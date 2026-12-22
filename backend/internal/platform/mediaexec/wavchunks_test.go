package mediaexec

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// riffChunk is one RIFF chunk: its ID, its declared size, and its payload,
// padded to an even size when pad is set.
func riffChunk(id string, size uint32, payload []byte, pad bool) []byte {
	chunk := append([]byte(id), binary.LittleEndian.AppendUint32(nil, size)...)
	chunk = append(chunk, payload...)
	if pad {
		chunk = append(chunk, 0)
	}
	return chunk
}

// wavOf is a RIFF WAVE file of chunks whose RIFF size matches its length.
func wavOf(chunks ...[]byte) []byte {
	wav := []byte("RIFF\x00\x00\x00\x00WAVE")
	for _, chunk := range chunks {
		wav = append(wav, chunk...)
	}
	binary.LittleEndian.PutUint32(wav[4:], uint32(len(wav)-8))
	return wav
}

var (
	fmtChunk  = riffChunk("fmt ", 16, make([]byte, 16), false)
	dataChunk = riffChunk("data", 4, []byte{1, 2, 3, 4}, false)
	listChunk = riffChunk("LIST", 4, []byte("INFO"), false)
)

// TestWAVChunksAreWellFormed pins the US-014 T9 rule: a WAV is its RIFF
// chunks exactly, with one fmt chunk before one data chunk, so every reader
// finds the same samples (L10).
func TestWAVChunksAreWellFormed(t *testing.T) {
	t.Parallel()

	riffSize := func(wav []byte, size uint32) []byte {
		wav = bytes.Clone(wav)
		binary.LittleEndian.PutUint32(wav[4:], size)
		return wav
	}
	valid := wavOf(fmtChunk, dataChunk)
	tests := []struct {
		name string
		wav  []byte
		ok   bool
	}{
		{name: "fmt then data", wav: valid, ok: true},
		{name: "trailing LIST after data", wav: wavOf(fmtChunk, dataChunk, listChunk), ok: true},
		{name: "LIST before fmt", wav: wavOf(listChunk, fmtChunk, dataChunk), ok: true},
		{name: "odd data chunk with its pad byte", wav: wavOf(fmtChunk, riffChunk("data", 3, []byte{1, 2, 3}, true)), ok: true},
		// T10 (L12) regression rows.
		{name: "odd unknown chunk with its pad byte", wav: wavOf(fmtChunk, riffChunk("note", 3, []byte("abc"), true), dataChunk), ok: true},
		{name: "JUNK chunk of 0xFFFFFFFF bytes after data", wav: wavOf(fmtChunk, dataChunk, riffChunk("JUNK", 0xFFFFFFFF, nil, false))},
		{name: "data chunk one byte past the end", wav: wavOf(fmtChunk, riffChunk("data", 5, []byte{1, 2, 3, 4}, false))},
		{name: "odd data chunk without its pad byte", wav: wavOf(fmtChunk, riffChunk("data", 3, []byte{1, 2, 3}, false))},
		{name: "two data chunks", wav: wavOf(fmtChunk, dataChunk, dataChunk)},
		{name: "two fmt chunks", wav: wavOf(fmtChunk, fmtChunk, dataChunk)},
		{name: "data before fmt", wav: wavOf(dataChunk, fmtChunk)},
		{name: "no data chunk", wav: wavOf(fmtChunk)},
		{name: "no fmt chunk", wav: wavOf(dataChunk)},
		{name: "data chunk past the end", wav: wavOf(fmtChunk, riffChunk("data", 400, []byte{1, 2, 3, 4}, false))},
		{name: "garbage after data", wav: wavOf(fmtChunk, dataChunk, []byte("junk"))},
		{name: "PCM after a shorter data chunk", wav: wavOf(fmtChunk, riffChunk("data", 4, bytes.Repeat([]byte{0x40, 0x7f, 0x01, 0x80}, 64), false))},
		{name: "RIFF size short of the file", wav: riffSize(valid, uint32(len(valid)-9))},
		{name: "RIFF size past the file", wav: riffSize(valid, uint32(len(valid)-7))},
		{name: "bytes after the RIFF chunk", wav: append(bytes.Clone(valid), dataChunk...)},
		{name: "not WAVE", wav: append([]byte("RIFF\x04\x00\x00\x00AVI "), fmtChunk...)},
		{name: "only the header", wav: []byte("RIFF\x04\x00\x00\x00WAVE")},
		{name: "short header", wav: []byte("RIFF\x04\x00")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := wavChunksWellFormed(bytes.NewReader(tt.wav), int64(len(tt.wav)))
			if tt.ok && err != nil {
				t.Fatalf("error = %v, want nil", err)
			}
			if !tt.ok {
				assertAdapterError(t, err, ErrorInvalidFrames)
			}
		})
	}
}
