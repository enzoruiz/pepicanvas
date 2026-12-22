package backup

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// SetFormat is the only set manifest format this package writes and reads.
	SetFormat = 1
	// SetManifestFile is written last; a set without it is never valid.
	SetManifestFile = "set.json"
	// DumpFile holds the sealed pg_dump archive of a set.
	DumpFile = "postgres.dump"
	// IncompleteGrace is how long an uncommitted set is kept, in case its
	// backup is still running.
	IncompleteGrace = 24 * time.Hour

	tempPrefix = ".tmp-"
	idLayout   = "20060102T150405Z"
)

var (
	ErrInvalidSet = errors.New("backup: invalid set")
	ErrIncomplete = errors.New("backup: set is incomplete and was never committed")
	ErrNotFound   = errors.New("backup: set not found")

	setIDPattern    = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{8}$`)
	fileNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// Set is the committed manifest of one backup set.
type Set struct {
	Format      int       `json:"format"`
	ID          string    `json:"id"`
	CreatedAt   time.Time `json:"createdAt"`
	CompletedAt time.Time `json:"completedAt"`
	Contents    Contents  `json:"contents"`
	Files       []File    `json:"files"`
}

// File is one sealed file of a set, described by its plaintext.
type File struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// Contents is what a backup captured at one PostgreSQL snapshot.
type Contents struct {
	SnapshotAt time.Time `json:"snapshotAt"`
	Release    string    `json:"release"`
	PostgreSQL string    `json:"postgresql"`
	Tables     []Table   `json:"tables"`
	Assets     []Asset   `json:"assets"`
}

// Table fingerprints one table at the snapshot: its row count and a digest of
// its rows in a canonical order.
type Table struct {
	Name   string `json:"name"`
	Rows   int64  `json:"rows"`
	Digest string `json:"digest"`
}

// Asset is one ready asset copied into the set file File.
type Asset struct {
	TenantID   string `json:"tenantId"`
	CanvasID   string `json:"canvasId"`
	AssetID    string `json:"assetId"`
	Kind       string `json:"kind"`
	StorageKey string `json:"storageKey"`
	Bytes      int64  `json:"bytes"`
	File       string `json:"file"`
}

// SetInfo is a listed set. Valid reports whether it loads; Committed whether
// it has a set manifest, readable or not.
type SetInfo struct {
	ID        string
	CreatedAt time.Time
	Valid     bool
	Committed bool
}

// Repository stores backup sets under one root directory (mode 0700). Each set
// is <root>/<id>/ (0700) of sealed files (0600). Every file, including the set
// manifest, is encrypted, so the repository holds no plaintext names, keys or
// rows; only the key holder can read it.
type Repository struct {
	root string
	key  Key
}

// Format never prints the key: fmt does not call methods of unexported
// fields, so without it %v of a Repository would print the raw key bytes.
func (r Repository) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "backup.Repository{root: %q, key: [REDACTED]}", r.root)
}

// OpenRepository creates root with mode 0700 when missing and refuses one that
// grants group or other permissions.
func OpenRepository(root string, key Key) (*Repository, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("backup: create repository: %w", err)
	}
	info, err := os.Lstat(root)
	if err != nil {
		return nil, fmt.Errorf("backup: repository: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%w: repository must be a directory without group or other permissions", ErrInvalidSet)
	}
	return &Repository{root: root, key: key}, nil
}

// Begin creates a new uncommitted set. Its ID sorts by creation time.
func (r *Repository) Begin(now time.Time) (*SetWriter, error) {
	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return nil, fmt.Errorf("backup: set id: %w", err)
	}
	created := now.UTC().Truncate(time.Second)
	id := created.Format(idLayout) + "-" + hex.EncodeToString(suffix[:])
	dir := filepath.Join(r.root, id)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, fmt.Errorf("backup: create set: %w", err)
	}
	if err := syncDir(r.root); err != nil {
		return nil, err
	}
	return &SetWriter{repo: r, id: id, dir: dir, created: created, open: map[string]bool{}}, nil
}

// SetWriter writes the files of one set and then commits it.
type SetWriter struct {
	repo    *Repository
	id      string
	dir     string
	created time.Time

	mu    sync.Mutex
	files []File
	open  map[string]bool
	done  bool
}

// ID returns the set identifier.
func (w *SetWriter) ID() string { return w.id }

// Create starts the sealed file name. It becomes part of the set only when its
// writer closes successfully.
func (w *SetWriter) Create(name string) (io.WriteCloser, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done {
		return nil, fmt.Errorf("%w: set already committed or aborted", ErrInvalidSet)
	}
	if !validFileName(name) || w.open[name] || w.has(name) {
		return nil, fmt.Errorf("%w: file name", ErrInvalidSet)
	}
	temp, err := os.CreateTemp(w.dir, tempPrefix+"*")
	if err != nil {
		return nil, fmt.Errorf("backup: create file: %w", err)
	}
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		_ = os.Remove(temp.Name())
		return nil, fmt.Errorf("backup: create file: %w", err)
	}
	sealed, err := Seal(temp, w.repo.key, fileLabel(w.id, name))
	if err != nil {
		_ = temp.Close()
		_ = os.Remove(temp.Name())
		return nil, err
	}
	w.open[name] = true
	return &fileWriter{set: w, name: name, temp: temp, sealed: sealed, hash: sha256.New()}, nil
}

func (w *SetWriter) has(name string) bool {
	return slices.ContainsFunc(w.files, func(f File) bool { return f.Name == name })
}

type fileWriter struct {
	set    *SetWriter
	name   string
	temp   *os.File
	sealed io.WriteCloser
	hash   hash.Hash
	bytes  int64
	closed bool
}

func (f *fileWriter) Write(p []byte) (int, error) {
	n, err := f.sealed.Write(p)
	f.hash.Write(p[:n])
	f.bytes += int64(n)
	return n, err
}

func (f *fileWriter) Close() (err error) {
	if f.closed {
		return errors.New("backup: file already closed")
	}
	f.closed = true
	defer func() {
		f.set.mu.Lock()
		delete(f.set.open, f.name)
		if err == nil {
			f.set.files = append(f.set.files, File{Name: f.name, Bytes: f.bytes, SHA256: hex.EncodeToString(f.hash.Sum(nil))})
		}
		f.set.mu.Unlock()
		if err != nil {
			_ = os.Remove(f.temp.Name())
		}
	}()
	err = f.sealed.Close()
	if err == nil {
		err = f.temp.Sync()
	}
	if closeErr := f.temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("backup: write %s: %w", f.name, err)
	}
	if err = os.Rename(f.temp.Name(), filepath.Join(f.set.dir, f.name)); err != nil {
		return fmt.Errorf("backup: write %s: %w", f.name, err)
	}
	return syncDir(f.set.dir)
}

// Commit writes the set manifest, the last file of a set: only then does the
// set become valid. contents must name only written files, the set must hold
// the dump, and no file may still be open; otherwise nothing is committed.
func (w *SetWriter) Commit(contents Contents, completedAt time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done || len(w.open) > 0 || !w.has(DumpFile) {
		return fmt.Errorf("%w: set is closed, has open files or lacks the dump", ErrInvalidSet)
	}
	used := map[string]bool{DumpFile: true}
	for _, asset := range contents.Assets {
		if asset.File == DumpFile || used[asset.File] || !w.has(asset.File) {
			return fmt.Errorf("%w: asset file", ErrInvalidSet)
		}
		used[asset.File] = true
	}
	if len(used) != len(w.files) {
		return fmt.Errorf("%w: set holds files no asset names", ErrInvalidSet)
	}
	files := slices.Clone(w.files)
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	set := Set{
		Format: SetFormat, ID: w.id, CreatedAt: w.created,
		CompletedAt: completedAt.UTC(), Contents: contents, Files: files,
	}
	data, err := json.Marshal(set)
	if err != nil {
		return fmt.Errorf("backup: encode set: %w", err)
	}
	w.done = true
	if err := w.writeManifest(data); err != nil {
		return err
	}
	return nil
}

func (w *SetWriter) writeManifest(data []byte) (err error) {
	temp, err := os.CreateTemp(w.dir, tempPrefix+"*")
	if err != nil {
		return fmt.Errorf("backup: write manifest: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.Remove(temp.Name())
		}
	}()
	if err = temp.Chmod(0o600); err == nil {
		var sealed io.WriteCloser
		if sealed, err = Seal(temp, w.repo.key, fileLabel(w.id, SetManifestFile)); err == nil {
			if _, err = sealed.Write(data); err == nil {
				err = sealed.Close()
			}
		}
		if err == nil {
			err = temp.Sync()
		}
	}
	if closeErr := temp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("backup: write manifest: %w", err)
	}
	if err = os.Rename(temp.Name(), filepath.Join(w.dir, SetManifestFile)); err != nil {
		return fmt.Errorf("backup: write manifest: %w", err)
	}
	return syncDir(w.dir)
}

// Abort removes an uncommitted set and everything written to it.
func (w *SetWriter) Abort() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done {
		return fmt.Errorf("%w: set already committed or aborted", ErrInvalidSet)
	}
	w.done = true
	if err := os.RemoveAll(w.dir); err != nil {
		return fmt.Errorf("backup: abort set: %w", err)
	}
	return syncDir(w.repo.root)
}

// Load reads and checks a committed set manifest: the set directory and its
// files must be regular, owner-only and exactly the files the manifest lists.
// Load does not read file contents; Verify does.
func (r *Repository) Load(id string) (Set, error) {
	if !setIDPattern.MatchString(id) {
		return Set{}, ErrNotFound
	}
	dir := filepath.Join(r.root, id)
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return Set{}, ErrNotFound
	}
	if err != nil {
		return Set{}, fmt.Errorf("backup: load set: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return Set{}, fmt.Errorf("%w: set directory", ErrCorrupt)
	}
	manifest, err := os.Open(filepath.Join(dir, SetManifestFile))
	if errors.Is(err, fs.ErrNotExist) {
		return Set{}, ErrIncomplete
	}
	if err != nil {
		return Set{}, fmt.Errorf("backup: load set: %w", err)
	}
	defer func() { _ = manifest.Close() }()
	plain, err := Unseal(manifest, r.key, fileLabel(id, SetManifestFile))
	if err != nil {
		return Set{}, err
	}
	data, err := io.ReadAll(plain)
	if err != nil {
		return Set{}, ErrCorrupt
	}
	var set Set
	if err := json.Unmarshal(data, &set); err != nil || set.Format != SetFormat || set.ID != id {
		return Set{}, fmt.Errorf("%w: set manifest", ErrCorrupt)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Set{}, fmt.Errorf("backup: load set: %w", err)
	}
	listed := map[string]bool{SetManifestFile: true}
	for _, file := range set.Files {
		listed[file.Name] = true
	}
	present := 0
	for _, entry := range entries {
		if !listed[entry.Name()] {
			return Set{}, fmt.Errorf("%w: unlisted file", ErrCorrupt)
		}
		info, err := os.Lstat(filepath.Join(dir, entry.Name()))
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
			return Set{}, fmt.Errorf("%w: file is not a regular owner-only file", ErrCorrupt)
		}
		present++
	}
	if present != len(listed) {
		return Set{}, fmt.Errorf("%w: listed file missing", ErrCorrupt)
	}
	return set, nil
}

// Open returns the plaintext of one file of a committed set. Reading it to the
// end fails with ErrCorrupt unless its size and SHA-256 match the manifest.
func (r *Repository) Open(id, name string) (io.ReadCloser, error) {
	set, err := r.Load(id)
	if err != nil {
		return nil, err
	}
	index := slices.IndexFunc(set.Files, func(f File) bool { return f.Name == name })
	if index < 0 {
		return nil, ErrNotFound
	}
	file, err := os.Open(filepath.Join(r.root, id, name))
	if err != nil {
		return nil, fmt.Errorf("backup: open %s: %w", name, err)
	}
	plain, err := Unseal(file, r.key, fileLabel(id, name))
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return &verifiedReader{file: file, plain: plain, want: set.Files[index], hash: sha256.New()}, nil
}

type verifiedReader struct {
	file  *os.File
	plain io.Reader
	want  File
	hash  hash.Hash
	bytes int64
}

func (v *verifiedReader) Read(p []byte) (int, error) {
	n, err := v.plain.Read(p)
	v.hash.Write(p[:n])
	v.bytes += int64(n)
	if v.bytes > v.want.Bytes {
		// Never hand out bytes past the declared size.
		allowed := max(v.want.Bytes-(v.bytes-int64(n)), 0)
		return int(min(int64(n), allowed)), ErrCorrupt
	}
	if errors.Is(err, io.EOF) && (v.bytes != v.want.Bytes || hex.EncodeToString(v.hash.Sum(nil)) != v.want.SHA256) {
		return n, ErrCorrupt
	}
	return n, err
}

func (v *verifiedReader) Close() error { return v.file.Close() }

// Verify loads a set and reads every file to the end, so a set that passes
// Verify restores byte for byte what its backup captured.
func (r *Repository) Verify(id string) error {
	set, err := r.Load(id)
	if err != nil {
		return err
	}
	for _, file := range set.Files {
		reader, err := r.Open(id, file.Name)
		if err != nil {
			return err
		}
		_, err = io.Copy(io.Discard, reader)
		_ = reader.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// List returns every set in ID order. A set is Valid when it loads.
func (r *Repository) List() ([]SetInfo, error) {
	entries, err := os.ReadDir(r.root)
	if err != nil {
		return nil, fmt.Errorf("backup: list sets: %w", err)
	}
	var sets []SetInfo
	for _, entry := range entries {
		id := entry.Name()
		if !setIDPattern.MatchString(id) {
			continue
		}
		created, err := time.Parse(idLayout, strings.SplitN(id, "-", 2)[0])
		if err != nil {
			continue
		}
		_, loadErr := r.Load(id)
		committed := !errors.Is(loadErr, ErrIncomplete) && !errors.Is(loadErr, ErrNotFound)
		sets = append(sets, SetInfo{ID: id, CreatedAt: created, Valid: loadErr == nil, Committed: committed})
	}
	return sets, nil
}

// Latest returns the newest valid set.
func (r *Repository) Latest() (Set, error) {
	sets, err := r.List()
	if err != nil {
		return Set{}, err
	}
	for i := len(sets) - 1; i >= 0; i-- {
		if sets[i].Valid {
			return r.Load(sets[i].ID)
		}
	}
	return Set{}, ErrNotFound
}

// Prune removes valid sets older than retentionDays, always keeping the newest
// valid set, and uncommitted sets older than IncompleteGrace. It never removes
// anything else: a committed set that does not load (another key, tampering)
// is kept for inspection, and when committed sets exist but none loads, Prune
// removes nothing and fails with ErrCorrupt, so a wrong key never prunes.
func (r *Repository) Prune(now time.Time, retentionDays int) (int, error) {
	if retentionDays <= 0 {
		return 0, fmt.Errorf("%w: retention must be at least one day", ErrInvalidSet)
	}
	sets, err := r.List()
	if err != nil {
		return 0, err
	}
	latest, committed := "", false
	for _, set := range sets {
		if set.Valid {
			latest = set.ID
		}
		committed = committed || set.Committed
	}
	if committed && latest == "" {
		return 0, fmt.Errorf("%w: no committed set loads with this key", ErrCorrupt)
	}
	removed := 0
	for _, set := range sets {
		age := now.Sub(set.CreatedAt)
		expired := (set.Valid && set.ID != latest && age > time.Duration(retentionDays)*24*time.Hour) ||
			(!set.Committed && age > IncompleteGrace)
		if !expired {
			continue
		}
		if err := os.RemoveAll(filepath.Join(r.root, set.ID)); err != nil {
			return removed, fmt.Errorf("backup: prune: %w", err)
		}
		removed++
	}
	return removed, syncDir(r.root)
}

// fileLabel binds a sealed file to its set and name, so a file copied from
// another set, even with identical content, never unseals.
func fileLabel(id, name string) string { return id + "/" + name }

func validFileName(name string) bool {
	return fileNamePattern.MatchString(name) && name != SetManifestFile
}

func syncDir(dir string) error {
	file, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("backup: sync %s: %w", filepath.Base(dir), err)
	}
	defer func() { _ = file.Close() }()
	if err := file.Sync(); err != nil {
		return fmt.Errorf("backup: sync %s: %w", filepath.Base(dir), err)
	}
	return nil
}
