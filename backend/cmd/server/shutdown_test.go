package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/media"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/correlation"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/mediaexec"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres/pgtest"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/s3/s3test"
)

// shutdownScenario names the persisted run of the shutdown under load.
const shutdownScenario = "shutdown-under-load"

// blockingRunner stands for ffprobe and ffmpeg in flight: each command of
// its executions blocks until the test releases them or the inspection's
// context ends. Released, ffprobe answers the canned PNG metadata, so the
// upload completes. The cgroup runner kills the process group of a command
// whose context ends (TE-005, mediaexec); this test relies on that contract
// and observes only the cancellation it is given.
type blockingRunner struct {
	entered, release chan struct{}
	enterOnce        sync.Once
	releaseOnce      sync.Once
	mu               sync.Mutex
	cancelled        bool
	closed           bool
}

func newBlockingRunner() *blockingRunner {
	return &blockingRunner{entered: make(chan struct{}), release: make(chan struct{})}
}

func (r *blockingRunner) Begin(ctx context.Context, _ media.Limits) (mediaexec.Execution, mediaexec.Result) {
	return &blockingExecution{runner: r, ctx: ctx}, mediaexec.SuccessfulResult()
}

// unblock lets every command run, now and later.
func (r *blockingRunner) unblock() {
	r.releaseOnce.Do(func() { close(r.release) })
}

// recorded returns whether a running command was cancelled and whether an
// execution was closed.
func (r *blockingRunner) recorded() (cancelled, closed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cancelled, r.closed
}

type blockingExecution struct {
	runner *blockingRunner
	ctx    context.Context
}

func (e *blockingExecution) Run(command mediaexec.Command, stdout, stderr io.Writer) mediaexec.Result {
	e.runner.enterOnce.Do(func() { close(e.runner.entered) })
	select {
	case <-e.runner.release:
		return cannedExecution{}.Run(command, stdout, stderr)
	case <-e.ctx.Done():
		e.runner.mu.Lock()
		e.runner.cancelled = true
		e.runner.mu.Unlock()
		return mediaexec.FailedResult(mediaexec.FailureCancelled)
	}
}

func (e *blockingExecution) Close() mediaexec.Result {
	e.runner.mu.Lock()
	e.runner.closed = true
	e.runner.mu.Unlock()
	return mediaexec.SuccessfulResult()
}

// mediaEnv is the environment of a process with object storage and the
// inspection, plus extra.
func mediaEnv(t *testing.T, dsn string, bucket *s3test.Server, extra map[string]string) map[string]string {
	t.Helper()
	ffprobe, ffmpeg := fakeTools(t)
	env := map[string]string{
		"PEPICANVAS_DATABASE_URL":      dsn,
		"PEPICANVAS_LISTEN_ADDR":       "127.0.0.1:0",
		"PEPICANVAS_ALLOWED_ORIGIN":    testOrigin,
		"PEPICANVAS_S3_ENDPOINT":       bucket.Endpoint,
		"PEPICANVAS_S3_BUCKET":         s3test.Bucket,
		"PEPICANVAS_S3_ACCESS_KEY":     s3test.AccessKey,
		"PEPICANVAS_S3_SECRET_KEY":     s3test.SecretKey,
		"PEPICANVAS_S3_SECURE":         "false",
		"PEPICANVAS_MEDIA_CGROUP_ROOT": "/sys/fs/cgroup/pepicanvas-media",
		"PEPICANVAS_FFPROBE_PATH":      ffprobe,
		"PEPICANVAS_FFMPEG_PATH":       ffmpeg,
		"PEPICANVAS_MEDIA_TEMP_DIR":    t.TempDir(),
	}
	for k, v := range extra {
		env[k] = v
	}
	return env
}

// shutdownPNG is the body of every upload; the runners answer its metadata.
var shutdownPNG = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{7}, 120)...)

// reply is one answer, or the transport error that replaced it.
type reply struct {
	code int
	body string
	err  error
}

