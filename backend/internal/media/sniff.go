package media

import "bytes"

// Content types of the approved audio formats (US-014).
const (
	AudioMPEG = "audio/mpeg"
	AudioWAV  = "audio/wav"
)

// SniffAudio names the approved audio format whose signature starts head:
// AudioMPEG for an ID3 tag or an MPEG audio Layer III frame header, AudioWAV
// for a RIFF WAVE header, and "" for anything else. The inspection requires
// it of an audio upload, and the content route serves audio under it, so a
// stored audio file is always served as the format it was accepted as.
func SniffAudio(head []byte) string {
	switch {
	case bytes.HasPrefix(head, []byte("ID3")):
		return AudioMPEG
	case len(head) >= 2 && head[0] == 0xFF && head[1]&0xE0 == 0xE0 &&
		// Version bits 01 are reserved; layer bits 01 are Layer III.
		(head[1]>>3)&0x03 != 0x01 && (head[1]>>1)&0x03 == 0x01:
		return AudioMPEG
	case len(head) >= 12 && bytes.HasPrefix(head, []byte("RIFF")) && bytes.Equal(head[8:12], []byte("WAVE")):
		return AudioWAV
	default:
		return ""
	}
}
