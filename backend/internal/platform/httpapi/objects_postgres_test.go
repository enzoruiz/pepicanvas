package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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

const objectMutationsRoute = "POST /api/tenants/{tenantID}/canvases/{canvasID}/objects/mutations"

func (p *pgEnv) mutateObject(s signedIn, path string, body any, extra ...option) *http.Response {
	p.t.Helper()
	return p.http.mutateObject(s, path, body, extra...)
}

// lockObject opens a lock session of s on the canvas at path and takes the
// lease on object.
func (p *pgEnv) lockObject(s signedIn, path, op, object string) string {
	p.t.Helper()
	id := p.http.openLock(s, path)
	res := p.http.lockAction(s, path, id, "acquire", acquiring(op, object))
	if got := decode(p.t, res); res.StatusCode != http.StatusOK || got["outcome"] != "granted" {
		p.t.Fatalf("acquire %s = %d %v, want granted", object, res.StatusCode, got)
	}
	return id
}

// expectRows checks the committed text objects of s's canvas, in z order,
// with its revision and its retained operation and outbox rows.
func (p *pgEnv) expectRows(s streamer, revision int64, operations, records int, texts ...[2]any) {
	p.t.Helper()
	loaded := p.load(s)
	if loaded.Revision != revision || len(loaded.Objects) != len(texts) {
		p.t.Fatalf("stored canvas = revision %d objects %+v, want revision %d with %d texts", loaded.Revision, loaded.Objects, revision, len(texts))
	}
	for i, o := range loaded.Objects {
		if o.Kind != canvas.KindText || o.Content != texts[i][0] || o.TextSize != texts[i][1] {
			p.t.Fatalf("stored object %d = %+v, want text %q size %v", i, o, texts[i][0], texts[i][1])
		}
	}
	if got := p.count("SELECT count(*) FROM canvas_operations WHERE tenant_id = $1 AND canvas_id = $2", s.tenantID, s.canvasID); got != operations {
		p.t.Fatalf("canvas_operations rows = %d, want %d", got, operations)
	}
	if got := p.count("SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1 AND canvas_id = $2", s.tenantID, s.canvasID); got != records {
		p.t.Fatalf("canvas_outbox rows = %d, want %d", got, records)
	}
}

