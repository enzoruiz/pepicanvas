package health_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/platform/correlation"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/health"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/logging"
)

// secretCause is the text of every failing probe: it names configuration a
// health answer or log record must never reveal (S9).
const secretCause = "dial postgres://pepi:hunter2@db.internal:5432/pepicanvas"

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// probe is a switchable check whose calls are counted.
type probe struct {
	failing atomic.Bool
	calls   atomic.Int64
}

func (p *probe) check(context.Context) error {
	p.calls.Add(1)
	if p.failing.Load() {
		return errors.New(secretCause)
	}
	return nil
}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type fixture struct {
	monitor  *health.Monitor
	postgres *probe
	storage  *probe
	clock    *clock
	logs     *syncBuffer
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{postgres: &probe{}, storage: &probe{}, clock: &clock{now: time.Unix(1_800_000_000, 0)}, logs: &syncBuffer{}}
	monitor, err := health.New(health.Config{
		Checks: []health.Check{
			{Name: "postgres", Required: true, Probe: f.postgres.check},
			{Name: "storage", Probe: f.storage.check},
		},
		Logger: slog.New(logging.NewHandler(slog.NewJSONHandler(f.logs, nil))),
		Now:    f.clock.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.monitor = monitor
	return f
}

type answer struct {
	status int
	header http.Header
	body   string
}

func serve(t *testing.T, h http.Handler, method string) answer {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, "/", nil))
	return answer{status: rec.Code, header: rec.Header(), body: rec.Body.String()}
}

func (f *fixture) live(t *testing.T) answer { return serve(t, f.monitor.LiveHandler(), http.MethodGet) }
func (f *fixture) ready(t *testing.T) answer {
	return serve(t, f.monitor.ReadyHandler(), http.MethodGet)
}

func expect(t *testing.T, what string, got answer, status int, body string) {
	t.Helper()
	if got.status != status || got.body != body {
		t.Fatalf("%s = %d %q, want %d %q", what, got.status, got.body, status, body)
	}
	for key, want := range map[string]string{
		"Content-Type":           "application/json",
		"Cache-Control":          "no-store",
		"X-Content-Type-Options": "nosniff",
	} {
		if v := got.header.Get(key); v != want {
			t.Fatalf("%s header %s = %q, want %q", what, key, v, want)
		}
	}
}

const (
	alive       = `{"status":"alive"}` + "\n"
	starting    = `{"status":"starting"}` + "\n"
	closing     = `{"status":"closing"}` + "\n"
	ready       = `{"status":"ready","checks":{"postgres":"ok","storage":"ok"}}` + "\n"
	unavailable = `{"status":"unavailable","checks":{"postgres":"fail","storage":"ok"}}` + "\n"
	degraded    = `{"status":"degraded","checks":{"postgres":"ok","storage":"fail"}}` + "\n"
	rejected    = `{"error":"unavailable"}` + "\n"
)

// gated serves next through the gate and reports whether next ran.
func gated(t *testing.T, m *health.Monitor) (answer, bool) {
	t.Helper()
	ran := false
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		ran = true
		w.WriteHeader(http.StatusNoContent)
	})
	return serve(t, m.Gate(next), http.MethodPost), ran
}

// S2, S10: before Ready the process is alive, readiness is negative without
// probing a dependency, and the gate refuses work before it reaches next.
func TestStartingIsAliveButNotReadyAndRefusesWork(t *testing.T) {
	f := newFixture(t)
	expect(t, "livez", f.live(t), http.StatusOK, alive)
	expect(t, "readyz", f.ready(t), http.StatusServiceUnavailable, starting)
	if n := f.postgres.calls.Load() + f.storage.calls.Load(); n != 0 {
		t.Fatalf("probes while starting = %d, want 0", n)
	}
	got, ran := gated(t, f.monitor)
	expect(t, "gated request", got, http.StatusServiceUnavailable, rejected)
	if ran || got.header.Get("Retry-After") != "1" {
		t.Fatalf("gate ran next = %v, Retry-After = %q", ran, got.header.Get("Retry-After"))
	}
	if f.monitor.Lifecycle() != health.Starting {
		t.Fatalf("lifecycle = %q", f.monitor.Lifecycle())
	}
}

