package backup_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/backup"
	"github.com/enzoruiz/pepicanvas/backend/internal/media"
)

var errBoom = errors.New("boom")

// Fixture identifiers of two tenants; none of them may reach a restore report.
var (
	fixtureAssets = []backup.Asset{
		{TenantID: "tenant-alpha", CanvasID: "canvas-alpha", AssetID: "asset-alpha-1", Kind: "image", StorageKey: "objects/k-alpha-1", Bytes: 11},
		{TenantID: "tenant-bravo", CanvasID: "canvas-bravo", AssetID: "asset-bravo-1", Kind: "image", StorageKey: "objects/k-bravo-1", Bytes: 10},
	}
	fixtureBytes = map[string][]byte{
		"objects/k-alpha-1": []byte("alpha-image"),
		"objects/k-bravo-1": []byte("bravo-png!"),
	}
	fixtureTables = []backup.Table{
		{Name: "accounts", Rows: 2, Digest: "aa11"},
		{Name: "canvases", Rows: 2, Digest: "bb22"},
		{Name: "outbox", Rows: 3, Digest: "cc33"},
	}
	fixtureDump = []byte("pg_dump custom archive")
)

// clock returns each instant in turn and fails the test when it runs out.
func clock(t *testing.T, instants ...time.Time) func() time.Time {
	t.Helper()
	return func() time.Time {
		if len(instants) == 0 {
			t.Fatal("clock called more often than expected")
		}
		next := instants[0]
		instants = instants[1:]
		return next
	}
}

type fakeSnapshot struct {
	version   string
	tables    []backup.Table
	assets    []backup.Asset
	tablesErr error
	closed    bool
}

func (s *fakeSnapshot) ID() string            { return "00000003-0000001B-1" }
func (s *fakeSnapshot) TakenAt() time.Time    { return t0 }
func (s *fakeSnapshot) ServerVersion() string { return s.version }
func (s *fakeSnapshot) Close() error          { s.closed = true; return nil }
func (s *fakeSnapshot) ReadyAssets(context.Context) ([]backup.Asset, error) {
	return slices.Clone(s.assets), nil
}
func (s *fakeSnapshot) Tables(context.Context) ([]backup.Table, error) {
	return slices.Clone(s.tables), s.tablesErr
}

type fakeSource struct{ snapshot *fakeSnapshot }

func (s fakeSource) OpenSnapshot(context.Context) (backup.Snapshot, error) { return s.snapshot, nil }

type fakeDumper struct {
	data       []byte
	err        error
	snapshotID string
}

func (d *fakeDumper) Dump(_ context.Context, snapshotID string, w io.Writer) error {
	d.snapshotID = snapshotID
	if _, err := w.Write(d.data); err != nil {
		return err
	}
	return d.err
}

type fakeReader struct {
	data    map[string][]byte
	openErr error
}

