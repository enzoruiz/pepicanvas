package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres/pgtest"
)

// objectsOf is the object mutation route of s's canvas.
func objectsOf(s streamerSession) string {
	return "/api/tenants/" + s.tenant + "/canvases/main/objects/mutations"
}

// transformBody is a set_transform of object to width x width at x under
// lock.
func transformBody(op, lock, object string, x, width int) []byte {
	return []byte(fmt.Sprintf(`{"operation_id":%q,"lock_session_id":%q,"type":"set_transform","mutation":{"object_id":%q,"x":%d,"y":0,"width":%d,"height":%d,"rotation":45}}`,
		op, lock, object, x, width, width))
}

// lockedText creates a text object of s and takes its lease in a new lock
// session, returning both.
func lockedText(t *testing.T, server *inProcess, s streamerSession, op string) (object, lock string) {
	t.Helper()
	got := server.try(http.MethodPost, objectsOf(s), "application/json",
		[]byte(`{"operation_id":"`+op+`","type":"create_text","mutation":{"content":"title","size":48,"x":0,"y":0,"width":100,"height":40}}`), s.auth())
	var created struct {
		ObjectID string `json:"object_id"`
	}
	if got.err != nil || got.code != http.StatusOK || json.Unmarshal([]byte(got.body), &created) != nil {
		t.Fatalf("create text = %+v", got)
	}
	return created.ObjectID, lockObject(t, server, s, created.ObjectID, op+"-lock")
}

// lockObject opens a lock session of s and takes the lease on object.
func lockObject(t *testing.T, server *inProcess, s streamerSession, object, op string) string {
	t.Helper()
	locks := "/api/tenants/" + s.tenant + "/canvases/main/locks"
	got := server.try(http.MethodPost, locks+"/sessions", "", nil, s.auth())
	var session struct {
		ID string `json:"lock_session_id"`
	}
	if got.err != nil || got.code != http.StatusCreated || json.Unmarshal([]byte(got.body), &session) != nil {
		t.Fatalf("open lock session = %+v", got)
	}
	if got := server.try(http.MethodPost, locks+"/sessions/"+session.ID+"/acquire", "application/json",
		[]byte(`{"operation_id":"`+op+`","object_id":"`+object+`"}`), s.auth()); got.err != nil || !strings.Contains(got.body, `"outcome":"granted"`) {
		t.Fatalf("acquire = %+v", got)
	}
	return session.ID
}

// placement is the stored revision, place, and order of object.
func placement(t *testing.T, dsn, tenant, object string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var got string
	if err := conn.QueryRow(ctx, `SELECT c.revision || ':' || o.x || ',' || o.width || 'x' || o.height || '@' || o.rotation || ' z' || o.z
		FROM canvases c JOIN canvas_objects o USING (tenant_id, canvas_id) WHERE c.tenant_id = $1 AND o.object_id = $2`, tenant, object).Scan(&got); err != nil {
		t.Fatalf("read placement: %v", err)
	}
	return got
}

// holdCanvas locks s's canvas row from another connection until release, so
// the next canvas mutation waits inside its transaction.
func holdCanvas(t *testing.T, dsn, tenant string) (release func()) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "SELECT 1 FROM canvases WHERE tenant_id = $1 FOR UPDATE", tenant); err != nil {
		t.Fatal(err)
	}
	released := false
	release = func() {
		if !released {
			released = true
			_ = tx.Rollback(ctx)
			_ = conn.Close(ctx)
		}
	}
	t.Cleanup(release)
	return release
}

// startTransform sends a transform in the background and waits until it
// waits for the held canvas row.
func startTransform(t *testing.T, server *inProcess, dsn string, s streamerSession, body []byte) <-chan reply {
	t.Helper()
	answered := make(chan reply, 1)
	go func() { answered <- server.try(http.MethodPost, objectsOf(s), "application/json", body, s.auth()) }()
	waitFor(t, 10*time.Second, func() bool {
		return queryInt(t, dsn, "SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE '%FROM canvases%FOR UPDATE%'") > 0
	}, func() string { return "the transform never waited for the canvas row" })
	return answered
}

