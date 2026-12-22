package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/canvas"
	"github.com/enzoruiz/pepicanvas/backend/internal/locking"
	"github.com/enzoruiz/pepicanvas/backend/internal/outbox"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/httpapi"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/httpx"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres/pgtest"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/telemetry"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/tracing/tracingtest"
)

// Natural sizes of the media objects the transform tests place.
var (
	landscape = canvas.Aspect{Width: 1920, Height: 1080}
	portrait  = canvas.Aspect{Width: 1080, Height: 1920}
)

// seedMedia commits an image or video object keeping aspect on s's canvas,
// as an upload does, and returns its ID.
func (p *pgEnv) seedMedia(s streamer, op string, kind canvas.Kind, t canvas.Transform, aspect canvas.Aspect) string {
	p.t.Helper()
	result, err := p.canvases.Apply(context.Background(), s.key(), canvas.Operation{ID: op},
		canvas.CreateObject{Kind: kind, Content: "ref-" + op, Transform: t, Aspect: aspect})
	if err != nil {
		p.t.Fatalf("seed %s object: %v", kind, err)
	}
	return result.ObjectID
}

// placed is one object of a committed canvas: where it is and its order.
type placed struct {
	id string
	t  canvas.Transform
	z  int64
}

// expectOrder checks s's stored canvas holds exactly want, bottom first, at
// revision with its retained operations.
func (p *pgEnv) expectOrder(s streamer, revision int64, operations int, want ...placed) {
	p.t.Helper()
	loaded := p.load(s)
	got := make([]placed, 0, len(loaded.Objects))
	for _, o := range loaded.Objects {
		got = append(got, placed{o.ID, o.Transform, o.Z})
	}
	if loaded.Revision != revision || !reflect.DeepEqual(got, want) {
		p.t.Fatalf("stored canvas revision %d objects %+v, want revision %d objects %+v", loaded.Revision, got, revision, want)
	}
	if n := p.count("SELECT count(*) FROM canvas_operations WHERE tenant_id = $1 AND canvas_id = $2", s.tenantID, s.canvasID); n != operations {
		p.t.Fatalf("canvas_operations rows = %d, want %d", n, operations)
	}
}

// expectSnapshot checks the canvas s reads at path lists want, bottom first.
func (e *env) expectSnapshot(s signedIn, path string, want ...placed) {
	e.t.Helper()
	objects := e.snapshotObjects(s, path)
	if len(objects) != len(want) {
		e.t.Fatalf("snapshot objects = %v, want %+v", objects, want)
	}
	for i, o := range objects {
		w := want[i]
		if o["id"] != w.id || o["x"] != float64(w.t.X) || o["y"] != float64(w.t.Y) || o["width"] != float64(w.t.Width) ||
			o["height"] != float64(w.t.Height) || o["rotation"] != w.t.Rotation || o["z"] != float64(w.z) {
			e.t.Fatalf("snapshot object %d = %v, want %+v", i, o, w)
		}
	}
}

func asPlace(t canvas.Transform) place {
	return place{x: t.X, y: t.Y, width: t.Width, height: t.Height, rotation: t.Rotation}
}

