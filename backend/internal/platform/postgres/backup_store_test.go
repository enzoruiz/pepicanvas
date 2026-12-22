package postgres_test

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/enzoruiz/pepicanvas/backend/internal/backup"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres/pgtest"
)

const emptyDigest = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

var integrityNames = []string{
	"usage_used_matches_ready",
	"usage_reserved_matches_pending",
	"reference_targets_ready",
	"outbox_revision_not_ahead",
	"outbox_usage_version_not_ahead",
}

// newDatabase creates an empty database on server and returns a pool and
// URL for it, migrated when migrate is set.
func newDatabase(t *testing.T, server *pgtest.Server, name string, migrate bool) (*pgxpool.Pool, string) {
	t.Helper()
	ctx := context.Background()
	admin, err := postgres.Open(ctx, server.DSN(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer admin.Close()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("CREATE DATABASE %s: %v", name, err)
	}
	target, err := url.Parse(server.DSN(t))
	if err != nil {
		t.Fatal(err)
	}
	target.Path = "/" + name
	pool, err := postgres.Open(ctx, target.String())
	if err != nil {
		t.Fatalf("Open %s: %v", name, err)
	}
	t.Cleanup(pool.Close)
	if migrate {
		if err := postgres.Migrate(ctx, pool); err != nil {
			t.Fatalf("Migrate %s: %v", name, err)
		}
	}
	return pool, target.String()
}

// seedConsistent stores two tenants whose usage, references and outbox agree:
// tenant t1 has two ready assets (300 bytes), one pending (50), one
// quarantined, one reference, and two canvas events plus one usage event of
// which two are unsettled; tenant t2 has one ready asset. Rows are inserted in
// reverse key order to prove that listings sort.
func seedConsistent(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	exec(t, pool, `
INSERT INTO canvases (tenant_id, canvas_id, revision) VALUES ('t2', 'c1', 0), ('t1', 'c1', 2);
INSERT INTO media_usage (tenant_id, canvas_id, used_bytes, reserved_bytes, version) VALUES
  ('t2', 'c1', 10, 0, 0), ('t1', 'c1', 300, 50, 1);
INSERT INTO media_assets (tenant_id, canvas_id, asset_id, state, kind, declared_bytes, storage_key, reserved_at, state_changed_at) VALUES
  ('t2', 'c1', 'b1', 'ready', 'gif', 10, 'media/t2/b1', '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z'),
  ('t1', 'c1', 'a4', 'quarantined', 'image', 70, 'media/t1/a4', '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z'),
  ('t1', 'c1', 'a3', 'pending', NULL, 50, 'media/t1/a3', '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z'),
  ('t1', 'c1', 'a2', 'ready', 'video', 200, 'media/t1/a2', '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z'),
  ('t1', 'c1', 'a1', 'ready', 'image', 100, 'media/t1/a1', '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z');
INSERT INTO media_references (tenant_id, canvas_id, reference_id, asset_id) VALUES ('t1', 'c1', 'r1', 'a1');
INSERT INTO canvas_outbox (tenant_id, canvas_id, revision, operation_id, kind, mutation, object_id, z, created_at, next_attempt_at, settled_at, outcome) VALUES
  ('t1', 'c1', 1, 'op-1', 'create_object', '{}', 'o1', 1, '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z', '2026-11-01T00:00:01Z', 'delivered'),
  ('t1', 'c1', 2, 'op-2', 'create_object', '{}', 'o2', 2, '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z', NULL, NULL),
  ('t1', 'c1', NULL, 'op-3', 'media_usage', '{"version": 1}', '', 0, '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z', NULL, NULL);
`)
}

var seededReady = []backup.Asset{
	{TenantID: "t1", CanvasID: "c1", AssetID: "a1", Kind: "image", StorageKey: "media/t1/a1", Bytes: 100},
	{TenantID: "t1", CanvasID: "c1", AssetID: "a2", Kind: "video", StorageKey: "media/t1/a2", Bytes: 200},
	{TenantID: "t2", CanvasID: "c1", AssetID: "b1", Kind: "gif", StorageKey: "media/t2/b1", Bytes: 10},
}

func tableByName(t *testing.T, tables []backup.Table, name string) backup.Table {
	t.Helper()
	for _, table := range tables {
		if table.Name == name {
			return table
		}
	}
	t.Fatalf("table %s missing from %+v", name, tables)
	return backup.Table{}
}

// TestBackupStore shares one server between its cases; each case works in
// databases of its own.
func TestBackupStore(t *testing.T) {
	server := pgtest.Start(t)
	for name, run := range map[string]func(*testing.T, *pgtest.Server){
		"SnapshotExcludesLaterCommitsAndDumpMatchesItsFingerprints": testSnapshotExcludesLaterCommitsAndDumpMatchesItsFingerprints,
		"FingerprintsDependOnContentNotInsertOrder":                 testFingerprintsDependOnContentNotInsertOrder,
		"ReadyAssetsListsOnlyReadyAssetsInKeyOrder":                 testReadyAssetsListsOnlyReadyAssetsInKeyOrder,
		"CheckEmptyRejectsADatabaseWithRelations":                   testCheckEmptyRejectsADatabaseWithRelations,
		"IntegrityCountsEachInconsistency":                          testIntegrityCountsEachInconsistency,
		"PendingOutboxCountsUnsettledRows":                          testPendingOutboxCountsUnsettledRows,
	} {
		t.Run(name, func(t *testing.T) { run(t, server) })
	}
}

func testSnapshotExcludesLaterCommitsAndDumpMatchesItsFingerprints(t *testing.T, server *pgtest.Server) {
	ctx := context.Background()
	tools := pgtest.ClientTools(t)
	pool, source := newDatabase(t, server, "source", true)
	seedConsistent(t, pool)

	before := time.Now()
	snapshot, err := postgres.OpenSnapshot(ctx, pool)
	if err != nil {
		t.Fatalf("OpenSnapshot: %v", err)
	}
	defer snapshot.Close()
	if snapshot.ID() == "" || snapshot.ServerVersion() != "17.4" {
		t.Fatalf("snapshot ID %q, server version %q; want an ID and 17.4", snapshot.ID(), snapshot.ServerVersion())
	}
	if at := snapshot.TakenAt(); at.Location() != time.UTC || at.Before(before.Add(-time.Minute)) || at.After(time.Now()) {
		t.Fatalf("TakenAt = %v, want a UTC time of the snapshot", at)
	}

	exec(t, pool, `
INSERT INTO canvases (tenant_id, canvas_id) VALUES ('t3', 'c1');
INSERT INTO media_usage (tenant_id, canvas_id, used_bytes) VALUES ('t3', 'c1', 5);
INSERT INTO media_assets (tenant_id, canvas_id, asset_id, state, kind, declared_bytes, storage_key, reserved_at, state_changed_at)
  VALUES ('t3', 'c1', 'late', 'ready', 'image', 5, 'media/t3/late', now(), now());
UPDATE canvases SET revision = 3 WHERE tenant_id = 't1'`)

	tables, err := snapshot.Tables(ctx)
	if err != nil {
		t.Fatalf("Tables: %v", err)
	}
	if got := tableByName(t, tables, "canvases").Rows; got != 2 {
		t.Fatalf("snapshot canvases rows = %d, want 2", got)
	}
	if got := tableByName(t, tables, "media_assets").Rows; got != 5 {
		t.Fatalf("snapshot media_assets rows = %d, want 5", got)
	}
	assets, err := snapshot.ReadyAssets(ctx)
	if err != nil || !reflect.DeepEqual(assets, seededReady) {
		t.Fatalf("snapshot ReadyAssets = %+v, %v; want %+v", assets, err, seededReady)
	}

	var archive bytes.Buffer
	if err := tools.Dump(ctx, source, snapshot.ID(), &archive); err != nil {
		t.Fatalf("Dump: %v", err)
	}
	target, targetURL := newDatabase(t, server, "restored", false)
	if err := postgres.CheckEmpty(ctx, target); err != nil {
		t.Fatalf("CheckEmpty(new database): %v", err)
	}
	if err := tools.Restore(ctx, targetURL, &archive); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	restored, err := postgres.Fingerprints(ctx, target)
	if err != nil {
		t.Fatalf("Fingerprints: %v", err)
	}
	if !reflect.DeepEqual(restored, tables) {
		t.Fatalf("restored fingerprints\n%+v\nwant the snapshot's\n%+v", restored, tables)
	}
	restoredAssets, err := postgres.ReadyAssets(ctx, target)
	if err != nil || !reflect.DeepEqual(restoredAssets, seededReady) {
		t.Fatalf("restored ReadyAssets = %+v, %v; want %+v", restoredAssets, err, seededReady)
	}
	if err := postgres.CheckEmpty(ctx, target); !errors.Is(err, backup.ErrTargetNotEmpty) {
		t.Fatalf("CheckEmpty(restored) = %v, want ErrTargetNotEmpty", err)
	}
}

func testFingerprintsDependOnContentNotInsertOrder(t *testing.T, server *pgtest.Server) {
	ctx := context.Background()
	first, _ := newDatabase(t, server, "first", true)
	second, _ := newDatabase(t, server, "second", true)
	exec(t, first, `INSERT INTO canvases (tenant_id, canvas_id, revision) VALUES ('a', 'c', 1), ('b', 'c', 2), ('c', 'c', 3)`)
	exec(t, second, `INSERT INTO canvases (tenant_id, canvas_id, revision) VALUES ('c', 'c', 3), ('a', 'c', 1)`)
	exec(t, second, `INSERT INTO canvases (tenant_id, canvas_id, revision) VALUES ('b', 'c', 2)`)

	fingerprints := func(pool *pgxpool.Pool) []backup.Table {
		t.Helper()
		tables, err := postgres.Fingerprints(ctx, pool)
		if err != nil {
			t.Fatalf("Fingerprints: %v", err)
		}
		return tables
	}
	a, b := fingerprints(first), fingerprints(second)
	names := make([]string, len(a))
	for i, table := range a {
		names[i] = table.Name
	}
	if !slices.IsSorted(names) || !slices.Contains(names, "goose_db_version") || !slices.Contains(names, "canvas_outbox") {
		t.Fatalf("tables %q, want every public base table sorted by name", names)
	}
	if len(a) != len(b) {
		t.Fatalf("table lists differ: %+v vs %+v", a, b)
	}
	for i := range a {
		// goose_db_version records when each database was migrated.
		if a[i].Name != "goose_db_version" && a[i] != b[i] {
			t.Errorf("table %s: %+v vs %+v", a[i].Name, a[i], b[i])
		}
	}
	if accounts := tableByName(t, a, "accounts"); accounts.Rows != 0 || accounts.Digest != emptyDigest {
		t.Fatalf("empty table fingerprint = %+v, want 0 rows and the digest of the empty string", accounts)
	}
	canvases := tableByName(t, a, "canvases")
	if canvases.Rows != 3 || canvases.Digest == emptyDigest || len(canvases.Digest) != 64 {
		t.Fatalf("canvases fingerprint = %+v", canvases)
	}

	exec(t, second, `UPDATE canvases SET revision = 4 WHERE tenant_id = 'b'`)
	changed := tableByName(t, fingerprints(second), "canvases")
	if changed.Rows != 3 || changed.Digest == canvases.Digest {
		t.Fatalf("after UPDATE canvases fingerprint = %+v, want 3 rows and a new digest", changed)
	}
}

func testReadyAssetsListsOnlyReadyAssetsInKeyOrder(t *testing.T, server *pgtest.Server) {
	pool, _ := newDatabase(t, server, "assets", true)
	seedConsistent(t, pool)
	assets, err := postgres.ReadyAssets(context.Background(), pool)
	if err != nil || !reflect.DeepEqual(assets, seededReady) {
		t.Fatalf("ReadyAssets = %+v, %v; want %+v", assets, err, seededReady)
	}
}

func testCheckEmptyRejectsADatabaseWithRelations(t *testing.T, server *pgtest.Server) {
	ctx := context.Background()
	fresh, _ := newDatabase(t, server, "fresh", false)
	if err := postgres.CheckEmpty(ctx, fresh); err != nil {
		t.Fatalf("CheckEmpty(fresh) = %v, want nil", err)
	}
	migrated, _ := newDatabase(t, server, "migrated", true)
	if err := postgres.CheckEmpty(ctx, migrated); !errors.Is(err, backup.ErrTargetNotEmpty) {
		t.Fatalf("CheckEmpty(migrated) = %v, want ErrTargetNotEmpty", err)
	}
	exec(t, fresh, `CREATE SEQUENCE stray`)
	if err := postgres.CheckEmpty(ctx, fresh); !errors.Is(err, backup.ErrTargetNotEmpty) {
		t.Fatalf("CheckEmpty(with a sequence) = %v, want ErrTargetNotEmpty", err)
	}
}

func testIntegrityCountsEachInconsistency(t *testing.T, server *pgtest.Server) {
	ctx := context.Background()
	cases := []struct {
		name   string
		mutate string
		want   [5]int64
	}{
		{"consistent", ``, [5]int64{}},
		{"used", `UPDATE media_usage SET used_bytes = used_bytes + 1`, [5]int64{2, 0, 0, 0, 0}},
		{"reserved", `UPDATE media_usage SET reserved_bytes = 49 WHERE tenant_id = 't1'`, [5]int64{0, 1, 0, 0, 0}},
		{"reference", `UPDATE media_assets SET state = 'quarantined' WHERE asset_id = 'a1';
			UPDATE media_usage SET used_bytes = 200 WHERE tenant_id = 't1'`, [5]int64{0, 0, 1, 0, 0}},
		{"revision", `UPDATE canvases SET revision = 0 WHERE tenant_id = 't1'`, [5]int64{0, 0, 0, 2, 0}},
		{"usage version", `UPDATE media_usage SET version = 0 WHERE tenant_id = 't1';
			INSERT INTO canvas_outbox (tenant_id, canvas_id, revision, operation_id, kind, mutation, object_id, z, created_at, next_attempt_at)
			VALUES ('t2', 'c1', NULL, 'op-4', 'media_usage', '{"version": 1}', '', 0, now(), now())`, [5]int64{0, 0, 0, 0, 2}},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pool, _ := newDatabase(t, server, "integrity_"+string(rune('a'+i)), true)
			seedConsistent(t, pool)
			if c.mutate != "" {
				exec(t, pool, c.mutate)
			}
			checks, err := postgres.Integrity(ctx, pool)
			if err != nil {
				t.Fatalf("Integrity: %v", err)
			}
			want := make([]backup.Check, len(integrityNames))
			for j, name := range integrityNames {
				want[j] = backup.Check{Name: name, Violations: c.want[j]}
			}
			if !reflect.DeepEqual(checks, want) {
				t.Fatalf("Integrity = %+v, want %+v", checks, want)
			}
		})
	}
}

func testPendingOutboxCountsUnsettledRows(t *testing.T, server *pgtest.Server) {
	ctx := context.Background()
	pool, _ := newDatabase(t, server, "pending", true)
	if n, err := postgres.PendingOutbox(ctx, pool); err != nil || n != 0 {
		t.Fatalf("PendingOutbox(empty) = %d, %v; want 0", n, err)
	}
	seedConsistent(t, pool)
	if n, err := postgres.PendingOutbox(ctx, pool); err != nil || n != 2 {
		t.Fatalf("PendingOutbox = %d, %v; want 2", n, err)
	}
	exec(t, pool, `UPDATE canvas_outbox SET settled_at = now(), outcome = 'rejected' WHERE operation_id = 'op-2'`)
	if n, err := postgres.PendingOutbox(ctx, pool); err != nil || n != 1 {
		t.Fatalf("PendingOutbox after settling = %d, %v; want 1", n, err)
	}
}
