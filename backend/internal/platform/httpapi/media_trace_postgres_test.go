package httpapi_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/media"
	"github.com/enzoruiz/pepicanvas/backend/internal/outbox"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/correlation"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/httpapi"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/httpx"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/logging"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/mediaexec"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/s3/s3test"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/telemetry"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/tracing"
)

// cannedVideoRunner stands in for the cgroup runner, which needs a delegated
// cgroup-v2 subtree: its executions run no process. ffprobe answers the
// metadata of a 64x48 H.264 MP4 of two frames and its frame probe those two
// frames; ffmpeg decodes without a diagnostic.
type cannedVideoRunner struct{ ffprobe string }

func (r cannedVideoRunner) Begin(context.Context, media.Limits) (mediaexec.Execution, mediaexec.Result) {
	return cannedVideoExecution(r), mediaexec.SuccessfulResult()
}

type cannedVideoExecution struct{ ffprobe string }

func (e cannedVideoExecution) Run(command mediaexec.Command, stdout, _ io.Writer) mediaexec.Result {
	switch {
	case command.Path == e.ffprobe && slices.Contains(command.Args, "-show_frames"):
		_, _ = io.WriteString(stdout, `{"frames":[{"width":64,"height":48},{"width":64,"height":48}]}`)
	case command.Path == e.ffprobe:
		_, _ = io.WriteString(stdout, `{"format":{"format_name":"mov,mp4,m4a,3gp,3g2,mj2","duration":"1"},`+
			`"streams":[{"codec_type":"video","codec_name":"h264","width":64,"height":48,"duration":"1","nb_frames":"2"}]}`)
	}
	return mediaexec.SuccessfulResult()
}

func (cannedVideoExecution) Close() mediaexec.Result { return mediaexec.SuccessfulResult() }

// cannedAudioRunner answers like cannedVideoRunner for a one-second MP3 at
// 48 kHz: its metadata and, from the sample probe, its decoded frame.
type cannedAudioRunner struct{ ffprobe string }

func (r cannedAudioRunner) Begin(context.Context, media.Limits) (mediaexec.Execution, mediaexec.Result) {
	return cannedAudioExecution(r), mediaexec.SuccessfulResult()
}

type cannedAudioExecution struct{ ffprobe string }

func (e cannedAudioExecution) Run(command mediaexec.Command, stdout, _ io.Writer) mediaexec.Result {
	switch {
	case command.Path == e.ffprobe && slices.Contains(command.Args, "-show_frames"):
		_, _ = io.WriteString(stdout, `{"frames":[{ "duration": 14112000, "nb_samples": 48000 }]}`)
	case command.Path == e.ffprobe:
		_, _ = io.WriteString(stdout, `{"format":{"format_name":"mp3","duration":"1"},`+
			`"streams":[{"codec_type":"audio","codec_name":"mp3","sample_rate":"48000","time_base":"1/14112000","duration":"1"}]}`)
	}
	return mediaexec.SuccessfulResult()
}

func (cannedAudioExecution) Close() mediaexec.Result { return mediaexec.SuccessfulResult() }