// try sends one request on a fresh connection and returns its answer or its
// transport error, so it may run outside the test goroutine and after the
// listener closed.
func (p *inProcess) try(method, path, contentType string, body []byte, headers map[string]string) reply {
	r, err := http.NewRequestWithContext(context.Background(), method, "http://"+p.addr+path, bytes.NewReader(body))
	if err != nil {
		return reply{err: err}
	}
	r.Header.Set("Origin", testOrigin)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 15 * time.Second}
	res, err := client.Do(r)
	if err != nil {
		return reply{err: err}
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	return reply{code: res.StatusCode, body: string(data), err: err}
}

func (s streamerSession) auth() map[string]string {
	return map[string]string{"Cookie": s.cookie, "X-CSRF-Token": s.csrf}
}

// upload posts shutdownPNG to the canvas of s under op.
func upload(p *inProcess, s streamerSession, op string) reply {
	return p.try(http.MethodPost, "/api/tenants/"+s.tenant+"/canvases/main/media/uploads?operation_id="+op+"&reference_id=ref-"+op,
		"application/octet-stream", shutdownPNG, s.auth())
}

// startUpload posts an upload of s in the background and waits until its
// inspection is in flight in runner.
func startUpload(t *testing.T, p *inProcess, runner *blockingRunner, s streamerSession, op string) <-chan reply {
	t.Helper()
	answered := make(chan reply, 1)
	go func() { answered <- upload(p, s, op) }()
	select {
	case <-runner.entered:
	case got := <-answered:
		t.Fatalf("upload answered before its inspection ran: %+v", got)
	case <-time.After(10 * time.Second):
		t.Fatal("the upload's inspection never ran")
	}
	return answered
}

// stopTimed stops p in the background and reports run's error and how long
// stopping took.
type stopped struct {
	err     error
	elapsed time.Duration
}

func stopTimed(p *inProcess) <-chan stopped {
	done := make(chan stopped, 1)
	go func() {
		began := time.Now()
		err := p.stop()
		done <- stopped{err: err, elapsed: time.Since(began)}
	}()
	return done
}

// logRecords returns the parsed JSON log records of logs.
func logRecords(logs string) []map[string]any {
	var out []map[string]any
	for _, line := range strings.Split(logs, "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil {
			out = append(out, record)
		}
	}
	return out
}

// shutdownRecords returns the shutdown started record's correlation ID and
// every record of the shutdown plan.
func shutdownRecords(t *testing.T, logs string) (correlation.ID, []map[string]any) {
	t.Helper()
	var id string
	var plan []map[string]any
	for _, record := range logRecords(logs) {
		switch record["msg"] {
		case "shutdown started":
			id, _ = record["correlation_id"].(string)
			plan = append(plan, record)
		case "shutdown step", "shutdown completed":
			plan = append(plan, record)
		}
	}
	parsed, err := correlation.Parse(id)
	if err != nil {
		t.Fatalf("shutdown started has correlation_id %q: %v\n%s", id, err, logs)
	}
	for _, record := range plan {
		if record["correlation_id"] != id {
			t.Errorf("%v has another correlation_id than shutdown started %s", record, id)
		}
	}
	return parsed, plan
}

// waitFor polls cond until it holds or fails at the deadline with describe.
func waitFor(t *testing.T, within time.Duration, cond func() bool, describe func() string) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("after %v: %s", within, describe())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// outboxOf counts the outbox records of tenant and those delivered.
func outboxOf(t *testing.T, dsn, tenant string) (total, delivered int64) {
	t.Helper()
	total = queryInt(t, dsn, "SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1", tenant)
	delivered = queryInt(t, dsn, "SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1 AND outcome = 'delivered' AND settled_at IS NOT NULL", tenant)
	return total, delivered
}

// usageOf returns the used plus reserved bytes of tenant's canvas, 0 when it
// has no usage row, and its usage rows.
func usageOf(t *testing.T, dsn, tenant string) (total, rows int64) {
	t.Helper()
	total = queryInt(t, dsn, "SELECT COALESCE(sum(used_bytes + reserved_bytes), 0)::bigint FROM media_usage WHERE tenant_id = $1", tenant)
	rows = queryInt(t, dsn, "SELECT count(*) FROM media_usage WHERE tenant_id = $1", tenant)
	return total, rows
}

