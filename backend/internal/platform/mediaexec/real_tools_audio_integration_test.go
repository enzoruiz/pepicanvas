package mediaexec

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/media"
)

// TestRealToolsAudioLimits inspects generated MP3 and WAV samples at the
// US-014 boundaries, other real types, and truncated, corrupt and
// contradictory samples with the real tools, inside the delegated cgroup
// when PEPICANVAS_TEST_CGROUP_ROOT is set.
func TestRealToolsAudioLimits(t *testing.T) {
	if os.Getenv("PEPICANVAS_TEST_MEDIA_TOOLS") != "1" {
		t.Skip("set PEPICANVAS_TEST_MEDIA_TOOLS=1 to run real-tool audio samples")
	}
	if testing.Short() {
		t.Skip("real-tool audio samples are disabled in short mode")
	}
	samples := t.TempDir()
	staging := t.TempDir()
	adapter := newRealToolAdapter(t, staging, realToolRunner(t))

	// LAME writes a gapless header, so the decoder trims the encoder delay
	// and padding: this MP3 decodes to exactly 60.000 s.
	mp3AtLimit := audioSample(samples, "at-limit.mp3", "60", "-c:a", "libmp3lame", "-b:a", "128k", "-id3v2_version", "0", "-f", "mp3")
	wavAtLimit := audioSample(samples, "at-limit.wav", "60", "-ac", "2", "-c:a", "pcm_s16le", "-f", "wav")
	type accepted struct {
		mediaType string
		duration  time.Duration
		streams   int
	}
	tests := []struct {
		name   string
		sample func(*testing.T) []byte
		want   accepted
		reject media.RejectionCode
	}{
		{name: "MP3 of 60.000 s and exactly 15000000 bytes", sample: id3Padded(mp3AtLimit, 15_000_000), want: accepted{media.AudioMPEG, 60 * time.Second, 1}},
		{name: "WAV of 60.000 s and exactly 15000000 bytes", sample: junkPadded(wavAtLimit, 15_000_000), want: accepted{media.AudioWAV, 60 * time.Second, 1}},
		{name: "MP3 without a gapless header", sample: audioSample(samples, "plain.mp3", "1", "-c:a", "libmp3lame", "-b:a", "64k", "-write_xing", "0", "-f", "mp3"), want: accepted{media.AudioMPEG, 1032 * time.Millisecond, 1}},
		{name: "MP3 at 44.1 kHz", sample: audioSampleAt(samples, "cd.mp3", 44100, "2", "-c:a", "libmp3lame", "-b:a", "128k", "-f", "mp3"), want: accepted{media.AudioMPEG, 2 * time.Second, 1}},
		{name: "WAV 24-bit", sample: audioSample(samples, "deep.wav", "1", "-c:a", "pcm_s24le", "-f", "wav"), want: accepted{media.AudioWAV, time.Second, 1}},
		{name: "MP3 of 15000001 bytes", sample: id3Padded(mp3AtLimit, 15_000_001), reject: media.RejectionInputTooLarge},
		{name: "WAV of 15000002 bytes", sample: junkPadded(wavAtLimit, 15_000_002), reject: media.RejectionInputTooLarge},
		{name: "MP3 of 60.001 s", sample: audioSample(samples, "long.mp3", "60.001", "-c:a", "libmp3lame", "-b:a", "32k", "-f", "mp3"), reject: media.RejectionDurationExceeded},
		{name: "WAV of 60.001 s", sample: audioSample(samples, "long.wav", "60.001", "-c:a", "pcm_s16le", "-f", "wav"), reject: media.RejectionDurationExceeded},
		{name: "FLAC", sample: audioSample(samples, "tone.flac", "1", "-c:a", "flac", "-f", "flac"), reject: media.RejectionUnsupportedKind},
		{name: "Ogg Vorbis", sample: audioSample(samples, "tone.ogg", "1", "-c:a", "libvorbis", "-f", "ogg"), reject: media.RejectionUnsupportedKind},
		{name: "M4A AAC", sample: audioSample(samples, "tone.m4a", "1", "-c:a", "aac", "-f", "ipod"), reject: media.RejectionUnsupportedKind},
		{name: "ADTS AAC", sample: audioSample(samples, "tone.aac", "1", "-c:a", "aac", "-f", "adts"), reject: media.RejectionUnsupportedKind},
		{name: "MPEG Layer II", sample: audioSample(samples, "tone.mp2", "1", "-c:a", "mp2", "-f", "mp2"), reject: media.RejectionUnsupportedKind},
		{name: "WAV with ADPCM", sample: audioSample(samples, "adpcm.wav", "1", "-c:a", "adpcm_ms", "-f", "wav"), reject: media.RejectionUnsupportedKind},
		{name: "WAV with MP3", sample: audioSample(samples, "mp3.wav", "1", "-c:a", "libmp3lame", "-f", "wav"), reject: media.RejectionUnsupportedKind},
		// US-014 L8: cover art is ignored; the duration is the audio's.
		{name: "MP3 with a JPEG cover", sample: coverArtMP3(samples, "mjpeg"), want: accepted{media.AudioMPEG, time.Second, 2}},
		{name: "MP3 with a PNG cover", sample: coverArtMP3(samples, "png"), want: accepted{media.AudioMPEG, time.Second, 2}},
		{name: "MP3 after leading junk", sample: leadingJunk(mp3AtLimit), reject: media.RejectionUnsupportedKind},
		// The gapless header still declares every frame, so only the decoded
		// samples reveal the missing ones.
		{name: "truncated MP3", sample: truncatedAudio(mp3AtLimit), reject: media.RejectionInvalidMetadata},
		{name: "MP3 whose header declares 10 s of 60 s", sample: lyingMP3(mp3AtLimit, 10*48000/1152), reject: media.RejectionInvalidMetadata},
		{name: "MP3 with a corrupt frame", sample: corruptAudio(mp3AtLimit, 100), reject: media.RejectionDecodeFailed},
		// T9 (L10): a truncated WAV no longer holds its declared chunks.
		{name: "truncated WAV", sample: truncatedAudio(wavAtLimit), reject: media.RejectionInvalidMetadata},
		// ffmpeg decodes the last data chunk, other readers the first.
		{name: "WAV with a second data chunk", sample: secondDataChunk(audioSampleAt(samples, "two-data.wav", 8000, "120", "-c:a", "pcm_s16le", "-f", "wav"), 8000*2), reject: media.RejectionInvalidMetadata},
		// The data chunk declares 30 s and 90 s of PCM follow it.
		{name: "WAV with PCM past its data chunk", sample: shortDataChunk(audioSampleAt(samples, "long-data.wav", 8000, "90", "-c:a", "pcm_s16le", "-f", "wav"), 30*8000*2), reject: media.RejectionInvalidMetadata},
		{name: "ffmpeg WAV with its LIST chunk", sample: wavAtLimit, want: accepted{media.AudioWAV, 60 * time.Second, 1}},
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
			want := media.Inspection{Kind: media.KindAudio, MediaType: tt.want.mediaType, InputBytes: int64(len(contents)), StreamCount: max(tt.want.streams, 1), Duration: tt.want.duration}
			if inspection.Kind != want.Kind || inspection.MediaType != want.MediaType || inspection.InputBytes != want.InputBytes ||
				inspection.StreamCount != want.StreamCount || inspection.Duration != want.Duration || inspection.Dimensions != (media.Dimensions{}) {
				t.Fatalf("inspection = %#v, want %#v", inspection, want)
			}
		})
	}
}

