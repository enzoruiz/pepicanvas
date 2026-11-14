package media

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func TestDefaultLimitsMatchApprovedMVPMatrix(t *testing.T) {
	t.Parallel()

	limits := DefaultLimits()
	const mebibyte = int64(1024 * 1024)

	if limits.MaxImageBytes != 10_000_000 || limits.MaxGIFBytes != 10_000_000 {
		t.Fatalf("image/GIF byte limits = %d/%d, want 10000000", limits.MaxImageBytes, limits.MaxGIFBytes)
	}
	if limits.MaxImageWidth != 4096 || limits.MaxImageHeight != 4096 {
		t.Fatalf("image/GIF dimension limits = %dx%d, want 4096x4096", limits.MaxImageWidth, limits.MaxImageHeight)
	}
	if limits.MaxAudioBytes != 50*mebibyte || limits.MaxVideoBytes != 100_000_000 {
		t.Fatalf("audio/video byte limits = %d/%d, want %d/100000000", limits.MaxAudioBytes, limits.MaxVideoBytes, 50*mebibyte)
	}
	if limits.MaxVideoLongSide != 1920 || limits.MaxVideoShortSide != 1080 || limits.MaxVideoPixels != 2_073_600 {
		t.Fatalf("video frame limits = %d long/%d short/%d pixels, want 1920/1080/2073600", limits.MaxVideoLongSide, limits.MaxVideoShortSide, limits.MaxVideoPixels)
	}
	if limits.MaxGIFDuration != 120*time.Second || limits.MaxAudioDuration != 600*time.Second || limits.MaxVideoDuration != 60*time.Second {
		t.Fatalf("duration limits = %s/%s/%s, want 2m/10m/1m", limits.MaxGIFDuration, limits.MaxAudioDuration, limits.MaxVideoDuration)
	}
	if limits.MaxGIFFrames != 3600 || limits.MaxStreams != 8 {
		t.Fatalf("count limits = %d frames/%d streams, want 3600/8", limits.MaxGIFFrames, limits.MaxStreams)
	}
	if limits.InspectionTimeout != 30*time.Second || limits.MaxCapturedOutputBytes != mebibyte {
		t.Fatalf("inspection limits = %s/%d bytes, want 30s/%d bytes", limits.InspectionTimeout, limits.MaxCapturedOutputBytes, mebibyte)
	}
	if limits.MaxTasks != 64 || limits.MaxMemoryBytes != 512*mebibyte || limits.MaxCPUTime != 30*time.Second {
		t.Fatalf("process limits = %d tasks/%d bytes/%s, want 64 tasks/%d bytes/30s", limits.MaxTasks, limits.MaxMemoryBytes, limits.MaxCPUTime, 512*mebibyte)
	}
	if limits.VideoInspectionTimeout != 120*time.Second || limits.MaxVideoCPUTime != 120*time.Second {
		t.Fatalf("video inspection budget = %s/%s CPU, want 2m/2m", limits.VideoInspectionTimeout, limits.MaxVideoCPUTime)
	}
	if err := limits.Validate(); err != nil {
		t.Fatalf("DefaultLimits().Validate() error = %v, want nil", err)
	}
}

