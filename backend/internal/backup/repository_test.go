package backup_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/backup"
)

var t0 = time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)

func openRepository(t *testing.T) (*backup.Repository, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "backups")
	repo, err := backup.OpenRepository(root, testKey(t))
	if err != nil {
		t.Fatalf("OpenRepository() error = %v", err)
	}
	return repo, root
}

func writeFile(t *testing.T, set *backup.SetWriter, name string, data []byte) {
	t.Helper()
	w, err := set.Create(name)
	if err != nil {
		t.Fatalf("Create(%q) error = %v", name, err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatalf("Write(%q) error = %v", name, err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close(%q) error = %v", name, err)
	}
}

func contents() backup.Contents {
	return backup.Contents{
		SnapshotAt: t0,
		Release:    "pilot-1",
		PostgreSQL: "17.4",
		Tables:     []backup.Table{{Name: "accounts", Rows: 2, Digest: "d41d8cd98f00b204e9800998ecf8427e"}},
		Assets: []backup.Asset{{
			TenantID: "tenant-a", CanvasID: "canvas-a", AssetID: "asset-1", Kind: "image",
			StorageKey: "media/key-1", Bytes: 5, File: "asset-000001",
		}},
	}
}

func commitSet(t *testing.T, repo *backup.Repository, at time.Time) string {
	t.Helper()
	set, err := repo.Begin(at)
	if err != nil {
		t.Fatalf("Begin() error = %v", err)
	}
	writeFile(t, set, backup.DumpFile, []byte("dump bytes"))
	writeFile(t, set, "asset-000001", []byte("image"))
	if err := set.Commit(contents(), at.Add(time.Minute)); err != nil {
		t.Fatalf("Commit() error = %v", err)
	}
	return set.ID()
}

func readAll(t *testing.T, repo *backup.Repository, id, name string) ([]byte, error) {
	t.Helper()
	r, err := repo.Open(id, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	return io.ReadAll(r)
}

func TestCommittedSetLoadsAndReads(t *testing.T) {
	repo, root := openRepository(t)
	id := commitSet(t, repo, t0)

	set, err := repo.Load(id)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if set.ID != id || !set.CreatedAt.Equal(t0) || !set.CompletedAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("Load() = %+v", set)
	}
	if set.Contents.Release != "pilot-1" || len(set.Contents.Assets) != 1 || len(set.Contents.Tables) != 1 {
		t.Fatalf("Load() contents = %+v", set.Contents)
	}
	names := []string{}
	for _, file := range set.Files {
		names = append(names, file.Name)
	}
	if !slices.Equal(names, []string{"asset-000001", backup.DumpFile}) {
		t.Fatalf("files = %v", names)
	}
	got, err := readAll(t, repo, id, backup.DumpFile)
	if err != nil || string(got) != "dump bytes" {
		t.Fatalf("Open(dump) = %q, %v", got, err)
	}
	if err := repo.Verify(id); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}

	assertMode(t, root, 0o700)
	assertMode(t, filepath.Join(root, id), 0o700)
	entries, err := os.ReadDir(filepath.Join(root, id))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		assertMode(t, filepath.Join(root, id, entry.Name()), 0o600)
		data, err := os.ReadFile(filepath.Join(root, id, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, plain := range []string{"dump bytes", "media/key-1", "tenant-a", "pilot-1"} {
			if strings.Contains(string(data), plain) {
				t.Fatalf("%s stores %q in plaintext", entry.Name(), plain)
			}
		}
	}
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != want {
		t.Fatalf("%s mode = %v, want %v", path, info.Mode().Perm(), want)
	}
}

func TestUncommittedSetIsNeverValidAndKeepsThePrevious(t *testing.T) {
	repo, _ := openRepository(t)
	previous := commitSet(t, repo, t0)

	set, err := repo.Begin(t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, set, backup.DumpFile, []byte("partial"))

	if _, err := repo.Load(set.ID()); !errors.Is(err, backup.ErrIncomplete) {
		t.Fatalf("Load(uncommitted) error = %v, want ErrIncomplete", err)
	}
	latest, err := repo.Latest()
	if err != nil || latest.ID != previous {
		t.Fatalf("Latest() = %q, %v; want %q", latest.ID, err, previous)
	}
	sets, err := repo.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(sets) != 2 || !sets[0].Valid || sets[1].Valid || sets[1].ID != set.ID() {
		t.Fatalf("List() = %+v", sets)
	}

	if err := set.Abort(); err != nil {
		t.Fatalf("Abort() error = %v", err)
	}
	if _, err := repo.Load(set.ID()); !errors.Is(err, backup.ErrNotFound) {
		t.Fatalf("Load(aborted) error = %v, want ErrNotFound", err)
	}
	if err := set.Commit(contents(), t0.Add(2*time.Hour)); err == nil {
		t.Fatal("Commit() after Abort succeeded")
	}
}

func TestCommitRejectsInconsistentContents(t *testing.T) {
	repo, _ := openRepository(t)
	cases := map[string]func(*backup.SetWriter){
		"asset file not written": func(*backup.SetWriter) {},
		"open file": func(set *backup.SetWriter) {
			writeFile(t, set, "asset-000001", []byte("image"))
			if _, err := set.Create("asset-000002"); err != nil {
				t.Fatal(err)
			}
		},
		"no dump": func(set *backup.SetWriter) {
			writeFile(t, set, "asset-000001", []byte("image"))
		},
	}
	for name, prepare := range cases {
		t.Run(name, func(t *testing.T) {
			set, err := repo.Begin(t0)
			if err != nil {
				t.Fatal(err)
			}
			if name != "no dump" {
				writeFile(t, set, backup.DumpFile, []byte("dump"))
			}
			prepare(set)
			if err := set.Commit(contents(), t0.Add(time.Minute)); !errors.Is(err, backup.ErrInvalidSet) {
				t.Fatalf("Commit() error = %v, want ErrInvalidSet", err)
			}
			if _, err := repo.Load(set.ID()); !errors.Is(err, backup.ErrIncomplete) {
				t.Fatalf("Load() error = %v, want ErrIncomplete", err)
			}
		})
	}
}

func TestCreateRejectsUnsafeNames(t *testing.T) {
	repo, _ := openRepository(t)
	set, err := repo.Begin(t0)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "../x", "a/b", ".hidden", backup.SetManifestFile} {
		if _, err := set.Create(name); !errors.Is(err, backup.ErrInvalidSet) {
			t.Fatalf("Create(%q) error = %v, want ErrInvalidSet", name, err)
		}
	}
	writeFile(t, set, "asset-000001", []byte("x"))
	if _, err := set.Create("asset-000001"); !errors.Is(err, backup.ErrInvalidSet) {
		t.Fatalf("Create(duplicate) error = %v, want ErrInvalidSet", err)
	}
}

func TestVerifyAndLoadRejectTamperedSets(t *testing.T) {
	cases := map[string]func(t *testing.T, root, id, other string){
		"file replaced by another set's file": func(t *testing.T, root, id, other string) {
			data, err := os.ReadFile(filepath.Join(root, other, backup.DumpFile))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, id, backup.DumpFile), data, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"file removed": func(t *testing.T, root, id, _ string) {
			if err := os.Remove(filepath.Join(root, id, "asset-000001")); err != nil {
				t.Fatal(err)
			}
		},
		"file truncated": func(t *testing.T, root, id, _ string) {
			if err := os.Truncate(filepath.Join(root, id, "asset-000001"), 10); err != nil {
				t.Fatal(err)
			}
		},
		"unlisted file": func(t *testing.T, root, id, _ string) {
			if err := os.WriteFile(filepath.Join(root, id, "extra"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"group readable file": func(t *testing.T, root, id, _ string) {
			if err := os.Chmod(filepath.Join(root, id, backup.DumpFile), 0o640); err != nil {
				t.Fatal(err)
			}
		},
		"manifest of another set": func(t *testing.T, root, id, other string) {
			data, err := os.ReadFile(filepath.Join(root, other, backup.SetManifestFile))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, id, backup.SetManifestFile), data, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"symlinked set": func(t *testing.T, root, id, other string) {
			if err := os.RemoveAll(filepath.Join(root, id)); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(root, other), filepath.Join(root, id)); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, tamper := range cases {
		t.Run(name, func(t *testing.T) {
			repo, root := openRepository(t)
			other := commitSet(t, repo, t0)
			id := commitSet(t, repo, t0.Add(time.Hour))
			tamper(t, root, id, other)
			_, loadErr := repo.Load(id)
			verifyErr := repo.Verify(id)
			if !errors.Is(loadErr, backup.ErrCorrupt) && !errors.Is(verifyErr, backup.ErrCorrupt) {
				t.Fatalf("Load() = %v, Verify() = %v; want ErrCorrupt", loadErr, verifyErr)
			}
			if verifyErr == nil {
				t.Fatal("Verify() accepted a tampered set")
			}
		})
	}
}

func TestPruneKeepsTheLatestValidSet(t *testing.T) {
	repo, _ := openRepository(t)
	oldest := commitSet(t, repo, t0)
	older := commitSet(t, repo, t0.Add(24*time.Hour))
	staleIncomplete, err := repo.Begin(t0.Add(25 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	now := t0.Add(60 * 24 * time.Hour)
	freshIncomplete, err := repo.Begin(now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}

	removed, err := repo.Prune(now, 14)
	if err != nil {
		t.Fatalf("Prune() error = %v", err)
	}
	if removed != 2 {
		t.Fatalf("Prune() removed = %d, want 2", removed)
	}
	sets, err := repo.List()
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, set := range sets {
		ids = append(ids, set.ID)
	}
	if !slices.Equal(ids, []string{older, freshIncomplete.ID()}) {
		t.Fatalf("after Prune: %v, want [%s %s] (oldest %s, stale %s removed)",
			ids, older, freshIncomplete.ID(), oldest, staleIncomplete.ID())
	}
	if _, err := repo.Prune(now, 0); !errors.Is(err, backup.ErrInvalidSet) {
		t.Fatalf("Prune(retention 0) error = %v, want ErrInvalidSet", err)
	}
}

func TestPruneNeverRemovesSetsItCannotRead(t *testing.T) {
	repo, root := openRepository(t)
	first := commitSet(t, repo, t0)
	second := commitSet(t, repo, t0.Add(24*time.Hour))
	now := t0.Add(60 * 24 * time.Hour)

	wrongKey, err := backup.OpenRepository(root, testKey(t))
	if err != nil {
		t.Fatal(err)
	}
	if removed, err := wrongKey.Prune(now, 14); !errors.Is(err, backup.ErrCorrupt) || removed != 0 {
		t.Fatalf("Prune(wrong key) = %d, %v; want 0, ErrCorrupt", removed, err)
	}

	tampered := commitSet(t, repo, t0.Add(48*time.Hour))
	if err := os.Truncate(filepath.Join(root, tampered, backup.SetManifestFile), 10); err != nil {
		t.Fatal(err)
	}
	removed, err := repo.Prune(now, 14)
	if err != nil || removed != 1 {
		t.Fatalf("Prune() = %d, %v; want 1, nil", removed, err)
	}
	sets, err := repo.List()
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, set := range sets {
		ids = append(ids, set.ID)
	}
	if !slices.Equal(ids, []string{second, tampered}) {
		t.Fatalf("after Prune: %v, want [%s %s] (only %s removed)", ids, second, tampered, first)
	}
}
