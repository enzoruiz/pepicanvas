package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/enzoruiz/pepicanvas/backend/internal/platform/logging"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres/pgtest"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/s3/s3test"
)

// gatedProxy forwards TCP connections to target. It starts held: it accepts
// connections at once but forwards them only once released, so a process
// connecting through it stays starting. Cut closes every forwarded
// connection and refuses new ones until restored.
type gatedProxy struct {
	listener net.Listener
	target   string
	released chan struct{}
	once     sync.Once
	mu       sync.Mutex
	cutOff   bool
	conns    map[net.Conn]struct{}
}

func startGatedProxy(t *testing.T, target string) *gatedProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g := &gatedProxy{listener: listener, target: target, released: make(chan struct{}), conns: map[net.Conn]struct{}{}}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go g.forward(client)
		}
	}()
	t.Cleanup(func() {
		g.release()
		_ = listener.Close()
		g.cut()
	})
	return g
}

func (g *gatedProxy) forward(client net.Conn) {
	<-g.released
	if !g.track(client) {
		_ = client.Close()
		return
	}
	upstream, err := net.Dial("tcp", g.target)
	if err != nil || !g.track(upstream) {
		_ = client.Close()
		if upstream != nil {
			_ = upstream.Close()
		}
		return
	}
	go func() {
		_, _ = io.Copy(upstream, client)
		_ = upstream.Close()
	}()
	_, _ = io.Copy(client, upstream)
	_ = client.Close()
}

func (g *gatedProxy) track(conn net.Conn) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cutOff {
		return false
	}
	g.conns[conn] = struct{}{}
	return true
}

func (g *gatedProxy) release() { g.once.Do(func() { close(g.released) }) }

func (g *gatedProxy) cut() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cutOff = true
	for conn := range g.conns {
		_ = conn.Close()
	}
	clear(g.conns)
}

func (g *gatedProxy) restore() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cutOff = false
}

