package main_test

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres/pgtest"
)

// answer returns the status and body of a request to p.
func answer(t *testing.T, p *process, method, path, body string) (int, string) {
	t.Helper()
	res := request(t, p, method, path, body, "")
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(data)
}

// pollAnswer asks path until it answers code and body, or fails at the
// deadline with the last answer.
func pollAnswer(t *testing.T, p *process, path string, code int, body string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		gotCode, gotBody := answer(t, p, http.MethodGet, path, "")
		if gotCode == code && gotBody == body {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET %s = %d %q, want %d %q", path, gotCode, gotBody, code, body)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// waitExit waits for p to exit after a signal and returns its exit code.
func waitExit(t *testing.T, p *process, within time.Duration) int {
	t.Helper()
	select {
	case err := <-p.done:
		if err == nil {
			return 0
		}
		var exit *exec.ExitError
		if errorsAs(err, &exit) {
			return exit.ExitCode()
		}
		t.Fatalf("server exit: %v\n%s", err, p.logs)
	case <-time.After(within):
		t.Fatalf("server did not stop within %v\n%s", within, p.logs)
	}
	return -1
}

// records returns the parsed JSON log records of logs.
func records(logs string) []map[string]any {
	var out []map[string]any
	for _, line := range strings.Split(logs, "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil {
			out = append(out, record)
		}
	}
	return out
}

// TE-016 S2, S7, S10: while PostgreSQL does not answer the process is alive
// but not ready, refuses work, never reports ready, and a signal stops it
// in order without exposing the DSN.
func TestReadinessStaysNegativeWhileStartingWithoutPostgres(t *testing.T) {
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var held []net.Conn
	var mu sync.Mutex
	go func() {
		for {
			conn, err := silent.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, conn)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = silent.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range held {
			_ = conn.Close()
		}
	})
	const password = "p4ssw0rd"
	dsn := "postgres://u:" + password + "@" + silent.Addr().String() + "/db?sslmode=disable&connect_timeout=30"
	bin := buildServer(t)
	server := startUntil(t, bin, "listening",
		"PEPICANVAS_DATABASE_URL="+dsn,
		"PEPICANVAS_LISTEN_ADDR=127.0.0.1:0",
		"PEPICANVAS_ALLOWED_ORIGIN="+origin,
	)

	var bodies []string
	for _, c := range []struct {
		method, path, body string
		code               int
		want               string
	}{
		{http.MethodGet, "/livez", "", http.StatusOK, `{"status":"alive"}` + "\n"},
		{http.MethodGet, "/readyz", "", http.StatusServiceUnavailable, `{"status":"starting"}` + "\n"},
		{http.MethodPost, "/api/accounts", `{"operation_id":"op-starting-acct-01","email":"alice@example.com","password":"correct horse battery"}`, http.StatusServiceUnavailable, `{"error":"unavailable"}` + "\n"},
		// US-009 S18: a transform is refused before the domain while starting.
		{http.MethodPost, "/api/tenants/tenant-a/canvases/main/objects/mutations", `{"operation_id":"op-starting-tf-01","type":"set_transform","mutation":{"object_id":"obj-1","x":0,"y":0,"width":1,"height":1,"rotation":0}}`, http.StatusServiceUnavailable, `{"error":"unavailable"}` + "\n"},
	} {
		code, body := answer(t, server, c.method, c.path, c.body)
		if code != c.code || body != c.want {
			t.Fatalf("%s %s = %d %q, want %d %q", c.method, c.path, code, body, c.code, c.want)
		}
		bodies = append(bodies, body)
	}

	if err := server.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if code := waitExit(t, server, 5*time.Second+2*time.Second); code != 0 {
		t.Fatalf("exit code = %d, want 0\n%s", code, server.logs)
	}
	logs := server.logs.String()
	var stopped bool
	for _, record := range records(logs) {
		switch record["msg"] {
		case "ready":
			t.Fatalf("the server got ready without PostgreSQL:\n%s", logs)
		case "stopped before ready":
			stopped = true
		}
	}
	if !stopped {
		t.Fatalf("logs lack stopped before ready:\n%s", logs)
	}
	for _, text := range append(bodies, logs) {
		if strings.Contains(text, password) || strings.Contains(text, dsn) {
			t.Fatalf("an answer or log exposes the DSN:\n%s", text)
		}
	}
}

// proxy forwards TCP connections to target until cut.
type proxy struct {
	listener net.Listener
	target   string
	mu       sync.Mutex
	cutOff   bool
	conns    map[net.Conn]struct{}
}

func startProxy(t *testing.T, target string) *proxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{listener: listener, target: target, conns: map[net.Conn]struct{}{}}
	go p.serve()
	t.Cleanup(func() {
		_ = listener.Close()
		p.cut()
	})
	return p
}

func (p *proxy) serve() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		go p.forward(client)
	}
}

