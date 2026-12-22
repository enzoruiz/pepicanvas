package mediaexec

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/media"
)

// TestRealToolsVideoLimits inspects generated MP4 samples at the US-012
// boundaries, other containers and codecs, and a truncated MP4 with the real
// tools, inside the delegated cgroup when PEPICANVAS_TEST_CGROUP_ROOT is set.
// The samples use few frames per second to stay cheap.
func TestRealToolsVideoLimits(t *testing.T) {
	if os.Getenv("PEPICANVAS_TEST_MEDIA_TOOLS") != "1" {
		t.Skip("set PEPICANVAS_TEST_MEDIA_TOOLS=1 to run real-tool video samples")
	}
	if testing.Short() {
		t.Skip("real-tool video samples are disabled in short mode")
	}
	samples := t.TempDir()
	staging := t.TempDir()
	adapter := newRealToolAdapter(t, staging, realToolRunner(t))

	h264 := []string{"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p"}
	aac := []string{"-c:a", "aac", "-b:a", "64k", "-shortest"}
	atLimit := videoSample(samples, "at-limit.mp4", 1920, 1080, 1, "60", false, h264, "-f", "mp4")
	type accepted struct {
		size     media.Dimensions
		duration time.Duration
		streams  int
	}
	tests := []struct {
		name   string
		sample func(*testing.T) []byte
		want   accepted
		reject media.RejectionCode
	}{
		{name: "H.264 AAC 1920x1080", sample: videoSample(samples, "landscape.mp4", 1920, 1080, 2, "1", true, h264, append(aac, "-f", "mp4")...), want: accepted{size: media.Dimensions{Width: 1920, Height: 1080}, duration: time.Second, streams: 2}},
		{name: "H.264 portrait 1080x1920 without audio", sample: videoSample(samples, "portrait.mp4", 1080, 1920, 2, "1", false, h264, "-f", "mp4"), want: accepted{size: media.Dimensions{Width: 1080, Height: 1920}, duration: time.Second, streams: 1}},
		{name: "1920x1080, 60.000 s and exactly 100000000 bytes", sample: paddedMP4(atLimit, 100_000_000), want: accepted{size: media.Dimensions{Width: 1920, Height: 1080}, duration: 60 * time.Second, streams: 1}},
		{name: "100000001 bytes", sample: paddedMP4(atLimit, 100_000_001), reject: media.RejectionInputTooLarge},
		// yuv420p needs even sides, so the first rejected size is one pixel more.
		{name: "landscape 1922x1080", sample: videoSample(samples, "wide.mp4", 1922, 1080, 2, "1", false, h264, "-f", "mp4"), reject: media.RejectionDimensionsExceeded},
		{name: "portrait 1080x1922", sample: videoSample(samples, "tall.mp4", 1080, 1922, 2, "1", false, h264, "-f", "mp4"), reject: media.RejectionDimensionsExceeded},
		{name: "60.5 s", sample: videoSample(samples, "long.mp4", 320, 240, 2, "60.5", false, h264, "-f", "mp4"), reject: media.RejectionDurationExceeded},
		{name: "MPEG-4 Part 2 video in MP4", sample: videoSample(samples, "mpeg4.mp4", 320, 240, 2, "1", false, []string{"-c:v", "mpeg4"}, "-f", "mp4"), reject: media.RejectionUnsupportedKind},
		{name: "MP3 audio in MP4", sample: videoSample(samples, "mp3.mp4", 320, 240, 2, "1", true, h264, "-c:a", "libmp3lame", "-shortest", "-f", "mp4"), reject: media.RejectionUnsupportedKind},
		{name: "H.264 in MOV", sample: videoSample(samples, "clip.mov", 320, 240, 2, "1", false, h264, "-f", "mov"), reject: media.RejectionUnsupportedKind},
		{name: "H.264 in 3GP", sample: videoSample(samples, "clip.3gp", 320, 240, 2, "1", false, h264, "-f", "3gp"), reject: media.RejectionUnsupportedKind},
		{name: "WebM VP9", sample: videoSample(samples, "clip.webm", 320, 240, 2, "1", false, []string{"-c:v", "libvpx-vp9", "-deadline", "realtime", "-cpu-used", "8"}, "-f", "webm"), reject: media.RejectionUnsupportedKind},
		// L9: a display that differs from the decoded frames has no
		// established size: rotated or anamorphic samples are rejected.
		{name: "rotated 90", sample: rotatedMP4(samples, "rotated-90.mp4", "90", videoSample(samples, "unrotated.mp4", 320, 240, 2, "1", true, h264, append(aac, "-f", "mp4")...)), reject: media.RejectionInvalidMetadata},
		{name: "rotated 180", sample: rotatedMP4(samples, "rotated-180.mp4", "180", videoSample(samples, "unrotated.mp4", 320, 240, 2, "1", true, h264, append(aac, "-f", "mp4")...)), reject: media.RejectionInvalidMetadata},
		{name: "rotated 270", sample: rotatedMP4(samples, "rotated-270.mp4", "270", videoSample(samples, "unrotated.mp4", 320, 240, 2, "1", true, h264, append(aac, "-f", "mp4")...)), reject: media.RejectionInvalidMetadata},
		{name: "rotated 0 is not rotated", sample: rotatedMP4(samples, "rotated-0.mp4", "0", videoSample(samples, "unrotated.mp4", 320, 240, 2, "1", true, h264, append(aac, "-f", "mp4")...)), want: accepted{size: media.Dimensions{Width: 320, Height: 240}, duration: time.Second, streams: 2}},
		{name: "SAR 4:3", sample: videoSample(samples, "anamorphic.mp4", 320, 240, 2, "1", false, append([]string{"-vf", "setsar=4/3"}, h264...), "-f", "mp4"), reject: media.RejectionInvalidMetadata},
		{name: "SAR 1:1", sample: videoSample(samples, "square.mp4", 320, 240, 2, "1", false, append([]string{"-vf", "setsar=1/1"}, h264...), "-f", "mp4"), want: accepted{size: media.Dimensions{Width: 320, Height: 240}, duration: time.Second, streams: 1}},
		// The moov box comes first, so ffprobe declares every frame and only
		// the frame probe finds the missing ones.
		{name: "truncated MP4", sample: truncatedMP4(videoSample(samples, "truncated.mp4", 320, 240, 10, "2", true, h264, append(aac, "-movflags", "+faststart", "-f", "mp4")...)), reject: media.RejectionInvalidMetadata},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			contents := tt.sample(t)
			inspection, err := adapter.Inspect(context.Background(), bytes.NewReader(contents))
			assertStagingRemoved(t, staging, nil)
			if tt.reject != "" {
				assertRejectionCode(t, err, tt.reject)
				if err.Error() != media.Reject(tt.reject).Error() {
					t.Fatalf("public error = %q, want the fixed rejection message", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Inspect() error = %v (%s), want nil", err, adapterErrorCode(err))
			}
			want := media.Inspection{
				Kind: media.KindVideo, MediaType: "video/mp4", InputBytes: int64(len(contents)),
				StreamCount: tt.want.streams, Dimensions: tt.want.size, Duration: tt.want.duration,
			}
			if inspection.Kind != want.Kind || inspection.MediaType != want.MediaType || inspection.InputBytes != want.InputBytes ||
				inspection.StreamCount != want.StreamCount || inspection.Dimensions != want.Dimensions || inspection.Duration != want.Duration {
				t.Fatalf("inspection = %#v, want %#v", inspection, want)
			}
		})
	}
}