// S2, S7: a ready monitor answers each check; a required check failing makes
// readiness negative while liveness stays positive (no restart loop), and
// its recovery makes it positive again. Work keeps flowing through the gate:
// only the lifecycle decides admission.
func TestRequiredCheckFailureWithdrawsReadinessButNotLiveness(t *testing.T) {
	f := newFixture(t)
	f.monitor.Ready(context.Background())
	expect(t, "readyz", f.ready(t), http.StatusOK, ready)
	if got, ran := gated(t, f.monitor); got.status != http.StatusNoContent || !ran {
		t.Fatalf("gated request while ready = %d, ran %v", got.status, ran)
	}

	f.postgres.failing.Store(true)
	f.clock.advance(time.Second)
	expect(t, "readyz with postgres down", f.ready(t), http.StatusServiceUnavailable, unavailable)
	expect(t, "livez with postgres down", f.live(t), http.StatusOK, alive)
	if got, ran := gated(t, f.monitor); got.status != http.StatusNoContent || !ran {
		t.Fatalf("gated request with postgres down = %d, ran %v", got.status, ran)
	}

	f.postgres.failing.Store(false)
	f.clock.advance(time.Second)
	expect(t, "readyz after recovery", f.ready(t), http.StatusOK, ready)
}

// S7: an optional dependency failing is identified as degraded without
// withdrawing readiness.
func TestOptionalCheckFailureIsDegradedButReady(t *testing.T) {
	f := newFixture(t)
	f.monitor.Ready(context.Background())
	f.storage.failing.Store(true)
	expect(t, "readyz with storage down", f.ready(t), http.StatusOK, degraded)
	expect(t, "livez with storage down", f.live(t), http.StatusOK, alive)
}

// S1: probes are cached, so a flood of readiness requests probes each
// dependency once per interval.
func TestReadinessCachesProbesForAnInterval(t *testing.T) {
	f := newFixture(t)
	f.monitor.Ready(context.Background())
	for range 5 {
		f.ready(t)
	}
	if n := f.postgres.calls.Load(); n != 1 {
		t.Fatalf("postgres probes within one interval = %d, want 1", n)
	}
	f.clock.advance(999 * time.Millisecond)
	f.ready(t)
	if n := f.postgres.calls.Load(); n != 1 {
		t.Fatalf("postgres probes before the interval ends = %d, want 1", n)
	}
	f.clock.advance(time.Millisecond)
	f.ready(t)
	if n := f.postgres.calls.Load(); n != 2 {
		t.Fatalf("postgres probes after the interval = %d, want 2", n)
	}
}

// S1: a probe that hangs counts as failed within the probe timeout.
func TestHangingProbeFailsWithinTheTimeout(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	monitor, err := health.New(health.Config{
		Checks: []health.Check{{Name: "postgres", Required: true, Probe: func(ctx context.Context) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-release:
				return nil
			}
		}}},
		ProbeTimeout: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	monitor.Ready(context.Background())
	began := time.Now()
	got := serve(t, monitor.ReadyHandler(), http.MethodGet)
	if elapsed := time.Since(began); elapsed > time.Second {
		t.Fatalf("readyz took %v", elapsed)
	}
	expect(t, "readyz with a hanging probe", got, http.StatusServiceUnavailable, `{"status":"unavailable","checks":{"postgres":"fail"}}`+"\n")
}

// S2, S10: Close withdraws readiness at once, refuses new work with a closing
// connection, lets the request already in flight finish, and Wait returns
// when it did.
func TestClosingRefusesNewWorkAndWaitsForTheInFlight(t *testing.T) {
	f := newFixture(t)
	f.monitor.Ready(context.Background())

	entered, finish := make(chan struct{}), make(chan struct{})
	slow := f.monitor.Gate(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-finish
		w.WriteHeader(http.StatusCreated)
	}))
	inFlight := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		slow.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
		inFlight <- rec.Code
	}()
	<-entered
	if n := f.monitor.InFlight(); n != 1 {
		t.Fatalf("in flight = %d, want 1", n)
	}

	f.monitor.Close(context.Background())
	expect(t, "readyz while closing", f.ready(t), http.StatusServiceUnavailable, closing)
	expect(t, "livez while closing", f.live(t), http.StatusOK, alive)
	got, ran := gated(t, f.monitor)
	expect(t, "new request while closing", got, http.StatusServiceUnavailable, rejected)
	if ran || got.header.Get("Connection") != "close" {
		t.Fatalf("gate ran next = %v, Connection = %q", ran, got.header.Get("Connection"))
	}

	expired, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.monitor.Wait(expired); !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait with the request in flight = %v, want context.Canceled", err)
	}
	close(finish)
	if code := <-inFlight; code != http.StatusCreated {
		t.Fatalf("request in flight at close = %d, want 201", code)
	}
	ctx, cancelWait := context.WithTimeout(context.Background(), time.Second)
	defer cancelWait()
	if err := f.monitor.Wait(ctx); err != nil {
		t.Fatalf("Wait after the request finished = %v", err)
	}
	if n := f.monitor.InFlight(); n != 0 {
		t.Fatalf("in flight = %d, want 0", n)
	}
	// Close is idempotent and Ready never reopens a closed monitor.
	f.monitor.Close(context.Background())
	f.monitor.Ready(context.Background())
	if f.monitor.Lifecycle() != health.Closing {
		t.Fatalf("lifecycle = %q, want closing", f.monitor.Lifecycle())
	}
}