func TestLimitsValidateRejectsNonPositiveConfiguration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*Limits)
	}{
		{name: "image bytes", mutate: func(l *Limits) { l.MaxImageBytes = 0 }},
		{name: "GIF bytes", mutate: func(l *Limits) { l.MaxGIFBytes = -1 }},
		{name: "audio bytes", mutate: func(l *Limits) { l.MaxAudioBytes = 0 }},
		{name: "video bytes", mutate: func(l *Limits) { l.MaxVideoBytes = -1 }},
		{name: "video long side", mutate: func(l *Limits) { l.MaxVideoLongSide = 0 }},
		{name: "video short side", mutate: func(l *Limits) { l.MaxVideoShortSide = -1 }},
		{name: "video pixels", mutate: func(l *Limits) { l.MaxVideoPixels = 0 }},
		{name: "image width", mutate: func(l *Limits) { l.MaxImageWidth = 0 }},
		{name: "image height", mutate: func(l *Limits) { l.MaxImageHeight = -1 }},
		{name: "GIF duration", mutate: func(l *Limits) { l.MaxGIFDuration = -time.Second }},
		{name: "audio duration", mutate: func(l *Limits) { l.MaxAudioDuration = 0 }},
		{name: "video duration", mutate: func(l *Limits) { l.MaxVideoDuration = -time.Second }},
		{name: "GIF frames", mutate: func(l *Limits) { l.MaxGIFFrames = 0 }},
		{name: "streams", mutate: func(l *Limits) { l.MaxStreams = -1 }},
		{name: "inspection timeout", mutate: func(l *Limits) { l.InspectionTimeout = 0 }},
		{name: "captured output", mutate: func(l *Limits) { l.MaxCapturedOutputBytes = -1 }},
		{name: "tasks", mutate: func(l *Limits) { l.MaxTasks = 0 }},
		{name: "memory", mutate: func(l *Limits) { l.MaxMemoryBytes = -1 }},
		{name: "CPU time", mutate: func(l *Limits) { l.MaxCPUTime = 0 }},
		{name: "video inspection timeout", mutate: func(l *Limits) { l.VideoInspectionTimeout = 0 }},
		{name: "video CPU time", mutate: func(l *Limits) { l.MaxVideoCPUTime = -time.Second }},
		{name: "video inspection timeout below the general one", mutate: func(l *Limits) { l.VideoInspectionTimeout = l.InspectionTimeout - time.Nanosecond }},
		{name: "video CPU time below the general one", mutate: func(l *Limits) { l.MaxVideoCPUTime = l.MaxCPUTime - time.Nanosecond }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			limits := DefaultLimits()
			tt.mutate(&limits)
			assertRejection(t, limits.Validate(), RejectionInvalidLimits)
			assertRejection(t, Validate(validInspection(KindImage), limits), RejectionInvalidLimits)
		})
	}
}

func TestValidateAcceptsExactBoundariesAndRejectsOneBeyond(t *testing.T) {
	t.Parallel()

	type boundaryCase struct {
		name       string
		inspection Inspection
		limits     Limits
		wantCode   RejectionCode
	}

	limits := DefaultLimits()
	gifFramesAtLimit := dimensions(limits.MaxGIFFrames, 1, 1)
	tests := []boundaryCase{
		{name: "image bytes exact", inspection: withBytes(validInspection(KindImage), limits.MaxImageBytes), limits: limits},
		{name: "image bytes one beyond", inspection: withBytes(validInspection(KindImage), limits.MaxImageBytes+1), limits: limits, wantCode: RejectionInputTooLarge},
		{name: "GIF bytes exact", inspection: withBytes(validInspection(KindGIF), limits.MaxGIFBytes), limits: limits},
		{name: "GIF bytes one beyond", inspection: withBytes(validInspection(KindGIF), limits.MaxGIFBytes+1), limits: limits, wantCode: RejectionInputTooLarge},
		{name: "audio bytes exact", inspection: withBytes(validInspection(KindAudio), limits.MaxAudioBytes), limits: limits},
		{name: "audio bytes one beyond", inspection: withBytes(validInspection(KindAudio), limits.MaxAudioBytes+1), limits: limits, wantCode: RejectionInputTooLarge},
		{name: "video bytes exact", inspection: withBytes(validInspection(KindVideo), limits.MaxVideoBytes), limits: limits},
		{name: "video bytes one beyond", inspection: withBytes(validInspection(KindVideo), limits.MaxVideoBytes+1), limits: limits, wantCode: RejectionInputTooLarge},
		{name: "horizontal dimensions exact", inspection: withDimensions(validInspection(KindImage), 3840, 2160), limits: limits},
		{name: "vertical dimensions exact", inspection: withDimensions(validInspection(KindVideo), 1080, 1920), limits: limits},
		{name: "image width one beyond", inspection: withDimensions(validInspection(KindImage), limits.MaxImageWidth+1, 1), limits: limits, wantCode: RejectionDimensionsExceeded},
		{name: "GIF height one beyond", inspection: withGIFDimensions(validInspection(KindGIF), 1, limits.MaxImageHeight+1), limits: limits, wantCode: RejectionDimensionsExceeded},
		{name: "video long side one beyond", inspection: withDimensions(validInspection(KindVideo), limits.MaxVideoLongSide+1, 1), limits: limits, wantCode: RejectionDimensionsExceeded},
		{name: "pixels exact", inspection: withDimensions(validInspection(KindVideo), 1, 11), limits: withMaxPixels(limits, 11)},
		{name: "pixels one beyond", inspection: withDimensions(validInspection(KindVideo), 3, 4), limits: withMaxPixels(limits, 11), wantCode: RejectionDimensionsExceeded},
		{name: "GIF duration exact", inspection: withDuration(validInspection(KindGIF), limits.MaxGIFDuration), limits: limits},
		{name: "GIF duration one beyond", inspection: withDuration(validInspection(KindGIF), limits.MaxGIFDuration+time.Nanosecond), limits: limits, wantCode: RejectionDurationExceeded},
		{name: "audio duration exact", inspection: withDuration(validInspection(KindAudio), limits.MaxAudioDuration), limits: limits},
		{name: "audio duration one beyond", inspection: withDuration(validInspection(KindAudio), limits.MaxAudioDuration+time.Nanosecond), limits: limits, wantCode: RejectionDurationExceeded},
		{name: "video duration exact", inspection: withDuration(validInspection(KindVideo), limits.MaxVideoDuration), limits: limits},
		{name: "video duration one beyond", inspection: withDuration(validInspection(KindVideo), limits.MaxVideoDuration+time.Nanosecond), limits: limits, wantCode: RejectionDurationExceeded},
		{name: "GIF frames exact", inspection: withGIFFrames(validInspection(KindGIF), gifFramesAtLimit), limits: limits},
		{name: "GIF frames one beyond", inspection: withGIFFrames(validInspection(KindGIF), dimensions(limits.MaxGIFFrames+1, 1, 1)), limits: limits, wantCode: RejectionFrameCountExceeded},
	}

	for _, kind := range []Kind{KindImage, KindGIF, KindAudio, KindVideo} {
		tests = append(tests,
			boundaryCase{name: string(kind) + " streams exact", inspection: withStreams(validInspection(kind), limits.MaxStreams), limits: limits},
			boundaryCase{name: string(kind) + " streams one beyond", inspection: withStreams(validInspection(kind), limits.MaxStreams+1), limits: limits, wantCode: RejectionStreamCountExceeded},
		)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := Validate(tt.inspection, tt.limits)
			if tt.wantCode == "" {
				if err != nil {
					t.Fatalf("Validate() error = %v, want nil", err)
				}
				return
			}
			assertRejection(t, err, tt.wantCode)
		})
	}
}

