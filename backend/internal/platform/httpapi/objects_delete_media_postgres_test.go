package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/media"
	"github.com/enzoruiz/pepicanvas/backend/internal/outbox"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/httpapi"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/httpx"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/telemetry"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/tracing"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/tracing/tracingtest"
	"github.com/enzoruiz/pepicanvas/backend/internal/realtime"
)

// withMediaLocks adds the lock service to the media routes' configuration.
func (m *mediaEnv) withMediaLocks() {
	m.t.Helper()
	mediaConfig := m.configure
	m.withLocks()
	locks := m.configure
	m.configure = func(c *httpapi.Config) {
		mediaConfig(c)
		locks(c)
	}
	m.serve(m.canvases)
}

// deleteUnderLock takes the lease of object in a new lock session of s and
// deletes it through the object-mutation route.
func (m *mediaEnv) deleteUnderLock(s signedIn, path, op, object string) sent {
	m.t.Helper()
	lock := m.lockObject(s, path, op+"-acq", object)
	return send(m.http.handler, http.MethodPost, path+"/objects/mutations", deleteObject(op, lock, object), withSession(s.token), withCSRF(s.csrf))
}

// uploadPNG uploads a real PNG as ref, which creates its image object.
func (m *mediaEnv) uploadPNG(s streamer, op, ref string, side int) (uploadJSON, []byte) {
	m.t.Helper()
	m.faults.set(inspectAs(media.KindImage, "image/png"))
	defer m.faults.reset()
	data := pngOf(m.t, side, side)
	up := strictBody[uploadJSON](m.t, m.uploadAs(s.signedIn, s.path, op, ref, "image/png", data), http.StatusCreated)
	if up.ObjectID != up.AssetID {
		m.t.Fatalf("upload = %+v, want its image object", up)
	}
	return up, data
}

func (m *mediaEnv) storageKeyOf(assetID string) string {
	m.t.Helper()
	var key string
	if err := m.pool.QueryRow(context.Background(), "SELECT storage_key FROM media_assets WHERE asset_id = $1", assetID).Scan(&key); err != nil {
		m.t.Fatalf("storage key of %s: %v", assetID, err)
	}
	return key
}

// wantGone checks the answer for a deleted reference: the not-found body
// alone, naming neither the asset, the reference, nor a storage path.
func (m *mediaEnv) wantGone(s streamer, ref, assetID string) {
	m.t.Helper()
	answer := m.content(s.signedIn, s.path, ref)
	wantMediaError(m.t, answer, http.StatusNotFound, "not_found", "")
	for _, leaked := range []string{assetID, ref, "assets/", m.storageKeyOf(assetID)} {
		if strings.Contains(answer.body, leaked) || strings.Contains(strings.Join(answer.header.Values("ETag"), ","), leaked) {
			m.t.Fatalf("the answer for a deleted reference names %q: %s", leaked, answer.body)
		}
	}
	m.wantNotServed(s, assetID)
}

