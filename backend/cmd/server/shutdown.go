package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/platform/correlation"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/health"
)

// abortGrace bounds the wait for the requests cancelled when the budget
// expires, so a handler that ignores its context cannot hold the process.
const abortGrace = time.Second

// shutdownOrder is the order of the shutdown steps. HTTP drains first, so no
// request commits any more; the publisher and the hub then stop after their
// last delivery; the reconciler and the relay stop before the lock sessions,
// the lock manager and the registry; the tracer exports the spans of every
// earlier step; the pool closes last.
var shutdownOrder = []string{
	"http", "outbox", "hub", "reconciler", "cut_relay",
	"lock_sessions", "lock_manager", "registry", "telemetry", "postgres",
}

// errBudgetExceeded is returned by run when shutdown overran its budget.
var errBudgetExceeded = errors.New("shutdown budget exceeded")

// closeStep closes one component within ctx and returns extra attributes of
// its shutdown step record. By the Close(ctx) contract of the components,
// a step whose ctx ended cancels its work in flight and returns ctx.Err().
type closeStep func(ctx context.Context) ([]any, error)

// shutdownPlan closes, under one deadline and one correlation ID, every
// component registered so far, so a partial startup closes what started.
type shutdownPlan struct {
	logger  *slog.Logger
	monitor *health.Monitor
	budget  time.Duration
	drain   time.Duration
	steps   map[string]closeStep
}

func newShutdownPlan(logger *slog.Logger, monitor *health.Monitor, budget, drain time.Duration) *shutdownPlan {
	return &shutdownPlan{logger: logger, monitor: monitor, budget: budget, drain: drain, steps: map[string]closeStep{}}
}

// add registers the close step of a component named in shutdownOrder.
func (p *shutdownPlan) add(component string, close func(context.Context) error) {
	p.addStep(component, func(ctx context.Context) ([]any, error) { return nil, close(ctx) })
}

func (p *shutdownPlan) addStep(component string, step closeStep) {
	p.steps[component] = step
}

// run withdraws readiness, keeps answering for the drain window, then runs
// every registered step in shutdownOrder. Steps are never retried or
// skipped: after the deadline each one gets the expired context. It returns
// errBudgetExceeded when a step overran the deadline or the plan its budget.
func (p *shutdownPlan) run() error {
	start := time.Now()
	ctx := context.Background()
	if id, err := correlation.New(); err == nil {
		ctx = correlation.WithID(ctx, id)
	}
	ctx, cancel := context.WithDeadline(ctx, start.Add(p.budget))
	defer cancel()
	p.logger.InfoContext(ctx, "shutdown started",
		slog.Int64("budget_ms", p.budget.Milliseconds()),
		slog.Int64("drain_ms", p.drain.Milliseconds()),
		slog.Int("in_flight", p.monitor.InFlight()))
	p.monitor.Close(ctx)
	if p.drain > 0 {
		drain := time.NewTimer(p.drain)
		select {
		case <-drain.C:
		case <-ctx.Done():
			drain.Stop()
		}
	}

	exceeded := false
	for _, component := range shutdownOrder {
		step, ok := p.steps[component]
		if !ok {
			continue
		}
		began := time.Now()
		extra, err := step(ctx)
		attrs := []any{slog.String("component", component)}
		level := slog.LevelInfo
		switch {
		case err == nil:
			attrs = append(attrs, slog.String("outcome", "ok"))
		case ctx.Err() != nil:
			exceeded = true
			level = slog.LevelWarn
			attrs = append(attrs, slog.String("outcome", "budget_exceeded"))
		default:
			level = slog.LevelError
			attrs = append(attrs, slog.String("outcome", "error"), slog.String("error", err.Error()))
		}
		attrs = append(attrs, slog.Int64("elapsed_ms", time.Since(began).Milliseconds()))
		p.logger.Log(ctx, level, "shutdown step", append(attrs, extra...)...)
	}

	elapsed := time.Since(start)
	outcome := "within_budget"
	if exceeded || elapsed > p.budget {
		exceeded = true
		outcome = "budget_exceeded"
	}
	p.logger.InfoContext(ctx, "shutdown completed",
		slog.Int64("elapsed_ms", elapsed.Milliseconds()),
		slog.Int64("budget_ms", p.budget.Milliseconds()),
		slog.String("outcome", outcome))
	if exceeded {
		return errBudgetExceeded
	}
	return nil
}