// committedMedia counts tenant's ready assets and canvas image objects.
func committedMedia(t *testing.T, dsn, tenant string) (ready, images int64) {
	t.Helper()
	ready = queryInt(t, dsn, "SELECT count(*) FROM media_assets WHERE tenant_id = $1 AND state = 'ready'", tenant)
	images = queryInt(t, dsn, "SELECT count(*) FROM canvas_objects WHERE tenant_id = $1 AND kind = 'image'", tenant)
	return ready, images
}

// TE-016 S6, S8, S9, S10: under load from two accounts (a committed resize
// with its outbox record and a held lock of B, an upload of A blocked in its
// inspection) a signal withdraws readiness while liveness holds and refuses
// B's new upload during the drain window; when the budget expires the
// in-flight upload is cancelled without a confirmation or a partial commit,
// the cancelled inspection is closed, and every step is logged in order
// under one correlation ID. A restart delivers every pending outbox record,
// leaves A's reservation released and the bucket without its bytes, keeps
// B's committed dimensions and no lock of the first process, without
// crossing the accounts. The run is persisted as durable evidence.
func TestShutdownUnderLoadCancelsPastTheBudgetAndRecoversOnRestart(t *testing.T) {
	startedAt := time.Now()
	db := pgtest.Start(t)
	bucket := s3test.Start(t)
	dsn := db.DSN(t)
	runner := newBlockingRunner()
	useRunner(t, runner)
	t.Cleanup(runner.unblock)
	const budget, drain = 3 * time.Second, time.Second
	server := runInProcess(t, mediaEnv(t, dsn, bucket, map[string]string{
		"PEPICANVAS_SHUTDOWN_BUDGET": budget.String(),
		"PEPICANVAS_SHUTDOWN_DRAIN":  drain.String(),
	}))
	alice := signUpOwner(t, server, dsn, "alice")
	bob := signUpOwner(t, server, dsn, "bob")

	if got := server.try(http.MethodPut, "/api/tenants/"+bob.tenant+"/canvases/main/dimensions", "application/json",
		[]byte(`{"operation_id":"op-shutdown-size-b1","width":1280,"height":720}`), bob.auth()); got.err != nil || got.code != http.StatusOK {
		t.Fatalf("bob resize = %+v", got)
	}
	locks := "/api/tenants/" + bob.tenant + "/canvases/main/locks"
	got := server.try(http.MethodPost, locks+"/sessions", "", nil, bob.auth())
	var session struct {
		ID string `json:"lock_session_id"`
	}
	if got.err != nil || got.code != http.StatusCreated || json.Unmarshal([]byte(got.body), &session) != nil || session.ID == "" {
		t.Fatalf("bob open lock session = %+v", got)
	}
	if got := server.try(http.MethodPost, locks+"/sessions/"+session.ID+"/acquire", "application/json",
		[]byte(`{"operation_id":"op-shutdown-lock-b1","object_id":"obj-1"}`), bob.auth()); got.err != nil || got.code != http.StatusOK || !strings.Contains(got.body, `"outcome":"granted"`) {
		t.Fatalf("bob acquire = %+v", got)
	}
	bobRecords, _ := outboxOf(t, dsn, bob.tenant)
	if bobRecords != 1 {
		t.Fatalf("bob's outbox records = %d, want the resize's 1", bobRecords)
	}
	bobUsage, bobUsageRows := usageOf(t, dsn, bob.tenant)
	answered := startUpload(t, server, runner, alice, "op-shutdown-up-a1")

	// The signal.
	done := stopTimed(server)
	waitFor(t, drain, func() bool {
		got := server.try(http.MethodGet, "/readyz", "", nil, nil)
		return got.err == nil && got.code == http.StatusServiceUnavailable && got.body == `{"status":"closing"}`+"\n"
	}, func() string { return "readiness never answered closing within the drain window" })
	for _, c := range []struct {
		name string
		got  reply
		code int
		body string
	}{
		{"GET /livez", server.try(http.MethodGet, "/livez", "", nil, nil), http.StatusOK, `{"status":"alive"}` + "\n"},
		{"bob's new upload", upload(server, bob, "op-shutdown-up-b1"), http.StatusServiceUnavailable, `{"error":"unavailable"}` + "\n"},
	} {
		if c.got.err != nil || c.got.code != c.code || c.got.body != c.body {
			t.Fatalf("%s during the drain window = %+v, want %d %q", c.name, c.got, c.code, c.body)
		}
	}

	var stop stopped
	select {
	case stop = <-done:
	case <-time.After(budget + abortGrace + 5*time.Second):
		t.Fatal("run did not return after the budget")
	}
	if !errors.Is(stop.err, errBudgetExceeded) {
		t.Fatalf("run = %v, want %v\n%s", stop.err, errBudgetExceeded, server.logs)
	}
	if limit := budget + abortGrace + time.Second; stop.elapsed > limit {
		t.Fatalf("shutdown took %v, over %v", stop.elapsed, limit)
	}
	t.Logf("shutdown under load took %v", stop.elapsed)
	var aliceReply reply
	select {
	case aliceReply = <-answered:
	case <-time.After(10 * time.Second):
		t.Fatal("alice's upload never answered or failed")
	}
	switch {
	case aliceReply.err != nil:
		t.Logf("alice's in-flight upload ended with a transport error: %v", aliceReply.err)
	case aliceReply.code >= 500:
		t.Logf("alice's in-flight upload answered %d %s", aliceReply.code, aliceReply.body)
	default:
		t.Fatalf("alice's in-flight upload answered %d %s, want a 5xx or a transport error", aliceReply.code, aliceReply.body)
	}
	if cancelled, closed := runner.recorded(); !cancelled || !closed {
		t.Fatalf("inspection cancelled = %v, closed = %v; want both", cancelled, closed)
	}

	logs := server.logs.String()
	id, plan := shutdownRecords(t, logs)
	var steps []string
	var completed map[string]any
	for _, record := range plan {
		switch record["msg"] {
		case "shutdown step":
			steps = append(steps, record["component"].(string))
			if record["component"] == "http" && (record["outcome"] != "budget_exceeded" || record["cancelled"] != float64(1)) {
				t.Errorf("http step = %v, want outcome budget_exceeded with cancelled 1", record)
			}
		case "shutdown completed":
			completed = record
		}
	}
	if want := "http,outbox,hub,reconciler,cut_relay,lock_sessions,lock_manager,registry,postgres"; strings.Join(steps, ",") != want {
		t.Errorf("shutdown steps = %s, want %s", strings.Join(steps, ","), want)
	}
	if completed == nil || completed["outcome"] != "budget_exceeded" {
		t.Errorf("shutdown completed = %v, want outcome budget_exceeded", completed)
	}
	// No partial commit, and B's new upload left nothing.
	if ready, images := committedMedia(t, dsn, alice.tenant); ready != 0 || images != 0 {
		t.Fatalf("alice has %d ready assets and %d image objects after a cancelled upload, want none", ready, images)
	}
	if usage, rows := usageOf(t, dsn, bob.tenant); usage != bobUsage || rows != bobUsageRows {
		t.Fatalf("bob's usage = %d bytes in %d rows, want %d in %d: the refused upload changed it", usage, rows, bobUsage, bobUsageRows)
	}
	if n := queryInt(t, dsn, "SELECT count(*) FROM media_operations WHERE tenant_id = $1", bob.tenant); n != 0 {
		t.Fatalf("bob has %d media operations, want none", n)
	}
	if total, _ := outboxOf(t, dsn, bob.tenant); total != bobRecords {
		t.Fatalf("bob's outbox records = %d after shutdown, want %d: none lost", total, bobRecords)
	}
	if t.Failed() {
		t.Fatalf("logs:\n%s", logs)
	}

	// The restart.
	useRunner(t, &cannedRunner{})
	restarted := runInProcess(t, mediaEnv(t, dsn, bucket, nil))
	waitFor(t, 10*time.Second, func() bool {
		for _, tenant := range []string{alice.tenant, bob.tenant} {
			if total, delivered := outboxOf(t, dsn, tenant); total == 0 || delivered != total {
				return false
			}
		}
		usage, _ := usageOf(t, dsn, alice.tenant)
		return usage == 0 && len(bucket.Keys(t)) == 0
	}, func() string {
		aliceTotal, aliceDelivered := outboxOf(t, dsn, alice.tenant)
		bobTotal, bobDelivered := outboxOf(t, dsn, bob.tenant)
		usage, _ := usageOf(t, dsn, alice.tenant)
		return fmt.Sprintf("recovery incomplete: alice outbox %d/%d delivered, bob outbox %d/%d, alice usage %d bytes, bucket %v\n%s",
			aliceDelivered, aliceTotal, bobDelivered, bobTotal, usage, bucket.Keys(t), restarted.logs)
	})
	if total, _ := outboxOf(t, dsn, bob.tenant); total != bobRecords {
		t.Fatalf("bob's outbox records = %d after restart, want %d", total, bobRecords)
	}
	if ready, images := committedMedia(t, dsn, alice.tenant); ready != 0 || images != 0 {
		t.Fatalf("alice has %d ready assets and %d image objects after restart, want none", ready, images)
	}
	if n := queryInt(t, dsn, "SELECT count(*) FROM canvases WHERE tenant_id = $1 AND width = 1280 AND height = 720 AND revision = 1", bob.tenant); n != 1 {
		t.Fatalf("bob's canvas lost its committed dimensions")
	}
	// S9: no record, operation or lock crosses the accounts.
	for _, c := range []struct{ own, other string }{{alice.tenant, bob.tenant}, {bob.tenant, alice.tenant}} {
		if n := queryInt(t, dsn, "SELECT count(*) FROM canvas_outbox WHERE tenant_id = $1 AND mutation::text LIKE '%' || $2 || '%'", c.own, c.other); n != 0 {
			t.Errorf("%d outbox records of %s mention %s", n, c.own, c.other)
		}
	}
	if n := queryInt(t, dsn, `SELECT count(*) FROM canvas_outbox a JOIN canvas_outbox b
		ON a.correlation_id = b.correlation_id AND a.tenant_id <> b.tenant_id`); n != 0 {
		t.Errorf("%d outbox records share a correlation with another tenant's", n)
	}
	if n := queryInt(t, dsn, `SELECT count(*) FROM media_operations m JOIN canvas_outbox o
		ON m.correlation_id = o.correlation_id AND m.tenant_id <> o.tenant_id`); n != 0 {
		t.Errorf("%d media operations share a correlation with another tenant's outbox record", n)
	}
	if got := restarted.try(http.MethodGet, locks, "", nil, bob.auth()); got.err != nil || got.code != http.StatusOK || got.body != `{"locks":[]}`+"\n" {
		t.Errorf("bob's locks after restart = %+v, want none", got)
	}
	if err := restarted.stop(); err != nil {
		t.Fatalf("restarted run = %v\n%s", err, restarted.logs)
	}

	// S6: the durable evidence of the shutdown.
	lines := logLinesOf(logs, id)
	timings := struct {
		BudgetMS  int64         `json:"budget_ms"`
		DrainMS   int64         `json:"drain_ms"`
		ElapsedMS int64         `json:"elapsed_ms"`
		Outcome   string        `json:"outcome"`
		Steps     []shutdownLeg `json:"steps"`
	}{Steps: []shutdownLeg{}}
	for _, record := range plan {
		switch record["msg"] {
		case "shutdown started":
			timings.BudgetMS, timings.DrainMS = int64(record["budget_ms"].(float64)), int64(record["drain_ms"].(float64))
		case "shutdown step":
			timings.Steps = append(timings.Steps, shutdownLeg{
				Component: record["component"].(string), Outcome: record["outcome"].(string), ElapsedMS: int64(record["elapsed_ms"].(float64)),
			})
		case "shutdown completed":
			timings.ElapsedMS, timings.Outcome = int64(record["elapsed_ms"].(float64)), record["outcome"].(string)
		}
	}
	timingsJSON, err := json.Marshal(timings)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("shutdown timings %s", timingsJSON)
	dir := persistRun(t, shutdownScenario, startedAt, id, []evidenceArtifact{
		{name: "logs.jsonl", kind: "log-records", data: []byte(strings.Join(lines, "\n") + "\n")},
		{name: "timings.json", kind: "shutdown-timings", data: append(timingsJSON, '\n')},
	})
	for _, name := range []string{"logs.jsonl", "timings.json"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		for secret, s := range map[string]string{
			"database URL":        dsn,
			"S3 secret key":       s3test.SecretKey,
			"alice session token": strings.TrimPrefix(alice.cookie, "__Host-pcs="),
			"alice CSRF token":    alice.csrf,
			"bob session token":   strings.TrimPrefix(bob.cookie, "__Host-pcs="),
			"bob CSRF token":      bob.csrf,
		} {
			if strings.Contains(string(data), s) {
				t.Errorf("evidence %s contains the %s", name, secret)
			}
		}
	}
}