// US-010 S11, S12: deleting the object of an asset's last reference frees
// its bytes from the usage in the delete's commit, and the reference then
// answers not found without metadata; an asset still named by another
// reference stays counted and served. The reconciler deletes the released
// bytes only.
func TestMediaObjectDeleteReleasesTheLastReferenceAtOnce(t *testing.T) {
	m := newMediaEnv(t, httpapi.DefaultLimits)
	m.withMediaLocks()
	alice := m.streamer(m.op, "alice1", "alice@example.com")
	r := m.reconciler()
	a, dataA := m.uploadPNG(alice, "op-mdel-01", "ref-a", 64)
	b, dataB := m.uploadPNG(alice, "op-mdel-02", "ref-b", 32)
	strictBody[attachJSON](t, m.attach(alice.signedIn, alice.path, "op-mdel-03", b.AssetID, "ref-b2"), http.StatusOK)
	sizeA, sizeB := int64(len(dataA)), int64(len(dataB))
	if got := strictBody[usageJSON](t, m.getUsage(alice.signedIn, alice.path), http.StatusOK); got != usageFor(sizeA+sizeB, 0) {
		t.Fatalf("usage = %+v", got)
	}

	if res := m.deleteUnderLock(alice.signedIn, alice.path, "op-mdel-04", a.ObjectID); res.status != http.StatusOK {
		t.Fatalf("delete = %d %s", res.status, res.body)
	}
	if got := strictBody[usageJSON](t, m.getUsage(alice.signedIn, alice.path), http.StatusOK); got != usageFor(sizeB, 0) {
		t.Fatalf("usage after deleting the last reference = %+v, want %+v", got, usageFor(sizeB, 0))
	}
	m.wantGone(alice, "ref-a", a.AssetID)
	if objects := m.objects(alice); len(objects) != 1 || objects[0].ID != b.ObjectID {
		t.Fatalf("objects = %+v, want only %s", objects, b.ObjectID)
	}

	if res := m.deleteUnderLock(alice.signedIn, alice.path, "op-mdel-05", b.ObjectID); res.status != http.StatusOK {
		t.Fatalf("delete = %d %s", res.status, res.body)
	}
	m.wantUsage(alice, sizeB, 0)
	wantContent(t, m.content(alice.signedIn, alice.path, "ref-b2"), "image/png", b.AssetID, dataB)
	wantMediaError(t, m.content(alice.signedIn, alice.path, "ref-b"), http.StatusNotFound, "not_found", "")

	reconcile(t, r, 1)
	m.wantBucket()
	wantContent(t, m.content(alice.signedIn, alice.path, "ref-b2"), "image/png", b.AssetID, dataB)
	strictBody[detachJSON](t, m.detach(alice.signedIn, alice.path, "op-mdel-06", "ref-b2"), http.StatusOK)
	m.wantUsage(alice, 0, 0)
	reconcile(t, r, 1)
	m.wantBucket()
	if keys := m.minio.Keys(t); len(keys) != 0 {
		t.Fatalf("bucket keys = %v, want none", keys)
	}
}

// failingDeletes fails every Delete of the bucket while armed.
type failingDeletes struct {
	media.ObjectStore
	fail bool
}

func (f *failingDeletes) Delete(ctx context.Context, key string) error {
	if f.fail {
		return errors.New("storage unavailable")
	}
	return f.ObjectStore.Delete(ctx, key)
}

