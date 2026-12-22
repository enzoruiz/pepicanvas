package mediaexec

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/media"
)

// mp3TimeBase is the time base ffprobe 6.1 reports for every MP3 stream:
// 14112000 is a multiple of every MPEG audio sample rate.
const mp3TimeBase = 14_112_000

// mp3Probe is an MP3 stream at 48 kHz that declares duration.
func mp3Probe(duration string) string {
	return fmt.Sprintf(`{"format":{"format_name":"mp3","duration":%q},"streams":[{"codec_type":"audio","codec_name":"mp3","sample_rate":"48000","time_base":"1/%d","duration":%q}]}`, duration, mp3TimeBase, duration)
}

// mp3CoverProbe is mp3Probe with a JPEG cover, an attached picture stream.
func mp3CoverProbe(duration string) string {
	return strings.Replace(mp3Probe(duration), `]}`, `,{"codec_type":"video","codec_name":"mjpeg","width":32,"height":32,"duration":"`+duration+`","disposition":{"attached_pic":1}}]}`, 1)
}

// wavProbe is a 16-bit PCM WAV stream at 48 kHz that declares duration.
func wavProbe(duration string) string {
	return fmt.Sprintf(`{"format":{"format_name":"wav","duration":%q},"streams":[{"codec_type":"audio","codec_name":"pcm_s16le","sample_rate":"48000","time_base":"1/48000","duration":%q}]}`, duration, duration)
}

// audioFrames lists decoded frames of samples each at 48 kHz in timeBase
// units, so that their samples add up to total, the last one shorter.
func audioFrames(total, samples int, timeBase int64) string {
	var frames []string
	for left := total; left > 0; left -= samples {
		count := min(left, samples)
		frames = append(frames, fmt.Sprintf(`{ "duration": %d, "nb_samples": %d }`, int64(count)*timeBase/48000, count))
	}
	return "{\n    \"frames\": [\n        " + strings.Join(frames, ",\n        ") + "\n    ]\n}\n"
}

func mp3Frames(total int) string { return audioFrames(total, 1152, mp3TimeBase) }
func wavFrames(total int) string { return audioFrames(total, 1024, 48000) }

var (
	mp3Head = []byte("ID3\x04\x00\x00\x00\x00\x00\x00")
	// wavHead is a well-formed WAV: one fmt chunk, then one data chunk.
	wavHead = wavOf(fmtChunk, dataChunk)
)