func TestValidateHonorsCustomLimitsAtExactBoundaryAndOneBeyond(t *testing.T) {
	t.Parallel()

	byteLimits := DefaultLimits()
	byteLimits.MaxImageBytes = 7
	axisLimits := DefaultLimits()
	axisLimits.MaxImageWidth = 20
	axisLimits.MaxImageHeight = 20
	axisLimits.MaxVideoLongSide = 20
	axisLimits.MaxVideoShortSide = 10
	pixelLimits := DefaultLimits()
	pixelLimits.MaxVideoPixels = 11
	durationLimits := DefaultLimits()
	durationLimits.MaxAudioDuration = 2 * time.Second
	frameLimits := DefaultLimits()
	frameLimits.MaxGIFFrames = 2
	streamLimits := DefaultLimits()
	streamLimits.MaxStreams = 2

	tests := []struct {
		name       string
		inspection Inspection
		limits     Limits
		wantCode   RejectionCode
	}{
		{name: "bytes exact", inspection: withBytes(validInspection(KindImage), byteLimits.MaxImageBytes), limits: byteLimits},
		{name: "bytes one beyond", inspection: withBytes(validInspection(KindImage), byteLimits.MaxImageBytes+1), limits: byteLimits, wantCode: RejectionInputTooLarge},
		{name: "width exact", inspection: withDimensions(validInspection(KindImage), axisLimits.MaxImageWidth, 1), limits: axisLimits},
		{name: "width one beyond", inspection: withDimensions(validInspection(KindImage), axisLimits.MaxImageWidth+1, 1), limits: axisLimits, wantCode: RejectionDimensionsExceeded},
		{name: "video long side exact", inspection: withDimensions(validInspection(KindVideo), 1, axisLimits.MaxVideoLongSide), limits: axisLimits},
		{name: "video long side one beyond", inspection: withDimensions(validInspection(KindVideo), 1, axisLimits.MaxVideoLongSide+1), limits: axisLimits, wantCode: RejectionDimensionsExceeded},
		{name: "video short side exact", inspection: withDimensions(validInspection(KindVideo), axisLimits.MaxVideoShortSide, axisLimits.MaxVideoShortSide), limits: axisLimits},
		{name: "video short side one beyond", inspection: withDimensions(validInspection(KindVideo), axisLimits.MaxVideoShortSide+1, axisLimits.MaxVideoShortSide+1), limits: axisLimits, wantCode: RejectionDimensionsExceeded},
		{name: "pixels exact", inspection: withDimensions(validInspection(KindVideo), 1, int(pixelLimits.MaxVideoPixels)), limits: pixelLimits},
		{name: "pixels one beyond", inspection: withDimensions(validInspection(KindVideo), 3, 4), limits: pixelLimits, wantCode: RejectionDimensionsExceeded},
		{name: "duration exact", inspection: withDuration(validInspection(KindAudio), durationLimits.MaxAudioDuration), limits: durationLimits},
		{name: "duration one beyond", inspection: withDuration(validInspection(KindAudio), durationLimits.MaxAudioDuration+time.Nanosecond), limits: durationLimits, wantCode: RejectionDurationExceeded},
		{name: "GIF frames exact", inspection: withGIFFrames(validInspection(KindGIF), dimensions(frameLimits.MaxGIFFrames, 1, 1)), limits: frameLimits},
		{name: "GIF frames one beyond", inspection: withGIFFrames(validInspection(KindGIF), dimensions(frameLimits.MaxGIFFrames+1, 1, 1)), limits: frameLimits, wantCode: RejectionFrameCountExceeded},
		{name: "streams exact", inspection: withStreams(validInspection(KindAudio), streamLimits.MaxStreams), limits: streamLimits},
		{name: "streams one beyond", inspection: withStreams(validInspection(KindAudio), streamLimits.MaxStreams+1), limits: streamLimits, wantCode: RejectionStreamCountExceeded},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := Validate(tt.inspection, tt.limits)
			if tt.wantCode == "" {
				if err != nil {
					t.Fatalf("Validate() error = %v, want nil", err)
				}
				return
			}
			assertRejection(t, err, tt.wantCode)
		})
	}
}