// US-010 S15 (CTRL-S3-01): each PostgreSQL/S3 transition of deleting a media
// object is interrupted: a delete failing at its commit, a delete committed
// whose answer was lost before the bytes were deleted, bytes deleted before
// the asset row was purged, and a failing storage delete. Each converges by
// reconciliation, never serves the released asset, and never deletes the
// bytes of the asset that stays.
func TestMediaObjectDeleteReconcilesEveryInterruptedTransition(t *testing.T) {
	m := newMediaEnv(t, httpapi.DefaultLimits)
	m.withMediaLocks()
	alice := m.streamer(m.op, "alice1", "alice@example.com")
	r := m.reconciler()
	kept, keptData := m.uploadPNG(alice, "op-ms3-00", "kept", 16)
	converged := func(t *testing.T, used int64) {
		t.Helper()
		m.wantUsage(alice, used, 0)
		m.wantBucket()
		wantContent(t, m.content(alice.signedIn, alice.path, "kept"), "image/png", kept.AssetID, keptData)
	}
	base := int64(len(keptData))

	t.Run("delete fails at its commit", func(t *testing.T) {
		up, data := m.uploadPNG(alice, "op-ms3-01", "ref-01", 20)
		lock := m.lockObject(alice.signedIn, alice.path, "op-ms3-acq-01", up.ObjectID)
		del := func() sent {
			return send(m.http.handler, http.MethodPost, alice.path+"/objects/mutations", deleteObject("op-ms3-02", lock, up.ObjectID), withSession(alice.token), withCSRF(alice.csrf))
		}
		installCommitFault(t, m.pool)
		res := del()
		if _, err := m.pool.Exec(context.Background(), "DROP TRIGGER fail_outbox_commit ON canvas_outbox; DROP FUNCTION fail_outbox_commit()"); err != nil {
			t.Fatalf("remove commit fault: %v", err)
		}
		expectSentError(t, res, http.StatusInternalServerError, "internal")
		reconcile(t, r, 0)
		converged(t, base+int64(len(data)))
		wantContent(t, m.content(alice.signedIn, alice.path, "ref-01"), "image/png", up.AssetID, data)
		if res := del(); res.status != http.StatusOK {
			t.Fatalf("delete after the fault = %d %s", res.status, res.body)
		}
		reconcile(t, r, 1)
		converged(t, base)
	})
	t.Run("delete committed, answer lost before the bytes are deleted", func(t *testing.T) {
		up, _ := m.uploadPNG(alice, "op-ms3-03", "ref-03", 20)
		key := m.storageKeyOf(up.AssetID)
		lock := m.lockObject(alice.signedIn, alice.path, "op-ms3-acq-03", up.ObjectID)
		first := send(m.http.handler, http.MethodPost, alice.path+"/objects/mutations", deleteObject("op-ms3-04", lock, up.ObjectID), withSession(alice.token), withCSRF(alice.csrf))
		if first.status != http.StatusOK {
			t.Fatalf("delete = %d %s", first.status, first.body)
		}
		m.wantGone(alice, "ref-03", up.AssetID)
		if !m.minio.Exists(t, key) {
			t.Fatal("the bytes were deleted before reconciliation")
		}
		m.wantUsage(alice, base, 0)
		// The client retries the lost answer: the same body, no second release.
		again := send(m.http.handler, http.MethodPost, alice.path+"/objects/mutations", deleteObject("op-ms3-04", lock, up.ObjectID), withSession(alice.token), withCSRF(alice.csrf))
		if again.status != http.StatusOK || again.body != first.body {
			t.Fatalf("retry = %d %s, want %s", again.status, again.body, first.body)
		}
		m.wantUsage(alice, base, 0)
		reconcile(t, r, 1)
		converged(t, base)
	})
	t.Run("bytes deleted, crash before the asset row is purged", func(t *testing.T) {
		up, _ := m.uploadPNG(alice, "op-ms3-05", "ref-05", 20)
		if res := m.deleteUnderLock(alice.signedIn, alice.path, "op-ms3-06", up.ObjectID); res.status != http.StatusOK {
			t.Fatalf("delete = %d %s", res.status, res.body)
		}
		if err := m.storage.Delete(context.Background(), m.storageKeyOf(up.AssetID)); err != nil {
			t.Fatal(err)
		}
		m.wantGone(alice, "ref-05", up.AssetID)
		reconcile(t, r, 1)
		converged(t, base)
		if n := m.count("SELECT count(*) FROM media_assets WHERE asset_id = $1", up.AssetID); n != 0 {
			t.Fatalf("asset rows = %d, want the purged asset forgotten", n)
		}
	})
	t.Run("storage delete fails, a later pass converges", func(t *testing.T) {
		up, _ := m.uploadPNG(alice, "op-ms3-07", "ref-07", 20)
		if res := m.deleteUnderLock(alice.signedIn, alice.path, "op-ms3-08", up.ObjectID); res.status != http.StatusOK {
			t.Fatalf("delete = %d %s", res.status, res.body)
		}
		storage := &failingDeletes{ObjectStore: m.storage, fail: true}
		failing, err := media.NewReconciler(media.ReconcilerConfig{Store: m.store, Storage: storage, Now: func() time.Time { return time.Now().Add(2 * time.Hour) }})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = failing.Close(context.Background()) })
		report, _ := failing.Run(context.Background(), "")
		if report.Failures == 0 || report.Purged != 0 {
			t.Fatalf("pass with a failing storage = %+v, want a failure and nothing purged", report)
		}
		m.wantGone(alice, "ref-07", up.AssetID)
		m.wantUsage(alice, base, 0)
		storage.fail = false
		if report, err := failing.Run(context.Background(), ""); err != nil || report.Purged != 1 || report.Failures != 0 {
			t.Fatalf("pass after the storage recovered = %+v, %v; want the asset purged", report, err)
		}
		converged(t, base)
	})
}