func (p *proxy) forward(client net.Conn) {
	if !p.track(client) {
		_ = client.Close()
		return
	}
	upstream, err := net.Dial("tcp", p.target)
	if err != nil || !p.track(upstream) {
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

// track records conn unless the proxy is cut.
func (p *proxy) track(conn net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cutOff {
		return false
	}
	p.conns[conn] = struct{}{}
	return true
}

// cut closes every proxied connection and refuses new ones.
func (p *proxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cutOff = true
	for conn := range p.conns {
		_ = conn.Close()
	}
	clear(p.conns)
}

// restore forwards new connections again.
func (p *proxy) restore() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cutOff = false
}

// TE-016 S2, S4, S7, S10, S11: readiness follows PostgreSQL without the
// process exiting, and a signal withdraws it, refuses new work during the
// drain window, and closes every component in order under one correlation
// ID within the budget.
func TestReadinessFollowsPostgresAndWithdrawsOnShutdown(t *testing.T) {
	db := pgtest.Start(t)
	direct := db.DSN(t)
	parsed, err := url.Parse(direct)
	if err != nil {
		t.Fatal(err)
	}
	pg := startProxy(t, parsed.Host)
	parsed.Host = pg.listener.Addr().String()
	dsn := parsed.String()
	userinfo := parsed.User.String()
	bin := buildServer(t)
	server := start(t, bin,
		"PEPICANVAS_DATABASE_URL="+dsn,
		"PEPICANVAS_LISTEN_ADDR=127.0.0.1:0",
		"PEPICANVAS_ALLOWED_ORIGIN="+origin,
		"PEPICANVAS_SHUTDOWN_DRAIN=2s",
	)
	const (
		ready       = `{"status":"ready","checks":{"cut_relay":"ok","outbox":"ok","postgres":"ok"}}` + "\n"
		unavailable = `{"status":"unavailable","checks":{"cut_relay":"ok","outbox":"ok","postgres":"fail"}}` + "\n"
		alive       = `{"status":"alive"}` + "\n"
	)
	var bodies []string
	check := func(method, path, body string, code int, want string) {
		t.Helper()
		gotCode, gotBody := answer(t, server, method, path, body)
		if gotCode != code || gotBody != want {
			t.Fatalf("%s %s = %d %q, want %d %q", method, path, gotCode, gotBody, code, want)
		}
		bodies = append(bodies, gotBody)
	}
	check(http.MethodGet, "/readyz", "", http.StatusOK, ready)

	pg.cut()
	pollAnswer(t, server, "/readyz", http.StatusServiceUnavailable, unavailable, 5*time.Second)
	check(http.MethodGet, "/livez", "", http.StatusOK, alive)
	select {
	case err := <-server.done:
		t.Fatalf("the server exited while PostgreSQL was down: %v\n%s", err, server.logs)
	default:
	}
	pg.restore()
	pollAnswer(t, server, "/readyz", http.StatusOK, ready, 5*time.Second)
	registerAndSignIn(t, server, "op-ready-alice-01", "alice@example.com")

	began := time.Now()
	if err := server.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	pollAnswer(t, server, "/readyz", http.StatusServiceUnavailable, `{"status":"closing"}`+"\n", time.Second)
	check(http.MethodGet, "/livez", "", http.StatusOK, alive)
	check(http.MethodPost, "/api/accounts", `{"operation_id":"op-ready-bob-0001","email":"bob@example.com","password":"correct horse battery"}`,
		http.StatusServiceUnavailable, `{"error":"unavailable"}`+"\n")
	if code := waitExit(t, server, 5*time.Second+2*time.Second); code != 0 {
		t.Fatalf("exit code = %d, want 0\n%s", code, server.logs)
	}
	if elapsed := time.Since(began); elapsed > 5*time.Second {
		t.Fatalf("shutdown took %v, over the 5s budget", elapsed)
	}
	if n := count(t, direct, "SELECT count(*) FROM accounts"); n != 1 {
		t.Fatalf("accounts = %d, want 1: work was accepted while closing", n)
	}

	logs := server.logs.String()
	var id any
	for _, record := range records(logs) {
		if record["msg"] == "shutdown started" {
			id = record["correlation_id"]
		}
	}
	if id == nil || id == "" {
		t.Fatalf("logs lack a correlated shutdown started:\n%s", logs)
	}
	var steps []string
	var changed, completed bool
	for _, record := range records(logs) {
		switch record["msg"] {
		case "readiness changed":
			if record["from"] == "ready" && record["to"] == "closing" {
				changed = record["correlation_id"] == id
			}
		case "shutdown step":
			if record["correlation_id"] != id || record["outcome"] != "ok" {
				t.Errorf("shutdown step = %v, want outcome ok with correlation_id %v", record, id)
			}
			steps = append(steps, record["component"].(string))
		case "shutdown completed":
			elapsed, _ := record["elapsed_ms"].(float64)
			completed = record["correlation_id"] == id && record["outcome"] == "within_budget" &&
				record["budget_ms"] == float64(5000) && elapsed <= 5000
		}
	}
	if !changed {
		t.Errorf("logs lack readiness changed ready to closing with correlation_id %v", id)
	}
	if !completed {
		t.Errorf("logs lack shutdown completed within_budget with correlation_id %v", id)
	}
	const want = "http,outbox,hub,cut_relay,lock_sessions,lock_manager,registry,postgres"
	if got := strings.Join(steps, ","); got != want {
		t.Errorf("shutdown steps = %s, want %s", got, want)
	}
	for _, text := range append(bodies, logs) {
		if strings.Contains(text, dsn) || strings.Contains(text, direct) || strings.Contains(text, userinfo+"@") {
			t.Fatalf("an answer or log exposes the DSN:\n%s", text)
		}
	}
	if t.Failed() {
		t.Logf("logs:\n%s", logs)
	}
}