func TestValidateRejectsInvalidNonFirstGIFFrame(t *testing.T) {
	t.Parallel()

	limits := DefaultLimits()
	tests := []struct {
		name       string
		dimensions Dimensions
	}{
		{name: "width exceeds limit", dimensions: Dimensions{Width: limits.MaxImageWidth + 1, Height: 1}},
		{name: "height exceeds limit", dimensions: Dimensions{Width: 1, Height: limits.MaxImageHeight + 1}},
		{name: "width one beyond 4096", dimensions: Dimensions{Width: 4097, Height: 4096}},
		{name: "height one beyond 4096", dimensions: Dimensions{Width: 4096, Height: 4097}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			frames := dimensions(2, 1, 1)
			frames[1] = tt.dimensions
			inspection := withGIFFrames(validInspection(KindGIF), frames)
			assertRejection(t, Validate(inspection, limits), RejectionDimensionsExceeded)
		})
	}
}

func TestValidateRejectsMalformedContradictoryAndMismatchedMetadata(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input Inspection
		code  RejectionCode
	}{
		{name: "unknown kind", input: Inspection{Kind: Kind("document"), InputBytes: 1, StreamCount: 1}, code: RejectionUnsupportedKind},
		{name: "missing input size", input: withBytes(validInspection(KindImage), 0), code: RejectionInvalidMetadata},
		{name: "negative input size", input: withBytes(validInspection(KindImage), -1), code: RejectionInvalidMetadata},
		{name: "missing streams", input: withStreams(validInspection(KindAudio), 0), code: RejectionInvalidMetadata},
		{name: "negative streams", input: withStreams(validInspection(KindAudio), -1), code: RejectionInvalidMetadata},
		{name: "missing image dimensions", input: withDimensions(validInspection(KindImage), 0, 0), code: RejectionInvalidMetadata},
		{name: "negative image width", input: withDimensions(validInspection(KindImage), -1, 1), code: RejectionInvalidMetadata},
		{name: "partial video dimensions", input: withDimensions(validInspection(KindVideo), 1920, 0), code: RejectionInvalidMetadata},
		{name: "image has duration", input: withDuration(validInspection(KindImage), time.Second), code: RejectionInvalidMetadata},
		{name: "image has GIF frames", input: withGIFFrames(validInspection(KindImage), dimensions(1, 1, 1)), code: RejectionInvalidMetadata},
		{name: "audio has dimensions", input: withDimensions(validInspection(KindAudio), 1, 1), code: RejectionInvalidMetadata},
		{name: "audio has GIF frame count", input: withGIFFrames(validInspection(KindAudio), dimensions(1, 1, 1)), code: RejectionInvalidMetadata},
		{name: "video missing duration", input: withDuration(validInspection(KindVideo), 0), code: RejectionInvalidMetadata},
		{name: "audio has negative duration", input: withDuration(validInspection(KindAudio), -time.Second), code: RejectionInvalidMetadata},
		{name: "video has GIF frames", input: withGIFFrames(validInspection(KindVideo), dimensions(1, 1, 1)), code: RejectionInvalidMetadata},
		{name: "GIF missing duration", input: withDuration(validInspection(KindGIF), 0), code: RejectionInvalidMetadata},
		{name: "GIF missing frame count", input: Inspection{Kind: KindGIF, InputBytes: 1, StreamCount: 1, Duration: time.Second}, code: RejectionInvalidMetadata},
		{name: "GIF has negative frame count", input: Inspection{Kind: KindGIF, InputBytes: 1, StreamCount: 1, Duration: time.Second, GIFFrameCount: -1}, code: RejectionInvalidMetadata},
		{name: "GIF frame count contradicts dimensions", input: Inspection{Kind: KindGIF, InputBytes: 1, StreamCount: 1, Duration: time.Second, GIFFrameCount: 2, GIFFrameDimensions: dimensions(1, 1, 1)}, code: RejectionInvalidMetadata},
		{name: "GIF frame lacks width", input: withGIFDimensions(validInspection(KindGIF), 0, 1), code: RejectionInvalidMetadata},
		{name: "GIF carries non-frame dimensions", input: withDimensions(validInspection(KindGIF), 1, 1), code: RejectionInvalidMetadata},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertRejection(t, Validate(tt.input, DefaultLimits()), tt.code)
		})
	}
}