// expectSentError checks the exact error body of a sent request.
func expectSentError(t *testing.T, s sent, status int, code string) {
	t.Helper()
	want := `{"error":"` + code + `","correlation_id":"` + s.header.Get(httpx.CorrelationHeader) + `"}`
	if s.status != status || strings.TrimSpace(s.body) != want {
		t.Fatalf("answer = %d %s, want %d %s", s.status, s.body, status, want)
	}
}

// US-010 S14 (CTRL-CONS-01): deleting a media object commits the delete and
// the usage release, with their outbox records under the request
// correlation, in one transaction; a process that confirms the delete and
// crashes before publishing confirms nothing in realtime, and after a
// restart the publisher delivers both, so the actor drops the object and
// learns the freed usage.
func TestMediaObjectDeleteIsDeliveredAfterACrashBeforePublish(t *testing.T) {
	m := newMediaEnv(t, httpapi.DefaultLimits)
	m.withMediaLocks()
	alice := m.streamer(m.op, "alice1", "alice@example.com")
	crashed := newPGHub(t)
	up, _ := m.uploadPNG(alice, "op-mcons-01", "ref-01", 24)
	res := m.deleteUnderLock(alice.signedIn, alice.path, "op-mcons-02", up.ObjectID)
	if res.status != http.StatusOK {
		t.Fatalf("delete = %d %s", res.status, res.body)
	}
	correlationID := res.header.Get(httpx.CorrelationHeader)
	for _, kind := range []string{"delete_object", "media_usage"} {
		if n := m.count("SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1 AND operation_id = 'op-mcons-02' AND kind = $2 AND correlation_id = $3",
			alice.tenantID, kind, correlationID); n != 1 {
			t.Fatalf("%s records of the delete = %d, want 1", kind, n)
		}
	}
	if got := pgHubEvents(t, crashed, alice.key()); len(got) != 0 {
		t.Fatalf("hub confirmed %+v before publication", got)
	}
	m.pool.Close()

	m.server.Restart(t)
	p := openPGEnv(t, m.server)
	events := postgres.NewOutboxStore(p.pool)
	hub := newPGHub(t)
	publisher, err := outbox.NewPublisher(outbox.Config{Store: events, Sink: outbox.NewHubSink(hub), PollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := publisher.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = publisher.Close(context.Background()) })
	pgEventually(t, "every record to be delivered", func() bool {
		stats, err := events.Stats(context.Background(), alice.tenantID)
		return err == nil && stats.Pending == 0
	})
	delivered := pgHubEvents(t, hub, alice.key())
	var kinds []realtime.Kind
	for _, event := range delivered {
		if event.CorrelationID == correlationID {
			kinds = append(kinds, event.Kind)
			if event.Kind == realtime.KindDelete && event.ObjectID != up.ObjectID {
				t.Fatalf("delete event = %+v, want object %s", event, up.ObjectID)
			}
			if event.Kind == realtime.KindUsage && !strings.Contains(string(event.Payload), `"used_bytes":0`) {
				t.Fatalf("usage event payload = %s, want the freed usage", event.Payload)
			}
		}
	}
	slices.Sort(kinds)
	if want := []realtime.Kind{realtime.KindDelete, realtime.KindUsage}; !slices.Equal(kinds, want) {
		t.Fatalf("delivered events of the delete = %v, want %v (all: %+v)", kinds, want, delivered)
	}
	if got := pgHubEvents(t, crashed, alice.key()); len(got) != 0 {
		t.Fatalf("crashed hub confirmed %+v", got)
	}
	if loaded, err := p.canvases.Load(context.Background(), alice.key()); err != nil || len(loaded.Objects) != 0 {
		t.Fatalf("canvas after restart = %+v, %v; want no object", loaded, err)
	}
}

