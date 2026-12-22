package mediaexec

import (
	"bufio"
	"encoding/binary"
	"io"
)

// wavChunksWellFormed walks the RIFF chunks of a WAV of size bytes without
// reading their data and requires the file to be exactly its chunks: a RIFF
// size that matches the file, every chunk and the pad byte of an odd one
// inside it, the walk ending at its end, and exactly one fmt chunk before
// exactly one data chunk. Other chunks, such as LIST, are allowed anywhere.
// ffmpeg decodes the last data chunk of a WAV and other readers the first,
// and PCM past a data chunk is read by nobody, so either would let the
// stored file differ from the inspected one (US-014 L10).
func wavChunksWellFormed(source io.Reader, size int64) error {
	reader := bufio.NewReader(source)
	var header [12]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return newError(ErrorInvalidFrames)
	}
	if string(header[:4]) != "RIFF" || string(header[8:]) != "WAVE" || int64(binary.LittleEndian.Uint32(header[4:8])) != size-8 {
		return newError(ErrorInvalidFrames)
	}
	offset := int64(len(header))
	fmtChunks, dataChunks := 0, 0
	for offset < size {
		var chunk [8]byte
		if size-offset < int64(len(chunk)) {
			return newError(ErrorInvalidFrames)
		}
		if _, err := io.ReadFull(reader, chunk[:]); err != nil {
			return newError(ErrorInvalidFrames)
		}
		length := int64(binary.LittleEndian.Uint32(chunk[4:]))
		length += length & 1 // An odd chunk is followed by a pad byte.
		if length > size-offset-int64(len(chunk)) {
			return newError(ErrorInvalidFrames)
		}
		switch string(chunk[:4]) {
		case "fmt ":
			fmtChunks++
			if fmtChunks > 1 || dataChunks > 0 {
				return newError(ErrorInvalidFrames)
			}
		case "data":
			dataChunks++
			if dataChunks > 1 || fmtChunks == 0 {
				return newError(ErrorInvalidFrames)
			}
		}
		if _, err := reader.Discard(int(length)); err != nil {
			return newError(ErrorInvalidFrames)
		}
		offset += int64(len(chunk)) + length
	}
	if fmtChunks != 1 || dataChunks != 1 {
		return newError(ErrorInvalidFrames)
	}
	return nil
}