// TestRealToolsAudioInspectionThatRunsOutOfTimeLeavesNothing gives the real
// tools a budget too short for an audio sample: the inspection times out,
// and neither staged files nor, under the delegated cgroup, an owned cgroup
// or a process remain.
func TestRealToolsAudioInspectionThatRunsOutOfTimeLeavesNothing(t *testing.T) {
	if os.Getenv("PEPICANVAS_TEST_MEDIA_TOOLS") != "1" {
		t.Skip("set PEPICANVAS_TEST_MEDIA_TOOLS=1 to run real-tool audio samples")
	}
	samples := t.TempDir()
	staging := t.TempDir()
	contents := audioSample(samples, "slow.wav", "60", "-ac", "2", "-c:a", "pcm_s16le", "-f", "wav")(t)
	config := Config{FFprobePath: realFFprobePath, FFmpegPath: realFFmpegPath, TempRoot: staging, Limits: media.DefaultLimits()}
	config.Limits.InspectionTimeout = 20 * time.Millisecond
	adapter, err := New(config, realToolRunner(t))
	if err != nil {
		t.Fatal(err)
	}
	_, err = adapter.Inspect(context.Background(), bytes.NewReader(contents))
	assertAdapterError(t, err, ErrorTimeout)
	assertStagingRemoved(t, staging, nil)
	if root := os.Getenv("PEPICANVAS_TEST_CGROUP_ROOT"); root != "" {
		entries, err := os.ReadDir(root)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "pepicanvas-media-") {
				t.Fatalf("owned cgroup remains after a timeout: %q", entry.Name())
			}
		}
	}
}

