package mediaexec

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/media"
)

// budgetExecution honors the context its commands run under, as the cgroup
// runner does, and records every Extend.
type budgetExecution struct {
	mu        sync.Mutex
	ctx       context.Context
	run       func(Command, io.Writer) time.Duration
	deadlines []time.Time
	extends   []budgetExtension
}

type budgetExtension struct {
	deadline time.Time
	cpu      time.Duration
}

func (execution *budgetExecution) Run(command Command, stdout, _ io.Writer) Result {
	execution.mu.Lock()
	ctx := execution.ctx
	deadline, _ := ctx.Deadline()
	execution.deadlines = append(execution.deadlines, deadline)
	execution.mu.Unlock()
	took := execution.run(command, stdout)
	timer := time.NewTimer(took)
	defer timer.Stop()
	select {
	case <-timer.C:
		return SuccessfulResult()
	case <-ctx.Done():
		return contextFailure(ctx)
	}
}

func (execution *budgetExecution) Extend(ctx context.Context, cpu time.Duration) Result {
	execution.mu.Lock()
	defer execution.mu.Unlock()
	deadline, _ := ctx.Deadline()
	execution.extends = append(execution.extends, budgetExtension{deadline: deadline, cpu: cpu})
	execution.ctx = ctx
	return SuccessfulResult()
}

func (*budgetExecution) Close() Result { return SuccessfulResult() }

// fixedBudgetExecution cannot extend its budget.
type fixedBudgetExecution struct{ inner *budgetExecution }

func (execution fixedBudgetExecution) Run(command Command, stdout, stderr io.Writer) Result {
	return execution.inner.Run(command, stdout, stderr)
}
func (fixedBudgetExecution) Close() Result { return SuccessfulResult() }

// TestInspectGivesOnlyVideoTheVideoBudget pins the L5 decision of US-012: a
// video whose declared metadata is within the limits moves to the video
// wall and CPU budget, both counted from the start of the inspection; any
// other kind, and every command before that point, keeps the general one.
func TestInspectGivesOnlyVideoTheVideoBudget(t *testing.T) {
	t.Parallel()

	const (
		general = 60 * time.Millisecond
		video   = 600 * time.Millisecond
		slow    = 150 * time.Millisecond // Beyond general, within video.
	)
	largeVideo := strings.NewReplacer(`"width":10`, `"width":1922`, `"height":20`, `"height":1080`).Replace(videoProbeJSON())
	tests := []struct {
		name      string
		metadata  string
		input     []byte
		slowStage string // metadata, frames, or decode
		took      time.Duration
		fixed     bool
		want      ErrorCode
		reject    media.RejectionCode
		extended  bool
	}{
		{name: "video frame probe and decode beyond the general budget", metadata: videoProbeJSON(), input: mp4Header("mp42"), slowStage: "frames+decode", took: slow, extended: true},
		{name: "video beyond the video budget", metadata: videoProbeJSON(), input: mp4Header("mp42"), slowStage: "decode", took: 2 * video, want: ErrorTimeout, extended: true},
		{name: "video metadata beyond the general budget", metadata: videoProbeJSON(), input: mp4Header("mp42"), slowStage: "metadata", took: slow, want: ErrorTimeout},
		{name: "video over the limits keeps the general budget", metadata: largeVideo, input: mp4Header("mp42"), reject: media.RejectionDimensionsExceeded},
		{name: "QuickTime keeps the general budget", metadata: videoProbeJSON(), input: mp4Header("qt  "), reject: media.RejectionUnsupportedKind},
		{name: "image decode beyond the general budget", metadata: imageProbe(), input: []byte("x"), slowStage: "decode", took: slow, want: ErrorTimeout},
		{name: "audio sample probe beyond the general budget", metadata: audioProbe(), input: mp3Head, slowStage: "frames", took: slow, want: ErrorTimeout},
		{name: "audio decode beyond the general budget", metadata: audioProbe(), input: mp3Head, slowStage: "decode", took: slow, want: ErrorTimeout},
		{name: "an execution that cannot extend keeps the general budget", metadata: videoProbeJSON(), input: mp4Header("mp42"), slowStage: "frames", took: slow, fixed: true, want: ErrorTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			config := testConfig(t)
			config.Limits.InspectionTimeout = general
			config.Limits.VideoInspectionTimeout = video
			execution := &budgetExecution{run: func(command Command, stdout io.Writer) time.Duration {
				stage := "decode"
				switch {
				case command.Path == config.FFprobePath && contains(command.Args, "-show_frames"):
					stage = "frames"
					if contains(command.Args, "a:0") {
						_, _ = io.WriteString(stdout, mp3Frames(48000))
					} else {
						_, _ = io.WriteString(stdout, videoFrames(10, 20, 2))
					}
				case command.Path == config.FFprobePath:
					stage = "metadata"
					_, _ = io.WriteString(stdout, tt.metadata)
				}
				if strings.Contains(tt.slowStage, stage) {
					return tt.took
				}
				return 0
			}}
			var begun media.Limits
			var begunAt time.Time // Both deadlines are set before Begin.
			adapter, err := New(config, beginFunc(func(ctx context.Context, limits media.Limits) (Execution, Result) {
				begun, begunAt = limits, time.Now()
				execution.ctx = ctx
				if tt.fixed {
					return fixedBudgetExecution{inner: execution}, SuccessfulResult()
				}
				return execution, SuccessfulResult()
			}))
			if err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			inspection, err := adapter.Inspect(context.Background(), bytes.NewReader(tt.input))
			switch {
			case tt.reject != "":
				assertRejectionCode(t, err, tt.reject)
			case tt.want != "":
				assertAdapterError(t, err, tt.want)
			case err != nil || inspection.Kind != media.KindVideo:
				t.Fatalf("Inspect() = %#v, %v, want an accepted video", inspection, err)
			}
			if begun.MaxCPUTime != config.Limits.MaxCPUTime || begun.InspectionTimeout != general {
				t.Fatalf("Begin limits = %s CPU/%s wall, want the general %s/%s", begun.MaxCPUTime, begun.InspectionTimeout, config.Limits.MaxCPUTime, general)
			}
			if !tt.extended {
				if len(execution.extends) != 0 {
					t.Fatalf("extends = %#v, want none", execution.extends)
				}
				for _, deadline := range execution.deadlines {
					if deadline.After(begunAt.Add(general)) {
						t.Fatalf("command deadline %s after Begin, want within the general %s", deadline.Sub(begunAt), general)
					}
				}
				return
			}
			if len(execution.extends) != 1 || execution.extends[0].cpu != config.Limits.MaxVideoCPUTime {
				t.Fatalf("extends = %#v, want one to %s CPU", execution.extends, config.Limits.MaxVideoCPUTime)
			}
			extended := execution.extends[0].deadline
			if extended.Before(started.Add(video)) || extended.After(begunAt.Add(video)) {
				t.Fatalf("video deadline %s after start, want %s", extended.Sub(started), video)
			}
			// The metadata probe runs before classification, under the
			// general deadline; the frame probe and decode under the video one.
			if len(execution.deadlines) != 3 || execution.deadlines[0].After(begunAt.Add(general)) ||
				!execution.deadlines[1].Equal(extended) || !execution.deadlines[2].Equal(extended) {
				t.Fatalf("command deadlines = %v, want general then video %s", execution.deadlines, extended)
			}
		})
	}
}