// TestRealToolsVideoInspectionBudget measures the inspection of the MP4 named
// by PEPICANVAS_TEST_VIDEO_SAMPLE inside the delegated cgroup, with the
// default limits. It reports the outcome, wall time and the CPU time of the
// tools instead of asserting them: it is evidence for the limits, not a rule.
func TestRealToolsVideoInspectionBudget(t *testing.T) {
	path := os.Getenv("PEPICANVAS_TEST_VIDEO_SAMPLE")
	if path == "" {
		t.Skip("PEPICANVAS_TEST_VIDEO_SAMPLE is not set to an MP4 sample")
	}
	if os.Getenv("PEPICANVAS_TEST_CGROUP_ROOT") == "" {
		t.Skip("PEPICANVAS_TEST_CGROUP_ROOT is not set to a disposable delegated cgroup")
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	staging := t.TempDir()
	adapter := newRealToolAdapter(t, staging, realToolRunner(t))
	before := childCPU(t)
	started := time.Now()
	inspection, err := adapter.Inspect(context.Background(), bytes.NewReader(contents))
	wall := time.Since(started)
	cpu := childCPU(t) - before
	assertStagingRemoved(t, staging, nil)
	limits := media.DefaultLimits()
	t.Logf("sample: %d bytes; wall %s (VideoInspectionTimeout %s); tools CPU %s (MaxVideoCPUTime %s)", len(contents), wall.Round(time.Millisecond), limits.VideoInspectionTimeout, cpu.Round(time.Millisecond), limits.MaxVideoCPUTime)
	if err != nil {
		t.Logf("outcome: rejected or failed: %s", adapterErrorCode(err))
		return
	}
	t.Logf("outcome: accepted %s %dx%d %s", inspection.MediaType, inspection.Dimensions.Width, inspection.Dimensions.Height, inspection.Duration)
}

func realToolRunner(t *testing.T) Runner {
	t.Helper()
	root := os.Getenv("PEPICANVAS_TEST_CGROUP_ROOT")
	if root == "" {
		return directProcessRunner{execution: &directProcessExecution{}}
	}
	runner, result := NewCgroupRunner(root)
	if !result.succeeded() {
		t.Fatalf("NewCgroupRunner() = %#v", result)
	}
	return runner
}

// childCPU is the user and system CPU time of every waited child process.
func childCPU(t *testing.T) time.Duration {
	t.Helper()
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_CHILDREN, &usage); err != nil {
		t.Fatal(err)
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}

// videoSample encodes a lavfi test pattern of width x height at fps frames
// per second for duration seconds, with a sine tone when withAudio is set.
func videoSample(dir, name string, width, height, fps int, duration string, withAudio bool, videoArgs []string, outputArgs ...string) func(*testing.T) []byte {
	return func(t *testing.T) []byte {
		t.Helper()
		output := filepath.Join(dir, name)
		if contents, err := os.ReadFile(output); err == nil {
			return contents
		}
		args := []string{"-hide_banner", "-v", "error", "-nostdin", "-y",
			"-f", "lavfi", "-i", fmt.Sprintf("testsrc2=s=%dx%d:r=%d:d=%s", width, height, fps, duration)}
		if withAudio {
			args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration="+duration, "-map", "0:v:0", "-map", "1:a:0")
		}
		args = append(args, "-map_metadata", "-1")
		args = append(append(append(args, videoArgs...), outputArgs...), output)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		command := exec.CommandContext(ctx, realFFmpegPath, args...)
		command.Env = []string{"HOME=" + dir, "LANG=C", "LC_ALL=C", "TMPDIR=" + dir}
		command.Dir = dir
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("generate %s: %v: %s", name, err, out)
		}
		contents, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		return contents
	}
}

