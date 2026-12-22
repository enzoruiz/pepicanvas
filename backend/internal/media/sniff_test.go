package media

import "testing"

// TestSniffAudioNamesOnlyMP3AndWAV pins the US-014 audio signatures the
// inspection requires and the content route serves: an ID3 tag or an MPEG
// Layer III frame header for MP3, and a RIFF WAVE header for WAV.
func TestSniffAudioNamesOnlyMP3AndWAV(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		head []byte
		want string
	}{
		{name: "ID3 tag", head: []byte("ID3\x04\x00\x00\x00\x00\x00\x23"), want: "audio/mpeg"},
		{name: "MPEG-1 Layer III frame", head: []byte{0xFF, 0xFB, 0x90, 0x64}, want: "audio/mpeg"},
		{name: "MPEG-1 Layer III frame without CRC flag", head: []byte{0xFF, 0xFA, 0x90, 0x64}, want: "audio/mpeg"},
		{name: "MPEG-2 Layer III frame", head: []byte{0xFF, 0xF3, 0x90, 0x64}, want: "audio/mpeg"},
		{name: "MPEG-2.5 Layer III frame", head: []byte{0xFF, 0xE3, 0x90, 0x64}, want: "audio/mpeg"},
		{name: "RIFF WAVE", head: []byte("RIFF\x24\x00\x00\x00WAVEfmt "), want: "audio/wav"},
		{name: "MPEG Layer II frame", head: []byte{0xFF, 0xFD, 0x90, 0x64}},
		{name: "MPEG Layer I frame", head: []byte{0xFF, 0xFF, 0x90, 0x64}},
		{name: "reserved MPEG version", head: []byte{0xFF, 0xEB, 0x90, 0x64}},
		{name: "ADTS AAC", head: []byte{0xFF, 0xF1, 0x50, 0x80}},
		{name: "RIFF AVI", head: []byte("RIFF\x24\x00\x00\x00AVI LIST")},
		{name: "short RIFF", head: []byte("RIFF\x24\x00\x00\x00WAV")},
		{name: "FLAC", head: []byte("fLaC\x00\x00\x00\x22")},
		{name: "Ogg", head: []byte("OggS\x00\x02")},
		{name: "MP4", head: []byte("\x00\x00\x00\x18ftypM4A ")},
		{name: "one sync byte", head: []byte{0xFF}},
		{name: "empty", head: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := SniffAudio(tt.head); got != tt.want {
				t.Fatalf("SniffAudio(% x) = %q, want %q", tt.head, got, tt.want)
			}
		})
	}
}