// startListening runs the server in the test process like runInProcess, but
// returns as soon as it listens, before it is ready.
func startListening(t *testing.T, env map[string]string) *inProcess {
	t.Helper()
	logs := &syncBuffer{}
	logger := slog.New(logging.NewHandler(slog.NewJSONHandler(logs, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, func(key string) string { return env[key] }, logger) }()
	var once sync.Once
	var stopErr error
	stop := func() error {
		once.Do(func() {
			cancel()
			select {
			case stopErr = <-done:
			case <-time.After(10 * time.Second):
				stopErr = errors.New("run did not return after cancel")
			}
		})
		return stopErr
	}
	t.Cleanup(func() { _ = stop() })
	var addr string
	waitFor(t, 30*time.Second, func() bool {
		if record := logRecord(logs.String(), "listening"); record != nil {
			addr, _ = record["addr"].(string)
		}
		return addr != ""
	}, func() string { return "run never listened\n" + logs.String() })
	return &inProcess{addr: addr, logs: logs, stop: stop}
}

// deleteVia posts a delete_object mutation of s under the lock session lock.
func deleteVia(p *inProcess, s streamerSession, lock, op, object string) reply {
	return p.try(http.MethodPost, "/api/tenants/"+s.tenant+"/canvases/main/objects/mutations", "application/json",
		fmt.Appendf(nil, `{"operation_id":%q,"lock_session_id":%q,"type":"delete_object","mutation":{"object_id":%q}}`, op, lock, object), s.auth())
}

// lockFor opens a lock session of s and takes the lease of each object.
func lockFor(t *testing.T, p *inProcess, s streamerSession, op string, objects ...string) string {
	t.Helper()
	locks := "/api/tenants/" + s.tenant + "/canvases/main/locks"
	got := p.try(http.MethodPost, locks+"/sessions", "", nil, s.auth())
	var session struct {
		ID string `json:"lock_session_id"`
	}
	if got.err != nil || got.code != http.StatusCreated || json.Unmarshal([]byte(got.body), &session) != nil || session.ID == "" {
		t.Fatalf("open lock session = %+v", got)
	}
	for i, object := range objects {
		if got := p.try(http.MethodPost, locks+"/sessions/"+session.ID+"/acquire", "application/json",
			fmt.Appendf(nil, `{"operation_id":"%s-%d","object_id":%q}`, op, i, object), s.auth()); got.err != nil || got.code != http.StatusOK || !strings.Contains(got.body, `"outcome":"granted"`) {
			t.Fatalf("acquire %s = %+v", object, got)
		}
	}
	return session.ID
}

// uploadObject uploads an image of s and returns its object ID, which is its
// asset ID.
func uploadObject(t *testing.T, p *inProcess, s streamerSession, op string) string {
	t.Helper()
	got := upload(p, s, op)
	var uploaded struct {
		AssetID  string `json:"asset_id"`
		ObjectID string `json:"object_id"`
	}
	if got.err != nil || got.code != http.StatusCreated || json.Unmarshal([]byte(got.body), &uploaded) != nil || uploaded.ObjectID != uploaded.AssetID {
		t.Fatalf("upload %s = %+v", op, got)
	}
	return uploaded.ObjectID
}

// US-010 S20 (CTRL-READY-01), S21 (CTRL-SHUTDOWN-01): a delete is refused
// while the process starts without PostgreSQL, and fails without an effect
// while PostgreSQL is down, liveness holding throughout. A delete in flight
// when the signal arrives commits within the budget and answers truthfully,
// a new delete during the drain window is refused, and the steps close in
// order. After a restart every outbox record of both deletes is delivered,
// the reconciler purges the released assets and their bytes, the kept image
// stays served with its bytes, and no lock of the first process remains.
// Deleting runs no subprocess.
func TestDeleteFollowsReadinessAndDrainsOnShutdown(t *testing.T) {
	db := pgtest.Start(t)
	bucket := s3test.Start(t)
	direct := db.DSN(t)
	parsed, err := url.Parse(direct)
	if err != nil {
		t.Fatal(err)
	}
	pg := startGatedProxy(t, parsed.Host)
	parsed.Host = pg.listener.Addr().String()
	runner := &cannedRunner{}
	useRunner(t, runner)
	const budget, drain = 5 * time.Second, 2 * time.Second
	server := startListening(t, mediaEnv(t, parsed.String(), bucket, map[string]string{
		"PEPICANVAS_SHUTDOWN_BUDGET": budget.String(),
		"PEPICANVAS_SHUTDOWN_DRAIN":  drain.String(),
	}))
	const unavailable, alive = `{"error":"unavailable"}` + "\n", `{"status":"alive"}` + "\n"
	expect := func(name string, got reply, code int, body string) {
		t.Helper()
		if got.err != nil || got.code != code || (body != "" && got.body != body) {
			t.Fatalf("%s = %+v, want %d %q", name, got, code, body)
		}
	}
	noLock := "pls_" + strings.Repeat("0", 32)
	fake := streamerSession{tenant: "tenant-alice", cookie: "__Host-pcs=pcs_fake", csrf: "fake"}

	// Starting: not ready, the delete never reaches the ingress or PostgreSQL.
	expect("readyz while starting", server.try(http.MethodGet, "/readyz", "", nil, nil), http.StatusServiceUnavailable, `{"status":"starting"}`+"\n")
	expect("livez while starting", server.try(http.MethodGet, "/livez", "", nil, nil), http.StatusOK, alive)
	expect("delete while starting", deleteVia(server, fake, noLock, "op-del-start-01", "obj-1"), http.StatusServiceUnavailable, unavailable)
	pg.release()
	waitFor(t, 30*time.Second, func() bool { return logRecord(server.logs.String(), "ready") != nil },
		func() string { return "run never got ready\n" + server.logs.String() })

	alice := signUpOwner(t, server, direct, "alice")
	kept := uploadObject(t, server, alice, "op-del-up-kept")
	first := uploadObject(t, server, alice, "op-del-up-a")
	second := uploadObject(t, server, alice, "op-del-up-b")
	size := int64(len(shutdownPNG))
	usage := func() int64 { total, _ := usageOf(t, direct, alice.tenant); return total }
	if got := usage(); got != 3*size {
		t.Fatalf("usage = %d, want %d", got, 3*size)
	}
	begins := runner.count()

	// PostgreSQL down: not ready but alive; the delete changes nothing.
	pg.cut()
	waitFor(t, 5*time.Second, func() bool {
		got := server.try(http.MethodGet, "/readyz", "", nil, nil)
		return got.code == http.StatusServiceUnavailable && strings.Contains(got.body, `"status":"unavailable"`) && strings.Contains(got.body, `"postgres":"fail"`)
	}, func() string { return "readiness never reported postgres failing" })
	expect("livez with PostgreSQL down", server.try(http.MethodGet, "/livez", "", nil, nil), http.StatusOK, alive)
	if got := deleteVia(server, alice, noLock, "op-del-down-01", first); got.err == nil && got.code < 500 {
		t.Fatalf("delete with PostgreSQL down = %+v, want a 5xx", got)
	}
	pg.restore()
	waitFor(t, 5*time.Second, func() bool {
		got := server.try(http.MethodGet, "/readyz", "", nil, nil)
		return got.code == http.StatusOK && strings.Contains(got.body, `"status":"ready"`)
	}, func() string { return "readiness never recovered" })
	if n := queryInt(t, direct, "SELECT count(*) FROM canvas_objects WHERE tenant_id = $1", alice.tenant); n != 3 {
		t.Fatalf("objects = %d after the failed delete, want 3", n)
	}
	lock := lockFor(t, server, alice, "op-del-acq-a", first)
	expect("delete", deleteVia(server, alice, lock, "op-del-a", first), http.StatusOK, "")
	if got := usage(); got != 2*size {
		t.Fatalf("usage after the delete = %d, want %d", got, 2*size)
	}

	// A delete in flight at the signal: the canvas row is held, so the
	// delete waits inside its transaction.
	lock = lockFor(t, server, alice, "op-del-acq-b", second)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, direct)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "SELECT 1 FROM canvases WHERE tenant_id = $1 FOR UPDATE", alice.tenant); err != nil {
		t.Fatal(err)
	}
	inFlight := make(chan reply, 1)
	go func() { inFlight <- deleteVia(server, alice, lock, "op-del-b", second) }()
	waitFor(t, 5*time.Second, func() bool {
		return queryInt(t, direct, "SELECT count(*) FROM pg_locks WHERE NOT granted") > 0
	}, func() string { return "the delete never waited for the canvas row" })

	done := stopTimed(server)
	waitFor(t, drain, func() bool {
		got := server.try(http.MethodGet, "/readyz", "", nil, nil)
		return got.err == nil && got.code == http.StatusServiceUnavailable && got.body == `{"status":"closing"}`+"\n"
	}, func() string { return "readiness never answered closing within the drain window" })
	expect("livez while closing", server.try(http.MethodGet, "/livez", "", nil, nil), http.StatusOK, alive)
	expect("new delete while closing", deleteVia(server, alice, lock, "op-del-kept", kept), http.StatusServiceUnavailable, unavailable)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var answered reply
	select {
	case answered = <-inFlight:
	case <-time.After(budget):
		t.Fatal("the in-flight delete never answered")
	}
	if answered.err != nil || answered.code != http.StatusOK || !strings.Contains(answered.body, `"object_id":"`+second+`"`) {
		t.Fatalf("in-flight delete = %+v, want 200 for %s", answered, second)
	}
	var stop stopped
	select {
	case stop = <-done:
	case <-time.After(budget + abortGrace + 5*time.Second):
		t.Fatal("run did not return")
	}
	if stop.err != nil || stop.elapsed > budget {
		t.Fatalf("run = %v after %v, want nil within %v\n%s", stop.err, stop.elapsed, budget, server.logs)
	}
	_, plan := shutdownRecords(t, server.logs.String())
	var steps []string
	for _, record := range plan {
		switch record["msg"] {
		case "shutdown step":
			steps = append(steps, record["component"].(string))
			if record["outcome"] != "ok" {
				t.Errorf("shutdown step = %v, want outcome ok", record)
			}
		case "shutdown completed":
			if record["outcome"] != "within_budget" {
				t.Errorf("shutdown completed = %v, want within_budget", record)
			}
		}
	}
	if want := "http,outbox,hub,reconciler,cut_relay,lock_sessions,lock_manager,registry,postgres"; strings.Join(steps, ",") != want {
		t.Errorf("shutdown steps = %s, want %s", strings.Join(steps, ","), want)
	}
	// No partial commit: each delete wrote its object removal and usage
	// release together, and the refused delete wrote nothing.
	for op, records := range map[string]int64{"op-del-a": 2, "op-del-b": 2, "op-del-kept": 0, "op-del-down-01": 0} {
		if n := queryInt(t, direct, "SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1 AND operation_id = $2", alice.tenant, op); n != records {
			t.Errorf("outbox records of %s = %d, want %d", op, n, records)
		}
	}
	if n := queryInt(t, direct, "SELECT count(*) FROM canvas_objects WHERE tenant_id = $1 AND object_id = $2", alice.tenant, kept); n != 1 {
		t.Fatalf("the kept object is gone")
	}
	if got := usage(); got != size {
		t.Fatalf("usage after shutdown = %d, want %d", got, size)
	}
	if runner.count() != begins {
		t.Fatalf("inspections %d -> %d: deleting ran a subprocess", begins, runner.count())
	}
	if t.Failed() {
		t.Fatalf("logs:\n%s", server.logs)
	}

	restarted := runInProcess(t, mediaEnv(t, direct, bucket, nil))
	waitFor(t, 10*time.Second, func() bool {
		total, delivered := outboxOf(t, direct, alice.tenant)
		assets := queryInt(t, direct, "SELECT count(*) FROM media_assets WHERE tenant_id = $1", alice.tenant)
		return total > 0 && delivered == total && assets == 1 && len(bucket.Keys(t)) == 1
	}, func() string {
		total, delivered := outboxOf(t, direct, alice.tenant)
		return fmt.Sprintf("recovery incomplete: outbox %d/%d delivered, bucket %v\n%s", delivered, total, bucket.Keys(t), restarted.logs)
	})
	if n := queryInt(t, direct, "SELECT count(*) FROM media_assets WHERE tenant_id = $1 AND asset_id = $2 AND state = 'ready'", alice.tenant, kept); n != 1 {
		t.Fatalf("the kept asset is not ready after restart")
	}
	content := restarted.try(http.MethodGet, "/api/tenants/"+alice.tenant+"/canvases/main/media/references/ref-op-del-up-kept/content", "", nil, alice.auth())
	expect("kept content", content, http.StatusOK, string(shutdownPNG))
	gone := restarted.try(http.MethodGet, "/api/tenants/"+alice.tenant+"/canvases/main/media/references/ref-op-del-up-b/content", "", nil, alice.auth())
	if gone.code != http.StatusNotFound || strings.Contains(gone.body, second) || strings.Contains(gone.body, "assets/") {
		t.Fatalf("deleted content = %+v, want a bare not found", gone)
	}
	expect("locks after restart", restarted.try(http.MethodGet, "/api/tenants/"+alice.tenant+"/canvases/main/locks", "", nil, alice.auth()),
		http.StatusOK, `{"locks":[]}`+"\n")
	if err := restarted.stop(); err != nil {
		t.Fatalf("restarted run = %v\n%s", err, restarted.logs)
	}
}
