// Package health answers liveness and readiness and gates new work by the
// process lifecycle (CTRL-READY-01, TE-016).
//
// Liveness never depends on a dependency: a process that answers is alive,
// so an orchestrator never restarts it in a loop while PostgreSQL is down.
// Readiness is positive only once the process is ready and every required
// check passes; an optional check failing only marks it degraded. Probes run
// concurrently, each bounded by a timeout, and their result is cached and
// shared by concurrent requests, so the unauthenticated endpoint cannot
// amplify load onto a dependency. Answers use a closed vocabulary (lifecycle,
// check name, ok or fail) and never carry a probe's error, so they reveal no
// configuration or credentials.
package health

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/platform/correlation"
)

// Lifecycle is the stage of the process that decides whether it accepts work.
type Lifecycle string

const (
	// Starting is the stage before dependencies are composed: no work yet.
	Starting Lifecycle = "starting"
	// Ready accepts work; readiness then depends on the required checks.
	Ready Lifecycle = "ready"
	// Closing refuses new work while the work in flight drains.
	Closing Lifecycle = "closing"
)

// Check probes one dependency. A failing required check withdraws readiness;
// a failing optional check only degrades it.
type Check struct {
	Name     string // ^[a-z][a-z_]{0,31}$, unique within a monitor
	Required bool
	Probe    func(context.Context) error
}

// Config tunes a Monitor. Zero durations select the defaults.
type Config struct {
	Checks       []Check
	Logger       *slog.Logger     // default discards
	ProbeTimeout time.Duration    // default 1s
	CacheFor     time.Duration    // default 1s
	Now          func() time.Time // default time.Now
}

// ErrNotClosing reports a Wait on a monitor that was not closed.
var ErrNotClosing = errors.New("health: monitor is not closing")

var checkName = regexp.MustCompile(`^[a-z][a-z_]{0,31}$`)

const (
	stateOK   = "ok"
	stateFail = "fail"
)

// Monitor holds the lifecycle, the cached check results and the count of
// gated requests in flight.
type Monitor struct {
	checks       []Check
	logger       *slog.Logger
	probeTimeout time.Duration
	cacheFor     time.Duration
	now          func() time.Time

	// mu guards the lifecycle and the in-flight count, so admission through
	// the gate is atomic with Close.
	mu        sync.Mutex
	lifecycle Lifecycle
	inFlight  int
	drained   chan struct{} // closed once closing with nothing in flight

	// probeMu serializes probing: concurrent readiness requests wait for one
	// probe and share its result.
	probeMu  sync.Mutex
	probed   bool
	probedAt time.Time
	passing  []bool
}

// New validates cfg and returns a monitor in the Starting stage.
func New(cfg Config) (*Monitor, error) {
	if cfg.ProbeTimeout < 0 || cfg.CacheFor < 0 {
		return nil, errors.New("health: negative duration")
	}
	seen := make(map[string]bool, len(cfg.Checks))
	for _, c := range cfg.Checks {
		if !checkName.MatchString(c.Name) {
			return nil, fmt.Errorf("health: invalid check name %q", c.Name)
		}
		if seen[c.Name] {
			return nil, fmt.Errorf("health: duplicate check %q", c.Name)
		}
		if c.Probe == nil {
			return nil, fmt.Errorf("health: check %q has no probe", c.Name)
		}
		seen[c.Name] = true
	}
	m := &Monitor{
		checks:       append([]Check(nil), cfg.Checks...),
		logger:       cfg.Logger,
		probeTimeout: cfg.ProbeTimeout,
		cacheFor:     cfg.CacheFor,
		now:          cfg.Now,
		lifecycle:    Starting,
		drained:      make(chan struct{}),
		passing:      make([]bool, len(cfg.Checks)),
	}
	if m.logger == nil {
		m.logger = slog.New(slog.DiscardHandler)
	}
	if m.probeTimeout == 0 {
		m.probeTimeout = time.Second
	}
	if m.cacheFor == 0 {
		m.cacheFor = time.Second
	}
	if m.now == nil {
		m.now = time.Now
	}
	return m, nil
}

// Ready moves a starting monitor to Ready. It never reopens a closed one.
func (m *Monitor) Ready(ctx context.Context) {
	m.mu.Lock()
	changed := m.lifecycle == Starting
	if changed {
		m.lifecycle = Ready
	}
	m.mu.Unlock()
	if changed {
		m.logTransition(ctx, Starting, Ready)
	}
}

// Close moves the monitor to Closing: readiness turns negative and the gate
// refuses new work. No request is admitted after Close returns. Repeated
// calls do nothing.
func (m *Monitor) Close(ctx context.Context) {
	m.mu.Lock()
	from := m.lifecycle
	if from != Closing {
		m.lifecycle = Closing
		if m.inFlight == 0 {
			close(m.drained)
		}
	}
	m.mu.Unlock()
	if from != Closing {
		m.logTransition(ctx, from, Closing)
	}
}