// Wait before Close does not wait: it is the drain of a closing monitor.
func TestWaitWithoutCloseReturnsAnError(t *testing.T) {
	f := newFixture(t)
	if err := f.monitor.Wait(context.Background()); !errors.Is(err, health.ErrNotClosing) {
		t.Fatalf("Wait = %v, want ErrNotClosing", err)
	}
}

// S1: health endpoints only answer GET and HEAD; HEAD carries no body.
func TestHealthEndpointsAnswerOnlyGetAndHead(t *testing.T) {
	f := newFixture(t)
	for name, h := range map[string]http.Handler{"livez": f.monitor.LiveHandler(), "readyz": f.monitor.ReadyHandler()} {
		got := serve(t, h, http.MethodPost)
		if got.status != http.StatusMethodNotAllowed || got.header.Get("Allow") != "GET, HEAD" || got.body != "" {
			t.Fatalf("POST %s = %d Allow %q body %q", name, got.status, got.header.Get("Allow"), got.body)
		}
		if got := serve(t, h, http.MethodHead); got.body != "" || got.header.Get("Cache-Control") != "no-store" {
			t.Fatalf("HEAD %s = %d body %q", name, got.status, got.body)
		}
	}
}

// S9, S11: answers and logs never carry a probe's error text; every
// lifecycle transition and check change is logged with a correlation ID,
// the transition with the caller's.
func TestTransitionsAreCorrelatedAndCausesNeverLeak(t *testing.T) {
	f := newFixture(t)
	id, err := correlation.New()
	if err != nil {
		t.Fatal(err)
	}
	ctx := correlation.WithID(context.Background(), id)
	f.monitor.Ready(ctx)
	f.postgres.failing.Store(true)
	f.storage.failing.Store(true)
	body := f.ready(t).body
	f.clock.advance(time.Second)
	f.postgres.failing.Store(false)
	f.ready(t)
	f.monitor.Close(ctx)

	logs := f.logs.String()
	for _, leak := range []string{"hunter2", "db.internal", "postgres://"} {
		if strings.Contains(body+logs, leak) {
			t.Fatalf("answer or logs reveal %q:\n%s\n%s", leak, body, logs)
		}
	}
	var transitions, changes int
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		if !strings.Contains(line, `"correlation_id":"`) {
			t.Fatalf("log record without correlation: %s", line)
		}
		switch {
		case strings.Contains(line, `"msg":"readiness changed"`):
			transitions++
			if !strings.Contains(line, `"correlation_id":"`+id.String()+`"`) {
				t.Fatalf("transition not correlated with the caller: %s", line)
			}
		case strings.Contains(line, `"msg":"readiness check changed"`):
			changes++
		}
	}
	// starting→ready, ready→closing; postgres fail and ok, storage fail.
	if transitions != 2 || changes != 3 {
		t.Fatalf("transitions = %d, check changes = %d; want 2 and 3\n%s", transitions, changes, logs)
	}
	if !strings.Contains(logs, `"msg":"readiness changed","from":"starting","to":"ready"`) ||
		!strings.Contains(logs, `"msg":"readiness check changed","check":"postgres","state":"fail","required":true`) {
		t.Fatalf("logs:\n%s", logs)
	}
}

func TestNewRejectsAnInvalidConfiguration(t *testing.T) {
	ok := func(context.Context) error { return nil }
	for name, checks := range map[string][]health.Check{
		"empty name":     {{Name: "", Probe: ok}},
		"upper case":     {{Name: "Postgres", Probe: ok}},
		"too long":       {{Name: strings.Repeat("a", 33), Probe: ok}},
		"duplicate":      {{Name: "postgres", Probe: ok}, {Name: "postgres", Probe: ok}},
		"missing probe":  {{Name: "postgres"}},
		"reserved chars": {{Name: "pg\"x", Probe: ok}},
	} {
		if _, err := health.New(health.Config{Checks: checks, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}); err == nil {
			t.Errorf("%s: New accepted %v", name, checks)
		}
	}
}