// paddedMP4 grows an MP4 to exactly size bytes with a trailing top-level free
// box, which demuxers skip.
func paddedMP4(sample func(*testing.T) []byte, size int) func(*testing.T) []byte {
	return func(t *testing.T) []byte {
		valid := sample(t)
		boxSize := size - len(valid)
		if boxSize < 8 {
			t.Fatalf("MP4 sample of %d bytes cannot be padded to %d", len(valid), size)
		}
		padded := make([]byte, size)
		copy(padded, valid)
		binary.BigEndian.PutUint32(padded[len(valid):], uint32(boxSize))
		copy(padded[len(valid)+4:], "free")
		return padded
	}
}

// rotatedMP4 remuxes an MP4 with a display matrix rotating it by degrees.
func rotatedMP4(dir, name, degrees string, sample func(*testing.T) []byte) func(*testing.T) []byte {
	return func(t *testing.T) []byte {
		t.Helper()
		input := filepath.Join(dir, name+".source.mp4")
		if err := os.WriteFile(input, sample(t), 0o600); err != nil {
			t.Fatal(err)
		}
		output := filepath.Join(dir, name)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		command := exec.CommandContext(ctx, realFFmpegPath, "-hide_banner", "-v", "error", "-nostdin", "-y",
			"-display_rotation", degrees, "-i", input, "-map", "0", "-c", "copy", "-f", "mp4", output)
		command.Env = []string{"HOME=" + dir, "LANG=C", "LC_ALL=C", "TMPDIR=" + dir}
		command.Dir = dir
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("rotate %s: %v: %s", name, err, out)
		}
		contents, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		return contents
	}
}

func truncatedMP4(sample func(*testing.T) []byte) func(*testing.T) []byte {
	return func(t *testing.T) []byte {
		valid := sample(t)
		return slices.Clone(valid[:len(valid)*3/4])
	}
}
