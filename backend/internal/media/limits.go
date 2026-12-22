package media

import "time"

const mebibyte int64 = 1024 * 1024

// Limits defines configurable acceptance and inspection resource ceilings.
// DefaultLimits returns the secure MVP defaults; callers may provide stricter
// positive values for a deployment or operation.
type Limits struct {
	MaxImageBytes          int64
	MaxGIFBytes            int64
	MaxAudioBytes          int64
	MaxVideoBytes          int64
	MaxVideoLongSide       int   // Longer side of a video frame, in either orientation.
	MaxVideoShortSide      int   // Shorter side of a video frame, in either orientation.
	MaxVideoPixels         int64 // Pixels of a video frame.
	MaxImageWidth          int   // Images and every GIF frame.
	MaxImageHeight         int   // Images and every GIF frame.
	MaxGIFDuration         time.Duration
	MaxAudioDuration       time.Duration
	MaxVideoDuration       time.Duration
	MaxGIFFrames           int
	MaxStreams             int
	InspectionTimeout      time.Duration
	MaxCapturedOutputBytes int64
	MaxTasks               int // Linux cgroup processes and threads.
	MaxMemoryBytes         int64
	MaxCPUTime             time.Duration
	// A video gets this wall and CPU time once its declared metadata is
	// within the limits; until then, and for any other kind, the
	// inspection keeps InspectionTimeout and MaxCPUTime. Both count from
	// the start of the inspection and are never below the general ones.
	VideoInspectionTimeout time.Duration
	MaxVideoCPUTime        time.Duration
}

// DefaultLimits returns the provisional secure defaults for the MVP. These
// values are configurable safeguards, not universal definitions of valid media.
func DefaultLimits() Limits {
	return Limits{
		MaxImageBytes:          10_000_000,
		MaxGIFBytes:            10_000_000,
		MaxAudioBytes:          50 * mebibyte,
		MaxVideoBytes:          100_000_000,
		MaxVideoLongSide:       1920,
		MaxVideoShortSide:      1080,
		MaxVideoPixels:         2_073_600,
		MaxImageWidth:          4096,
		MaxImageHeight:         4096,
		MaxGIFDuration:         120 * time.Second,
		MaxAudioDuration:       600 * time.Second,
		MaxVideoDuration:       60 * time.Second,
		MaxGIFFrames:           3600,
		MaxStreams:             8,
		InspectionTimeout:      30 * time.Second,
		MaxCapturedOutputBytes: mebibyte,
		MaxTasks:               64,
		MaxMemoryBytes:         512 * mebibyte,
		MaxCPUTime:             30 * time.Second,
		VideoInspectionTimeout: 120 * time.Second,
		MaxVideoCPUTime:        120 * time.Second,
	}
}

// Validate rejects incomplete, zero, or negative limit configurations, and a
// video budget below the general one.
func (limits Limits) Validate() error {
	if limits.MaxImageBytes <= 0 || limits.MaxGIFBytes <= 0 ||
		limits.MaxAudioBytes <= 0 || limits.MaxVideoBytes <= 0 ||
		limits.MaxVideoLongSide <= 0 || limits.MaxVideoShortSide <= 0 || limits.MaxVideoPixels <= 0 ||
		limits.MaxImageWidth <= 0 || limits.MaxImageHeight <= 0 ||
		limits.MaxGIFDuration <= 0 || limits.MaxAudioDuration <= 0 || limits.MaxVideoDuration <= 0 ||
		limits.MaxGIFFrames <= 0 || limits.MaxStreams <= 0 ||
		limits.InspectionTimeout <= 0 || limits.MaxCapturedOutputBytes <= 0 ||
		limits.MaxTasks <= 0 || limits.MaxMemoryBytes <= 0 || limits.MaxCPUTime <= 0 ||
		limits.VideoInspectionTimeout < limits.InspectionTimeout || limits.MaxVideoCPUTime < limits.MaxCPUTime {
		return newRejection(RejectionInvalidLimits)
	}
	return nil
}

func (limits Limits) maxInputBytes(kind Kind) int64 {
	switch kind {
	case KindImage:
		return limits.MaxImageBytes
	case KindGIF:
		return limits.MaxGIFBytes
	case KindAudio:
		return limits.MaxAudioBytes
	case KindVideo:
		return limits.MaxVideoBytes
	default:
		return 0
	}
}

func (limits Limits) maxDuration(kind Kind) time.Duration {
	switch kind {
	case KindGIF:
		return limits.MaxGIFDuration
	case KindAudio:
		return limits.MaxAudioDuration
	case KindVideo:
		return limits.MaxVideoDuration
	default:
		return 0
	}
}
