package backup_test

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"testing"

	"github.com/enzoruiz/pepicanvas/backend/internal/backup"
)

func testKey(t *testing.T) backup.Key {
	t.Helper()
	var raw [backup.KeySize]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatal(err)
	}
	key, err := backup.ParseKey(base64.StdEncoding.EncodeToString(raw[:]))
	if err != nil {
		t.Fatalf("ParseKey() error = %v", err)
	}
	return key
}

func seal(t *testing.T, key backup.Key, label string, plain []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w, err := backup.Seal(&out, key, label)
	if err != nil {
		t.Fatalf("Seal() error = %v", err)
	}
	if _, err := w.Write(plain); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	return out.Bytes()
}

func unseal(key backup.Key, label string, sealed []byte) ([]byte, error) {
	r, err := backup.Unseal(bytes.NewReader(sealed), key, label)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	data := make([]byte, n)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestSealRoundTripsEverySize(t *testing.T) {
	key := testKey(t)
	for _, size := range []int{0, 1, backup.ChunkSize - 1, backup.ChunkSize, backup.ChunkSize + 1, 3 * backup.ChunkSize} {
		plain := randomBytes(t, size)
		sealed := seal(t, key, "postgres.dump", plain)
		if size > 16 && bytes.Contains(sealed, plain[:16]) {
			t.Fatalf("size %d: sealed output contains plaintext", size)
		}
		got, err := unseal(key, "postgres.dump", sealed)
		if err != nil {
			t.Fatalf("size %d: Unseal() error = %v", size, err)
		}
		if !bytes.Equal(got, plain) {
			t.Fatalf("size %d: round trip differs", size)
		}
	}
}

func TestSealIsRandomized(t *testing.T) {
	key := testKey(t)
	plain := []byte("same plaintext")
	if bytes.Equal(seal(t, key, "a", plain), seal(t, key, "a", plain)) {
		t.Fatal("two seals of the same plaintext are identical")
	}
}

func TestUnsealRejectsTampering(t *testing.T) {
	key := testKey(t)
	plain := randomBytes(t, 2*backup.ChunkSize+10)
	sealed := seal(t, key, "asset-000001", plain)
	record := backup.ChunkSize + backup.RecordOverhead
	header := backup.HeaderSize

	flipped := bytes.Clone(sealed)
	flipped[len(flipped)/2] ^= 1
	swapped := bytes.Clone(sealed)
	copy(swapped[header:header+record], sealed[header+record:header+2*record])
	copy(swapped[header+record:header+2*record], sealed[header:header+record])

	cases := map[string]struct {
		key   backup.Key
		label string
		data  []byte
	}{
		"wrong key":         {key: testKey(t), label: "asset-000001", data: sealed},
		"wrong label":       {key: key, label: "asset-000002", data: sealed},
		"flipped byte":      {key: key, label: "asset-000001", data: flipped},
		"swapped chunks":    {key: key, label: "asset-000001", data: swapped},
		"final dropped":     {key: key, label: "asset-000001", data: sealed[:header+2*record]},
		"cut mid record":    {key: key, label: "asset-000001", data: sealed[:len(sealed)-3]},
		"header only":       {key: key, label: "asset-000001", data: sealed[:header]},
		"empty":             {key: key, label: "asset-000001", data: nil},
		"trailing data":     {key: key, label: "asset-000001", data: append(bytes.Clone(sealed), 0)},
		"bad magic":         {key: key, label: "asset-000001", data: append([]byte("XXXXXX"), sealed[6:]...)},
		"another file body": {key: key, label: "asset-000001", data: seal(t, key, "asset-000002", plain)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := unseal(tc.key, tc.label, tc.data); !errors.Is(err, backup.ErrCorrupt) {
				t.Fatalf("Unseal() error = %v, want ErrCorrupt", err)
			}
		})
	}
}

func TestParseKeyRequiresThirtyTwoBase64Bytes(t *testing.T) {
	for name, value := range map[string]string{
		"empty":      "",
		"short":      base64.StdEncoding.EncodeToString(make([]byte, 31)),
		"long":       base64.StdEncoding.EncodeToString(make([]byte, 33)),
		"not base64": "!!!!",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := backup.ParseKey(value); !errors.Is(err, backup.ErrInvalidKey) {
				t.Fatalf("ParseKey() error = %v, want ErrInvalidKey", err)
			}
		})
	}
}