// Wait returns nil once a closing monitor has no request in flight, or
// ctx.Err() if ctx ends first.
func (m *Monitor) Wait(ctx context.Context) error {
	if m.Lifecycle() != Closing {
		return ErrNotClosing
	}
	// Prefer the drain when both are ready.
	select {
	case <-m.drained:
		return nil
	default:
	}
	select {
	case <-m.drained:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Lifecycle returns the current stage.
func (m *Monitor) Lifecycle() Lifecycle {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lifecycle
}

// InFlight returns the number of gated requests being served.
func (m *Monitor) InFlight() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inFlight
}

// Gate serves next only while the monitor is Ready and counts the request
// in flight until next returns. Otherwise it answers 503 without calling
// next, and asks the client to close the connection while closing.
func (m *Monitor) Gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lifecycle, admitted := m.admit()
		if !admitted {
			h := w.Header()
			setHeaders(h)
			h.Set("Retry-After", "1")
			if lifecycle == Closing {
				h.Set("Connection", "close")
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unavailable"})
			return
		}
		defer m.release()
		next.ServeHTTP(w, r)
	})
}

func (m *Monitor) admit() (Lifecycle, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lifecycle != Ready {
		return m.lifecycle, false
	}
	m.inFlight++
	return m.lifecycle, true
}

func (m *Monitor) release() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.inFlight--
	if m.inFlight == 0 && m.lifecycle == Closing {
		close(m.drained)
	}
}

// LiveHandler always answers that the process is alive.
func (m *Monitor) LiveHandler() http.Handler {
	return healthHandler(func(*http.Request) (int, answer) {
		return http.StatusOK, answer{Status: "alive"}
	})
}

// ReadyHandler answers the lifecycle while starting or closing without
// probing, and the checks while ready: unavailable (503) if a required check
// fails, degraded (200) if only optional ones do, ready (200) otherwise.
func (m *Monitor) ReadyHandler() http.Handler {
	return healthHandler(func(r *http.Request) (int, answer) {
		if lifecycle := m.Lifecycle(); lifecycle != Ready {
			return http.StatusServiceUnavailable, answer{Status: string(lifecycle)}
		}
		passing := m.probe(r.Context())
		// Close may have run while probing: the lifecycle wins.
		if lifecycle := m.Lifecycle(); lifecycle != Ready {
			return http.StatusServiceUnavailable, answer{Status: string(lifecycle)}
		}
		status, code := "ready", http.StatusOK
		checks := make(map[string]string, len(m.checks))
		for i, c := range m.checks {
			if passing[i] {
				checks[c.Name] = stateOK
				continue
			}
			checks[c.Name] = stateFail
			if c.Required {
				status, code = "unavailable", http.StatusServiceUnavailable
			} else if code == http.StatusOK {
				status = "degraded"
			}
		}
		return code, answer{Status: status, Checks: checks}
	})
}

// probe returns whether each check passes, probing again only once the
// cached result is older than cacheFor.
func (m *Monitor) probe(ctx context.Context) []bool {
	m.probeMu.Lock()
	defer m.probeMu.Unlock()
	if m.probed && m.now().Sub(m.probedAt) < m.cacheFor {
		return m.passing
	}
	// The result is shared by every waiting request, so it must not end with
	// the request that happened to probe; only the timeout bounds it.
	ctx = withCorrelation(context.WithoutCancel(ctx))
	passing := make([]bool, len(m.checks))
	var wg sync.WaitGroup
	for i, c := range m.checks {
		wg.Go(func() { passing[i] = m.run(ctx, c) })
	}
	wg.Wait()
	for i, c := range m.checks {
		// The first probe reports only failures: passing is the expectation.
		if passing[i] != m.passing[i] || (!m.probed && !passing[i]) {
			state := stateOK
			if !passing[i] {
				state = stateFail
			}
			// The probe's error is never logged: it may name a DSN or a host.
			m.logger.InfoContext(ctx, "readiness check changed", "check", c.Name, "state", state, "required", c.Required)
		}
	}
	m.passing, m.probedAt, m.probed = passing, m.now(), true
	return passing
}

// run reports whether c passes within the probe timeout. A probe that
// ignores its context fails at the timeout; its goroutine ends when the
// probe returns. A panicking probe fails.
func (m *Monitor) run(ctx context.Context, c Check) bool {
	ctx, cancel := context.WithTimeout(ctx, m.probeTimeout)
	defer cancel()
	done := make(chan bool, 1)
	go func() {
		defer func() {
			if recover() != nil {
				done <- false
			}
		}()
		done <- c.Probe(ctx) == nil
	}()
	select {
	case ok := <-done:
		return ok && ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

func (m *Monitor) logTransition(ctx context.Context, from, to Lifecycle) {
	m.logger.InfoContext(withCorrelation(ctx), "readiness changed", "from", from, "to", to)
}

// withCorrelation returns ctx with a fresh correlation ID unless it already
// carries one, so every record of the monitor is correlated.
func withCorrelation(ctx context.Context) context.Context {
	if _, ok := correlation.FromContext(ctx); ok {
		return ctx
	}
	id, err := correlation.New()
	if err != nil {
		return ctx
	}
	return correlation.WithID(ctx, id)
}

// answer is the closed vocabulary of a health response.
type answer struct {
	Status string            `json:"status"`
	Checks map[string]string `json:"checks,omitempty"`
}

// healthHandler serves the answer of respond to GET and HEAD only.
func healthHandler(respond func(*http.Request) (int, answer)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setHeaders(w.Header())
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		code, body := respond(r)
		w.WriteHeader(code)
		if r.Method == http.MethodHead {
			return
		}
		// encoding/json sorts map keys, so the answer is deterministic.
		_ = json.NewEncoder(w).Encode(body)
	})
}

func setHeaders(h http.Header) {
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
}