// US-010 S18 (CTRL-TRACE-01): a media object delete is one trace under the
// request correlation: the http.request span, its postgres commit, and,
// past the outbox, the delivery of the delete and usage records to the
// realtime actor; no span carries the reference or the storage key.
func TestMediaObjectDeleteIsTracedToTheActor(t *testing.T) {
	m := newMediaEnv(t, httpapi.DefaultLimits)
	m.withMediaLocks()
	h := tracingtest.Start(t)
	configure := m.configure
	m.configure = func(c *httpapi.Config) {
		configure(c)
		c.Tracer = h.Tracer
	}
	m.serve(m.canvases)
	alice := m.streamer(m.op, "alice1", "alice@example.com")
	up, _ := m.uploadPNG(alice, "op-mtrace-01", "ref-decoy-trace-5e1", 24)
	key := m.storageKeyOf(up.AssetID)
	hub := newPGHub(t)
	publisher, err := outbox.NewPublisher(outbox.Config{
		Store: postgres.NewOutboxStore(m.pool), Sink: tracing.Sink(outbox.NewHubSink(tracing.Actor(hub, h.Tracer)), h.Tracer),
		PollInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := publisher.Start(); err != nil {
		t.Fatal(err)
	}
	res := m.deleteUnderLock(alice.signedIn, alice.path, "op-mtrace-02", up.ObjectID)
	if res.status != http.StatusOK {
		t.Fatalf("delete = %d %s", res.status, res.body)
	}
	id := res.header.Get(httpx.CorrelationHeader)
	pgEventually(t, "the delete's records to be delivered", func() bool {
		return m.count("SELECT count(*) FROM canvas_outbox WHERE correlation_id = $1 AND outcome = 'delivered'", id) == 2
	})
	if err := publisher.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	var trace []telemetry.SpanData
	all := h.Spans(t)
	for _, span := range all {
		if span.TraceID == id {
			trace = append(trace, span)
		}
	}
	var root *telemetry.SpanData
	for i, span := range trace {
		if span.Name == string(telemetry.SpanHTTPRequest) {
			root = &trace[i]
		}
	}
	if root == nil || root.ParentSpanID != "" || root.Attributes["status"] != "200" || root.Attributes["route"] != objectMutationsRoute[:telemetry.MaxAttributeBytes] {
		t.Fatalf("request span = %+v", root)
	}
	var commits, delivers []string
	for _, span := range trace {
		switch span.Name {
		case string(telemetry.SpanPostgres):
			if span.ParentSpanID == root.SpanID {
				commits = append(commits, span.Attributes["operation"]+":"+span.Attributes["outcome"])
			}
		case string(telemetry.SpanOutboxDeliver):
			delivers = append(delivers, span.Attributes["kind"]+":"+span.Attributes["outcome"])
			submits := 0
			for _, child := range tracingtest.Named(trace, telemetry.SpanRealtimeSubmit) {
				if child.ParentSpanID == span.SpanID {
					submits++
				}
			}
			if submits != 1 {
				t.Errorf("outbox.deliver %s has %d realtime.submit children", span.SpanID, submits)
			}
		}
	}
	slices.Sort(delivers)
	if !slices.Contains(commits, "canvas.apply:committed") || !slices.Equal(delivers, []string{"media_usage:delivered", "mutation:delivered"}) {
		t.Fatalf("commits %v, deliveries %v; want the canvas commit and both records delivered", commits, delivers)
	}
	raw, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{"ref-decoy-trace-5e1", key, alice.token, alice.csrf, "example.com"} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("spans carry %q", leaked)
		}
	}
	if line := logLine(m.http.logs.String(), "canvas object mutation confirmed", id); line == nil || line["type"] != "delete_object" {
		t.Fatalf("no correlated delete log: %s", m.http.logs.String())
	}
}
