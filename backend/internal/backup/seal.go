package backup

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
)

const (
	// KeySize is the length of an AES-256 backup key.
	KeySize = 32
	// ChunkSize is the plaintext size of every sealed record but the last.
	ChunkSize = 64 << 10
	// HeaderSize is the length of the magic and the per-file nonce prefix.
	HeaderSize = len(magic) + prefixSize
	// RecordOverhead is the per-record flag, length and GCM tag.
	RecordOverhead = 1 + 4 + tagSize

	prefixSize = 8
	tagSize    = 16
	magic      = "PCBK1\n"

	flagMore  byte = 0
	flagFinal byte = 1
)

var (
	ErrInvalidKey = errors.New("backup: key must be 32 bytes in standard base64")
	ErrCorrupt    = errors.New("backup: sealed data is corrupt or was sealed with another key")
)

// Key is an AES-256 key. It is kept apart from the backups it protects.
type Key struct {
	raw [KeySize]byte
}

// ParseKey decodes a standard base64 key of exactly KeySize bytes.
func ParseKey(encoded string) (Key, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(raw) != KeySize {
		return Key{}, ErrInvalidKey
	}
	var key Key
	copy(key.raw[:], raw)
	return key, nil
}

// String never prints the key.
func (Key) String() string { return "[REDACTED]" }

// GoString never prints the key.
func (Key) GoString() string { return "backup.Key([REDACTED])" }

// Format never prints the key, whatever the verb, so %d or %x cannot reveal
// its bytes either.
func (Key) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "[REDACTED]") }

func (k Key) aead() cipher.AEAD {
	block, err := aes.NewCipher(k.raw[:])
	if err != nil {
		panic(err) // unreachable: the key length is fixed
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		panic(err) // unreachable: standard nonce and tag sizes
	}
	return aead
}

// Seal returns a writer that encrypts and authenticates everything written to
// it into w, in records of ChunkSize plaintext bytes. The label (the file name)
// is authenticated, so a sealed file cannot be passed off as another. Close
// writes the final record; without it the output never unseals.
//
// Each record nonce is a random per-file prefix and the record counter, and the
// additional data binds the label, the prefix, the counter and whether the
// record is final, so reordered, dropped, truncated or extended output fails.
func Seal(w io.Writer, key Key, label string) (io.WriteCloser, error) {
	var prefix [prefixSize]byte
	if _, err := rand.Read(prefix[:]); err != nil {
		return nil, fmt.Errorf("backup: nonce: %w", err)
	}
	if _, err := io.WriteString(w, magic); err != nil {
		return nil, err
	}
	if _, err := w.Write(prefix[:]); err != nil {
		return nil, err
	}
	return &sealer{w: w, aead: key.aead(), label: label, prefix: prefix, buf: make([]byte, 0, ChunkSize)}, nil
}

type sealer struct {
	w       io.Writer
	aead    cipher.AEAD
	label   string
	prefix  [prefixSize]byte
	counter uint32
	buf     []byte
	out     []byte
	err     error
	closed  bool
}

func (s *sealer) Write(p []byte) (int, error) {
	if s.closed {
		return 0, errors.New("backup: write after close")
	}
	written := 0
	for len(p) > 0 {
		if s.err != nil {
			return written, s.err
		}
		n := copy(s.buf[len(s.buf):ChunkSize], p)
		s.buf = s.buf[:len(s.buf)+n]
		p = p[n:]
		written += n
		// A full chunk is flushed only once more data follows, so the final
		// record always carries the last bytes, possibly a full chunk.
		if len(s.buf) == ChunkSize && len(p) > 0 {
			s.err = s.flush(flagMore)
		}
	}
	return written, s.err
}

func (s *sealer) Close() error {
	if s.closed {
		return s.err
	}
	s.closed = true
	if s.err == nil {
		s.err = s.flush(flagFinal)
	}
	return s.err
}

func (s *sealer) flush(flag byte) error {
	if s.counter == math.MaxUint32 {
		return errors.New("backup: sealed file too large")
	}
	nonce, aad := recordContext(s.label, s.prefix, s.counter, flag)
	s.out = s.aead.Seal(s.out[:0], nonce, s.buf, aad)
	var head [5]byte
	head[0] = flag
	binary.BigEndian.PutUint32(head[1:], uint32(len(s.out)))
	if _, err := s.w.Write(head[:]); err != nil {
		return err
	}
	if _, err := s.w.Write(s.out); err != nil {
		return err
	}
	s.counter++
	s.buf = s.buf[:0]
	return nil
}

func recordContext(label string, prefix [prefixSize]byte, counter uint32, flag byte) ([]byte, []byte) {
	nonce := make([]byte, 0, prefixSize+4)
	nonce = append(nonce, prefix[:]...)
	nonce = binary.BigEndian.AppendUint32(nonce, counter)
	aad := make([]byte, 0, len(magic)+len(nonce)+1+len(label))
	aad = append(aad, magic...)
	aad = append(aad, nonce...)
	aad = append(aad, flag)
	aad = append(aad, label...)
	return nonce, aad
}

// Unseal returns a reader of the plaintext sealed in r under label. Any
// tampering, truncation, trailing data, other key or other label makes a read
// fail with ErrCorrupt; plaintext is only returned after its record verified.
func Unseal(r io.Reader, key Key, label string) (io.Reader, error) {
	header := make([]byte, HeaderSize)
	if _, err := io.ReadFull(r, header); err != nil {
		return nil, ErrCorrupt
	}
	if !bytes.Equal(header[:len(magic)], []byte(magic)) {
		return nil, ErrCorrupt
	}
	u := &unsealer{r: r, aead: key.aead(), label: label}
	copy(u.prefix[:], header[len(magic):])
	return u, nil
}

type unsealer struct {
	r       io.Reader
	aead    cipher.AEAD
	label   string
	prefix  [prefixSize]byte
	counter uint32
	plain   []byte
	sealed  []byte
	final   bool
	err     error
}

func (u *unsealer) Read(p []byte) (int, error) {
	for len(u.plain) == 0 {
		if u.err != nil {
			return 0, u.err
		}
		if u.final {
			u.err = u.expectEOF()
			continue
		}
		u.err = u.next()
	}
	n := copy(p, u.plain)
	u.plain = u.plain[n:]
	return n, nil
}

func (u *unsealer) next() error {
	var head [5]byte
	if _, err := io.ReadFull(u.r, head[:]); err != nil {
		return ErrCorrupt
	}
	flag, size := head[0], binary.BigEndian.Uint32(head[1:])
	if (flag != flagMore && flag != flagFinal) || size < tagSize || size > ChunkSize+tagSize ||
		(flag == flagMore && size != ChunkSize+tagSize) {
		return ErrCorrupt
	}
	if cap(u.sealed) < int(size) {
		u.sealed = make([]byte, size)
	}
	u.sealed = u.sealed[:size]
	if _, err := io.ReadFull(u.r, u.sealed); err != nil {
		return ErrCorrupt
	}
	nonce, aad := recordContext(u.label, u.prefix, u.counter, flag)
	plain, err := u.aead.Open(u.sealed[:0], nonce, u.sealed, aad)
	if err != nil {
		return ErrCorrupt
	}
	u.counter++
	u.plain = plain
	u.final = flag == flagFinal
	return nil
}

func (u *unsealer) expectEOF() error {
	var extra [1]byte
	n, err := u.r.Read(extra[:])
	for n == 0 && err == nil {
		n, err = u.r.Read(extra[:])
	}
	if n > 0 {
		return ErrCorrupt
	}
	if errors.Is(err, io.EOF) {
		return io.EOF
	}
	return ErrCorrupt
}