func TestRejectionsExposeOnlyBoundedSafeStrings(t *testing.T) {
	t.Parallel()

	tests := []struct {
		code    RejectionCode
		message string
	}{
		{code: RejectionInvalidLimits, message: "media limits are invalid"},
		{code: RejectionUnsupportedKind, message: "media kind is unsupported"},
		{code: RejectionInvalidMetadata, message: "media metadata is invalid"},
		{code: RejectionInputTooLarge, message: "media input exceeds the allowed size"},
		{code: RejectionDimensionsExceeded, message: "media dimensions exceed the allowed limit"},
		{code: RejectionDurationExceeded, message: "media duration exceeds the allowed limit"},
		{code: RejectionFrameCountExceeded, message: "media frame count exceeds the allowed limit"},
		{code: RejectionStreamCountExceeded, message: "media stream count exceeds the allowed limit"},
		{code: RejectionTypeMismatch, message: "media type does not match its content"},
		{code: RejectionDecodeFailed, message: "media could not be fully decoded"},
		{code: RejectionResourcesExceeded, message: "media inspection exceeded its resource limits"},
	}
	unsafeValues := []string{"/private/uploads/customer.mp4", "stderr", "raw_metadata", "h264", "customer secret"}

	for _, tt := range tests {
		t.Run(string(tt.code), func(t *testing.T) {
			t.Parallel()

			err := Reject(tt.code)
			if err.Code() != tt.code {
				t.Fatalf("Code() = %q, want %q", err.Code(), tt.code)
			}
			if err.Error() != tt.message {
				t.Fatalf("Error() = %q, want %q", err.Error(), tt.message)
			}
			if len(err.Error()) > 64 {
				t.Fatalf("Error() length = %d, want <= 64", len(err.Error()))
			}
			for _, unsafeValue := range unsafeValues {
				if strings.Contains(err.Error(), unsafeValue) {
					t.Fatalf("Error() = %q, must not contain %q", err.Error(), unsafeValue)
				}
			}
		})
	}
}