// audioSample encodes a sine tone at 48 kHz of duration seconds.
func audioSample(dir, name, duration string, outputArgs ...string) func(*testing.T) []byte {
	return audioSampleAt(dir, name, 48000, duration, outputArgs...)
}

func audioSampleAt(dir, name string, rate int, duration string, outputArgs ...string) func(*testing.T) []byte {
	return func(t *testing.T) []byte {
		t.Helper()
		output := filepath.Join(dir, name)
		if contents, err := os.ReadFile(output); err == nil {
			return contents
		}
		args := []string{"-hide_banner", "-v", "error", "-nostdin", "-y",
			"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=" + strconv.Itoa(rate) + ":duration=" + duration, "-map_metadata", "-1"}
		runFFmpeg(t, dir, name, append(append(args, outputArgs...), output)...)
		contents, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		return contents
	}
}

// coverArtMP3 is an MP3 with a cover picture encoded with codec, which
// ffprobe lists as a video stream with the attached_pic disposition.
func coverArtMP3(dir, codec string) func(*testing.T) []byte {
	return func(t *testing.T) []byte {
		t.Helper()
		cover := filepath.Join(dir, "cover.png")
		runFFmpeg(t, dir, "cover.png", "-hide_banner", "-v", "error", "-nostdin", "-y", "-f", "lavfi", "-i", "color=c=red:s=32x32", "-frames:v", "1", cover)
		output := filepath.Join(dir, "cover-"+codec+".mp3")
		runFFmpeg(t, dir, "cover.mp3", "-hide_banner", "-v", "error", "-nostdin", "-y",
			"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=1", "-i", cover,
			"-map", "0", "-map", "1", "-c:a", "libmp3lame", "-c:v", codec, "-disposition:v", "attached_pic", "-f", "mp3", output)
		contents, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		return contents
	}
}

func runFFmpeg(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, realFFmpegPath, args...)
	command.Env = []string{"HOME=" + dir, "LANG=C", "LC_ALL=C", "TMPDIR=" + dir}
	command.Dir = dir
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generate %s: %v: %s", name, err, out)
	}
}

// id3Padded prefixes an MP3 that has no ID3 tag with an ID3v2.4 tag holding
// only padding, so the file has exactly size bytes.
func id3Padded(sample func(*testing.T) []byte, size int) func(*testing.T) []byte {
	return func(t *testing.T) []byte {
		valid := sample(t)
		padding := size - len(valid) - 10
		if padding < 0 || padding >= 1<<28 || bytes.HasPrefix(valid, []byte("ID3")) {
			t.Fatalf("MP3 sample of %d bytes cannot be padded to %d", len(valid), size)
		}
		padded := make([]byte, 0, size)
		padded = append(padded, "ID3\x04\x00\x00"...)
		padded = append(padded, byte(padding>>21&0x7F), byte(padding>>14&0x7F), byte(padding>>7&0x7F), byte(padding&0x7F))
		padded = append(padded, make([]byte, padding)...)
		return append(padded, valid...)
	}
}