// S3, S4, S6, S7, S19: text at the inclusive limits is created without a
// lock and read back with its line breaks; an edit needs the session holding
// the object's lease, is refused for any other session without a write, and
// persists content, line breaks, and size for a fresh process.
func TestPostgresTextCreateAndLockedEditPersist(t *testing.T) {
	server := pgtest.Start(t)
	p := openPGEnv(t, server)
	p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	bob := p.moderator(alice, "bob@example.com")

	longest := strings.Repeat("é", canvas.MaxTextCharacters)
	lines := "one\n\n  three\n"
	object := expectMutated(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-txt-ok-001", lines, canvas.MinTextSize)), 1, 1)
	expectMutated(t, p.mutateObject(bob, alice.path, createText("op-pg-txt-ok-002", longest, canvas.MaxTextSize)), 2, 2)
	p.http.expectTexts(bob, alice.path, [2]any{lines, 12}, [2]any{longest, 200})
	p.expectRows(alice, 2, 2, 2, [2]any{lines, 12}, [2]any{longest, 200})

	// No lock, and a lock session of the other participant without the
	// lease, are refused without a write.
	expectError(t, p.mutateObject(alice.signedIn, alice.path, setText("op-pg-txt-ed-001", "", object, "nope", 40)), http.StatusConflict, "not_lock_holder")
	aliceLock := p.lockObject(alice.signedIn, alice.path, "op-pg-txt-acq-001", object)
	bobLock := p.http.openLock(bob, alice.path)
	res := p.http.lockAction(bob, alice.path, bobLock, "acquire", acquiring("op-pg-txt-acq-002", object))
	if got := decode(t, res); got["outcome"] != "denied" {
		t.Fatalf("second acquire = %v, want denied while alice holds it", got)
	}
	expectError(t, p.mutateObject(bob, alice.path, setText("op-pg-txt-ed-001", bobLock, object, "nope", 40)), http.StatusConflict, "not_lock_holder")
	p.expectRows(alice, 2, 2, 2, [2]any{lines, 12}, [2]any{longest, 200})

	edited := "edited\nsecond line\n"
	if got := expectMutated(t, p.mutateObject(alice.signedIn, alice.path, setText("op-pg-txt-ed-001", aliceLock, object, edited, 200)), 3, 0); got != object {
		t.Fatalf("edited object = %s, want %s", got, object)
	}

	// Once alice releases, bob holds the lease and alice's edits are refused.
	p.http.lockAction(alice.signedIn, alice.path, aliceLock, "release", releasing("op-pg-txt-rel-001", object, "finished"))
	res = p.http.lockAction(bob, alice.path, bobLock, "acquire", acquiring("op-pg-txt-acq-003", object))
	if got := decode(t, res); got["outcome"] != "granted" {
		t.Fatalf("acquire after release = %v, want granted", got)
	}
	expectError(t, p.mutateObject(alice.signedIn, alice.path, setText("op-pg-txt-ed-002", aliceLock, object, "late", 40)), http.StatusConflict, "not_lock_holder")
	expectMutated(t, p.mutateObject(bob, alice.path, setText("op-pg-txt-ed-003", bobLock, object, edited+"by bob", 13)), 4, 0)

	fresh := openPGEnv(t, server)
	fresh.http.expectTexts(alice.signedIn, alice.path, [2]any{edited + "by bob", 13}, [2]any{longest, 200})
	fresh.expectRows(alice, 4, 4, 4, [2]any{edited + "by bob", 13}, [2]any{longest, 200})
	if n := fresh.count("SELECT count(*) FROM canvas_objects WHERE tenant_id = $1 AND object_id = $2 AND text_size = 13 AND content = $3", alice.tenantID, object, edited+"by bob"); n != 1 {
		t.Fatalf("stored text rows = %d, want 1", n)
	}
}

// S5 over PostgreSQL: one invalid text of each class changes nothing.
func TestPostgresInvalidTextChangesNothing(t *testing.T) {
	p := openPGEnv(t, pgtest.Start(t))
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	expectMutated(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-txt-seed-01", "seed", 48)), 1, 1)

	for name, body := range map[string]map[string]any{
		"501 characters": createText("op-pg-txt-bad-001", strings.Repeat("a", 501), 48),
		"empty":          createText("op-pg-txt-bad-001", "", 48),
		"only spaces":    createText("op-pg-txt-bad-001", " \n ", 48),
		"size 11":        createText("op-pg-txt-bad-001", "hello", 11),
		"size 201":       createText("op-pg-txt-bad-001", "hello", 201),
	} {
		t.Run(name, func(t *testing.T) {
			expectError(t, p.mutateObject(alice.signedIn, alice.path, body), http.StatusBadRequest, "bad_request")
			p.expectRows(alice, 1, 1, 1, [2]any{"seed", 48})
		})
	}
}

// S8: a disconnection during an edit (the lock session ends) keeps the last
// confirmed text and frees the lock at once, as US-020 does; a late edit
// through the ended session is refused, and a new session edits again.
func TestPostgresTextEditAfterADisconnectionKeepsTheConfirmedText(t *testing.T) {
	p := openPGEnv(t, pgtest.Start(t))
	p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	bob := p.moderator(alice, "bob@example.com")
	object := expectMutated(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-txt-dis-01", "draft", 48)), 1, 1)
	aliceLock := p.lockObject(alice.signedIn, alice.path, "op-pg-txt-acq-001", object)
	expectMutated(t, p.mutateObject(alice.signedIn, alice.path, setText("op-pg-txt-dis-02", aliceLock, object, "confirmed", 60)), 2, 0)

	if res := p.http.endLock(alice.signedIn, alice.path, aliceLock); res.StatusCode != http.StatusNoContent {
		t.Fatalf("end lock session = %d", res.StatusCode)
	}
	expectError(t, p.mutateObject(alice.signedIn, alice.path, setText("op-pg-txt-dis-03", aliceLock, object, "unconfirmed", 60)), http.StatusGone, "lock_session_gone")
	p.http.expectLocks(bob, alice.path, lockList())
	p.expectRows(alice, 2, 2, 2, [2]any{"confirmed", 60})

	bobLock := p.lockObject(bob, alice.path, "op-pg-txt-acq-002", object)
	expectMutated(t, p.mutateObject(bob, alice.path, setText("op-pg-txt-dis-04", bobLock, object, "resumed", 60)), 3, 0)
	p.http.expectTexts(alice.signedIn, alice.path, [2]any{"resumed", 60})
}

// S9, S10: a revoked moderator, an inactive subscription, and another
// tenant can neither read nor edit; nothing is written and no refusal names
// the text. The revoked moderator's lock session is ended.
func TestPostgresTextIsClosedToRevokedInactiveAndForeignCallers(t *testing.T) {
	p := openPGEnv(t, pgtest.Start(t))
	directory := p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	carol := p.streamer(op, "carol1", "carol@example.com")
	bob := p.moderator(alice, "bob@example.com")
	bobID := p.http.sessionAccount(bob)
	const secret = "alice's private text"
	object := expectMutated(t, p.mutateObject(bob, alice.path, createText("op-pg-txt-auth-01", secret, 48)), 1, 1)
	bobLock := p.lockObject(bob, alice.path, "op-pg-txt-acq-001", object)

	res := p.http.do(http.MethodPost, "/api/members/"+bobID+"/revoke", map[string]string{"operation_id": "op-pg-txt-revoke-01"}, withSession(alice.token), withCSRF(alice.csrf))
	if res.StatusCode != http.StatusOK {
		t.Fatalf("revoke moderator = %d %s", res.StatusCode, p.lastBody())
	}
	refused := func(name string, res *http.Response) {
		t.Helper()
		body := p.lastBody()
		expectError(t, res, http.StatusForbidden, "forbidden")
		if strings.Contains(body, "private") || strings.Contains(body, object) || strings.Contains(body, alice.canvasID) {
			t.Fatalf("%s: refusal reveals the canvas: %s", name, body)
		}
	}
	for name, s := range map[string]signedIn{"revoked moderator": bob, "other tenant": carol.signedIn} {
		refused(name+" reads", p.http.do(http.MethodGet, alice.path, nil, withSession(s.token)))
		refused(name+" creates", p.mutateObject(s, alice.path, createText("op-pg-txt-auth-02", "x", 48)))
	}
	refused("revoked moderator edits", p.mutateObject(bob, alice.path, setText("op-pg-txt-auth-03", bobLock, object, "x", 48)))
	pgEventually(t, "the revoked moderator's lock session to end", func() bool {
		return directory.Use(context.Background(), bobLock, alice.tenantID, bobID, func(*locking.Session) error { return nil }) != nil
	})
	p.expectRows(alice, 1, 1, 1, [2]any{secret, 48})

	p.http.deactivate(op, "op-pg-txt-deact-01", "alice@example.com")
	refused("inactive owner reads", p.http.do(http.MethodGet, alice.path, nil, withSession(alice.token)))
	refused("inactive owner creates", p.mutateObject(alice.signedIn, alice.path, createText("op-pg-txt-auth-04", "x", 48)))
	p.expectRows(alice, 1, 1, 1, [2]any{secret, 48})
	p.expectRows(carol, 0, 0, 0)

	// The other tenant keeps editing its own canvas.
	expectMutated(t, p.mutateObject(carol.signedIn, carol.path, createText("op-pg-txt-auth-05", "carol", 48)), 1, 1)
}

// S10: two tenants edit their canvases at the same time, each under its own
// lock; every edit lands on its own canvas and outbox, and an object ID of
// the other tenant is the forbidden answer on one's own canvas.
func TestPostgresConcurrentTextEditsOnTwoCanvasesDoNotMix(t *testing.T) {
	p := openPGEnv(t, pgtest.Start(t))
	p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	carol := p.streamer(op, "carol1", "carol@example.com")
	type editor struct {
		s      streamer
		name   string
		object string
		lock   string
	}
	editors := []*editor{{s: alice, name: "alice"}, {s: carol, name: "carol"}}
	for _, e := range editors {
		e.object = expectMutated(t, p.mutateObject(e.s.signedIn, e.s.path, createText("op-pg-txt-iso-00", e.name+" start", 48)), 1, 1)
		e.lock = p.lockObject(e.s.signedIn, e.s.path, "op-pg-txt-acq-001", e.object)
	}

	const n = 8
	results := make([][]sent, len(editors))
	begin := make(chan struct{})
	var wg sync.WaitGroup
	for i, e := range editors {
		results[i] = make([]sent, n)
		for j := range n {
			wg.Go(func() {
				<-begin
				results[i][j] = send(p.http.handler, http.MethodPost, e.s.path+"/objects/mutations",
					setText(fmt.Sprintf("op-pg-txt-iso-%02d", j+1), e.lock, e.object, fmt.Sprintf("%s edit %d\nline", e.name, j), 20+j),
					withSession(e.s.token), withCSRF(e.s.csrf))
			})
		}
	}
	close(begin)
	wg.Wait()

	for i, e := range editors {
		for j, r := range results[i] {
			if r.status != http.StatusOK {
				t.Fatalf("%s edit %d = %d %s", e.name, j, r.status, r.body)
			}
		}
		loaded := p.load(e.s)
		if loaded.Revision != n+1 || len(loaded.Objects) != 1 || !strings.HasPrefix(loaded.Objects[0].Content, e.name+" edit ") {
			t.Fatalf("%s canvas = %+v", e.name, loaded)
		}
		other := editors[1-i].name
		if n := p.count("SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1 AND mutation::text LIKE $2", e.s.tenantID, "%"+other+"%"); n != 0 {
			t.Fatalf("%s outbox holds %d records of %s", e.name, n, other)
		}
		if records := p.count("SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1 AND kind = 'set_text'", e.s.tenantID); records != n {
			t.Fatalf("%s set_text records = %d, want %d", e.name, records, n)
		}
	}

	// alice takes the lease of carol's object ID on her own canvas: the
	// edit is refused without naming carol's object.
	res := p.http.lockAction(alice.signedIn, alice.path, editors[0].lock, "acquire", acquiring("op-pg-txt-acq-002", editors[1].object))
	if got := decode(t, res); got["outcome"] != "granted" {
		t.Fatalf("acquire = %v", got)
	}
	res = p.mutateObject(alice.signedIn, alice.path, setText("op-pg-txt-iso-99", editors[0].lock, editors[1].object, "overwrite", 48))
	body := p.lastBody()
	expectError(t, res, http.StatusForbidden, "forbidden")
	if strings.Contains(body, "carol") || strings.Contains(body, carol.canvasID) {
		t.Fatalf("refusal reveals carol's canvas: %s", body)
	}
	if loaded := p.load(carol); loaded.Revision != n+1 || !strings.HasPrefix(loaded.Objects[0].Content, "carol edit ") {
		t.Fatalf("carol's canvas = %+v", loaded)
	}
}

// S13, CTRL-IDEM-01: a create and a locked edit replay the same answer with
// one effect before and after a database restart and over a new lock
// session; a different payload under the same operation ID is a conflict;
// at exactly the retention the operation ID starts a new mutation.
func TestPostgresTextReplayAndRetention(t *testing.T) {
	server := pgtest.Start(t)
	t0 := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	clock := &pgClock{now: t0}
	const retention = postgres.DefaultOperationRetention
	options := []postgres.CanvasStoreOption{postgres.WithClock(clock.Now), postgres.WithRetention(retention)}
	p := openPGEnv(t, server, options...)
	p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")

	create := createText("op-pg-txt-idem-01", "hello\nworld", 48)
	object := expectMutated(t, p.mutateObject(alice.signedIn, alice.path, create), 1, 1)
	created := p.lastBody()
	lock := p.lockObject(alice.signedIn, alice.path, "op-pg-txt-acq-001", object)
	edit := setText("op-pg-txt-idem-02", lock, object, "edited", 60)
	expectMutated(t, p.mutateObject(alice.signedIn, alice.path, edit), 2, 0)
	edited := p.lastBody()

	replay := func(p *pgEnv, body map[string]any, want string) {
		t.Helper()
		p.mutateObject(alice.signedIn, alice.path, body)
		if got := p.lastBody(); got != want {
			t.Fatalf("replay = %s, want %s", got, want)
		}
	}
	replay(p, create, created)
	replay(p, edit, edited)
	expectError(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-txt-idem-01", "hello world", 48)), http.StatusConflict, "conflict")
	expectError(t, p.mutateObject(alice.signedIn, alice.path, setText("op-pg-txt-idem-02", lock, object, "edited", 61)), http.StatusConflict, "conflict")
	p.expectRows(alice, 2, 2, 2, [2]any{"edited", 60})

	// A timeout and a reconnection: the server restarts, the editor opens a
	// new lock session and takes the lease again.
	p.pool.Close()
	server.Restart(t)
	p = openPGEnv(t, server, options...)
	p.withLocks()
	replay(p, create, created)
	lock = p.lockObject(alice.signedIn, alice.path, "op-pg-txt-acq-002", object)
	edit["lock_session_id"] = lock
	replay(p, edit, edited)
	p.expectRows(alice, 2, 2, 2, [2]any{"edited", 60})

	clock.Set(t0.Add(retention - time.Nanosecond))
	replay(p, create, created)
	clock.Set(t0.Add(retention))
	expectMutated(t, p.mutateObject(alice.signedIn, alice.path, create), 3, 2)
	// Both earlier operations expired together; only the new one is retained.
	p.expectRows(alice, 3, 1, 3, [2]any{"edited", 60}, [2]any{"hello\nworld", 48})
}

// S12 (CTRL-CONS-01), S18: the text, its retained operation, and its outbox
// record commit in one transaction, so a failure at COMMIT leaves none; a
// process that confirms text and crashes before publishing confirms nothing
// in realtime, and after a restart the publisher delivers every mutation in
// order with the request correlation.
func TestPostgresTextIsDeliveredAfterACrashBeforePublish(t *testing.T) {
	server := pgtest.Start(t)
	p := openPGEnv(t, server)
	p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	crashed := newPGHub(t)

	installCommitFault(t, p.pool)
	expectError(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-txt-crash-0", "lost", 48)), http.StatusInternalServerError, "internal")
	p.expectRows(alice, 0, 0, 0)
	if _, err := p.pool.Exec(context.Background(), "DROP TRIGGER fail_outbox_commit ON canvas_outbox"); err != nil {
		t.Fatalf("remove commit fault: %v", err)
	}

	res := p.mutateObject(alice.signedIn, alice.path, createText("op-pg-txt-crash-0", "first\nline", 48))
	object := expectMutated(t, res, 1, 1)
	correlations := []string{res.Header.Get(httpx.CorrelationHeader)}
	lock := p.lockObject(alice.signedIn, alice.path, "op-pg-txt-acq-001", object)
	res = p.mutateObject(alice.signedIn, alice.path, setText("op-pg-txt-crash-1", lock, object, "second\nline", 72))
	expectMutated(t, res, 2, 0)
	correlations = append(correlations, res.Header.Get(httpx.CorrelationHeader))
	for i, correlationID := range correlations {
		operationID := fmt.Sprintf("op-pg-txt-crash-%d", i)
		for _, table := range []string{"canvas_operations", "canvas_outbox"} {
			query := "SELECT count(*) FROM " + table + " WHERE tenant_id = $1 AND canvas_id = $2 AND operation_id = $3 AND correlation_id = $4"
			if n := p.count(query, alice.tenantID, alice.canvasID, operationID, correlationID); n != 1 {
				t.Fatalf("%s has no row for %s with correlation %s", table, operationID, correlationID)
			}
		}
	}
	events := postgres.NewOutboxStore(p.pool)
	if stats, err := events.Stats(context.Background(), alice.tenantID); err != nil || stats.Pending != 2 {
		t.Fatalf("Stats before publication = %+v, %v; want 2 pending", stats, err)
	}
	if got := pgHubEvents(t, crashed, alice.key()); len(got) != 0 {
		t.Fatalf("hub confirmed %+v before publication", got)
	}
	p.pool.Close()

	server.Restart(t)
	p = openPGEnv(t, server)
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
	pgEventually(t, "every text mutation to be delivered", func() bool {
		stats, err := events.Stats(context.Background(), alice.tenantID)
		return err == nil && stats.Pending == 0
	})

	delivered := pgHubEvents(t, hub, alice.key())
	want := []struct {
		kind    string
		content string
		size    int
	}{{"create_object", "first\nline", 48}, {"set_text", "second\nline", 72}}
	if len(delivered) != len(want) {
		t.Fatalf("hub has %d events, want %d: %+v", len(delivered), len(want), delivered)
	}
	for i, event := range delivered {
		var payload struct {
			Kind     string `json:"kind"`
			Revision int64  `json:"revision"`
			Mutation struct {
				ObjectID string `json:"object_id"`
				Content  string `json:"content"`
				TextSize int    `json:"text_size"`
			} `json:"mutation"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("event %d payload %s: %v", i, event.Payload, err)
		}
		if event.ObjectID != object || payload.Kind != want[i].kind || payload.Revision != int64(i+1) ||
			payload.Mutation.Content != want[i].content || payload.Mutation.TextSize != want[i].size {
			t.Fatalf("event %d = %+v payload %s, want %+v revision %d", i, event, event.Payload, want[i], i+1)
		}
		if event.CorrelationID != correlations[i] {
			t.Fatalf("event %d correlation = %q, want %q", i, event.CorrelationID, correlations[i])
		}
	}
	if got := pgHubEvents(t, crashed, alice.key()); len(got) != 0 {
		t.Fatalf("crashed hub confirmed %+v", got)
	}
	p.http.expectTexts(alice.signedIn, alice.path, [2]any{"second\nline", 72})
}

// S17 (own part): with PostgreSQL unreachable a text mutation answers
// internal, and after recovery the text is the one confirmed before.
func TestPostgresTextWithTheDatabaseDownChangesNothing(t *testing.T) {
	server := pgtest.Start(t)
	p := openPGEnv(t, server)
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	expectMutated(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-txt-down-01", "kept", 48)), 1, 1)

	// Only the canvas store loses its connections: the session and the edit
	// check pass, and the commit cannot run.
	canvasPool, err := postgres.Open(context.Background(), server.DSN(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	p.serve(postgres.NewCanvasStore(canvasPool))
	canvasPool.Close()
	res := p.mutateObject(alice.signedIn, alice.path, createText("op-pg-txt-down-02", "lost", 48))
	body := p.lastBody()
	expectError(t, res, http.StatusInternalServerError, "internal")
	if strings.Contains(body, "lost") || strings.Contains(body, "pool") {
		t.Fatalf("internal answer leaks: %s", body)
	}

	recovered := openPGEnv(t, server)
	recovered.http.expectTexts(alice.signedIn, alice.path, [2]any{"kept", 48})
	recovered.expectRows(alice, 1, 1, 1, [2]any{"kept", 48})
	expectMutated(t, recovered.mutateObject(alice.signedIn, alice.path, createText("op-pg-txt-down-02", "after", 48)), 2, 2)
}

// S15 (CTRL-TRACE-01): a create and a locked edit each run in the
// http.request span of the route, whose trace is the request correlation,
// with a child postgres span of the commit; no span carries the text.
func TestPostgresTextMutationsAreTracedToPostgres(t *testing.T) {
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
	const decoy = "decoy-traced-text-7b1d"

	res := p.mutateObject(alice.signedIn, alice.path, createText("op-pg-txt-trace-1", decoy, 48))
	object := expectMutated(t, res, 1, 1)
	correlations := []string{res.Header.Get(httpx.CorrelationHeader)}
	lock := p.lockObject(alice.signedIn, alice.path, "op-pg-txt-acq-001", object)
	res = p.mutateObject(alice.signedIn, alice.path, setText("op-pg-txt-trace-2", lock, object, decoy+" edited", 60))
	expectMutated(t, res, 2, 0)
	correlations = append(correlations, res.Header.Get(httpx.CorrelationHeader))

	spans := h.Spans(t)
	for _, correlationID := range correlations {
		var root *telemetry.SpanData
		for i, span := range spans {
			if span.Name == string(telemetry.SpanHTTPRequest) && span.TraceID == correlationID {
				root = &spans[i]
			}
		}
		// Attribute values are bounded, so the exported route is the
		// pattern's first MaxAttributeBytes bytes.
		if root == nil || root.Attributes["route"] != objectMutationsRoute[:telemetry.MaxAttributeBytes] || root.Attributes["status"] != "200" || root.Attributes["method"] != "POST" {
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
	}
	raw, err := json.Marshal(spans)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), decoy) || strings.Contains(string(raw), alice.token) || strings.Contains(string(raw), "example.com") {
		t.Fatalf("exported spans carry the text or a secret")
	}
}