func validInspection(kind Kind) Inspection {
	inspection := Inspection{Kind: kind, InputBytes: 1, StreamCount: 1}
	switch kind {
	case KindImage:
		inspection.Dimensions = Dimensions{Width: 1, Height: 1}
	case KindGIF:
		inspection.Duration = time.Second
		inspection.GIFFrameCount = 1
		inspection.GIFFrameDimensions = dimensions(1, 1, 1)
	case KindAudio:
		inspection.Duration = time.Second
	case KindVideo:
		inspection.Dimensions = Dimensions{Width: 1, Height: 1}
		inspection.Duration = time.Second
	}
	return inspection
}

func withBytes(inspection Inspection, inputBytes int64) Inspection {
	inspection.InputBytes = inputBytes
	return inspection
}

func withStreams(inspection Inspection, streams int) Inspection {
	inspection.StreamCount = streams
	return inspection
}

func withDimensions(inspection Inspection, width, height int) Inspection {
	inspection.Dimensions = Dimensions{Width: width, Height: height}
	return inspection
}

func withGIFDimensions(inspection Inspection, width, height int) Inspection {
	inspection.GIFFrameDimensions[0] = Dimensions{Width: width, Height: height}
	return inspection
}

func withDuration(inspection Inspection, duration time.Duration) Inspection {
	inspection.Duration = duration
	return inspection
}

func withGIFFrames(inspection Inspection, frames []Dimensions) Inspection {
	inspection.GIFFrameCount = len(frames)
	inspection.GIFFrameDimensions = frames
	return inspection
}

func dimensions(count, width, height int) []Dimensions {
	frames := make([]Dimensions, count)
	for index := range frames {
		frames[index] = Dimensions{Width: width, Height: height}
	}
	return frames
}

func withMaxPixels(limits Limits, maxPixels int64) Limits {
	limits.MaxVideoPixels = maxPixels
	return limits
}

func assertRejection(t *testing.T, err error, wantCode RejectionCode) {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want rejection %q", wantCode)
	}
	var rejection *Rejection
	if !errors.As(err, &rejection) {
		t.Fatalf("error type = %T, want *Rejection", err)
	}
	if rejection.Code() != wantCode {
		t.Fatalf("rejection code = %q, want %q", rejection.Code(), wantCode)
	}
}

func TestValidateAppliesTheImageLimitsToImagesAndEveryGIFFrame(t *testing.T) {
	t.Parallel()

	limits := DefaultLimits()
	gifFrames := func(width, height int) Inspection {
		frames := dimensions(3, 1, 1)
		frames[1] = Dimensions{Width: width, Height: height}
		return withGIFFrames(validInspection(KindGIF), frames)
	}
	tests := []struct {
		name       string
		inspection Inspection
		wantCode   RejectionCode
	}{
		{name: "image bytes exactly 10000000", inspection: withBytes(validInspection(KindImage), 10_000_000)},
		{name: "image bytes 10000001", inspection: withBytes(validInspection(KindImage), 10_000_001), wantCode: RejectionInputTooLarge},
		{name: "GIF bytes exactly 10000000", inspection: withBytes(validInspection(KindGIF), 10_000_000)},
		{name: "GIF bytes 10000001", inspection: withBytes(validInspection(KindGIF), 10_000_001), wantCode: RejectionInputTooLarge},
		{name: "image 4096x4096", inspection: withDimensions(validInspection(KindImage), 4096, 4096)},
		{name: "image width 4097", inspection: withDimensions(validInspection(KindImage), 4097, 4096), wantCode: RejectionDimensionsExceeded},
		{name: "image height 4097", inspection: withDimensions(validInspection(KindImage), 4096, 4097), wantCode: RejectionDimensionsExceeded},
		{name: "GIF frame 4096x4096", inspection: gifFrames(4096, 4096)},
		{name: "GIF frame width 4097", inspection: gifFrames(4097, 4096), wantCode: RejectionDimensionsExceeded},
		{name: "GIF frame height 4097", inspection: gifFrames(4096, 4097), wantCode: RejectionDimensionsExceeded},
		{name: "media type does not affect validation", inspection: withMediaType(validInspection(KindImage), "image/svg+xml")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := Validate(tt.inspection, limits)
			if tt.wantCode == "" {
				if err != nil {
					t.Fatalf("Validate() error = %v, want nil", err)
				}
				return
			}
			assertRejection(t, err, tt.wantCode)
		})
	}
}