// junkPadded grows a WAV to exactly size bytes with a trailing JUNK chunk,
// which demuxers skip, and updates the RIFF size. A chunk has an even
// size, so only an even size can be reached.
func junkPadded(sample func(*testing.T) []byte, size int) func(*testing.T) []byte {
	return func(t *testing.T) []byte {
		valid := sample(t)
		chunk := size - len(valid) - 8
		if chunk < 0 || chunk%2 != 0 || !bytes.HasPrefix(valid, []byte("RIFF")) {
			t.Fatalf("WAV sample of %d bytes cannot be padded to %d", len(valid), size)
		}
		padded := make([]byte, size)
		copy(padded, valid)
		copy(padded[len(valid):], "JUNK")
		binary.LittleEndian.PutUint32(padded[len(valid)+4:], uint32(chunk))
		binary.LittleEndian.PutUint32(padded[4:], uint32(size-8))
		return padded
	}
}

func leadingJunk(sample func(*testing.T) []byte) func(*testing.T) []byte {
	return func(t *testing.T) []byte {
		return append([]byte("not an audio header"), sample(t)...)
	}
}

// secondDataChunk appends a data chunk of size silent bytes to a WAV and
// updates its RIFF size.
func secondDataChunk(sample func(*testing.T) []byte, size int) func(*testing.T) []byte {
	return func(t *testing.T) []byte {
		wav := slices.Clone(sample(t))
		chunk := make([]byte, 8+size)
		copy(chunk, "data")
		binary.LittleEndian.PutUint32(chunk[4:], uint32(size))
		wav = append(wav, chunk...)
		binary.LittleEndian.PutUint32(wav[4:], uint32(len(wav)-8))
		return wav
	}
}

// shortDataChunk rewrites the size of a WAV's data chunk to size, leaving
// the rest of its PCM after the chunk.
func shortDataChunk(sample func(*testing.T) []byte, size int) func(*testing.T) []byte {
	return func(t *testing.T) []byte {
		wav := slices.Clone(sample(t))
		data := bytes.Index(wav, []byte("data"))
		if data < 0 || int(binary.LittleEndian.Uint32(wav[data+4:])) <= size {
			t.Fatal("WAV sample has no data chunk longer than the new size")
		}
		binary.LittleEndian.PutUint32(wav[data+4:], uint32(size))
		return wav
	}
}

func truncatedAudio(sample func(*testing.T) []byte) func(*testing.T) []byte {
	return func(t *testing.T) []byte {
		valid := sample(t)
		return slices.Clone(valid[:len(valid)/2])
	}
}

// corruptAudio zeroes count bytes in the middle of a sample.
func corruptAudio(sample func(*testing.T) []byte, count int) func(*testing.T) []byte {
	return func(t *testing.T) []byte {
		corrupt := slices.Clone(sample(t))
		middle := len(corrupt) / 2
		clear(corrupt[middle : middle+count])
		return corrupt
	}
}

// lyingMP3 rewrites the frame count of an MP3's Xing or Info header.
func lyingMP3(sample func(*testing.T) []byte, frames uint32) func(*testing.T) []byte {
	return func(t *testing.T) []byte {
		lying := slices.Clone(sample(t))
		header := bytes.Index(lying[:4096], []byte("Info"))
		if header < 0 {
			header = bytes.Index(lying[:4096], []byte("Xing"))
		}
		if header < 0 || binary.BigEndian.Uint32(lying[header+4:])&1 == 0 {
			t.Fatal("MP3 sample has no gapless header with a frame count")
		}
		binary.BigEndian.PutUint32(lying[header+8:], frames)
		return lying
	}
}
