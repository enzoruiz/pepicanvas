package mediaexec

import (
	"bytes"
	"encoding/json"
	"io"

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
