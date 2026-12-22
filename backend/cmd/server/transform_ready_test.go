package main_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres/pgtest"
)

// readyOwner registers and signs in email on p and gives it an active
// tenant with a canvas holding one text object.
func readyOwner(t *testing.T, p *process, dsn, email, tenant string) session {
	t.Helper()
	s := registerAndSignIn(t, p, "op-ready-tf-reg-01", email)
	seed(t, dsn,
		"INSERT INTO tenants (tenant_id, subscription_status) VALUES ('"+tenant+"', 'active')",
		"INSERT INTO canvases (tenant_id, canvas_id, revision, next_z) VALUES ('"+tenant+"', 'main', 1, 2)",
		"INSERT INTO memberships (tenant_id, account_id, role) SELECT '"+tenant+"', account_id, 'owner' FROM accounts WHERE email = '"+email+"'",
		"INSERT INTO canvas_objects (tenant_id, canvas_id, object_id, kind, content, text_size, x, y, width, height, rotation, z) VALUES ('"+tenant+"', 'main', 'obj-1', 'text', 'kept', 48, 0, 0, 100, 40, 0, 1)",
	)
	return s
}

// readyLock opens a lock session of s on tenant's canvas and takes obj-1.
func readyLock(t *testing.T, p *process, s session, tenant string) string {
	t.Helper()
	locks := "/api/tenants/" + tenant + "/canvases/main/locks"
	res := requestWith(t, p, http.MethodPost, locks+"/sessions", "", s.cookie, s.csrf)
	id, _ := decodeBody(t, res)["lock_session_id"].(string)
	if res.StatusCode != http.StatusCreated || id == "" {
		t.Fatalf("open lock session = %d", res.StatusCode)
	}
	res = requestWith(t, p, http.MethodPost, locks+"/sessions/"+id+"/acquire", `{"operation_id":"op-ready-tf-lock-`+fmt.Sprint(time.Now().UnixNano())+`","object_id":"obj-1"}`, s.cookie, s.csrf)
	if body := decodeBody(t, res); res.StatusCode != http.StatusOK || body["outcome"] != "granted" {
		t.Fatalf("acquire = %d %v", res.StatusCode, body)
	}
	return id
}

// tryTransform sends a set_transform of obj-1 and returns its status, or 0
// when the request failed in transport.
func tryTransform(p *process, s session, tenant, op, lock string, x int) (int, string) {
	body := fmt.Sprintf(`{"operation_id":%q,"lock_session_id":%q,"type":"set_transform","mutation":{"object_id":"obj-1","x":%d,"y":0,"width":100,"height":40,"rotation":0}}`, op, lock, x)
	r, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://"+p.addr+"/api/tenants/"+tenant+"/canvases/main/objects/mutations", strings.NewReader(body))
	if err != nil {
		return 0, err.Error()
	}
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Cookie", s.cookie)
	r.Header.Set("X-CSRF-Token", s.csrf)
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 15 * time.Second}
	res, err := client.Do(r)
	if err != nil {
		return 0, err.Error()
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return 0, err.Error()
	}
	return res.StatusCode, string(data)
}

// objectAt returns the stored revision and x and z of obj-1.
func objectAt(t *testing.T, dsn, tenant string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var got string
	if err := conn.QueryRow(ctx, `SELECT c.revision || ' x' || o.x || ' z' || o.z FROM canvases c JOIN canvas_objects o USING (tenant_id, canvas_id)
		WHERE c.tenant_id = $1 AND o.object_id = 'obj-1'`, tenant).Scan(&got); err != nil {
		t.Fatalf("read obj-1: %v", err)
	}
	return got
}

