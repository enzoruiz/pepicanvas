// Command server is the PepiCanvas backend: it migrates PostgreSQL, serves
// the HTTP API, and serves the built frontend from one origin. In the same
// process it runs the outbox publisher, which delivers committed canvas
// mutations to the realtime hub (TE-012), the live-connection registry
// (TE-002), and the relay that applies each confirmed access cut to it
// (US-003 deactivations, US-006 moderator revocations); cuts a stopped
// process left pending are applied at start, before work is accepted. The
// canvas storage quota is always served (US-016); uploads need object
// storage and contained inspection, and with them the asset reconciler runs
// (TE-013). Without any media variable, uploads answer media_unavailable.
// Object locks are held in memory, in lock sessions bound to registry leases
// (US-020).
//
// The server runs as one process without an orchestrator (TE-016). After
// the configuration is validated it listens at once, logs "listening", and
// answers GET /livez (always 200 while the process answers) and GET /readyz
// (503 while starting, 200 once ready unless a required check fails); every
// other request answers 503 until PostgreSQL is migrated and every component
// started, when it logs "ready". Readiness checks postgres, outbox and
// cut_relay, and with media reconciler (required) and storage (optional,
// degrades readiness only). On SIGINT or SIGTERM, a startup failure or a
// serve failure, one shutdown plan runs under one correlation ID and one
// deadline, the release budget: readiness turns to closing and new work is
// refused, the listener keeps answering for the drain window, then HTTP
// drains and the publisher, the hub, the reconciler, the relay, the lock
// sessions, the lock manager, the registry, the tracer and the pool close in
// that order, each logged as a "shutdown step". When the budget expires,
// request contexts are cancelled, every later step gets the expired context,
// and the process exits 1; a signal before ready exits 0.
//
// Usage:
//
//	server                         serve the API and the frontend
//	server grant-operator <email>  give the account of email the operator
//	                               role (US-002); granting again is a no-op
//
// grant-operator reads only PEPICANVAS_DATABASE_URL, applies pending
// migrations, prints "operator granted: <account_id>", and exits 0. It exits
// 1 when no account has the email or the database fails, and 2 on bad usage.
//
// Configuration (environment):
//
//	PEPICANVAS_DATABASE_URL    PostgreSQL connection string (required)
//	PEPICANVAS_ALLOWED_ORIGIN  exact editor origin, scheme://host[:port] (required)
//	PEPICANVAS_LISTEN_ADDR     listen address (default 127.0.0.1:8080)
//	PEPICANVAS_STATIC_DIR      built frontend directory (optional)
//	PEPICANVAS_TRACE_FILE      owner-only file of exported spans, one JSON
//	                           object per line (optional; unset keeps export
//	                           disabled and local logs correlated)
//	PEPICANVAS_SHUTDOWN_BUDGET Go duration from 1s to 60s that bounds the
//	                           whole shutdown (default 5s, the release budget)
//	PEPICANVAS_SHUTDOWN_DRAIN  Go duration, shorter than the budget, that the
//	                           listener keeps answering with readiness
//	                           negative before HTTP drains (default 0s)
//
// Media storage (optional; setting any of the first six requires the five
// without a default, or the server refuses to start):
//
//	PEPICANVAS_S3_ENDPOINT        S3 API host[:port], without scheme
//	PEPICANVAS_S3_BUCKET          existing bucket of the media objects
//	PEPICANVAS_S3_ACCESS_KEY      S3 access key (secret, never logged)
//	PEPICANVAS_S3_SECRET_KEY      S3 secret key (secret, never logged)
//	PEPICANVAS_S3_SECURE          use HTTPS, true or false (default true)
//	PEPICANVAS_MEDIA_CGROUP_ROOT  delegated cgroup v2 subtree that contains
//	                              every inspection
//	PEPICANVAS_FFPROBE_PATH       absolute ffprobe path (default /usr/bin/ffprobe)
//	PEPICANVAS_FFMPEG_PATH        absolute ffmpeg path (default /usr/bin/ffmpeg)
//	PEPICANVAS_MEDIA_TEMP_DIR     absolute directory that stages inspected
//	                              uploads (default the system temp directory)
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/enzoruiz/pepicanvas/backend/internal/access"
	"github.com/enzoruiz/pepicanvas/backend/internal/canvas"
	"github.com/enzoruiz/pepicanvas/backend/internal/invitation"
	"github.com/enzoruiz/pepicanvas/backend/internal/locking"
	"github.com/enzoruiz/pepicanvas/backend/internal/media"
	"github.com/enzoruiz/pepicanvas/backend/internal/outbox"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/correlation"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/health"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/httpapi"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/ingress"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/locksession"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/logging"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/password"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/s3"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/telemetry"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/tracing"
	"github.com/enzoruiz/pepicanvas/backend/internal/realtime"
	"github.com/enzoruiz/pepicanvas/backend/internal/revocation"
	"github.com/enzoruiz/pepicanvas/backend/internal/subscription"
)

