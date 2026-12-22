package httpapi_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/access"
	"github.com/enzoruiz/pepicanvas/backend/internal/locking"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres/pgtest"
	"github.com/enzoruiz/pepicanvas/backend/internal/subscription"
)

// expectDeleteRecords checks the delete_object outbox records of s's canvas.
func (p *pgEnv) expectDeleteRecords(s streamer, want int) {
	p.t.Helper()
	if got := p.count("SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1 AND canvas_id = $2 AND kind = 'delete_object'", s.tenantID, s.canvasID); got != want {
		p.t.Fatalf("delete_object records = %d, want %d", got, want)
	}
}

// US-010 S4, S5, S6, S7, S9: a moderator holding the lease deletes the
// owner's text; an edit accepted before the delete was applied, and every
// command after it is the forbidden answer. Cancelling another delete keeps
// its object and frees its lock at once. Nothing of the deleted object is
// left in PostgreSQL, and a fresh process (a reconnection) reads the canvas
// without it.
func TestPostgresDeleteUnderTheLockIsPermanent(t *testing.T) {
	server := pgtest.Start(t)
	p := openPGEnv(t, server)
	p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	bob := p.moderator(alice, "bob@example.com")
	kept := expectMutated(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-del-seed-01", "kept", 48)), 1, 1)
	gone := expectMutated(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-del-seed-02", "gone", 48)), 2, 2)

	expectError(t, p.mutateObject(bob, alice.path, deleteObject("op-pg-del-01", "", gone)), http.StatusConflict, "not_lock_holder")
	bobLock := p.lockObject(bob, alice.path, "op-pg-del-acq-01", gone)
	expectMutated(t, p.mutateObject(bob, alice.path, setText("op-pg-del-02", bobLock, gone, "edited first", 60)), 3, 0)

	// alice cancels her delete of the other object: it stays, and bob takes
	// its lock at once.
	aliceLock := p.lockObject(alice.signedIn, alice.path, "op-pg-del-acq-02", kept)
	res := p.http.lockAction(alice.signedIn, alice.path, aliceLock, "release", releasing("op-pg-del-rel-01", kept, "cancelled"))
	if got := decode(t, res); res.StatusCode != http.StatusOK || got["outcome"] != "released" {
		t.Fatalf("cancel = %d %v", res.StatusCode, got)
	}
	res = p.http.lockAction(bob, alice.path, bobLock, "acquire", acquiring("op-pg-del-acq-03", kept))
	if got := decode(t, res); got["outcome"] != "granted" {
		t.Fatalf("acquire after the cancel = %v, want granted", got)
	}
	p.expectRows(alice, 3, 3, 3, [2]any{"kept", 48}, [2]any{"edited first", 60})

	if got := expectMutated(t, p.mutateObject(bob, alice.path, deleteObject("op-pg-del-03", bobLock, gone)), 4, 0); got != gone {
		t.Fatalf("deleted object = %s, want %s", got, gone)
	}
	for name, body := range map[string]map[string]any{
		"edit after the delete":   setText("op-pg-del-04", bobLock, gone, "back", 48),
		"delete after the delete": deleteObject("op-pg-del-05", bobLock, gone),
	} {
		res := p.mutateObject(bob, alice.path, body)
		raw := p.lastBody()
		expectError(t, res, http.StatusForbidden, "forbidden")
		if strings.Contains(raw, gone) || strings.Contains(raw, "edited") {
			t.Fatalf("%s: refusal names the object: %s", name, raw)
		}
	}
	p.expectRows(alice, 4, 4, 4, [2]any{"kept", 48})
	p.expectDeleteRecords(alice, 1)
	for _, table := range []string{"canvas_objects"} {
		if n := p.count("SELECT count(*) FROM "+table+" WHERE object_id = $1", gone); n != 0 {
			t.Fatalf("%s keeps %d rows of the deleted object", table, n)
		}
	}

	fresh := openPGEnv(t, server)
	fresh.http.expectTexts(bob, alice.path, [2]any{"kept", 48})
	fresh.http.expectTexts(alice.signedIn, alice.path, [2]any{"kept", 48})
}

// US-010 S8: concurrent deletes of one object, under different operations
// through the holder's session and by the other participant, produce one
// deleted result: exactly one delete commits once, the others are refused,
// and one delete_object record is written.
func TestPostgresConcurrentDeletesProduceOneResult(t *testing.T) {
	p := openPGEnv(t, pgtest.Start(t))
	p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	bob := p.moderator(alice, "bob@example.com")
	object := expectMutated(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-del-seed-01", "raced", 48)), 1, 1)
	aliceLock := p.lockObject(alice.signedIn, alice.path, "op-pg-del-acq-01", object)
	bobLock := p.http.openLock(bob, alice.path)

	const n = 8
	results := make([]sent, n)
	begin := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		s, lock := alice.signedIn, aliceLock
		if i%4 == 3 {
			s, lock = bob, bobLock
		}
		wg.Go(func() {
			<-begin
			results[i] = send(p.http.handler, http.MethodPost, alice.path+"/objects/mutations",
				deleteObject(fmt.Sprintf("op-pg-del-race-%d", i), lock, object), withSession(s.token), withCSRF(s.csrf))
		})
	}
	close(begin)
	wg.Wait()
	deleted := 0
	for i, r := range results {
		switch {
		case r.status == http.StatusOK:
			deleted++
		case r.status == http.StatusForbidden, r.status == http.StatusConflict && strings.Contains(r.body, "not_lock_holder"):
		default:
			t.Fatalf("delete %d = %d %s", i, r.status, r.body)
		}
	}
	if deleted != 1 {
		t.Fatalf("%d deletes committed, want exactly one: %+v", deleted, results)
	}
	p.expectRows(alice, 2, 2, 2)
	p.expectDeleteRecords(alice, 1)
}

// US-010 S10: losing access before the delete commits refuses it: a
// moderator revoked between the route check and the reauthorization, and a
// tenant deactivated between the reauthorization and the commit, both get
// the forbidden answer, the object stays, and the revoked moderator's lock
// session ends.
func TestPostgresDeleteIsRefusedWhenAccessIsLostBeforeTheCommit(t *testing.T) {
	p := openPGEnv(t, pgtest.Start(t))
	directory := p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	bob := p.moderator(alice, "bob@example.com")
	bobID := p.http.sessionAccount(bob)
	object := expectMutated(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-del-seed-01", "kept", 48)), 1, 1)
	var operatorID string
	if err := p.pool.QueryRow(context.Background(), "SELECT account_id FROM operators").Scan(&operatorID); err != nil {
		t.Fatal(err)
	}
	service := subscription.NewService(postgres.NewSubscriptionStore(p.pool))
	hooked := func(afterCalls int, hook func()) {
		p.memberships = func(store access.MembershipStore) access.MembershipStore {
			return &deactivatingMemberships{MembershipStore: store, tenantID: alice.tenantID, afterCalls: afterCalls, deactivate: hook}
		}
		p.serve(p.canvases)
	}

	bobLock := p.lockObject(bob, alice.path, "op-pg-del-acq-01", object)
	hooked(1, func() {
		if _, err := p.pool.Exec(context.Background(), "DELETE FROM memberships WHERE account_id = $1", bobID); err != nil {
			t.Errorf("revoke moderator: %v", err)
		}
	})
	expectError(t, p.mutateObject(bob, alice.path, deleteObject("op-pg-del-01", bobLock, object)), http.StatusForbidden, "forbidden")
	p.expectRows(alice, 1, 1, 1, [2]any{"kept", 48})
	if err := directory.Use(context.Background(), bobLock, alice.tenantID, bobID, func(*locking.Session) error { return nil }); err == nil {
		t.Fatal("the revoked moderator's lock session is still open")
	}

	aliceLock := p.lockObject(alice.signedIn, alice.path, "op-pg-del-acq-02", object)
	hooked(2, func() {
		got, err := service.Deactivate(context.Background(), subscription.DeactivateRequest{
			OperatorID: access.AccountID(operatorID), OperationID: "op-pg-del-deact-01", Email: "alice@example.com",
		})
		if err != nil || !got.Deactivated {
			t.Errorf("Deactivate = %+v, %v", got, err)
		}
	})
	expectError(t, p.mutateObject(alice.signedIn, alice.path, deleteObject("op-pg-del-02", aliceLock, object)), http.StatusForbidden, "forbidden")
	p.expectRows(alice, 1, 1, 1, [2]any{"kept", 48})
	p.expectDeleteRecords(alice, 0)
}

// US-010 S12: another tenant cannot delete through the canvas route, and an
// object ID of another tenant on one's own canvas is the same forbidden
// answer, which confirms neither its existence nor a deletion. Two tenants
// deleting at the same time keep independent states.
func TestPostgresDeletesStayInsideTheirTenant(t *testing.T) {
	p := openPGEnv(t, pgtest.Start(t))
	p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	carol := p.streamer(op, "carol1", "carol@example.com")
	aliceObject := expectMutated(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-del-seed-01", "alice secret", 48)), 1, 1)
	expectMutated(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-del-seed-02", "alice kept", 48)), 2, 2)
	carolObject := expectMutated(t, p.mutateObject(carol.signedIn, carol.path, createText("op-pg-del-seed-01", "carol secret", 48)), 1, 1)
	expectMutated(t, p.mutateObject(carol.signedIn, carol.path, createText("op-pg-del-seed-02", "carol kept", 48)), 2, 2)
	carolLock := p.lockObject(carol.signedIn, carol.path, "op-pg-del-acq-01", carolObject)
	aliceLock := p.lockObject(alice.signedIn, alice.path, "op-pg-del-acq-01", aliceObject)

	refused := func(name string, res *http.Response) {
		t.Helper()
		raw := p.lastBody()
		expectError(t, res, http.StatusForbidden, "forbidden")
		if strings.Contains(raw, "secret") || strings.Contains(raw, aliceObject) || strings.Contains(raw, carolObject) || strings.Contains(raw, alice.canvasID) {
			t.Fatalf("%s: refusal reveals the object: %s", name, raw)
		}
	}
	refused("carol on alice's canvas", p.mutateObject(carol.signedIn, alice.path, deleteObject("op-pg-del-01", carolLock, aliceObject)))
	// carol takes the lease of alice's object ID on her own canvas.
	res := p.http.lockAction(carol.signedIn, carol.path, carolLock, "acquire", acquiring("op-pg-del-acq-02", aliceObject))
	if got := decode(t, res); got["outcome"] != "granted" {
		t.Fatalf("acquire = %v", got)
	}
	refused("alice's object ID on carol's canvas", p.mutateObject(carol.signedIn, carol.path, deleteObject("op-pg-del-02", carolLock, aliceObject)))
	p.expectRows(alice, 2, 2, 2, [2]any{"alice secret", 48}, [2]any{"alice kept", 48})

	results := make([]sent, 2)
	var wg sync.WaitGroup
	for i, c := range []struct {
		s            streamer
		lock, object string
	}{{alice, aliceLock, aliceObject}, {carol, carolLock, carolObject}} {
		wg.Go(func() {
			results[i] = send(p.http.handler, http.MethodPost, c.s.path+"/objects/mutations", deleteObject("op-pg-del-03", c.lock, c.object), withSession(c.s.token), withCSRF(c.s.csrf))
		})
	}
	wg.Wait()
	for i, r := range results {
		if r.status != http.StatusOK {
			t.Fatalf("delete %d = %d %s", i, r.status, r.body)
		}
	}
	p.expectRows(alice, 3, 3, 3, [2]any{"alice kept", 48})
	p.expectRows(carol, 3, 3, 3, [2]any{"carol kept", 48})
	p.expectDeleteRecords(alice, 1)
	p.expectDeleteRecords(carol, 1)
}

// US-010 S16 (CTRL-IDEM-01): a delete retried after its answer, after a
// database restart with a new lock session (a timeout and a reconnection),
// answers the same body with one effect; another object under the same
// operation ID is a conflict; once the retention ends the operation ID is a
// new delete, which finds no object.
func TestPostgresDeleteReplayAndRetention(t *testing.T) {
	server := pgtest.Start(t)
	t0 := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	clock := &pgClock{now: t0}
	const retention = postgres.DefaultOperationRetention
	options := []postgres.CanvasStoreOption{postgres.WithClock(clock.Now), postgres.WithRetention(retention)}
	p := openPGEnv(t, server, options...)
	p.withLocks()
	op := p.operator("operator@example.com")
	alice := p.streamer(op, "alice1", "alice@example.com")
	gone := expectMutated(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-del-seed-01", "gone", 48)), 1, 1)
	kept := expectMutated(t, p.mutateObject(alice.signedIn, alice.path, createText("op-pg-del-seed-02", "kept", 48)), 2, 2)
	lock := p.lockObject(alice.signedIn, alice.path, "op-pg-del-acq-01", gone)
	del := deleteObject("op-pg-del-idem-01", lock, gone)
	expectMutated(t, p.mutateObject(alice.signedIn, alice.path, del), 3, 0)
	first := p.lastBody()

	replay := func(p *pgEnv) {
		t.Helper()
		p.mutateObject(alice.signedIn, alice.path, del)
		if got := p.lastBody(); got != first {
			t.Fatalf("replay = %s, want %s", got, first)
		}
	}
	replay(p)
	res := p.http.lockAction(alice.signedIn, alice.path, lock, "acquire", acquiring("op-pg-del-acq-02", kept))
	if got := decode(t, res); got["outcome"] != "granted" {
		t.Fatalf("acquire = %v", got)
	}
	expectError(t, p.mutateObject(alice.signedIn, alice.path, deleteObject("op-pg-del-idem-01", lock, kept)), http.StatusConflict, "conflict")
	p.expectRows(alice, 3, 3, 3, [2]any{"kept", 48})

	p.pool.Close()
	server.Restart(t)
	p = openPGEnv(t, server, options...)
	p.withLocks()
	del["lock_session_id"] = p.lockObject(alice.signedIn, alice.path, "op-pg-del-acq-03", gone)
	replay(p)
	p.expectRows(alice, 3, 3, 3, [2]any{"kept", 48})

	clock.Set(t0.Add(retention - time.Nanosecond))
	replay(p)
	clock.Set(t0.Add(retention))
	expectError(t, p.mutateObject(alice.signedIn, alice.path, del), http.StatusForbidden, "forbidden")
	// The refused delete rolls back, purge included.
	p.expectRows(alice, 3, 3, 3, [2]any{"kept", 48})
	p.expectDeleteRecords(alice, 1)
}
