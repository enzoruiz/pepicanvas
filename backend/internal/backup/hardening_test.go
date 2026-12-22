package backup_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enzoruiz/pepicanvas/backend/internal/backup"
)

func TestKeyAndRepositoryNeverFormatTheKey(t *testing.T) {
	raw := bytes.Repeat([]byte{0xab}, backup.KeySize)
	key, err := backup.ParseKey(base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	repo, err := backup.OpenRepository(filepath.Join(t.TempDir(), "r"), key)
	if err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%d", "%x", "%X", "%o", "%b"} {
		for name, value := range map[string]any{"key": key, "*repository": repo, "repository": *repo} {
			out := fmt.Sprintf(verb, value)
			for _, leak := range []string{"171 171", "abab", "ABAB", "253 253", "10101011 10101011", "q6ur"} {
				if strings.Contains(out, leak) {
					t.Fatalf("%s formatted with %s = %q leaks key bytes", name, verb, out)
				}
			}
		}
	}
}

func TestOpenNeverReturnsBytesPastTheDeclaredSize(t *testing.T) {
	raw := bytes.Repeat([]byte{0x01}, backup.KeySize)
	key, err := backup.ParseKey(base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "r")
	repo, err := backup.OpenRepository(root, key)
	if err != nil {
		t.Fatal(err)
	}
	id := commitSet(t, repo, t0)

	// Reseal a longer body under the file's own label: only the declared size
	// and digest in the manifest can catch it.
	longer := append([]byte("image"), bytes.Repeat([]byte("X"), 100)...)
	var sealed bytes.Buffer
	w, err := backup.Seal(&sealed, key, id+"/asset-000001")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(longer); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, id, "asset-000001"), sealed.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	r, err := repo.Open(id, "asset-000001")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	got, err := io.ReadAll(r)
	if !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("ReadAll() error = %v, want ErrCorrupt", err)
	}
	if len(got) > len("image") {
		t.Fatalf("ReadAll() returned %d bytes, more than the declared %d", len(got), len("image"))
	}
}