const (
	defaultListenAddr = "127.0.0.1:8080"
	startupTimeout    = 15 * time.Second
	// shutdownBudget is the shutdown budget defined per release: one
	// deadline for the drain window, HTTP draining and closing every
	// component in shutdownOrder. PEPICANVAS_SHUTDOWN_BUDGET overrides it.
	shutdownBudget = 5 * time.Second
	// outboxOperationPrefix starts the operation ID of every command
	// outbox.HubSink submits (outbox-<record ID>).
	outboxOperationPrefix = "outbox-"
)

func main() {
	logger := slog.New(logging.NewHandler(slog.NewJSONHandler(os.Stdout, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if len(os.Args) > 1 && os.Args[1] == "grant-operator" {
		code := grantOperator(ctx, os.Args[2:], os.Getenv, os.Stdout, os.Stderr, logger)
		stop()
		os.Exit(code)
	}
	if err := run(ctx, os.Getenv, logger); err != nil {
		logger.Error("server stopped", slog.Any("error", err))
		os.Exit(1)
	}
}

// grantOperator runs the grant-operator subcommand and returns the exit code.
// Errors go through the redacting logger, which never sees the DSN.
func grantOperator(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer, logger *slog.Logger) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: server grant-operator <email>")
		return 2
	}
	dsn := getenv("PEPICANVAS_DATABASE_URL")
	if dsn == "" {
		logger.Error("grant operator failed", slog.String("error", "PEPICANVAS_DATABASE_URL is required"))
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	pool, err := postgres.Open(ctx, dsn)
	if err != nil {
		logger.Error("grant operator failed", slog.Any("error", err))
		return 1
	}
	defer pool.Close()
	if err := postgres.Migrate(ctx, pool); err != nil {
		logger.Error("grant operator failed", slog.Any("error", err))
		return 1
	}
	account, err := postgres.NewSubscriptionStore(pool).GrantOperator(ctx, args[0])
	if errors.Is(err, subscription.ErrAccountNotFound) {
		logger.Error("grant operator failed", slog.String("error", "no account has that email"))
		return 1
	}
	if err != nil {
		logger.Error("grant operator failed", slog.Any("error", err))
		return 1
	}
	fmt.Fprintf(stdout, "operator granted: %s\n", account)
	return 0
}

func run(ctx context.Context, getenv func(string) string, logger *slog.Logger) error {
	dsn := getenv("PEPICANVAS_DATABASE_URL")
	if dsn == "" {
		return errors.New("PEPICANVAS_DATABASE_URL is required")
	}
	origin := getenv("PEPICANVAS_ALLOWED_ORIGIN")
	if origin == "" {
		return errors.New("PEPICANVAS_ALLOWED_ORIGIN is required")
	}
	listenAddr := getenv("PEPICANVAS_LISTEN_ADDR")
	if listenAddr == "" {
		listenAddr = defaultListenAddr
	}
	// How long a pending access cut waits without a commit's wake; zero
	// keeps the relay's default.
	var cutPoll time.Duration
	if value := getenv("PEPICANVAS_CUT_RELAY_POLL_INTERVAL"); value != "" {
		poll, err := time.ParseDuration(value)
		if err != nil || poll <= 0 {
			return errors.New("PEPICANVAS_CUT_RELAY_POLL_INTERVAL must be a positive duration")
		}
		cutPoll = poll
	}
	budget := shutdownBudget
	if value := getenv("PEPICANVAS_SHUTDOWN_BUDGET"); value != "" {
		d, err := time.ParseDuration(value)
		if err != nil || d < time.Second || d > 60*time.Second {
			return errors.New("PEPICANVAS_SHUTDOWN_BUDGET must be a duration from 1s to 60s")
		}
		budget = d
	}
	var drain time.Duration
	if value := getenv("PEPICANVAS_SHUTDOWN_DRAIN"); value != "" {
		d, err := time.ParseDuration(value)
		if err != nil || d < 0 || d >= budget {
			return errors.New("PEPICANVAS_SHUTDOWN_DRAIN must be a non-negative duration shorter than the shutdown budget")
		}
		drain = d
	}
	// An origin that would weaken the ingress controls stops the process
	// before any dependency is opened or any request is accepted.
	in, err := ingress.New(ingress.Config{AllowedOrigins: []string{origin}, Limits: ingress.DefaultLimits, Logger: logger})
	if err != nil {
		return err
	}
	// So does a partial or invalid media configuration.
	mediaConfig, err := mediaFromEnv(getenv)
	if err != nil {
		return err
	}
	var inspector media.Inspector
	if mediaConfig != nil {
		if inspector, err = mediaConfig.inspector(); err != nil {
			return err
		}
	}
	// So does an unusable trace file.
	tracer, stopTracer, err := tracerFromEnv(getenv, logger)
	if err != nil {
		return err
	}

	// The components are composed after the listener opens. The checks and
	// the gate read them only once the monitor is ready, which happens after
	// they are assigned; a component still nil fails its check.
	var (
		pool       *pgxpool.Pool
		publisher  *outbox.Publisher
		relay      *subscription.CutRelay
		reconciler *media.Reconciler
		objects    *s3.Storage
		app        http.Handler
	)
	checks := []health.Check{
		{Name: "postgres", Required: true, Probe: func(ctx context.Context) error {
			if pool == nil {
				return errNotStarted
			}
			return pool.Ping(ctx)
		}},
		{Name: "outbox", Required: true, Probe: running(func() bool { return publisher != nil && publisher.Running() })},
		{Name: "cut_relay", Required: true, Probe: running(func() bool { return relay != nil && relay.Running() })},
	}
	if mediaConfig != nil {
		checks = append(checks,
			health.Check{Name: "reconciler", Required: true, Probe: running(func() bool { return reconciler != nil && reconciler.Running() })},
			health.Check{Name: "storage", Probe: func(ctx context.Context) error {
				if objects == nil {
					return errNotStarted
				}
				_, err := objects.List(ctx, "", 1)
				return err
			}},
		)
	}
	monitor, err := health.New(health.Config{Checks: checks, Logger: logger})
	if err != nil {
		return err
	}
	plan := newShutdownPlan(logger, monitor, budget, drain)
	if tracer != nil {
		plan.add("telemetry", stopTracer)
	}

	// Health is served outside /api and outside the gate; every other
	// request waits for readiness and is refused again while closing.
	root := http.NewServeMux()
	root.Handle("/livez", monitor.LiveHandler())
	root.Handle("/readyz", monitor.ReadyHandler())
	root.Handle("/", monitor.Gate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { app.ServeHTTP(w, r) })))

	listener, err := net.Listen("tcp", listenAddr)
	if err != nil {
		stopCtx, cancelStop := context.WithTimeout(context.Background(), budget)
		defer cancelStop()
		_ = stopTracer(stopCtx)
		return fmt.Errorf("listen: %w", err)
	}
	// Request contexts end only when the shutdown budget expires.
	requests, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	server := &http.Server{
		Handler:           root,
		BaseContext:       func(net.Listener) context.Context { return requests },
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}
	// Shutdown waits for the requests it tracks and the gate for the gated
	// ones. Hijacked WebSocket connections are tracked by the registry, not
	// by Shutdown or the gate: US-017's route must not keep the gate's
	// in-flight count for the life of a WebSocket.
	plan.addStep("http", func(ctx context.Context) ([]any, error) {
		err := server.Shutdown(ctx)
		if err == nil {
			err = monitor.Wait(ctx)
		}
		if err == nil || ctx.Err() == nil {
			return nil, err
		}
		cancelled := monitor.InFlight()
		cancelRequests()
		_ = server.Close()
		grace, cancelGrace := context.WithTimeout(context.WithoutCancel(ctx), abortGrace)
		defer cancelGrace()
		_ = monitor.Wait(grace)
		return []any{slog.Int("cancelled", cancelled)}, ctx.Err()
	})
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	logger.Info("listening", slog.String("addr", listener.Addr().String()))

	startCtx, cancel := context.WithTimeout(ctx, startupTimeout)
	defer cancel()
	if id, err := correlation.New(); err == nil {
		startCtx = correlation.WithID(startCtx, id)
	}
	// Each component registers its shutdown step once created, so a failed
	// start closes what started.
	startErr := func() error {
		var err error
		if pool, err = postgres.Open(startCtx, dsn); err != nil {
			return err
		}
		plan.add("postgres", func(ctx context.Context) error {
			pool.Close()
			return ctx.Err()
		})
		if err := postgres.Migrate(startCtx, pool); err != nil {
			return err
		}

		// The hub only receives what the outbox publisher delivers: mutations
		// PostgreSQL already committed after TE-001 authorized them. No client
		// submits to it yet (US-017), so it refuses every other command.
		hub, err := realtime.NewHub(realtime.Config{Authorize: authorizeOutbox})
		if err != nil {
			return err
		}
		plan.add("hub", hub.Close)
		if publisher, err = outbox.NewPublisher(outbox.Config{
			Store:  postgres.NewOutboxStore(pool),
			Sink:   tracing.Sink(outbox.NewHubSink(tracing.Actor(hub, tracer)), tracer),
			Logger: logger,
		}); err != nil {
			return err
		}
		// No request can commit any more when it closes, so the publisher
		// stops after its last delivery and the hub after the commands it
		// queued. Undelivered records stay pending for the next start.
		plan.add("outbox", publisher.Close)

		store := postgres.NewAccountStore(pool)
		accounts, err := access.NewService(store, store, password.Argon2id{})
		if err != nil {
			return err
		}
		registry, err := revocation.NewRegistry(revocation.Config{Logger: logger})
		if err != nil {
			return err
		}
		// Ends every live connection with the retryable shutdown reason.
		plan.add("registry", registry.Close)
		// Every lock is reauthorized against the memberships on each acquire
		// and heartbeat, and each lock session holds a registry lease, so an
		// access cut frees its locks.
		lockManager, err := locking.NewManager(locking.Config{Authorize: httpapi.LockAuthorizer(store), Logger: logger})
		if err != nil {
			return err
		}
		// The lock sessions close before the lock manager, which drains
		// protected commits, and both before the registry, so sessions end
		// as shutdown rather than as cut connections.
		plan.add("lock_manager", lockManager.Close)
		lockSessions, err := locksession.New(locksession.Config{Manager: lockManager, Registry: registry, Logger: logger})
		if err != nil {
			return err
		}
		plan.add("lock_sessions", lockSessions.Close)
		subscriptions := postgres.NewSubscriptionStore(pool)
		invitations := postgres.NewInvitationStore(pool)
		// Every committed usage change wrote an outbox record (CTRL-CONS-01).
		mediaStore := postgres.NewMediaStore(pool, postgres.WithMediaCommitted(func(media.CanvasKey) { publisher.Notify() }))
		var storage media.ObjectStore
		if mediaConfig == nil {
			logger.Info("media storage disabled")
		} else {
			if objects, err = s3.Open(startCtx, mediaConfig.storage); err != nil {
				return fmt.Errorf("media storage: %w", err)
			}
			storage = objects
			if reconciler, err = media.NewReconciler(media.ReconcilerConfig{Store: mediaStore, Storage: objects, Correlate: func(ctx context.Context, id string) context.Context {
				// Passes run outside requests, so they also need the tracer to export.
				return telemetry.WithTracer(correlate(ctx, id), tracer)
			}}); err != nil {
				return err
			}
			// Interrupted passes resume from their persisted states on the
			// next start.
			plan.add("reconciler", reconciler.Close)
		}
		if relay, err = subscription.NewCutRelay(subscription.RelayConfig{
			Store:        subscriptions,
			Cutter:       registry,
			Logger:       logger,
			Correlate:    correlate,
			PollInterval: cutPoll,
		}); err != nil {
			return err
		}
		// Closes after HTTP drained, so no deactivation or revocation commits
		// a cut the stopped relay would leave for the next start, and before
		// the pool closes.
		plan.add("cut_relay", relay.Close)
		api, err := httpapi.New(httpapi.Config{
			Accounts: accounts,
			// Activation writes the memberships and tenants rows MembershipOf reads.
			Memberships: store,
			// Canvas mutations are rejected for a tenant that is not active.
			Canvases:      postgres.NewCanvasStore(pool, postgres.WithCommitted(func(canvas.Key) { publisher.Notify() })),
			Subscriptions: subscription.NewService(subscriptions, subscription.WithCommitted(relay.Notify)),
			Tenants:       subscriptions,
			// The store clock keeps PostgreSQL's precision, so replayed answers
			// match. A committed moderator revocation wakes the relay (US-006).
			Invitations: invitation.NewService(invitations, invitation.WithClock(invitations.Now), invitation.WithCommitted(relay.Notify)),
			Media:       mediaStore,
			Storage:     storage,
			Inspector:   inspector,
			Locks:       &httpapi.Locks{Directory: lockSessions, Manager: lockManager, Grants: store},
			Ingress:     in,
			Logger:      logger,
			Limits:      httpapi.DefaultLimits,
			Tracer:      tracer,
		})
		if err != nil {
			return err
		}
		mux := http.NewServeMux()
		mux.Handle("/api/", api)
		if dir := getenv("PEPICANVAS_STATIC_DIR"); dir != "" {
			mux.Handle("/", in.Static(staticFiles(dir)))
		}

		if err := relay.Start(); err != nil {
			return err
		}
		if reconciler != nil {
			// Passes resume from the states PostgreSQL persisted, so assets an
			// earlier process left half done converge before uploads arrive.
			if err := reconciler.Start(); err != nil {
				return err
			}
		}
		// Records left pending by an earlier process are delivered on the
		// first pass.
		if err := publisher.Start(); err != nil {
			return err
		}
		app = mux
		return nil
	}()

	var cause error
	switch {
	case startErr != nil && ctx.Err() != nil:
		// A signal during startup is an orderly stop.
	case startErr != nil:
		cause = startErr
	default:
		monitor.Ready(startCtx)
		logger.InfoContext(startCtx, "ready", slog.String("addr", listener.Addr().String()))
		select {
		case err := <-served:
			cause = fmt.Errorf("serve: %w", err)
		case <-ctx.Done():
		}
	}
	shutdownErr := plan.run()
	switch {
	case cause != nil:
		return cause
	case shutdownErr != nil:
		return shutdownErr
	case startErr != nil:
		logger.Info("stopped before ready")
	default:
		logger.Info("stopped")
	}
	return nil
}