func TestRejectPanicsOnAnUnknownCode(t *testing.T) {
	t.Parallel()

	defer func() {
		if recover() == nil {
			t.Fatal("Reject(unknown) did not panic")
		}
	}()
	_ = Reject(RejectionCode("internal detail"))
}

func withMediaType(inspection Inspection, mediaType string) Inspection {
	inspection.MediaType = mediaType
	return inspection
}

// TestValidateAppliesTheVideoLimitsInBothOrientations pins the US-012 video
// limits: one long and one short side shared by landscape and portrait.
func TestValidateAppliesTheVideoLimitsInBothOrientations(t *testing.T) {
	t.Parallel()

	limits := DefaultLimits()
	pixelLimits := DefaultLimits()
	pixelLimits.MaxVideoPixels = 1000
	hugeLimits := DefaultLimits()
	hugeLimits.MaxVideoLongSide = math.MaxInt
	hugeLimits.MaxVideoShortSide = math.MaxInt
	hugeLimits.MaxVideoPixels = math.MaxInt64
	tests := []struct {
		name       string
		inspection Inspection
		limits     Limits
		wantCode   RejectionCode
	}{
		{name: "landscape 1920x1080", inspection: withDimensions(validInspection(KindVideo), 1920, 1080), limits: limits},
		{name: "portrait 1080x1920", inspection: withDimensions(validInspection(KindVideo), 1080, 1920), limits: limits},
		{name: "landscape long side 1921", inspection: withDimensions(validInspection(KindVideo), 1921, 1080), limits: limits, wantCode: RejectionDimensionsExceeded},
		{name: "portrait long side 1921", inspection: withDimensions(validInspection(KindVideo), 1080, 1921), limits: limits, wantCode: RejectionDimensionsExceeded},
		{name: "landscape short side 1081", inspection: withDimensions(validInspection(KindVideo), 1920, 1081), limits: limits, wantCode: RejectionDimensionsExceeded},
		{name: "portrait short side 1081", inspection: withDimensions(validInspection(KindVideo), 1081, 1920), limits: limits, wantCode: RejectionDimensionsExceeded},
		{name: "square 1080x1080", inspection: withDimensions(validInspection(KindVideo), 1080, 1080), limits: limits},
		{name: "square 1081x1081", inspection: withDimensions(validInspection(KindVideo), 1081, 1081), limits: limits, wantCode: RejectionDimensionsExceeded},
		{name: "pixels exactly at a stricter cap", inspection: withDimensions(validInspection(KindVideo), 40, 25), limits: pixelLimits},
		{name: "portrait pixels exactly at a stricter cap", inspection: withDimensions(validInspection(KindVideo), 25, 40), limits: pixelLimits},
		{name: "pixels one row beyond a stricter cap", inspection: withDimensions(validInspection(KindVideo), 40, 26), limits: pixelLimits, wantCode: RejectionDimensionsExceeded},
		{name: "pixel product overflow", inspection: withDimensions(validInspection(KindVideo), 1<<40, 1<<40), limits: hugeLimits, wantCode: RejectionDimensionsExceeded},
		{name: "bytes exactly 100000000", inspection: withBytes(validInspection(KindVideo), 100_000_000), limits: limits},
		{name: "bytes 100000001", inspection: withBytes(validInspection(KindVideo), 100_000_001), limits: limits, wantCode: RejectionInputTooLarge},
		{name: "duration exactly 60 s", inspection: withDuration(validInspection(KindVideo), 60*time.Second), limits: limits},
		{name: "duration 60.001 s", inspection: withDuration(validInspection(KindVideo), 60*time.Second+time.Millisecond), limits: limits, wantCode: RejectionDurationExceeded},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := Validate(tt.inspection, tt.limits)
			if tt.wantCode == "" {
				if err != nil {
					t.Fatalf("Validate() error = %v, want nil", err)
				}
				return
			}
			assertRejection(t, err, tt.wantCode)
		})
	}
}