// US-009 S19 (CTRL-SHUTDOWN-01) over run in this process. A signal with a
// transform in flight withdraws readiness, refuses a new transform during
// the drain window, and lets the in-flight one commit within the budget with
// a truthful answer; the closed process accepts no connection. A second
// signal past the budget cancels the in-flight transform without a commit.
// After each restart no lock of the old process remains, the outbox
// delivers every committed transform, and the cancelled operation ID
// commits once.
func TestTransformShutdownDrainsWithoutPartialCommits(t *testing.T) {
	db := pgtest.Start(t)
	direct := db.DSN(t)
	env := func(budget, drain string) map[string]string {
		return map[string]string{
			"PEPICANVAS_DATABASE_URL":    direct,
			"PEPICANVAS_LISTEN_ADDR":     "127.0.0.1:0",
			"PEPICANVAS_ALLOWED_ORIGIN":  testOrigin,
			"PEPICANVAS_SHUTDOWN_BUDGET": budget,
			"PEPICANVAS_SHUTDOWN_DRAIN":  drain,
		}
	}
	const unavailable = `{"error":"unavailable"}` + "\n"
	server := runInProcess(t, env("5s", "1s"))
	alice := signUpOwner(t, server, direct, "alice")
	object, lock := lockedText(t, server, alice, "op-tf-proc-text1")
	if got := server.try(http.MethodPost, objectsOf(alice), "application/json", transformBody("op-tf-proc-move1", lock, object, 10, 50), alice.auth()); got.err != nil || got.code != http.StatusOK {
		t.Fatalf("transform while ready = %+v", got)
	}

	// S19: a transform in flight when the signal arrives commits within the
	// budget; a new one during the drain window is refused.
	release := holdCanvas(t, direct, alice.tenant)
	answered := startTransform(t, server, direct, alice, transformBody("op-tf-proc-move2", lock, object, 20, 60))
	done := stopTimed(server)
	waitFor(t, time.Second, func() bool {
		got := server.try(http.MethodGet, "/readyz", "", nil, nil)
		return got.err == nil && got.body == `{"status":"closing"}`+"\n"
	}, func() string { return "readiness never answered closing" })
	if got := server.try(http.MethodPost, objectsOf(alice), "application/json", transformBody("op-tf-proc-new1", lock, object, 30, 70), alice.auth()); got.err != nil || got.code != http.StatusServiceUnavailable || got.body != unavailable {
		t.Fatalf("new transform during the drain window = %+v, want 503", got)
	}
	time.AfterFunc(300*time.Millisecond, release)
	if got := <-answered; got.err != nil || got.code != http.StatusOK || !strings.Contains(got.body, `"revision":3`) {
		t.Fatalf("in-flight transform = %+v, want its confirmation at revision 3", got)
	}
	if stop := <-done; stop.err != nil || stop.elapsed > 5*time.Second {
		t.Fatalf("shutdown = %v after %v, want nil within the 5s budget\n%s", stop.err, stop.elapsed, server.logs)
	}
	if got := server.try(http.MethodGet, "/livez", "", nil, nil); got.err == nil {
		t.Fatalf("the closed process accepted a connection: %+v", got)
	}
	confirmed := placement(t, direct, alice.tenant, object)
	if confirmed != "3:20,60x60@45 z3" {
		t.Fatalf("placement = %s, want the in-flight transform on top at revision 3", confirmed)
	}
	if n := queryInt(t, direct, "SELECT count(*) FROM canvas_operations WHERE operation_id = 'op-tf-proc-new1'"); n != 0 {
		t.Fatal("the transform refused during the drain was retained")
	}

	// A restart holds no lock of the old process; past the budget, an
	// in-flight transform is cancelled without a commit.
	server = runInProcess(t, env("1s", "0s"))
	if got := server.try(http.MethodPost, objectsOf(alice), "application/json", transformBody("op-tf-proc-move3", lock, object, 40, 80), alice.auth()); got.err != nil || got.code != http.StatusGone {
		t.Fatalf("transform under the old process's lock session = %+v, want 410", got)
	}
	lockedText(t, server, alice, "op-tf-proc-text2")
	lock = lockObject(t, server, alice, object, "op-tf-proc-lock3")
	before := placement(t, direct, alice.tenant, object)
	release = holdCanvas(t, direct, alice.tenant)
	answered = startTransform(t, server, direct, alice, transformBody("op-tf-proc-move3", lock, object, 40, 80))
	done = stopTimed(server)
	var stop stopped
	select {
	case stop = <-done:
	case <-time.After(time.Second + abortGrace + 5*time.Second):
		t.Fatal("run did not return after the budget")
	}
	if !errors.Is(stop.err, errBudgetExceeded) || stop.elapsed > time.Second+abortGrace+time.Second {
		t.Fatalf("shutdown = %v after %v, want %v within the budget and its grace\n%s", stop.err, stop.elapsed, errBudgetExceeded, server.logs)
	}
	if got := <-answered; got.err == nil && got.code < 500 {
		t.Fatalf("cancelled transform = %+v, want a 5xx or a transport error", got)
	}
	release()
	if got := placement(t, direct, alice.tenant, object); got != before {
		t.Fatalf("placement after the cancelled transform = %s, want %s", got, before)
	}
	for _, table := range []string{"canvas_operations", "canvas_outbox"} {
		if n := queryInt(t, direct, "SELECT count(*) FROM "+table+" WHERE operation_id = 'op-tf-proc-move3'"); n != 0 {
			t.Fatalf("%s holds the cancelled transform", table)
		}
	}
	var steps []string
	for _, record := range logRecords(server.logs.String()) {
		if record["msg"] == "shutdown step" {
			steps = append(steps, record["component"].(string))
		}
	}
	if want := "http,outbox,hub,cut_relay,lock_sessions,lock_manager,registry,postgres"; strings.Join(steps, ",") != want {
		t.Fatalf("shutdown steps = %s, want %s", strings.Join(steps, ","), want)
	}

	// The next process delivers every record and commits the cancelled
	// operation ID once.
	server = runInProcess(t, env("5s", "0s"))
	waitFor(t, 10*time.Second, func() bool {
		total, delivered := outboxOf(t, direct, alice.tenant)
		return total > 0 && total == delivered
	}, func() string { return "the outbox was not delivered after the restart" })
	if got := server.try(http.MethodGet, "/api/tenants/"+alice.tenant+"/canvases/main/locks", "", nil, alice.auth()); got.err != nil || got.body != `{"locks":[]}`+"\n" {
		t.Fatalf("locks after restart = %+v, want none", got)
	}
	lockedText(t, server, alice, "op-tf-proc-text3")
	lock = lockObject(t, server, alice, object, "op-tf-proc-lock4")
	for range 2 {
		if got := server.try(http.MethodPost, objectsOf(alice), "application/json", transformBody("op-tf-proc-move3", lock, object, 40, 80), alice.auth()); got.err != nil || got.code != http.StatusOK || !strings.Contains(got.body, `"revision":6`) {
			t.Fatalf("retry of the cancelled transform = %+v, want one commit at revision 6", got)
		}
	}
	if n := queryInt(t, direct, "SELECT count(*) FROM canvas_outbox WHERE operation_id = 'op-tf-proc-move3'"); n != 1 {
		t.Fatalf("outbox records of the retried transform = %d, want 1", n)
	}
	if err := server.stop(); err != nil {
		t.Fatalf("last run = %v\n%s", err, server.logs)
	}
}