// errNotStarted fails the check of a component not composed yet.
var errNotStarted = errors.New("not started")

// running probes a component by whether its loop runs.
func running(isRunning func() bool) func(context.Context) error {
	return func(context.Context) error {
		if !isRunning() {
			return errNotStarted
		}
		return nil
	}
}

// correlate carries a stored cut's correlation ID into the registry's context,
// so its logs relate to the deactivation request, and a reconciliation pass's
// into its store and storage calls. A missing or malformed ID is dropped.
func correlate(ctx context.Context, id string) context.Context {
	parsed, err := correlation.Parse(id)
	if err != nil {
		return ctx
	}
	return correlation.WithID(ctx, parsed)
}

// authorizeOutbox accepts only commands submitted by outbox.HubSink, whose
// mutations were authorized before they committed.
func authorizeOutbox(_ context.Context, command realtime.Command) error {
	if !strings.HasPrefix(command.OperationID, outboxOperationPrefix) {
		return access.ErrAccessDenied
	}
	return nil
}

// staticFiles serves the built frontend. HTML documents are never cached, so
// every page load asks the server again (TE-003, US-001 S4).
func staticFiles(dir string) http.Handler {
	files := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.Redirect(w, r, "/editor/", http.StatusFound)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/") {
			// Serve directory index pages only; never list a directory.
			index := filepath.Join(dir, filepath.FromSlash(path.Clean(r.URL.Path)), "index.html")
			if info, err := os.Stat(index); err != nil || !info.Mode().IsRegular() {
				http.NotFound(w, r)
				return
			}
		}
		if strings.HasSuffix(r.URL.Path, "/") || path.Ext(r.URL.Path) == ".html" {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
		}
		files.ServeHTTP(w, r)
	})
}
