package mediaexec

import (
	"bytes"
	"encoding/json"
	"io"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/media"
)

type frameDocument struct {
	Frames []frame `json:"frames"`
}

type frame struct {
	Width  int `json:"width"`
	Height int `json:"height"`
	// SideData is listed without entries; any field in it is unknown.
	SideData []struct{} `json:"side_data_list"`
}

// mergeGIFFrames records one decoded size per declared frame. Every decoded
// frame must measure exactly the declared stream size.
func mergeGIFFrames(inspection media.Inspection, declared media.Dimensions, data []byte) (media.Inspection, error) {
	dimensions, err := decodedFrames(data, declared, inspection.GIFFrameCount)
	if err != nil {
		return media.Inspection{}, err
	}
	inspection.GIFFrameDimensions = dimensions
	return inspection, nil
}

// checkVideoFrames requires the decoded video frames to be exactly the
// declared count, each of exactly the declared stream size.
func checkVideoFrames(format normalizedFormat, data []byte) error {
	_, err := decodedFrames(data, format.declared, format.declaredFrames)
	return err
}

func decodedFrames(data []byte, declared media.Dimensions, count int) ([]media.Dimensions, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var document frameDocument
	if err := decoder.Decode(&document); err != nil {
		return nil, newError(ErrorInvalidFrames)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF || count <= 0 || len(document.Frames) != count {
		return nil, newError(ErrorInvalidFrames)
	}

	dimensions := make([]media.Dimensions, len(document.Frames))
	for index, frame := range document.Frames {
		if frame.Width <= 0 || frame.Height <= 0 || frame.Width != declared.Width || frame.Height != declared.Height {
			return nil, newError(ErrorInvalidFrames)
		}
		dimensions[index] = media.Dimensions{Width: frame.Width, Height: frame.Height}
	}
	return dimensions, nil
}

// Audio duration rules (US-014). The LAME tag of an MP3 declares up to 4095
// samples of encoder delay and 4095 of padding, which the declared duration
// counts and the decoder trims. The story measures duration to the
// millisecond, so declared and decoded durations agree within
// audioDurationSlack.
const (
	maxGaplessTrimSamples = 4095 + 4095
	audioDurationSlack    = time.Millisecond
	maxFrameSamples       = 1 << 24
)

type audioFrameDocument struct {
	Frames []audioFrame `json:"frames"`
}

type audioFrame struct {
	Duration int64 `json:"duration"`
	Samples  int64 `json:"nb_samples"`
	// SideData is listed without entries; any field in it is unknown.
	SideData []struct{} `json:"side_data_list"`
}

// gaplessTrim is the longest stretch the decoder may trim from the declared
// duration of format.
func gaplessTrim(format normalizedFormat) time.Duration {
	if !format.gapless() {
		return 0
	}
	return samplesDuration(maxGaplessTrimSamples, format.sampleRate)
}

// decodedAudioDuration is the duration of the decoded audio frames the
// sample probe lists: their samples at the declared rate. Every frame must
// have samples and last exactly them at that rate.
func decodedAudioDuration(format normalizedFormat, data []byte) (time.Duration, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var document audioFrameDocument
	if err := decoder.Decode(&document); err != nil {
		return 0, newError(ErrorInvalidFrames)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF || len(document.Frames) == 0 || format.sampleRate <= 0 || format.timeBase[0] != 1 {
		return 0, newError(ErrorInvalidFrames)
	}
	unitsPerSample := format.timeBase[1] / format.sampleRate
	var total int64
	for _, frame := range document.Frames {
		if frame.Samples <= 0 || frame.Samples > maxFrameSamples || frame.Duration != frame.Samples*unitsPerSample {
			return 0, newError(ErrorInvalidFrames)
		}
		total += frame.Samples
	}
	return samplesDuration(total, format.sampleRate), nil
}

// checkAudioDuration requires the declared duration to be the decoded one,
// longer only by the gapless trim, within audioDurationSlack either way.
func checkAudioDuration(format normalizedFormat, declared, decoded time.Duration) error {
	if decoded > declared+audioDurationSlack || declared-decoded > gaplessTrim(format)+audioDurationSlack {
		return newError(ErrorInvalidFrames)
	}
	return nil
}

// samplesDuration is samples at rate, rounded down to the nanosecond.
func samplesDuration(samples, rate int64) time.Duration {
	return time.Duration(samples/rate)*time.Second + time.Duration(samples%rate)*time.Second/time.Duration(rate)
}