func (r fakeReader) Open(_ context.Context, key string) (io.ReadCloser, error) {
	if r.openErr != nil {
		return nil, r.openErr
	}
	data, ok := r.data[key]
	if !ok {
		return nil, media.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

type createFixture struct {
	repo     *backup.Repository
	root     string
	snapshot *fakeSnapshot
	dumper   *fakeDumper
	reader   fakeReader
}

func newCreateFixture(t *testing.T) *createFixture {
	t.Helper()
	repo, root := openRepository(t)
	data := map[string][]byte{}
	for key, value := range fixtureBytes {
		data[key] = slices.Clone(value)
	}
	return &createFixture{
		repo: repo, root: root,
		snapshot: &fakeSnapshot{version: "17.4 (Debian 17.4-1.pgdg120+2)", tables: fixtureTables, assets: fixtureAssets},
		dumper:   &fakeDumper{data: fixtureDump},
		reader:   fakeReader{data: data},
	}
}

func (f *createFixture) config(now func() time.Time) backup.CreateConfig {
	return backup.CreateConfig{
		Repository: f.repo, Source: fakeSource{f.snapshot}, Dumper: f.dumper, Objects: f.reader,
		Release: "pilot-1", PostgreSQL: "17.4", Now: now,
	}
}

func (f *createFixture) create(t *testing.T, at time.Time) (backup.Set, error) {
	t.Helper()
	f.snapshot.closed = false
	return backup.Create(context.Background(), f.config(clock(t, at, at.Add(time.Minute))))
}

func TestCreateCopiesDumpAndReadyAssetsAtOneSnapshot(t *testing.T) {
	f := newCreateFixture(t)
	set, err := f.create(t, t0.Add(time.Second))
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	latest, err := f.repo.Latest()
	if err != nil || latest.ID != set.ID {
		t.Fatalf("Latest() = %s, %v; want %s", latest.ID, err, set.ID)
	}
	if !f.snapshot.closed {
		t.Fatal("snapshot not closed")
	}
	if f.dumper.snapshotID != "00000003-0000001B-1" {
		t.Fatalf("dump snapshot = %q", f.dumper.snapshotID)
	}
	contents := latest.Contents
	if !contents.SnapshotAt.Equal(t0) || contents.Release != "pilot-1" || contents.PostgreSQL != "17.4" {
		t.Fatalf("contents = %+v", contents)
	}
	if !slices.Equal(contents.Tables, fixtureTables) {
		t.Fatalf("tables = %+v", contents.Tables)
	}
	if len(contents.Assets) != len(fixtureAssets) {
		t.Fatalf("assets = %+v", contents.Assets)
	}
	for i, asset := range contents.Assets {
		want := fixtureAssets[i]
		want.File = fmt.Sprintf("asset-%06d", i+1)
		if asset != want {
			t.Fatalf("asset %d = %+v, want %+v", i, asset, want)
		}
		got, err := readAll(t, f.repo, set.ID, asset.File)
		if err != nil || !bytes.Equal(got, fixtureBytes[asset.StorageKey]) {
			t.Fatalf("asset %d bytes = %q, %v", i, got, err)
		}
	}
	got, err := readAll(t, f.repo, set.ID, backup.DumpFile)
	if err != nil || !bytes.Equal(got, fixtureDump) {
		t.Fatalf("dump = %q, %v", got, err)
	}
	if err := f.repo.Verify(set.ID); err != nil {
		t.Fatalf("Verify() error = %v", err)
	}
}

func TestCreateFailureAbortsTheSetAndKeepsThePrevious(t *testing.T) {
	cases := map[string]func(*createFixture){
		"server version is not the pin":       func(f *createFixture) { f.snapshot.version = "17.5" },
		"server version only shares a prefix": func(f *createFixture) { f.snapshot.version = "17.40" },
		"dump fails":                          func(f *createFixture) { f.dumper.err = errBoom },
		"tables fail":                         func(f *createFixture) { f.snapshot.tablesErr = errBoom },
		"asset open fails":                    func(f *createFixture) { f.reader.openErr = errBoom },
		"asset copy is short": func(f *createFixture) {
			f.reader.data["objects/k-bravo-1"] = []byte("bravo")
		},
		"asset copy is long": func(f *createFixture) {
			f.reader.data["objects/k-bravo-1"] = []byte("bravo-png!-extra")
		},
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			f := newCreateFixture(t)
			previous, err := f.create(t, t0.Add(time.Second))
			if err != nil {
				t.Fatalf("first Create() error = %v", err)
			}
			breakIt(f)
			if _, err := f.create(t, t0.Add(time.Hour)); err == nil {
				t.Fatal("Create() error = nil")
			}
			if !f.snapshot.closed {
				t.Fatal("snapshot not closed")
			}
			sets, err := f.repo.List()
			if err != nil || len(sets) != 1 || sets[0].ID != previous.ID || !sets[0].Valid {
				t.Fatalf("List() = %+v, %v", sets, err)
			}
			entries, err := os.ReadDir(f.root)
			if err != nil || len(entries) != 1 {
				t.Fatalf("repository holds %d entries, %v", len(entries), err)
			}
			latest, err := f.repo.Latest()
			if err != nil || latest.ID != previous.ID {
				t.Fatalf("Latest() = %s, %v", latest.ID, err)
			}
		})
	}
}

type storedObject struct {
	owner media.Owner
	data  []byte
}

// fakeStore is the target bucket; calls is shared with fakeTarget so tests
// can assert the order of every stage.
type fakeStore struct {
	calls     *[]string
	objects   map[string]storedObject
	putErr    error
	statOwner map[string]media.Owner
}