// US-009 S18 (CTRL-READY-01) over the binary: a transform commits while
// ready; while PostgreSQL is down readiness is negative, liveness holds, the
// process keeps running, and a transform commits nothing; once PostgreSQL is
// back transforms commit again; after the signal readiness is closing and a
// transform is refused with 503 before the domain. The answers and logs
// never show the DSN.
func TestTransformFollowsReadinessThroughAnOutageAndTheShutdown(t *testing.T) {
	db := pgtest.Start(t)
	direct := db.DSN(t)
	parsed, err := url.Parse(direct)
	if err != nil {
		t.Fatal(err)
	}
	pg := startProxy(t, parsed.Host)
	parsed.Host = pg.listener.Addr().String()
	dsn := parsed.String()
	server := start(t, buildServer(t),
		"PEPICANVAS_DATABASE_URL="+dsn,
		"PEPICANVAS_LISTEN_ADDR=127.0.0.1:0",
		"PEPICANVAS_ALLOWED_ORIGIN="+origin,
		"PEPICANVAS_SHUTDOWN_DRAIN=2s",
	)
	const tenant = "tenant-ready-tf"
	alice := readyOwner(t, server, direct, "alice@example.com", tenant)
	lock := readyLock(t, server, alice, tenant)
	if code, body := tryTransform(server, alice, tenant, "op-ready-tf-move-1", lock, 10); code != http.StatusOK {
		t.Fatalf("transform while ready = %d %s", code, body)
	}
	if got := objectAt(t, direct, tenant); got != "2 x10 z2" {
		t.Fatalf("obj-1 = %s, want revision 2 at x 10 on top", got)
	}

	pg.cut()
	pollAnswer(t, server, "/readyz", http.StatusServiceUnavailable, `{"status":"unavailable","checks":{"cut_relay":"ok","outbox":"ok","postgres":"fail"}}`+"\n", 5*time.Second)
	if code, body := answer(t, server, http.MethodGet, "/livez", ""); code != http.StatusOK || body != `{"status":"alive"}`+"\n" {
		t.Fatalf("liveness while PostgreSQL is down = %d %q", code, body)
	}
	code, down := tryTransform(server, alice, tenant, "op-ready-tf-move-2", lock, 20)
	if code != 0 && code < 500 {
		t.Fatalf("transform while PostgreSQL is down = %d %s, want a refusal", code, down)
	}
	select {
	case err := <-server.done:
		t.Fatalf("the server exited while PostgreSQL was down: %v\n%s", err, server.logs)
	default:
	}
	pg.restore()
	pollAnswer(t, server, "/readyz", http.StatusOK, `{"status":"ready","checks":{"cut_relay":"ok","outbox":"ok","postgres":"ok"}}`+"\n", 5*time.Second)
	if got := objectAt(t, direct, tenant); got != "2 x10 z2" {
		t.Fatalf("obj-1 after the outage = %s, want it unchanged", got)
	}
	// The outage may have outlasted the lock session; end it and lock again.
	requestWith(t, server, http.MethodDelete, "/api/tenants/"+tenant+"/canvases/main/locks/sessions/"+lock, "", alice.cookie, alice.csrf)
	lock = readyLock(t, server, alice, tenant)
	if code, body := tryTransform(server, alice, tenant, "op-ready-tf-move-3", lock, 30); code != http.StatusOK {
		t.Fatalf("transform after the outage = %d %s", code, body)
	}

	if err := server.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	pollAnswer(t, server, "/readyz", http.StatusServiceUnavailable, `{"status":"closing"}`+"\n", time.Second)
	code, closing := tryTransform(server, alice, tenant, "op-ready-tf-move-4", lock, 40)
	if code != http.StatusServiceUnavailable || closing != `{"error":"unavailable"}`+"\n" {
		t.Fatalf("transform while closing = %d %q, want 503 unavailable", code, closing)
	}
	if code := waitExit(t, server, 7*time.Second); code != 0 {
		t.Fatalf("exit code = %d, want 0\n%s", code, server.logs)
	}
	if got := objectAt(t, direct, tenant); got != "3 x30 z3" {
		t.Fatalf("obj-1 = %s, want only the transforms sent while ready", got)
	}
	if n := count(t, direct, "SELECT count(*) FROM canvas_operations WHERE operation_id IN ('op-ready-tf-move-2', 'op-ready-tf-move-4')"); n != 0 {
		t.Fatalf("%d transforms sent while not ready were retained", n)
	}
	for _, text := range []string{down, closing, server.logs.String()} {
		if strings.Contains(text, dsn) || strings.Contains(text, direct) {
			t.Fatalf("an answer or log exposes the DSN:\n%s", text)
		}
	}
}