// writeTool writes an executable file named name that the canned runner
// stands in for.
func writeTool(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// US-012 S18 (CTRL-TRACE-01): with export to an owner-only span file, a
// declared video upload is queryable by its correlation from the HTTP
// acceptance through the media store's PostgreSQL commits, the S3 put and
// read, the inspection and its ffprobe and ffmpeg subprocesses, and, past
// the outbox, the delivery of its usage and video object records to the
// realtime actor; the correlation reaches the retained operations, the
// outbox rows, and the local logs. Another account's upload stays apart, and
// neither the span file nor the logs hold a credential, a storage key, a
// reference, a signed URL, or the inspection's temporary path.
func TestMediaVideoUploadIsTracedAcrossEveryBoundary(t *testing.T) {
	traceUploadAcrossEveryBoundary(t, traceCase{
		contentType: "video/mp4", kind: "video", data: mp4Of,
		runner: func(ffprobe string) mediaexec.Runner { return cannedVideoRunner{ffprobe: ffprobe} },
	})
}

// US-014 S18 (CTRL-TRACE-01): a declared audio upload is traced the same
// way, through its metadata and sample probes and its decode, to the
// delivery of its audio control.
func TestMediaAudioUploadIsTracedAcrossEveryBoundary(t *testing.T) {
	traceUploadAcrossEveryBoundary(t, traceCase{
		contentType: "audio/mpeg", kind: "audio", data: mp3Of,
		runner: func(ffprobe string) mediaexec.Runner { return cannedAudioRunner{ffprobe: ffprobe} },
	})
}

// traceCase is a declared upload whose canned inspection creates an object.
type traceCase struct {
	contentType, kind string
	data              func(*testing.T, int) []byte
	runner            func(ffprobe string) mediaexec.Runner
}

func traceUploadAcrossEveryBoundary(t *testing.T, c traceCase) {
	m := newMediaEnv(t, httpapi.DefaultLimits)
	spanFile := filepath.Join(t.TempDir(), "spans.jsonl")
	exporter, err := telemetry.OpenFile(spanFile)
	if err != nil {
		t.Fatal(err)
	}
	tracer, err := telemetry.New(telemetry.Config{Exporter: exporter})
	if err != nil {
		t.Fatal(err)
	}
	tools, tempRoot := t.TempDir(), t.TempDir()
	ffprobe := writeTool(t, tools, "ffprobe")
	inspector, err := mediaexec.New(mediaexec.Config{
		FFprobePath: ffprobe, FFmpegPath: writeTool(t, tools, "ffmpeg"), TempRoot: tempRoot, Limits: media.DefaultLimits(),
	}, c.runner(ffprobe))
	if err != nil {
		t.Fatal(err)
	}
	configure := m.configure
	m.configure = func(c *httpapi.Config) {
		configure(c)
		c.Inspector = inspector
		c.Tracer = tracer
	}
	m.serve(m.canvases)
	alice := m.streamer(m.op, "alice1", "alice@example.com")
	bob := m.streamer(m.op, "bob001", "bob@example.com")

	hub := newPGHub(t)
	publisher, err := outbox.NewPublisher(outbox.Config{
		Store:        postgres.NewOutboxStore(m.pool),
		Sink:         tracing.Sink(outbox.NewHubSink(tracing.Actor(hub, tracer)), tracer),
		Logger:       slog.New(logging.NewHandler(slog.NewJSONHandler(m.http.logs, nil))),
		PollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := publisher.Start(); err != nil {
		t.Fatal(err)
	}
	closed := false
	closePublisher := func() {
		if closed {
			return
		}
		closed = true
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := publisher.Close(ctx); err != nil {
			t.Errorf("publisher Close: %v", err)
		}
	}
	t.Cleanup(closePublisher)

	upload := func(s streamer, op, ref string) (correlation.ID, uploadJSON) {
		t.Helper()
		answer := m.uploadAs(s.signedIn, s.path, op, ref, c.contentType, c.data(t, 1024), func(r *http.Request) {
			r.Header.Set("Authorization", "Bearer decoy-trace-secret-41aa")
		})
		up := strictBody[uploadJSON](t, answer, http.StatusCreated)
		if up.Kind != c.kind || up.ObjectID != up.AssetID {
			t.Fatalf("upload = %+v", up)
		}
		id, err := correlation.Parse(answer.header.Get(httpx.CorrelationHeader))
		if err != nil {
			t.Fatal(err)
		}
		return id, up
	}
	aliceID, aliceUp := upload(alice, "op-vtrace-01", "ref-vtrace-alice")
	bobID, _ := upload(bob, "op-vtrace-02", "ref-vtrace-bob")
	publisher.Notify()

	for _, id := range []correlation.ID{aliceID, bobID} {
		const records = "SELECT count(*) FROM canvas_outbox WHERE correlation_id = $1"
		pgEventually(t, "the upload's outbox records are delivered", func() bool {
			total := m.count(records, id.String())
			return total == 3 && m.count(records+" AND outcome = 'delivered'", id.String()) == total
		})
		if n := m.count(records+" AND kind = 'create_object'", id.String()); n != 1 {
			t.Fatalf("create_object records of %s = %d, want 1", id, n)
		}
		for _, stage := range []string{"/reserve", "/complete"} {
			if n := m.count("SELECT count(*) FROM media_operations WHERE operation_id LIKE '%' || $1 AND correlation_id = $2", stage, id.String()); n != 1 {
				t.Fatalf("%s operation of %s = %d, want 1", stage, id, n)
			}
		}
	}
	closePublisher()
	if err := tracer.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := exporter.Close(); err != nil {
		t.Fatal(err)
	}

	query := func(id correlation.ID) []telemetry.SpanData {
		t.Helper()
		f, err := os.Open(spanFile)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		spans, malformed, err := telemetry.Query(f, id)
		if err != nil || malformed != 0 {
			t.Fatalf("Query = %v, %d malformed", err, malformed)
		}
		return spans
	}
	aliceSpans, bobSpans := query(aliceID), query(bobID)
	checkVideoTrace(t, aliceSpans, aliceID)
	checkVideoTrace(t, bobSpans, bobID)
	for _, a := range aliceSpans {
		for _, b := range bobSpans {
			if a.SpanID == b.SpanID {
				t.Fatalf("span %s is in both uploads' traces", a.SpanID)
			}
		}
	}
	if entries, err := os.ReadDir(tempRoot); err != nil || len(entries) != 0 {
		t.Fatalf("inspection temp root = %v, %v; want it empty", entries, err)
	}

	lines := logLinesWith(m.http.logs.String(), aliceID.String())
	if line := logLine(m.http.logs.String(), "media upload confirmed", aliceID.String()); line == nil || line["asset_id"] != aliceUp.AssetID {
		t.Fatalf("no confirmation log for %s: %v", aliceID, lines)
	}
	raw, err := os.ReadFile(spanFile)
	if err != nil {
		t.Fatal(err)
	}
	secrets := map[string]string{
		"alice session": alice.token, "alice csrf": alice.csrf, "bob session": bob.token, "bob csrf": bob.csrf,
		"password": password, "email": "example.com", "S3 secret key": s3test.SecretKey, "S3 access key": s3test.AccessKey,
		"S3 endpoint": m.minio.Endpoint, "signed URL": "X-Amz-", "decoy": "decoy-trace-secret-41aa",
		"alice reference": "ref-vtrace-alice", "bob reference": "ref-vtrace-bob", "temp root": tempRoot, "tools": tools,
	}
	for i, key := range m.storageKeys() {
		secrets[fmt.Sprintf("storage key %d", i)] = key
	}
	for name, value := range secrets {
		if strings.Contains(string(raw), value) {
			t.Errorf("span file contains the %s", name)
		}
		if strings.Contains(m.http.logs.String(), value) {
			t.Errorf("logs contain the %s", name)
		}
	}
}

// checkVideoTrace asserts that the spans of id form one trace: the request
// span is the root, the media store commits, the S3 put and read, and the
// inspection are its children, the inspection's ffprobe metadata and frame
// probes and ffmpeg decode are its subprocess children, and each of the
// upload's three outbox records is delivered in its own span that submits to
// the realtime actor.
func checkVideoTrace(t *testing.T, spans []telemetry.SpanData, id correlation.ID) {
	t.Helper()
	named := map[string][]telemetry.SpanData{}
	for _, span := range spans {
		if span.TraceID != id.String() {
			t.Errorf("span %s has trace %s, want %s", span.Name, span.TraceID, id)
		}
		named[span.Name] = append(named[span.Name], span)
	}
	requests := named[string(telemetry.SpanHTTPRequest)]
	if len(requests) != 1 {
		t.Fatalf("trace %s has %d request spans: %+v", id, len(requests), spans)
	}
	request := requests[0]
	if request.ParentSpanID != "" || request.Attributes["route"] != "POST /api/tenants/{tenantID}/canvases/{canvasID}/media/uploads" ||
		request.Attributes["status"] != "201" || request.Attributes["method"] != "POST" {
		t.Fatalf("request span = %+v", request)
	}
	children := func(name telemetry.SpanName, parent string) []telemetry.SpanData {
		var found []telemetry.SpanData
		for _, span := range named[string(name)] {
			if span.ParentSpanID == parent {
				found = append(found, span)
			}
		}
		return found
	}
	operations := func(spans []telemetry.SpanData) []string {
		var ops []string
		for _, span := range spans {
			ops = append(ops, span.Attributes["operation"]+":"+span.Status)
		}
		slices.Sort(ops)
		return ops
	}
	if got := operations(children(telemetry.SpanPostgres, request.SpanID)); len(got) < 2 || slices.ContainsFunc(got, func(op string) bool { return op != "media.apply:ok" }) {
		t.Errorf("postgres spans under the request = %v, want the reserve and complete commits", got)
	}
	if got := operations(children(telemetry.SpanS3, request.SpanID)); !slices.Equal(got, []string{"open:ok", "put:ok"}) {
		t.Errorf("s3 spans under the request = %v, want put and open", got)
	}
	inspects := children(telemetry.SpanMediaInspect, request.SpanID)
	if len(inspects) != 1 || inspects[0].Status != "ok" {
		t.Fatalf("media.inspect spans under the request = %+v", inspects)
	}
	if got := operations(children(telemetry.SpanSubprocess, inspects[0].SpanID)); !slices.Equal(got, []string{"ffmpeg:ok", "ffprobe:ok", "ffprobe:ok"}) {
		t.Errorf("subprocess spans under the inspection = %v, want the ffprobe metadata and frame probes and the ffmpeg decode", got)
	}
	delivers := named[string(telemetry.SpanOutboxDeliver)]
	kinds := []string{}
	for _, deliver := range delivers {
		kinds = append(kinds, deliver.Attributes["kind"]+":"+deliver.Attributes["outcome"])
		if submits := children(telemetry.SpanRealtimeSubmit, deliver.SpanID); len(submits) != 1 {
			t.Errorf("outbox.deliver %s has %d realtime.submit children", deliver.SpanID, len(submits))
		}
	}
	slices.Sort(kinds)
	if !slices.Equal(kinds, []string{"media_usage:delivered", "media_usage:delivered", "mutation:delivered"}) {
		t.Errorf("outbox.deliver spans = %v, want the reserve and complete usage records and the video object", kinds)
	}
}

// logLinesWith returns the log lines that carry id.
func logLinesWith(logs, id string) []string {
	var lines []string
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, id) {
			lines = append(lines, line)
		}
	}
	return lines
}