// US-009 S4-S8, S11 (demonstration with three objects and two participants):
// the owner and a moderator move, resize, and rotate a text, an image, and a
// video, each under its own lock; every confirmed transform puts its object
// on top and persists for a fresh process. Taking and cancelling a lock (the
// editor's selection takes none), a transform without the lease, under
// another object's lease, or stretching an image changes neither the order
// nor the revision.
func TestPostgresTransformsPersistOnTopForTwoParticipants(t *testing.T) {
	server := pgtest.Start(t)
	p := openPGEnv(t, server)
	p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	bob := p.moderator(alice, "bob@example.com")

	textBox := canvas.Transform{X: 10, Y: 20, Width: 300, Height: 80}
	imageBox := canvas.Transform{X: 480, Y: 270, Width: 960, Height: 540}
	videoBox := canvas.Transform{X: 656, Width: 608, Height: 1080}
	text := expectMutated(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-tf-demo-01", "title", 48)), 1, 1)
	image := p.seedMedia(alice, "op-pg-tf-demo-02", canvas.KindImage, imageBox, landscape)
	video := p.seedMedia(alice, "op-pg-tf-demo-03", canvas.KindVideo, videoBox, portrait)
	start := []placed{{text, textBox, 1}, {image, imageBox, 2}, {video, videoBox, 3}}
	p.expectOrder(alice, 3, 3, start...)

	bobLock := p.lockObject(bob, alice.path, "op-pg-tf-acq-01", text)
	p.http.lockAction(bob, alice.path, bobLock, "release", releasing("op-pg-tf-rel-01", text, "cancelled"))
	p.expectOrder(alice, 3, 3, start...)

	moved := canvas.Transform{X: 100, Y: 50, Width: 1280, Height: 720, Rotation: 15}
	bobLock = p.lockObject(bob, alice.path, "op-pg-tf-acq-02", image)
	aliceLock := p.lockObject(alice.signedIn, alice.path, "op-pg-tf-acq-03", video)
	for name, c := range map[string]struct {
		s      signedIn
		body   map[string]any
		status int
		code   string
	}{
		"without a lock session":        {alice.signedIn, setTransform("op-pg-tf-demo-04", "", image, asPlace(moved)), http.StatusConflict, "not_lock_holder"},
		"under another object's lease":  {alice.signedIn, setTransform("op-pg-tf-demo-04", aliceLock, image, asPlace(moved)), http.StatusConflict, "not_lock_holder"},
		"stretching the image":          {bob, setTransform("op-pg-tf-demo-04", bobLock, image, place{width: 1280, height: 1280}), http.StatusBadRequest, "bad_request"},
		"turning the video into square": {alice.signedIn, setTransform("op-pg-tf-demo-04", aliceLock, video, place{width: 608, height: 608}), http.StatusBadRequest, "bad_request"},
	} {
		expectNamedError(t, name, p.mutateObject(c.s, alice.path, c.body), c.status, c.code)
		p.expectOrder(alice, 3, 3, start...)
	}

	expectMutated(t, p.mutateObject(bob, alice.path, setTransform("op-pg-tf-demo-04", bobLock, image, asPlace(moved))), 4, 4)
	p.http.lockAction(bob, alice.path, bobLock, "release", releasing("op-pg-tf-rel-02", image, "finished"))
	// 304 x 540 keeps 1080 x 1920 (303.75 from the height).
	shrunk := canvas.Transform{X: 1500, Y: 500, Width: 304, Height: 540, Rotation: 270}
	expectMutated(t, p.mutateObject(alice.signedIn, alice.path, setTransform("op-pg-tf-demo-05", aliceLock, video, asPlace(shrunk))), 5, 5)
	p.http.lockAction(alice.signedIn, alice.path, aliceLock, "release", releasing("op-pg-tf-rel-03", video, "finished"))
	// Text resizes freely.
	tall := canvas.Transform{X: -20, Y: 900, Width: 50, Height: 400, Rotation: 359.75}
	bobLock = p.lockObject(bob, alice.path, "op-pg-tf-acq-04", text)
	expectMutated(t, p.mutateObject(bob, alice.path, setTransform("op-pg-tf-demo-06", bobLock, text, asPlace(tall))), 6, 6)

	final := []placed{{image, moved, 4}, {video, shrunk, 5}, {text, tall, 6}}
	p.expectOrder(alice, 6, 6, final...)
	if n := p.count("SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1 AND kind = 'set_transform'", alice.tenantID); n != 3 {
		t.Fatalf("set_transform records = %d, want 3", n)
	}
	fresh := openPGEnv(t, server)
	fresh.http.expectSnapshot(alice.signedIn, alice.path, final...)
	fresh.http.expectSnapshot(bob, alice.path, final...)
	for _, o := range fresh.http.snapshotObjects(bob, alice.path) {
		var want any
		switch o["id"] {
		case image:
			want = map[string]any{"width": float64(1920), "height": float64(1080)}
		case video:
			want = map[string]any{"width": float64(1080), "height": float64(1920)}
		}
		if !reflect.DeepEqual(o["aspect"], want) {
			t.Fatalf("snapshot aspect of %v = %v, want %v", o["id"], o["aspect"], want)
		}
	}
}

// US-009 S7: transforms of two objects by two participants run at the same
// time and all commit, each object ending at one of its own placements with
// a distinct order; transforms of the same object under the other
// participant's lock session are all refused, also after the lease changes
// hands.
func TestPostgresTransformsOfDistinctObjectsRunInParallelUnderOneHolderEach(t *testing.T) {
	p := openPGEnv(t, pgtest.Start(t))
	p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	bob := p.moderator(alice, "bob@example.com")
	first := expectMutated(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-tf-par-01", "first", 48)), 1, 1)
	second := p.seedMedia(alice, "op-pg-tf-par-02", canvas.KindImage, canvas.Transform{Width: 1920, Height: 1080}, landscape)
	aliceLock := p.lockObject(alice.signedIn, alice.path, "op-pg-tf-acq-01", first)
	bobLock := p.lockObject(bob, alice.path, "op-pg-tf-acq-02", second)

	const n = 6
	type outcome struct {
		object string
		own    bool // sent under the session holding the object's lease
		want   place
		got    sent
	}
	var (
		mu       sync.Mutex
		outcomes []outcome
		wg       sync.WaitGroup
	)
	begin := make(chan struct{})
	submit := func(s signedIn, lock, object string, own bool, op string, pl place) {
		wg.Go(func() {
			<-begin
			got := send(p.http.handler, http.MethodPost, alice.path+"/objects/mutations", setTransform(op, lock, object, pl), withSession(s.token), withCSRF(s.csrf))
			mu.Lock()
			outcomes = append(outcomes, outcome{object, own, pl, got})
			mu.Unlock()
		})
	}
	for i := range n {
		submit(alice.signedIn, aliceLock, first, true, fmt.Sprintf("op-pg-tf-par-a%d", i), place{x: i, y: i, width: 10 + i, height: 300 - i, rotation: float64(i)})
		width := 160 * (i + 1)
		submit(bob, bobLock, second, true, fmt.Sprintf("op-pg-tf-par-b%d", i), place{x: -i, width: width, height: landscape.HeightFor(width), rotation: float64(10 * i)})
		// The same objects under the other participant's session.
		submit(bob, bobLock, first, false, fmt.Sprintf("op-pg-tf-par-x%d", i), place{width: 1, height: 1})
		submit(alice.signedIn, aliceLock, second, false, fmt.Sprintf("op-pg-tf-par-y%d", i), place{width: 16, height: 9})
	}
	close(begin)
	wg.Wait()

	committed := map[string][]place{}
	zs := map[float64]bool{}
	for _, o := range outcomes {
		switch {
		case o.own && o.got.status == http.StatusOK:
			var body map[string]any
			if err := json.Unmarshal([]byte(o.got.body), &body); err != nil || zs[body["z"].(float64)] {
				t.Fatalf("answer %s repeats an order", o.got.body)
			}
			zs[body["z"].(float64)] = true
			committed[o.object] = append(committed[o.object], o.want)
		case !o.own && o.got.status == http.StatusConflict && strings.Contains(o.got.body, "not_lock_holder"):
		default:
			t.Fatalf("transform of %s (own lease %v) = %d %s", o.object, o.own, o.got.status, o.got.body)
		}
	}
	if len(committed[first]) != n || len(committed[second]) != n {
		t.Fatalf("committed %d and %d transforms, want %d each", len(committed[first]), len(committed[second]), n)
	}
	loaded := p.load(alice)
	if loaded.Revision != 2+2*n {
		t.Fatalf("revision = %d, want %d", loaded.Revision, 2+2*n)
	}
	for _, o := range loaded.Objects {
		found := false
		for _, pl := range committed[o.ID] {
			found = found || asPlace(o.Transform) == pl
		}
		if !found {
			t.Fatalf("object %s ended at %+v, none of its own placements %+v", o.ID, o.Transform, committed[o.ID])
		}
	}
	if n := p.count("SELECT count(*) FROM canvas_operations WHERE tenant_id = $1 AND (operation_id LIKE 'op-pg-tf-par-x%' OR operation_id LIKE 'op-pg-tf-par-y%')", alice.tenantID); n != 0 {
		t.Fatalf("%d refused transforms were retained", n)
	}

	// The lease of first passes to bob: alice's next transform is refused.
	p.http.lockAction(alice.signedIn, alice.path, aliceLock, "release", releasing("op-pg-tf-rel-01", first, "finished"))
	bobFirst := p.http.lockAction(bob, alice.path, bobLock, "acquire", acquiring("op-pg-tf-acq-03", first))
	if got := decode(t, bobFirst); got["outcome"] != "granted" {
		t.Fatalf("bob's acquire = %v", got)
	}
	before := p.load(alice)
	expectError(t, p.mutateObject(alice.signedIn, alice.path, setTransform("op-pg-tf-par-late", aliceLock, first, place{width: 1, height: 1})), http.StatusConflict, "not_lock_holder")
	if after := p.load(alice); !reflect.DeepEqual(after, before) {
		t.Fatalf("a refused transform changed the canvas: %+v", after)
	}
}

// US-009 S10: a revoked moderator, an inactive subscription, and another
// tenant never confirm a transform; nothing is written, the order stays,
// and no refusal names the canvas or the object.
func TestPostgresTransformIsClosedToRevokedInactiveAndForeignCallers(t *testing.T) {
	p := openPGEnv(t, pgtest.Start(t))
	directory := p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	carol := p.streamer(op, "carol1", "carol@example.com")
	bob := p.moderator(alice, "bob@example.com")
	bobID := p.http.sessionAccount(bob)
	box := canvas.Transform{Width: 1920, Height: 1080}
	image := p.seedMedia(alice, "op-pg-tf-auth-01", canvas.KindImage, box, landscape)
	text := expectMutated(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-tf-auth-02", "on top", 48)), 2, 2)
	start := []placed{{image, box, 1}, {text, canvas.Transform{X: 10, Y: 20, Width: 300, Height: 80}, 2}}
	bobLock := p.lockObject(bob, alice.path, "op-pg-tf-acq-01", image)
	carolLock := p.lockObject(carol.signedIn, carol.path, "op-pg-tf-acq-02", image)
	moved := place{width: 960, height: 540}

	refused := func(name string, res *http.Response) {
		t.Helper()
		body := p.lastBody()
		expectNamedError(t, name, res, http.StatusForbidden, "forbidden")
		if strings.Contains(body, image) || strings.Contains(body, alice.canvasID) || strings.Contains(body, alice.tenantID) {
			t.Fatalf("%s: refusal reveals the canvas: %s", name, body)
		}
		p.expectOrder(alice, 2, 2, start...)
	}
	// carol holds a lease named like alice's image on her own canvas.
	refused("other tenant on alice's canvas", p.mutateObject(carol.signedIn, alice.path, setTransform("op-pg-tf-auth-03", carolLock, image, moved)))
	refused("other tenant, own canvas path", p.mutateObject(carol.signedIn, "/api/tenants/"+alice.tenantID+"/canvases/"+carol.canvasID, setTransform("op-pg-tf-auth-03", carolLock, image, moved)))
	refused("alice's object on carol's canvas", p.mutateObject(carol.signedIn, carol.path, setTransform("op-pg-tf-auth-03", carolLock, image, moved)))

	res := p.http.do(http.MethodPost, "/api/members/"+bobID+"/revoke", map[string]string{"operation_id": "op-pg-tf-revoke-01"}, withSession(alice.token), withCSRF(alice.csrf))
	if res.StatusCode != http.StatusOK {
		t.Fatalf("revoke moderator = %d %s", res.StatusCode, p.lastBody())
	}
	refused("revoked moderator", p.mutateObject(bob, alice.path, setTransform("op-pg-tf-auth-04", bobLock, image, moved)))
	pgEventually(t, "the revoked moderator's lock session to end", func() bool {
		return directory.Use(context.Background(), bobLock, alice.tenantID, bobID, func(*locking.Session) error { return nil }) != nil
	})

	aliceLock := p.lockObject(alice.signedIn, alice.path, "op-pg-tf-acq-03", image)
	p.http.deactivate(op, "op-pg-tf-deact-01", "alice@example.com")
	refused("inactive owner", p.mutateObject(alice.signedIn, alice.path, setTransform("op-pg-tf-auth-05", aliceLock, image, moved)))
	if n := p.count("SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1 AND kind = 'set_transform'", alice.tenantID); n != 0 {
		t.Fatalf("set_transform records = %d, want none", n)
	}
	// carol keeps transforming her own canvas.
	own := expectMutated(t, p.mutateObject(carol.signedIn, carol.path, createText("op-pg-tf-auth-06", "carol", 48)), 1, 1)
	lock := p.lockObject(carol.signedIn, carol.path, "op-pg-tf-acq-04", own)
	expectMutated(t, p.mutateObject(carol.signedIn, carol.path, setTransform("op-pg-tf-auth-07", lock, own, moved)), 2, 2)
}

// US-009 S10: two tenants transform their objects at the same time; each
// canvas ends with only its own objects in its own order, and no outbox
// record or retained operation of one names the other's objects.
func TestPostgresConcurrentTransformsOnTwoTenantsDoNotMix(t *testing.T) {
	p := openPGEnv(t, pgtest.Start(t))
	p.withLocks()
	op := p.operator("operator@example.com")
	type owner struct {
		s       streamer
		objects []string
		lock    string
	}
	owners := []*owner{{s: p.streamer(op, "alice1", "alice@example.com")}, {s: p.streamer(op, "carol1", "carol@example.com")}}
	for _, o := range owners {
		for i := range 3 {
			o.objects = append(o.objects, p.seedMedia(o.s, fmt.Sprintf("op-pg-tf-iso-%d", i), canvas.KindVideo, canvas.Transform{Width: 1920, Height: 1080}, landscape))
		}
		o.lock = p.http.openLock(o.s.signedIn, o.s.path)
		for i, object := range o.objects {
			p.http.lockAction(o.s.signedIn, o.s.path, o.lock, "acquire", acquiring(fmt.Sprintf("op-pg-tf-acq-%d", i), object))
		}
	}

	const rounds = 4
	var wg sync.WaitGroup
	results := make([][]sent, len(owners))
	begin := make(chan struct{})
	for i, o := range owners {
		results[i] = make([]sent, rounds*len(o.objects))
		for r := range rounds {
			for j, object := range o.objects {
				wg.Go(func() {
					<-begin
					width := 100*(i+1) + 10*r + j
					results[i][r*len(o.objects)+j] = send(p.http.handler, http.MethodPost, o.s.path+"/objects/mutations",
						setTransform(fmt.Sprintf("op-pg-tf-iso-%d-%d", r, j), o.lock, object, place{x: i, width: width, height: landscape.HeightFor(width)}),
						withSession(o.s.token), withCSRF(o.s.csrf))
				})
			}
		}
	}
	close(begin)
	wg.Wait()

	for i, o := range owners {
		for k, r := range results[i] {
			if r.status != http.StatusOK {
				t.Fatalf("owner %d transform %d = %d %s", i, k, r.status, r.body)
			}
		}
		loaded := p.load(o.s)
		if loaded.Revision != int64(3+rounds*3) || len(loaded.Objects) != 3 {
			t.Fatalf("owner %d canvas = %+v", i, loaded)
		}
		seen := map[int64]bool{}
		for k, object := range loaded.Objects {
			if !strings.Contains(strings.Join(o.objects, ","), object.ID) || object.Transform.X != i || object.Z < 4 || object.Z > 3+rounds*3 || seen[object.Z] {
				t.Fatalf("owner %d object %d = %+v", i, k, object)
			}
			seen[object.Z] = true
		}
		other := owners[1-i]
		for _, id := range other.objects {
			for _, table := range []string{"canvas_outbox", "canvas_operations"} {
				if n := p.count("SELECT count(*) FROM "+table+" WHERE tenant_id = $1 AND object_id = $2", o.s.tenantID, id); n != 0 {
					t.Fatalf("owner %d %s names %d of the other tenant's object", i, table, n)
				}
			}
		}
	}
}

// US-009 S14, CTRL-IDEM-01: a transform answer lost before and after a
// restart (a timeout and a reconnection with a new lock session) is replayed
// with the same body and one effect; another placement under the same
// operation ID is a conflict; at exactly the retention the ID starts a new
// transform.
func TestPostgresTransformReplayAndRetention(t *testing.T) {
	server := pgtest.Start(t)
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	clock := &pgClock{now: t0}
	const retention = postgres.DefaultOperationRetention
	options := []postgres.CanvasStoreOption{postgres.WithClock(clock.Now), postgres.WithRetention(retention)}
	p := openPGEnv(t, server, options...)
	p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	image := p.seedMedia(alice, "op-pg-tf-idem-00", canvas.KindImage, canvas.Transform{Width: 1920, Height: 1080}, landscape)
	other := expectMutated(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-tf-idem-01", "other", 48)), 2, 2)
	lock := p.lockObject(alice.signedIn, alice.path, "op-pg-tf-acq-01", image)
	moved := place{x: 7, y: 8, width: 960, height: 540, rotation: 33.25}
	transform := setTransform("op-pg-tf-idem-02", lock, image, moved)
	expectMutated(t, p.mutateObject(alice.signedIn, alice.path, transform), 3, 3)
	answer := p.lastBody()
	want := []placed{{other, canvas.Transform{X: 10, Y: 20, Width: 300, Height: 80}, 2}, {image, canvas.Transform{X: 7, Y: 8, Width: 960, Height: 540, Rotation: 33.25}, 3}}

	replay := func(p *pgEnv) {
		t.Helper()
		p.mutateObject(alice.signedIn, alice.path, transform)
		if got := p.lastBody(); got != answer {
			t.Fatalf("replay = %s, want %s", got, answer)
		}
		p.expectOrder(alice, 3, 3, want...)
	}
	replay(p)
	for name, pl := range map[string]place{"other x": {x: 8, y: 8, width: 960, height: 540, rotation: 33.25}, "other rotation": {x: 7, y: 8, width: 960, height: 540, rotation: 33.5}} {
		expectNamedError(t, name, p.mutateObject(alice.signedIn, alice.path, setTransform("op-pg-tf-idem-02", lock, image, pl)), http.StatusConflict, "conflict")
	}
	p.expectOrder(alice, 3, 3, want...)

	p.pool.Close()
	server.Restart(t)
	p = openPGEnv(t, server, options...)
	p.withLocks()
	transform["lock_session_id"] = p.lockObject(alice.signedIn, alice.path, "op-pg-tf-acq-02", image)
	replay(p)

	clock.Set(t0.Add(retention - time.Nanosecond))
	replay(p)
	clock.Set(t0.Add(retention))
	expectMutated(t, p.mutateObject(alice.signedIn, alice.path, transform), 4, 4)
	if n := p.count("SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1 AND kind = 'set_transform'", alice.tenantID); n != 2 {
		t.Fatalf("set_transform records = %d, want 2", n)
	}
}

// US-009 S9, S11, S13 (CTRL-CONS-01): a transform, its retained operation,
// and its outbox record commit in one transaction, so a failure at COMMIT
// leaves none. A process that confirms transforms and crashes before
// publishing confirms nothing in realtime; after a restart a reconnecting
// client's retry gets the confirmed answer, the publisher delivers every
// mutation in order with its correlation, and folding the delivered events
// gives exactly the persisted canvas.
func TestPostgresTransformsAreDeliveredAfterACrashAndConvergeWithTheStore(t *testing.T) {
	server := pgtest.Start(t)
	p := openPGEnv(t, server)
	p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	crashed := newPGHub(t)
	image := p.seedMedia(alice, "op-pg-tf-crash-0", canvas.KindImage, canvas.Transform{Width: 1920, Height: 1080}, landscape)
	text := expectMutated(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-tf-crash-1", "text", 48)), 2, 2)
	lock := p.lockObject(alice.signedIn, alice.path, "op-pg-tf-acq-01", image)

	installCommitFault(t, p.pool)
	expectError(t, p.mutateObject(alice.signedIn, alice.path, setTransform("op-pg-tf-crash-2", lock, image, place{width: 960, height: 540})), http.StatusInternalServerError, "internal")
	p.expectOrder(alice, 2, 2, placed{image, canvas.Transform{Width: 1920, Height: 1080}, 1}, placed{text, canvas.Transform{X: 10, Y: 20, Width: 300, Height: 80}, 2})
	if _, err := p.pool.Exec(context.Background(), "DROP TRIGGER fail_outbox_commit ON canvas_outbox"); err != nil {
		t.Fatalf("remove commit fault: %v", err)
	}

	first := setTransform("op-pg-tf-crash-2", lock, image, place{x: 5, width: 960, height: 540, rotation: 90})
	res := p.mutateObject(alice.signedIn, alice.path, first)
	expectMutated(t, res, 3, 3)
	answer := p.lastBody()
	correlations := map[string]string{"op-pg-tf-crash-2": res.Header.Get(httpx.CorrelationHeader)}
	textLock := p.lockObject(alice.signedIn, alice.path, "op-pg-tf-acq-02", text)
	res = p.mutateObject(alice.signedIn, alice.path, setTransform("op-pg-tf-crash-3", textLock, text, place{y: 600, width: 40, height: 40, rotation: 1}))
	expectMutated(t, res, 4, 4)
	correlations["op-pg-tf-crash-3"] = res.Header.Get(httpx.CorrelationHeader)
	events := postgres.NewOutboxStore(p.pool)
	if stats, err := events.Stats(context.Background(), alice.tenantID); err != nil || stats.Pending != 4 {
		t.Fatalf("Stats before publication = %+v, %v; want 4 pending", stats, err)
	}
	if got := pgHubEvents(t, crashed, alice.key()); len(got) != 0 {
		t.Fatalf("hub confirmed %+v before publication", got)
	}
	p.pool.Close()

	server.Restart(t)
	p = openPGEnv(t, server)
	p.withLocks()
	// The client lost the first answer and reconnects: its retry, under a
	// new lock session, gets the confirmed answer.
	first["lock_session_id"] = p.lockObject(alice.signedIn, alice.path, "op-pg-tf-acq-03", image)
	p.mutateObject(alice.signedIn, alice.path, first)
	if got := p.lastBody(); got != answer {
		t.Fatalf("retry after reconnecting = %s, want %s", got, answer)
	}
	events = postgres.NewOutboxStore(p.pool)
	hub := newPGHub(t)
	publisher, err := outbox.NewPublisher(outbox.Config{Store: events, Sink: outbox.NewHubSink(hub), PollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatalf("NewPublisher: %v", err)
	}
	if err := publisher.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = publisher.Close(context.Background()) })
	pgEventually(t, "every mutation to be delivered", func() bool {
		stats, err := events.Stats(context.Background(), alice.tenantID)
		return err == nil && stats.Pending == 0
	})

	remote := canvas.Canvas{Key: alice.key(), Dimensions: canvas.DefaultDimensions, Objects: []canvas.Object{}}
	delivered := pgHubEvents(t, hub, alice.key())
	if len(delivered) != 4 {
		t.Fatalf("hub has %d events, want 4", len(delivered))
	}
	for i, event := range delivered {
		var payload struct {
			Kind     string          `json:"kind"`
			Mutation json.RawMessage `json:"mutation"`
			Revision int64           `json:"revision"`
			ObjectID string          `json:"object_id"`
			Z        int64           `json:"z"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("event %d payload %s: %v", i, event.Payload, err)
		}
		mutation, err := outbox.DecodeMutation(payload.Kind, payload.Mutation)
		if err != nil {
			t.Fatalf("event %d mutation: %v", i, err)
		}
		if want, ok := correlations[event.OperationID]; ok && event.CorrelationID != want {
			t.Fatalf("event %d correlation = %q, want %q", i, event.CorrelationID, want)
		}
		if remote, err = canvas.Fold(remote, mutation, canvas.Result{Revision: payload.Revision, ObjectID: payload.ObjectID, Z: payload.Z}); err != nil {
			t.Fatalf("fold event %d: %v", i, err)
		}
	}
	if persisted := p.load(alice); !reflect.DeepEqual(remote, persisted) {
		t.Fatalf("remote state\n %+v\ndiffers from the persisted\n %+v", remote, persisted)
	}
	if got := pgHubEvents(t, crashed, alice.key()); len(got) != 0 {
		t.Fatalf("crashed hub confirmed %+v", got)
	}
}

// US-009 S16 (CTRL-TRACE-01): a transform runs in the http.request span of
// the route, whose trace is the request correlation, with one committed
// postgres span as its child; no span carries a token or an email.
func TestPostgresTransformIsTracedToPostgres(t *testing.T) {
	p := openPGEnv(t, pgtest.Start(t))
	p.withLocks()
	h := tracingtest.Start(t)
	locks := p.configure
	p.configure = func(config *httpapi.Config) {
		locks(config)
		config.Tracer = h.Tracer
	}
	p.serve(p.canvases)
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	image := p.seedMedia(alice, "op-pg-tf-trace-0", canvas.KindImage, canvas.Transform{Width: 1920, Height: 1080}, landscape)
	lock := p.lockObject(alice.signedIn, alice.path, "op-pg-tf-acq-01", image)

	res := p.mutateObject(alice.signedIn, alice.path, setTransform("op-pg-tf-trace-1", lock, image, place{width: 960, height: 540}))
	expectMutated(t, res, 2, 2)
	correlationID := res.Header.Get(httpx.CorrelationHeader)

	spans := h.Spans(t)
	var root *telemetry.SpanData
	for i, span := range spans {
		if span.Name == string(telemetry.SpanHTTPRequest) && span.TraceID == correlationID {
			root = &spans[i]
		}
	}
	if root == nil || root.Attributes["route"] != objectMutationsRoute[:telemetry.MaxAttributeBytes] || root.Attributes["status"] != "200" {
		t.Fatalf("http.request span of %s = %+v", correlationID, root)
	}
	var commits []telemetry.SpanData
	for _, span := range tracingtest.Named(spans, telemetry.SpanPostgres) {
		if span.TraceID == correlationID && span.ParentSpanID == root.SpanID {
			commits = append(commits, span)
		}
	}
	if len(commits) != 1 || commits[0].Attributes["operation"] != "canvas.apply" || commits[0].Attributes["outcome"] != "committed" {
		t.Fatalf("postgres spans of %s = %+v, want one committed canvas.apply", correlationID, commits)
	}
	if n := p.count("SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1 AND kind = 'set_transform' AND correlation_id = $2", alice.tenantID, correlationID); n != 1 {
		t.Fatalf("set_transform records with the request correlation = %d, want 1", n)
	}
	raw, err := json.Marshal(spans)
	if err != nil {
		t.Fatal(err)
	}
	for name, secret := range map[string]string{"session token": alice.token, "CSRF token": alice.csrf, "email": "example.com", "lock session": lock} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("exported spans carry the %s", name)
		}
	}
}

// US-009 S10 (L10, risk 2): a stretched size for an object missing from the
// canvas, or for another tenant's object ID, is the forbidden answer, never
// a bad request that would tell the object apart; nothing changes. S14: a
// transform refused as a bad request retains nothing, so the same operation
// ID with a valid size then commits.
func TestPostgresStretchedTransformOfAMissingObjectIsForbidden(t *testing.T) {
	p := openPGEnv(t, pgtest.Start(t))
	p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	carol := p.streamer(op, "carol1", "carol@example.com")
	box := canvas.Transform{Width: 1920, Height: 1080}
	image := p.seedMedia(alice, "op-pg-tf-ghost-0", canvas.KindImage, box, landscape)
	start := placed{image, box, 1}
	aliceLock := p.lockObject(alice.signedIn, alice.path, "op-pg-tf-acq-01", image)
	p.http.lockAction(alice.signedIn, alice.path, aliceLock, "acquire", acquiring("op-pg-tf-acq-02", "obj-ghost"))
	carolLock := p.lockObject(carol.signedIn, carol.path, "op-pg-tf-acq-03", image)
	stretched := place{width: 100, height: 100}

	for name, c := range map[string]struct {
		s    signedIn
		path string
		body map[string]any
	}{
		"missing object under alice's lease": {alice.signedIn, alice.path, setTransform("op-pg-tf-ghost-1", aliceLock, "obj-ghost", stretched)},
		"alice's image ID on carol's canvas": {carol.signedIn, carol.path, setTransform("op-pg-tf-ghost-2", carolLock, image, stretched)},
	} {
		res := p.mutateObject(c.s, c.path, c.body)
		body := p.lastBody()
		expectNamedError(t, name, res, http.StatusForbidden, "forbidden")
		if strings.Contains(body, image) || strings.Contains(body, "ghost") {
			t.Fatalf("%s: refusal names the object: %s", name, body)
		}
		p.expectOrder(alice, 1, 1, start)
	}
	if loaded := p.load(carol); loaded.Revision != 0 || len(loaded.Objects) != 0 {
		t.Fatalf("carol's canvas = %+v, want it untouched", loaded)
	}

	expectError(t, p.mutateObject(alice.signedIn, alice.path, setTransform("op-pg-tf-ghost-3", aliceLock, image, stretched)), http.StatusBadRequest, "bad_request")
	p.expectOrder(alice, 1, 1, start)
	expectMutated(t, p.mutateObject(alice.signedIn, alice.path, setTransform("op-pg-tf-ghost-3", aliceLock, image, place{width: 960, height: 540})), 2, 2)
	p.expectOrder(alice, 2, 2, placed{image, canvas.Transform{Width: 960, Height: 540}, 2})
}