func (s *fakeStore) Put(_ context.Context, key string, owner media.Owner, body io.Reader, size int64) error {
	*s.calls = append(*s.calls, "put")
	if s.putErr != nil {
		return s.putErr
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if int64(len(data)) != size {
		return fmt.Errorf("size %d, body %d", size, len(data))
	}
	s.objects[key] = storedObject{owner: owner, data: data}
	return nil
}

func (s *fakeStore) Open(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("unexpected Open")
}

func (s *fakeStore) Delete(_ context.Context, key string) error {
	delete(s.objects, key)
	return nil
}

func (s *fakeStore) Stat(_ context.Context, key string) (media.Object, error) {
	*s.calls = append(*s.calls, "stat")
	object, ok := s.objects[key]
	if !ok {
		return media.Object{}, media.ErrNotFound
	}
	owner := object.owner
	if override, ok := s.statOwner[key]; ok {
		owner = override
	}
	return media.Object{Key: key, Owner: owner, Owned: true}, nil
}

func (s *fakeStore) List(_ context.Context, after string, limit int) ([]media.Object, error) {
	*s.calls = append(*s.calls, "list")
	keys := []string{}
	for key := range s.objects {
		if key > after {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	objects := []media.Object{}
	for _, key := range keys[:min(limit, len(keys))] {
		objects = append(objects, media.Object{Key: key})
	}
	return objects, nil
}

type fakeTarget struct {
	calls        *[]string
	emptyErr     error
	restored     []byte
	restoreErr   error
	fingerprints []backup.Table
	migrateErr   error
	checks       []backup.Check
	ready        []backup.Asset
	pending      int64
}

func (t *fakeTarget) log(call string) { *t.calls = append(*t.calls, call) }

func (t *fakeTarget) CheckEmpty(context.Context) error { t.log("check-empty"); return t.emptyErr }
func (t *fakeTarget) Restore(_ context.Context, r io.Reader) error {
	t.log("restore")
	if t.restoreErr != nil {
		return t.restoreErr
	}
	data, err := io.ReadAll(r)
	t.restored = data
	return err
}
func (t *fakeTarget) Fingerprints(context.Context) ([]backup.Table, error) {
	t.log("fingerprints")
	return slices.Clone(t.fingerprints), nil
}
func (t *fakeTarget) Migrate(context.Context) error { t.log("migrate"); return t.migrateErr }
func (t *fakeTarget) Integrity(context.Context) ([]backup.Check, error) {
	t.log("integrity")
	return slices.Clone(t.checks), nil
}
func (t *fakeTarget) PendingOutbox(context.Context) (int64, error) {
	t.log("pending-outbox")
	return t.pending, nil
}
func (t *fakeTarget) ReadyAssets(context.Context) ([]backup.Asset, error) {
	t.log("ready-assets")
	return slices.Clone(t.ready), nil
}

type artifact struct {
	name, kind string
	data       []byte
}

type fakeEvidence struct {
	artifacts   []artifact
	result      string
	completedAt time.Time
}

func (e *fakeEvidence) Add(name, kind string, data []byte) error {
	e.artifacts = append(e.artifacts, artifact{name: name, kind: kind, data: slices.Clone(data)})
	return nil
}

func (e *fakeEvidence) Complete(result string, completedAt time.Time) error {
	e.result, e.completedAt = result, completedAt
	return nil
}

type restoreFixture struct {
	root      string
	calls     []string
	config    backup.RestoreConfig
	target    *fakeTarget
	store     *fakeStore
	evidence  *fakeEvidence
	reconcile media.Report
	onRun     func()
}

var (
	restoreStart  = t0.Add(90 * time.Minute)
	restoreFinish = restoreStart.Add(45 * time.Second)
)

func newRestoreFixture(t *testing.T) *restoreFixture {
	t.Helper()
	c := newCreateFixture(t)
	set, err := c.create(t, t0.Add(time.Second))
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	f := &restoreFixture{root: c.root, evidence: &fakeEvidence{}, reconcile: media.Report{Complete: true, Claimed: 0}}
	f.target = &fakeTarget{
		calls: &f.calls, fingerprints: slices.Clone(fixtureTables), ready: slices.Clone(fixtureAssets), pending: 3,
		checks: []backup.Check{{Name: "usage_used_matches_ready"}, {Name: "reference_targets_ready"}},
	}
	f.store = &fakeStore{calls: &f.calls, objects: map[string]storedObject{}}
	f.config = backup.RestoreConfig{
		Repository: c.repo, SetID: set.ID, Target: f.target, Objects: f.store, Evidence: f.evidence,
		Reconcile: func(context.Context) (media.Report, error) {
			f.calls = append(f.calls, "reconcile")
			if f.onRun != nil {
				f.onRun()
			}
			return f.reconcile, nil
		},
		Now: clock(t, restoreStart, restoreFinish), RetentionDays: 30,
		MaxRPO: 24 * time.Hour, MaxRTO: 4 * time.Hour,
	}
	return f
}

func (f *restoreFixture) run(t *testing.T) backup.Report {
	t.Helper()
	report, err := backup.Restore(context.Background(), f.config)
	if err != nil {
		t.Fatalf("Restore() error = %v", err)
	}
	if len(f.evidence.artifacts) != 1 {
		t.Fatalf("evidence artifacts = %d, want 1", len(f.evidence.artifacts))
	}
	got := f.evidence.artifacts[0]
	if got.name != "restore-report.json" || got.kind != "restore-report" {
		t.Fatalf("artifact = %s (%s)", got.name, got.kind)
	}
	if f.evidence.result != report.Result || !f.evidence.completedAt.Equal(restoreFinish) {
		t.Fatalf("Complete(%q, %v), report result %q", f.evidence.result, f.evidence.completedAt, report.Result)
	}
	var decoded backup.Report
	if err := json.Unmarshal(got.data, &decoded); err != nil {
		t.Fatalf("report JSON: %v", err)
	}
	if !jsonEqual(t, decoded, report) {
		t.Fatalf("artifact report = %s, returned %+v", got.data, report)
	}
	for _, asset := range fixtureAssets {
		for _, id := range []string{asset.TenantID, asset.CanvasID, asset.AssetID, asset.StorageKey, "k-alpha", "k-bravo"} {
			if strings.Contains(string(got.data), id) {
				t.Fatalf("report names %q: %s", id, got.data)
			}
		}
	}
	return report
}

func jsonEqual(t *testing.T, a, b backup.Report) bool {
	t.Helper()
	left, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	right, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Equal(left, right)
}

func TestRestorePassesWhenEveryStageHolds(t *testing.T) {
	f := newRestoreFixture(t)
	f.reconcile = media.Report{Complete: true, Claimed: 1, Young: 2, CorrelationID: "corr-should-not-leak"}
	report := f.run(t)

	if report.Result != "PASS" || len(report.Problems) != 0 {
		t.Fatalf("Restore() = %s %v", report.Result, report.Problems)
	}
	wantCalls := []string{
		"check-empty", "list", "put", "put", "restore", "fingerprints", "migrate", "integrity",
		"ready-assets", "stat", "stat", "reconcile", "stat", "stat", "pending-outbox",
	}
	if !slices.Equal(f.calls, wantCalls) {
		t.Fatalf("calls = %v\nwant %v", f.calls, wantCalls)
	}
	if !bytes.Equal(f.target.restored, fixtureDump) {
		t.Fatalf("restored dump = %q", f.target.restored)
	}
	for _, asset := range fixtureAssets {
		object, ok := f.store.objects[asset.StorageKey]
		wantOwner := media.Owner{Key: media.CanvasKey{TenantID: asset.TenantID, CanvasID: asset.CanvasID}, AssetID: asset.AssetID}
		if !ok || object.owner != wantOwner || !bytes.Equal(object.data, fixtureBytes[asset.StorageKey]) {
			t.Fatalf("object %s = %+v, %v", asset.StorageKey, object, ok)
		}
	}
	if report.RPOSeconds != 90*60 || report.RTOSeconds != 45 {
		t.Fatalf("RPO/RTO = %d/%d", report.RPOSeconds, report.RTOSeconds)
	}
	if report.SetID != f.config.SetID || !report.SnapshotAt.Equal(t0) ||
		!report.StartedAt.Equal(restoreStart) || !report.FinishedAt.Equal(restoreFinish) {
		t.Fatalf("report instants = %+v", report)
	}
	wantTables := []backup.TableResult{
		{Name: "accounts", Rows: 2, Match: true}, {Name: "canvases", Rows: 2, Match: true}, {Name: "outbox", Rows: 3, Match: true},
	}
	if !slices.Equal(report.Tables, wantTables) {
		t.Fatalf("tables = %+v", report.Tables)
	}
	if !slices.Equal(report.Checks, f.target.checks) || report.Assets != 2 || report.AssetBytes != 21 || report.PendingOutbox != 3 {
		t.Fatalf("report = %+v", report)
	}
	wantReconcile := backup.Reconciliation{Complete: true, Claimed: 1, Young: 2}
	if report.Reconciliation != wantReconcile {
		t.Fatalf("reconciliation = %+v", report.Reconciliation)
	}
	if report.Access != "owner-only" || report.Encryption != "aes-256-gcm" || report.RetentionDays != 30 ||
		report.MaxRPOSeconds != 24*60*60 || report.MaxRTOSeconds != 4*60*60 {
		t.Fatalf("declarations = %+v", report)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(f.evidence.artifacts[0].data, &fields); err != nil {
		t.Fatal(err)
	}
	keys := []string{}
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	wantKeys := []string{
		"access", "assetBytes", "assets", "checks", "encryption", "finishedAt", "maxRpoSeconds", "maxRtoSeconds",
		"pendingOutbox", "problems", "reconciliation", "result", "retentionDays", "rpoSeconds", "rtoSeconds",
		"setId", "snapshotAt", "startedAt", "tables",
	}
	if !slices.Equal(keys, wantKeys) {
		t.Fatalf("report fields = %v", keys)
	}
	if strings.Contains(string(f.evidence.artifacts[0].data), "corr-should-not-leak") {
		t.Fatal("report names the reconciliation correlation")
	}
}

func TestRestoreFailureIsInconclusiveAndStopsAtTheStage(t *testing.T) {
	cases := []struct {
		name     string
		breakIt  func(*restoreFixture)
		problems []string
		// lastCall is the last call made; nothing after it may run.
		lastCall string
	}{
		{"corrupt set", func(f *restoreFixture) {
			path := filepath.Join(f.root, f.config.SetID, backup.DumpFile)
			file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
			if err == nil {
				_, err = file.Write([]byte("x"))
				err = errors.Join(err, file.Close())
			}
			if err != nil {
				panic(err)
			}
		}, []string{"backup_unverifiable"}, ""},
		{"target database not empty", func(f *restoreFixture) {
			f.target.emptyErr = backup.ErrTargetNotEmpty
		}, []string{"target_not_clean"}, "check-empty"},
		{"target bucket not empty", func(f *restoreFixture) {
			f.store.objects["objects/left-over"] = storedObject{data: []byte("x")}
		}, []string{"target_not_clean"}, "list"},
		{"asset put fails", func(f *restoreFixture) { f.store.putErr = errBoom }, []string{"asset_restore_failed"}, "put"},
		{"pg_restore fails", func(f *restoreFixture) { f.target.restoreErr = errBoom }, []string{"postgres_restore_failed"}, "restore"},
		{"table fingerprints differ", func(f *restoreFixture) {
			f.target.fingerprints[1].Digest = "other"
			f.target.fingerprints = append(f.target.fingerprints, backup.Table{Name: "extra", Rows: 1, Digest: "dd44"})
		}, []string{"table_mismatch:canvases", "table_mismatch:extra"}, "fingerprints"},
		{"table missing", func(f *restoreFixture) {
			f.target.fingerprints = f.target.fingerprints[:2]
		}, []string{"table_mismatch:outbox"}, "fingerprints"},
		{"migrate fails", func(f *restoreFixture) { f.target.migrateErr = errBoom }, []string{"migrate_failed"}, "migrate"},
		{"integrity violated", func(f *restoreFixture) {
			f.target.checks[1].Violations = 2
		}, []string{"integrity:reference_targets_ready"}, "integrity"},
		{"ready asset row missing", func(f *restoreFixture) {
			f.target.ready = f.target.ready[:1]
		}, []string{"ready_asset_mismatch"}, "ready-assets"},
		{"ready object has another owner", func(f *restoreFixture) {
			f.store.statOwner = map[string]media.Owner{"objects/k-alpha-1": {
				Key: media.CanvasKey{TenantID: "tenant-bravo", CanvasID: "canvas-bravo"}, AssetID: "asset-alpha-1",
			}}
		}, []string{"ready_asset_mismatch"}, "stat"},
		{"reconcile reports missing ready", func(f *restoreFixture) {
			f.reconcile = media.Report{Complete: true, MissingReady: 1}
		}, []string{"reconcile_not_converged"}, "reconcile"},
		{"reconcile deleted an orphan", func(f *restoreFixture) {
			f.reconcile = media.Report{Complete: true, OrphansDeleted: 1}
		}, []string{"reconcile_not_converged"}, "reconcile"},
		{"reconcile incomplete", func(f *restoreFixture) {
			f.reconcile = media.Report{Complete: false}
		}, []string{"reconcile_not_converged"}, "reconcile"},
		{"reconcile lost a ready object", func(f *restoreFixture) {
			f.onRun = func() { delete(f.store.objects, "objects/k-alpha-1") }
		}, []string{"ready_asset_lost"}, "stat"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRestoreFixture(t)
			tc.breakIt(f)
			before := len(f.store.objects)
			report := f.run(t)
			if report.Result != "INCONCLUSIVE" || f.evidence.result != "INCONCLUSIVE" {
				t.Fatalf("result = %s, evidence %s", report.Result, f.evidence.result)
			}
			if !slices.Equal(report.Problems, tc.problems) {
				t.Fatalf("problems = %v, want %v", report.Problems, tc.problems)
			}
			last := ""
			if len(f.calls) > 0 {
				last = f.calls[len(f.calls)-1]
			}
			if last != tc.lastCall {
				t.Fatalf("calls = %v, want last %q", f.calls, tc.lastCall)
			}
			if tc.problems[0] == "target_not_clean" {
				if slices.Contains(f.calls, "put") || slices.Contains(f.calls, "restore") || len(f.store.objects) != before {
					t.Fatalf("target written: calls %v, objects %d", f.calls, len(f.store.objects))
				}
			}
			if slices.Contains(f.calls, "pending-outbox") {
				t.Fatal("a failed restore reached the last stage")
			}
		})
	}
}

// The fixture restore observes RPO 90 min and RTO 45 s.
func TestRestoreEnforcesTheDeclaredRPOAndRTO(t *testing.T) {
	const rpo, rto = 90 * time.Minute, 45 * time.Second
	cases := []struct {
		name           string
		maxRPO, maxRTO time.Duration
		breakIt        func(*restoreFixture)
		problems       []string
	}{
		{"exactly at both bounds", rpo, rto, nil, []string{}},
		{"rpo above its bound", rpo - time.Nanosecond, rto, nil, []string{"rpo_exceeded"}},
		{"rto above its bound", rpo, rto - time.Nanosecond, nil, []string{"rto_exceeded"}},
		{"both above their bounds", time.Minute, time.Second, nil, []string{"rpo_exceeded", "rto_exceeded"}},
		{"after a failed stage", time.Minute, time.Second,
			func(f *restoreFixture) { f.target.migrateErr = errBoom },
			[]string{"migrate_failed", "rpo_exceeded", "rto_exceeded"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newRestoreFixture(t)
			f.config.MaxRPO, f.config.MaxRTO = tc.maxRPO, tc.maxRTO
			if tc.breakIt != nil {
				tc.breakIt(f)
			}
			report := f.run(t)
			want := "PASS"
			if len(tc.problems) > 0 {
				want = "INCONCLUSIVE"
			}
			if report.Result != want || f.evidence.result != want || !slices.Equal(report.Problems, tc.problems) {
				t.Fatalf("Restore() = %s %v, evidence %s; want %s %v", report.Result, report.Problems, f.evidence.result, want, tc.problems)
			}
			if report.RPOSeconds != 90*60 || report.RTOSeconds != 45 ||
				report.MaxRPOSeconds != int64(tc.maxRPO/time.Second) || report.MaxRTOSeconds != int64(tc.maxRTO/time.Second) {
				t.Fatalf("report RPO/RTO = %d/%d, bounds %d/%d", report.RPOSeconds, report.RTOSeconds, report.MaxRPOSeconds, report.MaxRTOSeconds)
			}
		})
	}
}

func TestRestoreRequiresPositiveBounds(t *testing.T) {
	cases := map[string]func(*backup.RestoreConfig){
		"rpo zero":     func(c *backup.RestoreConfig) { c.MaxRPO = 0 },
		"rpo negative": func(c *backup.RestoreConfig) { c.MaxRPO = -time.Second },
		"rto zero":     func(c *backup.RestoreConfig) { c.MaxRTO = 0 },
		"rto negative": func(c *backup.RestoreConfig) { c.MaxRTO = -time.Second },
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			f := newRestoreFixture(t)
			breakIt(&f.config)
			if _, err := backup.Restore(context.Background(), f.config); !errors.Is(err, backup.ErrInvalidSet) {
				t.Fatalf("Restore() error = %v, want ErrInvalidSet", err)
			}
			if len(f.calls) != 0 || len(f.evidence.artifacts) != 0 || f.evidence.result != "" {
				t.Fatalf("an invalid config ran: calls %v, evidence %+v", f.calls, f.evidence)
			}
		})
	}
}