// TestInspectAudioEstablishesTheDecodedDurationWithinTheLimits pins the
// US-014 audio rules: only bytes that sniff as MP3 or WAV are audio, the
// declared duration is bounded before decoding, the duration is the one
// the sample probe decodes, which the declared one may exceed only by the
// MP3 gapless trim, and the limits apply to it inclusively.
func TestInspectAudioEstablishesTheDecodedDurationWithinTheLimits(t *testing.T) {
	t.Parallel()

	const (
		stageMetadata = "metadata"
		stageSamples  = "samples"
		stageDecode   = "decode"
		atLimit       = 60 * 48000 // Samples of 60.000 s at 48 kHz.
	)
	type accepted struct {
		mediaType string
		duration  time.Duration
		streams   int
	}
	tests := []struct {
		name     string
		metadata string
		samples  string
		input    []byte
		limits   func(*media.Limits)
		stderr   map[string]string
		fail     map[string]Result
		want     accepted
		reject   media.RejectionCode
		calls    int
	}{
		// An MP3 encoded at exactly 60.000 s declares its untrimmed frames.
		{name: "MP3 decoding to exactly 60.000 s", metadata: mp3Probe("60.024000"), samples: mp3Frames(atLimit), input: mp3Head, want: accepted{media.AudioMPEG, 60 * time.Second, 1}, calls: 3},
		// US-014 L8: the cover art is ignored, never decoded.
		{name: "MP3 with cover art", metadata: mp3CoverProbe("1.000000"), samples: mp3Frames(48000), input: mp3Head, want: accepted{media.AudioMPEG, time.Second, 2}, calls: 3},
		{name: "MP3 declared as decoded", metadata: mp3Probe("1.000000"), samples: mp3Frames(48000), input: []byte{0xFF, 0xFB, 0x90, 0x64}, want: accepted{media.AudioMPEG, time.Second, 1}, calls: 3},
		{name: "MP3 at the largest gapless trim", metadata: mp3Probe("1.170625"), samples: mp3Frames(48000), input: mp3Head, want: accepted{media.AudioMPEG, time.Second, 1}, calls: 3},
		{name: "WAV of exactly 60.000 s", metadata: wavProbe("60.000000"), samples: wavFrames(atLimit), input: wavHead, want: accepted{media.AudioWAV, 60 * time.Second, 1}, calls: 3},
		{name: "WAV within 1 ms of its declared duration", metadata: wavProbe("1.000999"), samples: wavFrames(48000), input: wavHead, want: accepted{media.AudioWAV, time.Second, 1}, calls: 3},
		{name: "WAV exactly at the byte limit", metadata: wavProbe("1.000000"), samples: wavFrames(48000), input: wavHead, limits: func(l *media.Limits) { l.MaxAudioBytes = int64(len(wavHead)) }, want: accepted{media.AudioWAV, time.Second, 1}, calls: 3},

		{name: "MP3 bytes without an audio signature", metadata: mp3Probe("1.000000"), input: []byte("x"), reject: media.RejectionUnsupportedKind, calls: 1},
		{name: "WAV probe over MP3 bytes", metadata: wavProbe("1.000000"), input: mp3Head, reject: media.RejectionUnsupportedKind, calls: 1},
		// T9: a WAV is its RIFF chunks exactly (L10).
		{name: "WAV with a second data chunk", metadata: wavProbe("1.000000"), input: wavOf(fmtChunk, dataChunk, dataChunk), reject: media.RejectionInvalidMetadata, calls: 1},
		{name: "WAV with bytes past its data chunk", metadata: wavProbe("1.000000"), input: wavOf(fmtChunk, dataChunk, []byte("junk")), reject: media.RejectionInvalidMetadata, calls: 1},
		{name: "MP3 probe over WAV bytes", metadata: mp3Probe("1.000000"), input: wavHead, reject: media.RejectionUnsupportedKind, calls: 1},
		{name: "one byte over the limit", metadata: wavProbe("1.000000"), input: wavHead, limits: func(l *media.Limits) { l.MaxAudioBytes = int64(len(wavHead)) - 1 }, reject: media.RejectionInputTooLarge, calls: 1},
		{name: "declared beyond the limit and any trim", metadata: mp3Probe("60.171626"), input: mp3Head, reject: media.RejectionDurationExceeded, calls: 1},
		{name: "WAV declared 1 ms over the limit", metadata: wavProbe("60.001001"), input: wavHead, reject: media.RejectionDurationExceeded, calls: 1},
		{name: "MP3 decoding to 60.001 s", metadata: mp3Probe("60.024000"), samples: mp3Frames(atLimit + 48), input: mp3Head, reject: media.RejectionDurationExceeded, calls: 2},
		{name: "WAV decoding to 60.001 s", metadata: wavProbe("60.001000"), samples: wavFrames(atLimit + 48), input: wavHead, reject: media.RejectionDurationExceeded, calls: 2},

		{name: "truncated MP3 decodes shorter than declared", metadata: mp3Probe("60.024000"), samples: mp3Frames(atLimit / 2), input: mp3Head, reject: media.RejectionInvalidMetadata, calls: 2},
		{name: "MP3 declared shorter than it decodes", metadata: mp3Probe("10.000000"), samples: mp3Frames(atLimit), input: mp3Head, reject: media.RejectionInvalidMetadata, calls: 2},
		{name: "MP3 beyond the largest gapless trim", metadata: mp3Probe("1.171626"), samples: mp3Frames(48000), input: mp3Head, reject: media.RejectionInvalidMetadata, calls: 2},
		{name: "WAV declared 2 ms longer than it decodes", metadata: wavProbe("1.002000"), samples: wavFrames(48000), input: wavHead, reject: media.RejectionInvalidMetadata, calls: 2},
		{name: "WAV decoding 2 ms longer than declared", metadata: wavProbe("1.000000"), samples: wavFrames(48096), input: wavHead, reject: media.RejectionInvalidMetadata, calls: 2},
		{name: "frame at another sample rate", metadata: mp3Probe("1.000000"), samples: `{"frames":[{ "duration": 14112000, "nb_samples": 44100 }]}`, input: mp3Head, reject: media.RejectionInvalidMetadata, calls: 2},
		{name: "frame without samples", metadata: wavProbe("1.000000"), samples: `{"frames":[{ "duration": 0, "nb_samples": 0 }]}`, input: wavHead, reject: media.RejectionInvalidMetadata, calls: 2},
		{name: "no decoded frame", metadata: wavProbe("1.000000"), samples: `{"frames":[]}`, input: wavHead, reject: media.RejectionInvalidMetadata, calls: 2},
		{name: "malformed sample probe", metadata: wavProbe("1.000000"), samples: `{"frames":[`, input: wavHead, reject: media.RejectionInvalidMetadata, calls: 2},
		{name: "unknown frame field", metadata: wavProbe("1.000000"), samples: `{"frames":[{ "duration": 48000, "nb_samples": 48000, "pts": 0 }]}`, input: wavHead, reject: media.RejectionInvalidMetadata, calls: 2},
		{name: "more frames than the output budget", metadata: mp3Probe("1.000000"), samples: mp3Frames(atLimit), input: mp3Head, limits: func(l *media.Limits) { l.MaxCapturedOutputBytes = int64(len(mp3Probe("1.000000"))) + 64 }, reject: media.RejectionInvalidMetadata, calls: 2},
		{name: "sample probe cannot decode", metadata: mp3Probe("1.000000"), fail: map[string]Result{stageSamples: FailedResult(FailureToolExit)}, input: mp3Head, reject: media.RejectionDecodeFailed, calls: 2},
		{name: "sample probe CPU limit", metadata: mp3Probe("1.000000"), fail: map[string]Result{stageSamples: FailedResult(FailureCPULimit)}, input: mp3Head, reject: media.RejectionResourcesExceeded, calls: 2},
		{name: "full decode fails", metadata: wavProbe("1.000000"), samples: wavFrames(48000), fail: map[string]Result{stageDecode: FailedResult(FailureToolExit)}, input: wavHead, reject: media.RejectionDecodeFailed, calls: 3},
		{name: "full decode reports an error", metadata: mp3Probe("1.000000"), samples: mp3Frames(48000), stderr: map[string]string{stageDecode: "invalid frame"}, input: mp3Head, reject: media.RejectionDecodeFailed, calls: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			config := testConfig(t)
			if tt.limits != nil {
				tt.limits(&config.Limits)
			}
			calls := 0
			adapter, err := New(config, beginFunc(func(context.Context, media.Limits) (Execution, Result) {
				return &stagedExecution{run: func(command Command, stdout, stderr io.Writer) Result {
					calls++
					stage := stageDecode
					output := ""
					switch {
					case command.Path == config.FFmpegPath && (!contains(command.Args, "0:a:0") || contains(command.Args, "0:v?")):
						t.Fatalf("audio decode maps %v, want only the audio stream", command.Args)
					case command.Path == config.FFprobePath && contains(command.Args, "-show_frames"):
						if !contains(command.Args, "a:0") {
							t.Fatalf("audio frame probe selects %v, want the audio stream", command.Args)
						}
						stage, output = stageSamples, tt.samples
					case command.Path == config.FFprobePath:
						stage, output = stageMetadata, tt.metadata
					}
					if result, failed := tt.fail[stage]; failed {
						return result
					}
					_, _ = io.WriteString(stderr, tt.stderr[stage])
					_, _ = io.WriteString(stdout, output)
					return SuccessfulResult()
				}}, SuccessfulResult()
			}))
			if err != nil {
				t.Fatal(err)
			}
			inspection, err := adapter.Inspect(context.Background(), bytes.NewReader(tt.input))
			if tt.reject != "" {
				assertRejectionCode(t, err, tt.reject)
				if !reflect.DeepEqual(inspection, media.Inspection{}) {
					t.Fatalf("inspection = %#v, want zero value after a rejection", inspection)
				}
			} else {
				want := media.Inspection{Kind: media.KindAudio, MediaType: tt.want.mediaType, InputBytes: int64(len(tt.input)), StreamCount: max(tt.want.streams, 1), Duration: tt.want.duration}
				if err != nil || !reflect.DeepEqual(inspection, want) {
					t.Fatalf("Inspect() = %#v, %v (%s), want %#v, nil", inspection, err, adapterErrorCode(err), want)
				}
			}
			if calls != tt.calls {
				t.Fatalf("runner calls = %d, want %d", calls, tt.calls)
			}
			entries, readErr := os.ReadDir(config.TempRoot)
			if readErr != nil || len(entries) != 0 {
				t.Fatalf("temp root entries = %v, %v, want empty", entries, readErr)
			}
		})
	}
}