// shutdownLeg is one step of the timings artifact.
type shutdownLeg struct {
	Component string `json:"component"`
	Outcome   string `json:"outcome"`
	ElapsedMS int64  `json:"elapsed_ms"`
}

// TE-016 S8, S10: an upload in flight when the signal arrives commits once
// its inspection finishes within the budget, and its answer is truthful: one
// 201, one ready asset and one image object; the closed process refuses new
// work and run returns nil within the budget.
func TestShutdownLetsAnInFlightUploadCommitWithinTheBudget(t *testing.T) {
	db := pgtest.Start(t)
	bucket := s3test.Start(t)
	dsn := db.DSN(t)
	runner := newBlockingRunner()
	useRunner(t, runner)
	t.Cleanup(runner.unblock)
	const budget = 5 * time.Second
	server := runInProcess(t, mediaEnv(t, dsn, bucket, map[string]string{
		"PEPICANVAS_SHUTDOWN_BUDGET": budget.String(),
		"PEPICANVAS_SHUTDOWN_DRAIN":  "0s",
	}))
	alice := signUpOwner(t, server, dsn, "alice")
	answered := startUpload(t, server, runner, alice, "op-shutdown-up-a2")

	done := stopTimed(server)
	waitFor(t, budget, func() bool { return logRecord(server.logs.String(), "shutdown started") != nil },
		func() string { return "no shutdown started" })
	time.AfterFunc(300*time.Millisecond, runner.unblock)

	var got reply
	select {
	case got = <-answered:
	case <-time.After(budget + abortGrace):
		t.Fatal("alice's upload never answered")
	}
	var uploaded struct {
		AssetID string `json:"asset_id"`
		Kind    string `json:"kind"`
	}
	if got.err != nil || got.code != http.StatusCreated || json.Unmarshal([]byte(got.body), &uploaded) != nil || uploaded.Kind != "image" {
		t.Fatalf("in-flight upload = %+v, want 201 with kind image", got)
	}
	var stop stopped
	select {
	case stop = <-done:
	case <-time.After(budget + abortGrace + 5*time.Second):
		t.Fatal("run did not return")
	}
	if stop.err != nil {
		t.Fatalf("run = %v, want nil\n%s", stop.err, server.logs)
	}
	if stop.elapsed > budget {
		t.Fatalf("shutdown took %v, over the %v budget", stop.elapsed, budget)
	}
	t.Logf("shutdown with an in-flight upload took %v", stop.elapsed)
	if ready, images := committedMedia(t, dsn, alice.tenant); ready != 1 || images != 1 {
		t.Fatalf("alice has %d ready assets and %d image objects, want 1 and 1", ready, images)
	}
	if n := queryInt(t, dsn, "SELECT count(*) FROM media_assets WHERE tenant_id = $1 AND asset_id = $2 AND state = 'ready'", alice.tenant, uploaded.AssetID); n != 1 {
		t.Fatalf("the answered asset %s is not ready", uploaded.AssetID)
	}
	if after := upload(server, alice, "op-shutdown-up-a3"); after.err == nil && after.code != http.StatusServiceUnavailable {
		t.Fatalf("upload after close = %+v, want refused or 503", after)
	}
	logs := server.logs.String()
	_, plan := shutdownRecords(t, logs)
	var completed map[string]any
	for _, record := range plan {
		if record["msg"] == "shutdown completed" {
			completed = record
		}
	}
	if completed == nil || completed["outcome"] != "within_budget" {
		t.Fatalf("shutdown completed = %v, want outcome within_budget\n%s", completed, logs)
	}
}
