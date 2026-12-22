package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/minio/minio-go/v7"

	"github.com/enzoruiz/pepicanvas/backend/internal/backup"
	"github.com/enzoruiz/pepicanvas/backend/internal/canvas"
	"github.com/enzoruiz/pepicanvas/backend/internal/evidence"
	"github.com/enzoruiz/pepicanvas/backend/internal/latency"
	"github.com/enzoruiz/pepicanvas/backend/internal/media"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/correlation"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres/pgtest"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/s3"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/s3/s3test"
	"github.com/enzoruiz/pepicanvas/backend/internal/secret"
)

// The real repository pins: the restore evidence must match them.
var (
	manifestPath = filepath.Join("..", "..", "..", "releases", "client-support-release.json")
	goModPath    = filepath.Join("..", "..", "go.mod")
	lockPath     = filepath.Join("..", "..", "..", "frontend", "package-lock.json")
	pinArgs      = []string{"-manifest", manifestPath, "-gomod", goModPath, "-lock", lockPath}
)

type env map[string]string

func (e env) getenv(name string) string { return e[name] }

func (e env) with(pairs ...string) env {
	next := env{}
	for name, value := range e {
		next[name] = value
	}
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] == "" {
			delete(next, pairs[i])
		} else {
			next[pairs[i]] = pairs[i+1]
		}
	}
	return next
}

type result struct {
	code           int
	stdout, stderr string
}

func runCLI(e env, args ...string) result {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), args, e.getenv, &stdout, &stderr)
	return result{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

func randomHex(t *testing.T, n int) string {
	t.Helper()
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(buf)
}

func randomKey(t *testing.T) string {
	t.Helper()
	buf := make([]byte, backup.KeySize)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf)
}

func pins(t *testing.T) latency.Pins {
	t.Helper()
	loaded, err := latency.LoadPins(manifestPath, goModPath, lockPath)
	if err != nil {
		t.Fatalf("LoadPins: %v", err)
	}
	return loaded
}

// configEnv is a complete configuration whose services do not exist, for
// tests that must stop before touching anything.
func configEnv(t *testing.T) env {
	root := t.TempDir()
	return env{
		"PEPICANVAS_BACKUP_DIR":            filepath.Join(root, "backups"),
		"PEPICANVAS_BACKUP_KEY":            randomKey(t),
		"PEPICANVAS_PG_DUMP_PATH":          filepath.Join(root, "missing-pg_dump"),
		"PEPICANVAS_PG_RESTORE_PATH":       filepath.Join(root, "missing-pg_restore"),
		"PEPICANVAS_DATABASE_URL":          "postgres://op:source-db-secret@127.0.0.1:1/source",
		"PEPICANVAS_S3_ENDPOINT":           "127.0.0.1:1",
		"PEPICANVAS_S3_BUCKET":             "source",
		"PEPICANVAS_S3_ACCESS_KEY":         "source-access-key",
		"PEPICANVAS_S3_SECRET_KEY":         "source-s3-secret",
		"PEPICANVAS_S3_SECURE":             "false",
		"PEPICANVAS_RESTORE_DATABASE_URL":  "postgres://op:target-db-secret@127.0.0.1:2/target",
		"PEPICANVAS_RESTORE_S3_ENDPOINT":   "127.0.0.1:2",
		"PEPICANVAS_RESTORE_S3_BUCKET":     "target",
		"PEPICANVAS_RESTORE_S3_ACCESS_KEY": "target-access-key",
		"PEPICANVAS_RESTORE_S3_SECRET_KEY": "target-s3-secret",
		"PEPICANVAS_RESTORE_S3_SECURE":     "false",
		"PEPICANVAS_EVIDENCE_DIR":          filepath.Join(root, "evidence"),
	}
}

func assertNoSecrets(t *testing.T, e env, texts ...string) {
	t.Helper()
	for _, name := range []string{"PEPICANVAS_BACKUP_KEY", "PEPICANVAS_S3_SECRET_KEY", "PEPICANVAS_RESTORE_S3_SECRET_KEY",
		"PEPICANVAS_DATABASE_URL", "PEPICANVAS_RESTORE_DATABASE_URL"} {
		value := e[name]
		if value == "" {
			continue
		}
		secrets := []string{value}
		if parsed, err := url.Parse(value); err == nil && parsed.User != nil {
			if password, ok := parsed.User.Password(); ok {
				secrets = append(secrets, password)
			}
		}
		for _, text := range texts {
			for _, secret := range secrets {
				if strings.Contains(text, secret) {
					t.Fatalf("output exposes %s: %q", name, text)
				}
			}
		}
	}
}

func TestUsageAndConfigurationErrors(t *testing.T) {
	base := configEnv(t)
	cases := []struct {
		name   string
		env    env
		args   []string
		stderr string
	}{
		{"no subcommand", base, nil, usage + "\n"},
		{"unknown subcommand", base, []string{"frobnicate"}, usage + "\n"},
		{"unknown flag", base, append([]string{"create", "-bogus"}, pinArgs...), usage + "\n"},
		{"missing pin flags", base, []string{"create"}, usage + "\n"},
		{"stray argument", base, append(append([]string{"restore"}, pinArgs...), "extra"), usage + "\n"},
		{"missing backup dir", base.with("PEPICANVAS_BACKUP_DIR", ""), append([]string{"create"}, pinArgs...),
			"backup: PEPICANVAS_BACKUP_DIR is required\n"},
		{"missing backup key", base.with("PEPICANVAS_BACKUP_KEY", ""), append([]string{"restore"}, pinArgs...),
			"backup: PEPICANVAS_BACKUP_KEY is required\n"},
		{"malformed backup key", base.with("PEPICANVAS_BACKUP_KEY", "c2hvcnQ="), []string{"prune"},
			"backup: PEPICANVAS_BACKUP_KEY must be 32 bytes in standard base64\n"},
		{"missing source database", base.with("PEPICANVAS_DATABASE_URL", ""), append([]string{"create"}, pinArgs...),
			"backup: PEPICANVAS_DATABASE_URL is required\n"},
		{"source database is not a URL", base.with("PEPICANVAS_DATABASE_URL", "host=127.0.0.1 password=source-db-secret"),
			append([]string{"create"}, pinArgs...),
			"backup: PEPICANVAS_DATABASE_URL must be a postgres:// or postgresql:// URL\n"},
		{"missing source secret key", base.with("PEPICANVAS_S3_SECRET_KEY", ""), append([]string{"create"}, pinArgs...),
			"backup: PEPICANVAS_S3_SECRET_KEY is required\n"},
		{"invalid source secure", base.with("PEPICANVAS_S3_SECURE", "maybe"), append([]string{"create"}, pinArgs...),
			"backup: PEPICANVAS_S3_SECURE must be true or false\n"},
		{"missing restore database", base.with("PEPICANVAS_RESTORE_DATABASE_URL", ""), append([]string{"restore"}, pinArgs...),
			"backup: PEPICANVAS_RESTORE_DATABASE_URL is required\n"},
		{"missing restore bucket", base.with("PEPICANVAS_RESTORE_S3_BUCKET", ""), append([]string{"restore"}, pinArgs...),
			"backup: PEPICANVAS_RESTORE_S3_BUCKET is required\n"},
		{"missing evidence dir", base.with("PEPICANVAS_EVIDENCE_DIR", ""), append([]string{"restore"}, pinArgs...),
			"backup: PEPICANVAS_EVIDENCE_DIR is required\n"},
		{"retention out of range", base, append([]string{"restore", "-retention-days", "366"}, pinArgs...),
			"backup: -retention-days must be between 1 and 365\n"},
		{"prune retention not positive", base, []string{"prune", "-retention-days", "0"},
			"backup: -retention-days must be between 1 and 365\n"},
		{"max rpo not a duration", base, append([]string{"restore", "-max-rpo", "daily"}, pinArgs...),
			"backup: -max-rpo must be a positive duration\n"},
		{"max rpo zero", base, append([]string{"restore", "-max-rpo", "0s"}, pinArgs...),
			"backup: -max-rpo must be a positive duration\n"},
		{"max rpo negative", base, append([]string{"restore", "-max-rpo", "-1h"}, pinArgs...),
			"backup: -max-rpo must be a positive duration\n"},
		{"max rto not a duration", base, append([]string{"restore", "-max-rto", "4"}, pinArgs...),
			"backup: -max-rto must be a positive duration\n"},
		{"max rto zero", base, append([]string{"restore", "-max-rto", "0"}, pinArgs...),
			"backup: -max-rto must be a positive duration\n"},
		{"max rto negative", base, append([]string{"restore", "-max-rto", "-4h"}, pinArgs...),
			"backup: -max-rto must be a positive duration\n"},
		{"restore database is the source", base.with("PEPICANVAS_RESTORE_DATABASE_URL", base["PEPICANVAS_DATABASE_URL"]),
			append([]string{"restore"}, pinArgs...),
			"backup: PEPICANVAS_RESTORE_DATABASE_URL must not name the source database of PEPICANVAS_DATABASE_URL\n"},
		{"restore database differs only in password", base.with("PEPICANVAS_RESTORE_DATABASE_URL", "postgres://op:other@127.0.0.1:1/source"),
			append([]string{"restore"}, pinArgs...),
			"backup: PEPICANVAS_RESTORE_DATABASE_URL must not name the source database of PEPICANVAS_DATABASE_URL\n"},
		{"restore bucket is the source", base.with("PEPICANVAS_RESTORE_S3_ENDPOINT", "127.0.0.1:1", "PEPICANVAS_RESTORE_S3_BUCKET", "source"),
			append([]string{"restore"}, pinArgs...),
			"backup: PEPICANVAS_RESTORE_S3_ENDPOINT and PEPICANVAS_RESTORE_S3_BUCKET must not name the source bucket of PEPICANVAS_S3_ENDPOINT and PEPICANVAS_S3_BUCKET\n"},
		{"missing tools", base, append([]string{"create"}, pinArgs...),
			"backup: PostgreSQL client tools: pgtools: pg_dump: cannot execute missing-pg_dump\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := runCLI(tc.env, tc.args...)
			if got.code != 2 || got.stdout != "" || got.stderr != tc.stderr {
				t.Fatalf("run = %d, stdout %q, stderr %q; want 2, no stdout, stderr %q", got.code, got.stdout, got.stderr, tc.stderr)
			}
			assertNoSecrets(t, tc.env, got.stdout, got.stderr)
			for _, dir := range []string{"PEPICANVAS_BACKUP_DIR", "PEPICANVAS_EVIDENCE_DIR"} {
				if _, err := os.Stat(tc.env[dir]); tc.env[dir] != "" && !os.IsNotExist(err) {
					t.Fatalf("%s was created by a rejected run", dir)
				}
			}
		})
	}
}

func TestPruneKeepsTheLatestValidSet(t *testing.T) {
	// Without PEPICANVAS_EVIDENCE_DIR, prune touches backup sets only.
	e := configEnv(t).with("PEPICANVAS_EVIDENCE_DIR", "")
	key, err := backup.ParseKey(e["PEPICANVAS_BACKUP_KEY"])
	if err != nil {
		t.Fatal(err)
	}
	repo, err := backup.OpenRepository(e["PEPICANVAS_BACKUP_DIR"], key)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-30 * 24 * time.Hour)
	var ids []string
	for i := range 3 {
		writer, err := repo.Begin(old.Add(time.Duration(i) * 24 * time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		file, err := writer.Create(backup.DumpFile)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write([]byte("dump")); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		if err := writer.Commit(backup.Contents{Release: "0.1.0", PostgreSQL: "17.4"}, old); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, writer.ID())
	}

	wrong := e.with("PEPICANVAS_BACKUP_KEY", base64.StdEncoding.EncodeToString(make([]byte, backup.KeySize)))
	got := runCLI(wrong, "prune", "-retention-days", "14")
	if got.code != 1 || got.stdout != "" ||
		!strings.HasPrefix(got.stderr, "backup: prune failed after 0 sets: ") || !strings.Contains(got.stderr, "no committed set loads with this key") {
		t.Fatalf("prune with another key = %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	if sets, err := repo.List(); err != nil || len(sets) != 3 {
		t.Fatalf("sets after prune with another key = %+v, %v; want all 3 kept", sets, err)
	}

	got = runCLI(e, "prune", "-retention-days", "14")
	if got.code != 0 || got.stdout != "pruned 2 sets\n" || got.stderr != "" {
		t.Fatalf("prune = %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	sets, err := repo.List()
	if err != nil || len(sets) != 1 || sets[0].ID != ids[2] {
		t.Fatalf("sets after prune = %+v, %v; want only %s", sets, err, ids[2])
	}
	if got := runCLI(e, "prune"); got.code != 0 || got.stdout != "pruned 0 sets\n" || got.stderr != "" {
		t.Fatalf("second prune = %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	assertNoSecrets(t, e, got.stdout, got.stderr)
}

// beginRun starts an evidence run of the restore scenario.
func beginRun(t *testing.T, root string, startedAt time.Time, retentionDays int) *evidence.Writer {
	t.Helper()
	id, err := correlation.New()
	if err != nil {
		t.Fatal(err)
	}
	run, err := evidence.Begin(root, evidence.Run{
		Scenario: restoreScenario, StartedAt: startedAt, CorrelationID: id,
		Versions: pins(t), Role: operatorRole, RetentionDays: retentionDays,
	})
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	return run
}

// completeRun completes a run with one artifact, as Complete requires.
func completeRun(t *testing.T, run *evidence.Writer, completedAt time.Time) {
	t.Helper()
	if err := run.Add(backup.ReportFile, backup.ReportKind, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := run.Complete(evidence.ResultPass, completedAt); err != nil {
		t.Fatalf("Complete: %v", err)
	}
}

func setMtime(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func TestPrunePurgesExpiredEvidenceRuns(t *testing.T) {
	e := configEnv(t)
	root := e["PEPICANVAS_EVIDENCE_DIR"]
	now := time.Now()

	expired := beginRun(t, root, now.Add(-72*time.Hour), 1)
	completeRun(t, expired, now.Add(-71*time.Hour))
	kept := beginRun(t, root, now.Add(-72*time.Hour), 90)
	completeRun(t, kept, now.Add(-71*time.Hour))
	stale := beginRun(t, root, now.Add(-25*time.Hour), 90)
	setMtime(t, filepath.Join(stale.Dir(), evidence.MarkerName), now.Add(-25*time.Hour))
	fresh := beginRun(t, root, now.Add(-23*time.Hour), 90)
	setMtime(t, filepath.Join(fresh.Dir(), evidence.MarkerName), now.Add(-23*time.Hour))

	got := runCLI(e, "prune")
	if got.code != 0 || got.stdout != "pruned 0 sets\npurged 2 evidence runs\n" || got.stderr != "" {
		t.Fatalf("prune = %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	for _, gone := range []string{expired.Dir(), stale.Dir()} {
		if _, err := os.Lstat(gone); !os.IsNotExist(err) {
			t.Fatalf("%s survived prune: %v", gone, err)
		}
	}
	for _, survivor := range []string{kept.Dir(), fresh.Dir()} {
		if _, err := os.Lstat(survivor); err != nil {
			t.Fatalf("prune removed %s: %v", survivor, err)
		}
	}
	if got := runCLI(e, "prune"); got.code != 0 || got.stdout != "pruned 0 sets\npurged 0 evidence runs\n" || got.stderr != "" {
		t.Fatalf("second prune = %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	assertNoSecrets(t, e, got.stdout, got.stderr)
}

const operator = "backupop"

// createOperator adds a login role whose password is unique to the test, so
// any leak of it is detectable.
func createOperator(t *testing.T, server *pgtest.Server, password string) {
	t.Helper()
	admin, err := postgres.Open(context.Background(), server.DSN(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer admin.Close()
	if _, err := admin.Exec(context.Background(), "CREATE ROLE "+operator+" LOGIN PASSWORD '"+password+"'"); err != nil {
		t.Fatalf("CREATE ROLE: %v", err)
	}
}

// newDatabase creates an empty database owned by the operator and returns
// its operator URL.
func newDatabase(t *testing.T, server *pgtest.Server, name, password string) string {
	t.Helper()
	admin, err := postgres.Open(context.Background(), server.DSN(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer admin.Close()
	if _, err := admin.Exec(context.Background(), "CREATE DATABASE "+name+" OWNER "+operator); err != nil {
		t.Fatalf("CREATE DATABASE %s: %v", name, err)
	}
	target, err := url.Parse(server.DSN(t))
	if err != nil {
		t.Fatal(err)
	}
	target.User = url.UserPassword(operator, password)
	target.Path = "/" + name
	return target.String()
}

func openPool(t *testing.T, databaseURL string) *pgxpool.Pool {
	t.Helper()
	pool, err := postgres.Open(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql); err != nil {
		t.Fatalf("exec: %v", err)
	}
}

const (
	accountOne = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	accountTwo = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	emailOne   = "owner-one@example.test"
)

// seed stores two tenants whose usage, references and outbox agree. Tenant
// t1 has two ready assets (300 bytes), one pending upload still inside its
// reservation (50), one quarantined asset, an image and a video object
// whose references resolve to its ready image and video, two text objects
// (sizes 48 and 200) and three unsettled outbox events; its image and video
// were transformed on top of the text with their natural aspect kept, one
// transform delivered and one pending; tenant t2 has two ready assets, one
// image object with its reference, one text object (size 12) and one audio
// control (o4) at its fixed 1x1 transform with no aspect whose reference r2
// resolves to its ready MP3 b3 (US-008, US-009, US-012, US-014:
// CTRL-RESTORE-01 proof), plus a second image object (o3, asset b2 of 20
// bytes behind r3) that the test deletes before the backup (US-010). Every
// other table holds one row of the consumer that writes it (operation
// records, sessions, operators, invitations, access cuts), so the set covers
// every table.
func seed(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	exec(t, pool, `
INSERT INTO accounts (account_id, email, password_hash, created_at) VALUES
  ('`+accountOne+`', '`+emailOne+`', 'hash-one', '2026-11-01T00:00:00Z'),
  ('`+accountTwo+`', 'owner-two@example.test', 'hash-two', '2026-11-01T00:00:00Z');
INSERT INTO tenants (tenant_id, subscription_status, owner_account_id, canvas_id) VALUES
  ('t1', 'active', '`+accountOne+`', 'c1'), ('t2', 'active', '`+accountTwo+`', 'c1');
INSERT INTO memberships (tenant_id, account_id, role) VALUES ('t1', '`+accountOne+`', 'owner'), ('t2', '`+accountTwo+`', 'owner');
INSERT INTO canvases (tenant_id, canvas_id, width, height, revision, next_z) VALUES ('t1', 'c1', 1920, 1080, 4, 7), ('t2', 'c1', 1280, 720, 1, 5);
INSERT INTO canvas_objects (tenant_id, canvas_id, object_id, kind, content, x, y, width, height, rotation, z, text_size, aspect_width, aspect_height) VALUES
  ('t1', 'c1', 'o1', 'text', 'hello', 0, 0, 100, 50, 0, 1, 48, NULL, NULL),
  ('t1', 'c1', 'o2', 'image', 'r1', 10, 10, 400, 225, 12.5, 5, NULL, 1920, 1080),
  ('t1', 'c1', 'o3', 'video', 'r2', 300, 300, 304, 540, 270, 6, NULL, 1080, 1920),
  ('t1', 'c1', 'o4', 'text', 'title', 5, 5, 300, 220, 0, 4, 200, NULL, NULL),
  ('t2', 'c1', 'o1', 'image', 'r1', 0, 0, 100, 100, 0, 1, NULL, 100, 100),
  ('t2', 'c1', 'o2', 'text', 'note', 0, 120, 80, 20, 0, 2, 12, NULL, NULL),
  ('t2', 'c1', 'o3', 'image', 'r3', 0, 200, 50, 50, 0, 3, NULL, 50, 50),
  ('t2', 'c1', 'o4', 'audio', 'r2', 0, 0, 1, 1, 0, 4, NULL, NULL, NULL);
INSERT INTO media_usage (tenant_id, canvas_id, used_bytes, reserved_bytes, version) VALUES
  ('t1', 'c1', 300, 50, 1), ('t2', 'c1', 70, 0, 0);
INSERT INTO media_assets (tenant_id, canvas_id, asset_id, state, kind, declared_bytes, storage_key, reserved_at, state_changed_at) VALUES
  ('t1', 'c1', 'a1', 'ready', 'image', 100, 'media/t1/c1/a1', '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z'),
  ('t1', 'c1', 'a2', 'ready', 'video', 200, 'media/t1/c1/a2', '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z'),
  ('t1', 'c1', 'a3', 'pending', NULL, 50, 'media/t1/c1/a3', now(), now()),
  ('t1', 'c1', 'a4', 'quarantined', 'image', 70, 'media/t1/c1/a4', '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z'),
  ('t2', 'c1', 'b1', 'ready', 'gif', 10, 'media/t2/c1/b1', '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z'),
  ('t2', 'c1', 'b2', 'ready', 'image', 20, 'media/t2/c1/b2', '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z'),
  ('t2', 'c1', 'b3', 'ready', 'audio', 40, 'media/t2/c1/b3', '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z');
INSERT INTO media_references (tenant_id, canvas_id, reference_id, asset_id) VALUES ('t1', 'c1', 'r1', 'a1'), ('t1', 'c1', 'r2', 'a2'), ('t2', 'c1', 'r1', 'b1'), ('t2', 'c1', 'r2', 'b3'), ('t2', 'c1', 'r3', 'b2');
INSERT INTO canvas_outbox (tenant_id, canvas_id, revision, operation_id, kind, mutation, object_id, z, created_at, next_attempt_at, settled_at, outcome) VALUES
  ('t1', 'c1', 1, 'op-t1-1', 'create_object', '{}', 'o1', 1, '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z', '2026-11-01T00:00:01Z', 'delivered'),
  ('t1', 'c1', 2, 'op-t1-2', 'create_object', '{}', 'o2', 2, '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z', NULL, NULL),
  ('t1', 'c1', NULL, 'op-t1-3', 'media_usage', '{"version": 1}', '', 0, '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z', NULL, NULL),
  ('t1', 'c1', 3, 'op-t1-4', 'set_transform', '{}', 'o2', 5, '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z', NULL, NULL),
  ('t1', 'c1', 4, 'op-t1-5', 'set_transform', '{}', 'o3', 6, '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z', '2026-11-01T00:00:01Z', 'delivered'),
  ('t2', 'c1', 1, 'op-t2-1', 'create_object', '{}', 'o1', 1, '2026-11-01T00:00:00Z', '2026-11-01T00:00:00Z', '2026-11-01T00:00:01Z', 'delivered');
INSERT INTO canvas_operations (tenant_id, canvas_id, operation_id, fingerprint, revision, object_id, z, correlation_id, accepted_at) VALUES
  ('t1', 'c1', 'op-t1-1', decode(repeat('01', 32), 'hex'), 1, 'o1', 1, 'corr-canvas', '2026-11-01T00:00:00Z');
INSERT INTO account_registrations (operation_id, email_digest, account_id, correlation_id, accepted_at) VALUES
  ('register-op-00001', decode(repeat('02', 32), 'hex'), '`+accountOne+`', 'corr-register', '2026-11-01T00:00:00Z');
INSERT INTO sessions (token_hash, account_id, created_at, last_seen_at) VALUES
  (decode(repeat('03', 32), 'hex'), '`+accountOne+`', '2026-11-01T00:00:00Z', '2026-11-01T01:00:00Z');
INSERT INTO operators (account_id, granted_at) VALUES ('`+accountTwo+`', '2026-11-01T00:00:00Z');
INSERT INTO subscription_activations (operation_id, fingerprint, operator_account_id, account_id, tenant_id, canvas_id, created, correlation_id, accepted_at) VALUES
  ('activate-op-00001', decode(repeat('04', 32), 'hex'), '`+accountTwo+`', '`+accountOne+`', 't1', 'c1', true, 'corr-activate', '2026-11-01T00:00:00Z');
INSERT INTO media_operations (tenant_id, canvas_id, operation_id, fingerprint, asset_id, storage_key, quota_bytes, used_bytes, reserved_bytes, correlation_id, accepted_at) VALUES
  ('t1', 'c1', 'upload-a1', decode(repeat('05', 32), 'hex'), 'a1', 'media/t1/c1/a1', 1000000000, 100, 0, 'corr-upload', '2026-11-01T00:00:00Z');
INSERT INTO subscription_deactivations (operation_id, fingerprint, operator_account_id, account_id, tenant_id, canvas_id, deactivated, version, correlation_id, accepted_at) VALUES
  ('deactivate-op-0001', decode(repeat('06', 32), 'hex'), '`+accountTwo+`', '`+accountOne+`', 't1', 'c1', false, 1, 'corr-deactivate', '2026-11-01T00:00:00Z');
INSERT INTO access_cuts (tenant_id, version, kind, account_id, correlation_id, created_at, applied_at) VALUES
  ('t1', 1, 'deactivation', NULL, 'corr-cut', '2026-11-01T00:00:00Z', '2026-11-01T00:00:01Z'),
  ('t1', 2, 'revocation', '`+accountTwo+`', 'corr-revoke', '2026-11-01T00:00:00Z', NULL);
INSERT INTO invitations (invitation_id, tenant_id, token_hash, created_by, created_at, expires_at) VALUES
  ('dddddddddddddddddddddddddddddddd', 't1', decode(repeat('07', 32), 'hex'), '`+accountOne+`', '2026-11-01T00:00:00Z', '2026-11-08T00:00:00Z');
INSERT INTO invitation_operations (operation_id, kind, owner_account_id, fingerprint, tenant_id, invitation_id, created_at, expires_at, correlation_id, accepted_at) VALUES
  ('invite-op-0000001', 'create', '`+accountOne+`', decode(repeat('08', 32), 'hex'), 't1', 'dddddddddddddddddddddddddddddddd', '2026-11-01T00:00:00Z', '2026-11-08T00:00:00Z', 'corr-invite', '2026-11-01T00:00:00Z');
INSERT INTO invitation_operations (operation_id, kind, owner_account_id, fingerprint, tenant_id, invitation_id, status, canvas_id, correlation_id, accepted_at) VALUES
  ('accept-op-0000001', 'accept', '`+accountTwo+`', decode(repeat('0a', 32), 'hex'), 't1', 'dddddddddddddddddddddddddddddddd', 'accepted', 'c1', 'corr-accept', '2026-11-01T00:00:00Z');
INSERT INTO membership_revocations (operation_id, fingerprint, owner_account_id, tenant_id, account_id, version, correlation_id, accepted_at) VALUES
  ('revoke-op-0000001', decode(repeat('09', 32), 'hex'), '`+accountOne+`', 't1', '`+accountTwo+`', 1, 'corr-revoke', '2026-11-01T00:00:00Z');
`)
}

type seededObject struct {
	key   string
	owner media.Owner
	ready bool
	data  []byte
}

func seedObjects(t *testing.T) []seededObject {
	t.Helper()
	object := func(tenant, asset string, size int, ready bool) seededObject {
		data := make([]byte, size)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		return seededObject{
			key:   "media/" + tenant + "/c1/" + asset,
			owner: media.Owner{Key: media.CanvasKey{TenantID: tenant, CanvasID: "c1"}, AssetID: asset},
			ready: ready, data: data,
		}
	}
	// The audio bytes start as an MP3 does, so they would serve as one.
	mp3 := object("t2", "b3", 40, true)
	copy(mp3.data, "ID3\x04\x00\x00\x00\x00\x00\x00")
	return []seededObject{
		object("t1", "a1", 100, true), object("t1", "a2", 200, true), object("t1", "a3", 50, false),
		object("t1", "a4", 70, false), object("t2", "b1", 10, true), mp3,
		// b2's object is deleted before the backup (US-010): its asset is
		// released, so the set holds neither its row as ready nor its bytes.
		object("t2", "b2", 20, false),
	}
}

// textObjectsQuery lists every text object with its content and size.
const textObjectsQuery = `SELECT tenant_id || '/' || object_id || '=' || content || ':' || text_size::text
FROM canvas_objects WHERE kind = 'text' ORDER BY 1`

// mediaObjectsQuery resolves every object of a media kind to the ready asset
// its reference names, as GetReadyReference does when the canvas serves it.
const mediaObjectsQuery = `SELECT o.tenant_id || '/' || o.object_id || '=' || r.reference_id || '>' || a.asset_id || ':' || a.kind || ':' || a.storage_key
FROM canvas_objects o
JOIN media_references r ON r.tenant_id = o.tenant_id AND r.canvas_id = o.canvas_id AND r.reference_id = o.content
JOIN media_assets a ON a.tenant_id = r.tenant_id AND a.canvas_id = r.canvas_id AND a.asset_id = r.asset_id AND a.state = 'ready'
WHERE o.kind = $1 ORDER BY 1`

// videoObjectsQuery and audioObjectsQuery resolve the video objects and the
// audio controls.
var (
	videoObjectsQuery = strings.Replace(mediaObjectsQuery, "$1", "'video'", 1)
	audioObjectsQuery = strings.Replace(mediaObjectsQuery, "$1", "'audio'", 1)
)

// placedObjectsQuery lists every image and video object with its place,
// rotation, order and kept aspect, and every canvas with its revision and
// next order (US-009).
const placedObjectsQuery = `SELECT tenant_id || '/' || object_id || '=' || x || ',' || y || ' ' || width || 'x' || height || '@' || rotation || ' z' || z || ' aspect ' || aspect_width || 'x' || aspect_height
FROM canvas_objects WHERE kind IN ('image', 'video')
UNION ALL SELECT tenant_id || ' revision ' || revision || ' next_z ' || next_z FROM canvases ORDER BY 1`

// domainQueries read what a restore must preserve. Quarantined and deleting
// assets are left out: the reconciler purges them after the restore.
var domainQueries = []string{
	"SELECT t::text FROM accounts t ORDER BY 1",
	"SELECT t::text FROM tenants t ORDER BY 1",
	"SELECT t::text FROM memberships t ORDER BY 1",
	"SELECT t::text FROM canvases t ORDER BY 1",
	"SELECT t::text FROM canvas_objects t ORDER BY 1",
	"SELECT t::text FROM media_usage t ORDER BY 1",
	"SELECT t::text FROM media_references t ORDER BY 1",
	"SELECT t::text FROM media_assets t WHERE state NOT IN ('quarantined', 'deleting') ORDER BY 1",
	"SELECT t::text FROM canvas_outbox t ORDER BY 1",
}

func domainRows(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	ctx := context.Background()
	var rows []string
	for _, query := range domainQueries {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "SET LOCAL TimeZone = 'UTC'"); err != nil {
			t.Fatal(err)
		}
		result, err := tx.Query(ctx, query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		for result.Next() {
			var row string
			if err := result.Scan(&row); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, query+" => "+row)
		}
		if err := result.Err(); err != nil {
			t.Fatal(err)
		}
		_ = tx.Rollback(ctx)
	}
	return rows
}

func queryStrings(t *testing.T, pool *pgxpool.Pool, query string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	var values []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return values
}

// baseTables lists every base table of schema public in byte order, as the
// backup fingerprints them.
func baseTables(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	return queryStrings(t, pool, `SELECT table_name::text FROM information_schema.tables
WHERE table_schema = 'public' AND table_type = 'BASE TABLE' ORDER BY table_name::text COLLATE "C"`)
}

func makeBucket(t *testing.T, server *s3test.Server, name string) {
	t.Helper()
	if err := server.Client.MakeBucket(context.Background(), name, minio.MakeBucketOptions{}); err != nil {
		t.Fatalf("make bucket %s: %v", name, err)
	}
}

func bucketKeys(t *testing.T, server *s3test.Server, bucket string) []string {
	t.Helper()
	keys := []string{}
	for object := range server.Client.ListObjects(context.Background(), bucket, minio.ListObjectsOptions{Recursive: true}) {
		if object.Err != nil {
			t.Fatalf("list %s: %v", bucket, object.Err)
		}
		keys = append(keys, object.Key)
	}
	return keys
}

// readTree returns every file below root by relative path.
func readTree(t *testing.T, root string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return files
	}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		files[rel] = data
		return nil
	})
	if err != nil {
		t.Fatalf("read %s: %v", root, err)
	}
	return files
}

// copyTree copies a repository keeping its owner-only modes.
func copyTree(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, path)
		dest := filepath.Join(to, rel)
		if entry.IsDir() {
			return os.MkdirAll(dest, 0o700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(dest, data, 0o600)
	})
	if err != nil {
		t.Fatalf("copy %s: %v", from, err)
	}
}

var (
	createLine  = regexp.MustCompile(`^backup (\S+) committed: 4 assets, 350 bytes, snapshot (\S+)\n$`)
	restoreLine = regexp.MustCompile(`^restore (\S+): (PASS|INCONCLUSIVE) rpo=([0-9]+)s rto=([0-9]+)s evidence (\S+)\n`)
)

type restoreOutput struct {
	setID, result, runDir string
	rpo, rto              int64
	problems              []string
}

func parseRestore(t *testing.T, stdout string) restoreOutput {
	t.Helper()
	match := restoreLine.FindStringSubmatch(stdout)
	if match == nil {
		t.Fatalf("restore stdout %q does not start with the result line", stdout)
	}
	out := restoreOutput{setID: match[1], result: match[2], runDir: match[5], problems: []string{}}
	out.rpo, _ = strconv.ParseInt(match[3], 10, 64)
	out.rto, _ = strconv.ParseInt(match[4], 10, 64)
	for _, line := range strings.Split(strings.TrimSuffix(stdout[len(match[0]):], "\n"), "\n") {
		if line == "" {
			continue
		}
		code, ok := strings.CutPrefix(line, "problem ")
		if !ok {
			t.Fatalf("unexpected restore line %q", line)
		}
		out.problems = append(out.problems, code)
	}
	return out
}

func openTargetStorage(t *testing.T, e env) *s3.Storage {
	t.Helper()
	storage, err := s3.Open(context.Background(), s3.Config{
		Endpoint:  e["PEPICANVAS_RESTORE_S3_ENDPOINT"],
		Bucket:    e["PEPICANVAS_RESTORE_S3_BUCKET"],
		AccessKey: secret.New(secret.KindPassword, e["PEPICANVAS_RESTORE_S3_ACCESS_KEY"]),
		SecretKey: secret.New(secret.KindPassword, e["PEPICANVAS_RESTORE_S3_SECRET_KEY"]),
	})
	if err != nil {
		t.Fatalf("open target storage: %v", err)
	}
	return storage
}

func readReport(t *testing.T, runDir string) backup.Report {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(runDir, backup.ReportFile))
	if err != nil {
		t.Fatalf("read report: %v", err)
	}
	var report backup.Report
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	return report
}

func TestBackupAndRestoreEndToEnd(t *testing.T) {
	ctx := context.Background()
	tools := pgtest.ClientTools(t)
	sourcePG, targetPG := pgtest.Start(t), pgtest.Start(t)
	sourceS3, targetS3 := s3test.Start(t), s3test.Start(t)
	password := "op-" + randomHex(t, 12)
	createOperator(t, sourcePG, password)
	createOperator(t, targetPG, password)

	sourceURL := newDatabase(t, sourcePG, "source", password)
	source := openPool(t, sourceURL)
	if err := postgres.Migrate(ctx, source); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	seed(t, source)
	objects := seedObjects(t)
	sourceStorage := sourceS3.Storage(t)
	for _, object := range objects {
		if err := sourceStorage.Put(ctx, object.key, object.owner, bytes.NewReader(object.data), int64(len(object.data))); err != nil {
			t.Fatalf("Put %s: %v", object.key, err)
		}
	}
	// US-010 (#23): a confirmed delete before the backup. The delete of the
	// image object o3 also releases its last reference r3 and the 20 bytes of
	// b2, and leaves its delete_object and media_usage records pending.
	deleted, err := postgres.NewCanvasStore(source).Apply(ctx, canvas.Key{TenantID: "t2", CanvasID: "c1"},
		canvas.Operation{ID: "op-t2-delete", CorrelationID: "corr-delete"}, canvas.DeleteObject{ObjectID: "o3"})
	if err != nil || deleted.Revision != 2 {
		t.Fatalf("delete o3 = %+v, %v", deleted, err)
	}

	root := t.TempDir()
	base := env{
		"PEPICANVAS_BACKUP_DIR":      filepath.Join(root, "backups"),
		"PEPICANVAS_BACKUP_KEY":      randomKey(t),
		"PEPICANVAS_PG_DUMP_PATH":    tools.DumpPath,
		"PEPICANVAS_PG_RESTORE_PATH": tools.RestorePath,
		"PEPICANVAS_DATABASE_URL":    sourceURL,
		"PEPICANVAS_S3_ENDPOINT":     sourceS3.Endpoint,
		"PEPICANVAS_S3_BUCKET":       s3test.Bucket,
		"PEPICANVAS_S3_ACCESS_KEY":   s3test.AccessKey,
		"PEPICANVAS_S3_SECRET_KEY":   s3test.SecretKey,
		"PEPICANVAS_S3_SECURE":       "false",
		"PEPICANVAS_EVIDENCE_DIR":    filepath.Join(root, "evidence"),
	}
	restoreEnv := func(database, bucket string) env {
		return base.with(
			"PEPICANVAS_RESTORE_DATABASE_URL", newDatabase(t, targetPG, database, password),
			"PEPICANVAS_RESTORE_S3_ENDPOINT", targetS3.Endpoint,
			"PEPICANVAS_RESTORE_S3_BUCKET", bucket,
			"PEPICANVAS_RESTORE_S3_ACCESS_KEY", s3test.AccessKey,
			"PEPICANVAS_RESTORE_S3_SECRET_KEY", s3test.SecretKey,
			"PEPICANVAS_RESTORE_S3_SECURE", "false",
		)
	}
	key, err := backup.ParseKey(base["PEPICANVAS_BACKUP_KEY"])
	if err != nil {
		t.Fatal(err)
	}
	var outputs []string
	t.Cleanup(func() {
		files := readTree(t, base["PEPICANVAS_EVIDENCE_DIR"])
		for _, data := range files {
			outputs = append(outputs, string(data))
		}
		assertNoSecrets(t, base, outputs...)
	})

	var setID string
	var snapshotAt time.Time
	var atBackup []string
	if !t.Run("create commits one set of the snapshot and its ready assets", func(t *testing.T) {
		got := runCLI(base, append([]string{"create"}, pinArgs...)...)
		outputs = append(outputs, got.stdout, got.stderr)
		match := createLine.FindStringSubmatch(got.stdout)
		if got.code != 0 || match == nil || got.stderr != "" {
			t.Fatalf("create = %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
		}
		setID = match[1]
		if snapshotAt, err = time.Parse(time.RFC3339, match[2]); err != nil {
			t.Fatalf("snapshot instant %q: %v", match[2], err)
		}
		atBackup = domainRows(t, source)
		repo, err := backup.OpenRepository(base["PEPICANVAS_BACKUP_DIR"], key)
		if err != nil {
			t.Fatal(err)
		}
		set, err := repo.Load(setID)
		if err != nil {
			t.Fatalf("Load %s: %v", setID, err)
		}
		// Every table of every consumer must carry rows, so the restore
		// proves each of them (CTRL-RESTORE-01, retroactive proof).
		var names, empty []string
		for _, table := range set.Contents.Tables {
			names = append(names, table.Name)
			if table.Rows < 1 {
				empty = append(empty, table.Name)
			}
		}
		if want := baseTables(t, source); !slices.Equal(names, want) || len(empty) != 0 {
			t.Fatalf("set tables = %v, empty %v; want every base table %v with rows", names, empty, want)
		}
		for path, data := range readTree(t, base["PEPICANVAS_BACKUP_DIR"]) {
			if bytes.Contains(data, []byte(emailOne)) || bytes.Contains(data, []byte("media/t1/c1/a1")) || bytes.Contains(data, objects[0].data) {
				t.Fatalf("backup file %s holds plaintext", path)
			}
		}
	}) {
		t.FailNow()
	}

	// A write after the backup lies beyond its recovery point.
	exec(t, source, `INSERT INTO accounts (account_id, email, password_hash, created_at)
VALUES ('cccccccccccccccccccccccccccccccc', 'late@example.test', 'hash-late', now())`)

	t.Run("restore into a clean isolated environment passes and preserves both tenants", func(t *testing.T) {
		e := restoreEnv("restored", "restored")
		makeBucket(t, targetS3, "restored")
		got := runCLI(e, append([]string{"restore"}, pinArgs...)...)
		outputs = append(outputs, got.stdout, got.stderr)
		out := parseRestore(t, got.stdout)
		if got.code != 0 || got.stderr != "" || out.setID != setID || out.result != "PASS" || len(out.problems) != 0 {
			t.Fatalf("restore = %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
		}
		if filepath.Dir(out.runDir) != base["PEPICANVAS_EVIDENCE_DIR"] {
			t.Fatalf("evidence %s is not under the evidence dir", out.runDir)
		}
		if check := evidence.Check(out.runDir, pins(t), time.Now()); check.Classification != evidence.Pass {
			t.Fatalf("evidence = %+v; want PASS", check)
		}
		report := readReport(t, out.runDir)
		if report.Result != backup.ResultPass || report.SetID != setID || !report.SnapshotAt.Equal(snapshotAt) ||
			report.RPOSeconds != out.rpo || report.RTOSeconds != out.rto || report.RPOSeconds < 0 ||
			report.Assets != 4 || report.AssetBytes != 350 || report.PendingOutbox != 5 ||
			report.Reconciliation.Purged != 2 || report.Reconciliation.OrphansDeleted != 0 || !report.Reconciliation.Complete ||
			report.MaxRPOSeconds != 24*60*60 || report.MaxRTOSeconds != 4*60*60 {
			t.Fatalf("report = %+v", report)
		}
		var tables []string
		for _, table := range report.Tables {
			tables = append(tables, table.Name)
			if !table.Match || table.Rows < 1 {
				t.Fatalf("restored table %+v; want rows and a matching fingerprint", table)
			}
		}
		if want := baseTables(t, source); !slices.Equal(tables, want) {
			t.Fatalf("report tables = %v; want every base table %v", tables, want)
		}

		target := openPool(t, e["PEPICANVAS_RESTORE_DATABASE_URL"])
		if restored := domainRows(t, target); !slices.Equal(restored, atBackup) {
			t.Fatalf("restored rows differ from the backup point:\n got %q\nwant %q", restored, atBackup)
		}
		if late := queryStrings(t, target, "SELECT account_id FROM accounts WHERE email = 'late@example.test'"); len(late) != 0 {
			t.Fatalf("a write after the snapshot was restored: %v", late)
		}
		if pending := queryStrings(t, target, "SELECT operation_id || ':' || kind FROM canvas_outbox WHERE settled_at IS NULL ORDER BY 1"); !slices.Equal(pending, []string{
			"op-t1-2:create_object", "op-t1-3:media_usage", "op-t1-4:set_transform", "op-t2-delete:delete_object", "op-t2-delete:media_usage",
		}) {
			t.Fatalf("unsettled outbox rows = %v; want op-t1-2, op-t1-3, the transform op-t1-4 and both records of the delete still retryable", pending)
		}
		if states := queryStrings(t, target, "SELECT asset_id || '=' || state FROM media_assets ORDER BY 1"); !slices.Equal(states, []string{"a1=ready", "a2=ready", "a3=pending", "b1=ready", "b3=ready"}) {
			t.Fatalf("restored asset states = %v", states)
		}
		if len(report.Checks) == 0 {
			t.Fatal("report holds no integrity checks")
		}
		for _, check := range report.Checks {
			if check.Violations != 0 {
				t.Fatalf("integrity check %+v; want no violations", check)
			}
		}
		// US-008 (#21): text objects keep their content and size, at both
		// bounds of the allowed range.
		if texts := queryStrings(t, target, textObjectsQuery); !slices.Equal(texts, []string{"t1/o1=hello:48", "t1/o4=title:200", "t2/o2=note:12"}) {
			t.Fatalf("restored text objects = %v", texts)
		}
		// US-009 (#22): transformed image and video objects keep their place,
		// rotation, top order and natural aspect, and the canvas its revision
		// and next order, so the next transform still goes on top. t2's
		// revision 2 is its delete (US-010), which leaves next_z as it was and
		// takes the deleted o3 out of the list.
		if placed := queryStrings(t, target, placedObjectsQuery); !slices.Equal(placed, []string{
			"t1 revision 4 next_z 7", "t1/o2=10,10 400x225@12.5 z5 aspect 1920x1080", "t1/o3=300,300 304x540@270 z6 aspect 1080x1920",
			"t2 revision 2 next_z 5", "t2/o1=0,0 100x100@0 z1 aspect 100x100",
		}) {
			t.Fatalf("restored placed objects = %v", placed)
		}
		// US-012 (#25): a video object's content is a reference that still
		// resolves to its ready video asset; the object loop below checks that
		// asset's bytes and owner.
		if videos := queryStrings(t, target, videoObjectsQuery); !slices.Equal(videos, []string{"t1/o3=r2>a2:video:media/t1/c1/a2"}) {
			t.Fatalf("restored video objects = %v; want t1/o3 resolving to the ready video a2", videos)
		}
		// US-014 (#26): an audio control keeps its fixed 1x1 transform and no
		// aspect, and its reference still resolves to its ready audio asset,
		// whose bytes and owner the object loop below checks.
		if audios := queryStrings(t, target, audioObjectsQuery); !slices.Equal(audios, []string{"t2/o4=r2>b3:audio:media/t2/c1/b3"}) {
			t.Fatalf("restored audio controls = %v; want t2/o4 resolving to the ready audio b3", audios)
		}
		if controls := queryStrings(t, target, "SELECT tenant_id || '/' || object_id || '@' || x || ',' || y || ':' || width || 'x' || height || ' aspect ' || coalesce(aspect_width::text, 'none') FROM canvas_objects WHERE kind = 'audio' ORDER BY 1"); !slices.Equal(controls, []string{"t2/o4@0,0:1x1 aspect none"}) {
			t.Fatalf("restored audio control transforms = %v", controls)
		}
		// US-010 (#23): the deleted object, its reference and its released
		// asset do not come back; the freed bytes stay free, and the delete's
		// operation is retained, so a retry still replays its result.
		for query, want := range map[string][]string{
			"SELECT object_id FROM canvas_objects WHERE tenant_id = 't2' ORDER BY 1":                                           {"o1", "o2", "o4"},
			"SELECT reference_id FROM media_references WHERE tenant_id = 't2' ORDER BY 1":                                      {"r1", "r2"},
			"SELECT asset_id FROM media_assets WHERE tenant_id = 't2' ORDER BY 1":                                              {"b1", "b3"},
			"SELECT used_bytes::text || '/' || version::text FROM media_usage WHERE tenant_id = 't2'":                          {"50/1"},
			"SELECT revision::text || ':' || object_id FROM canvas_operations WHERE operation_id = 'op-t2-delete'":             {"2:o3"},
			"SELECT kind FROM canvas_outbox WHERE operation_id = 'op-t2-delete' AND correlation_id = 'corr-delete' ORDER BY 1": {"delete_object", "media_usage"},
		} {
			if got := queryStrings(t, target, query); !slices.Equal(got, want) {
				t.Fatalf("%s = %v; want %v", query, got, want)
			}
		}

		var wantKeys []string
		for _, object := range objects {
			if object.ready {
				wantKeys = append(wantKeys, object.key)
			}
		}
		if keys := bucketKeys(t, targetS3, "restored"); !slices.Equal(keys, wantKeys) {
			t.Fatalf("restored objects = %v; want only the ready %v", keys, wantKeys)
		}
		restoredStorage := openTargetStorage(t, e)
		for _, object := range objects {
			body, err := restoredStorage.Open(ctx, object.key)
			if !object.ready {
				if err != media.ErrNotFound {
					t.Fatalf("non-ready %s is servable: %v", object.key, err)
				}
				continue
			}
			if err != nil {
				t.Fatalf("Open %s: %v", object.key, err)
			}
			data, err := io.ReadAll(body)
			_ = body.Close()
			if err != nil || !bytes.Equal(data, object.data) {
				t.Fatalf("restored %s differs: %v", object.key, err)
			}
			stat, err := restoredStorage.Stat(ctx, object.key)
			if err != nil || !stat.Owned || stat.Owner != object.owner {
				t.Fatalf("restored %s owner = %+v, %v; want %+v", object.key, stat.Owner, err, object.owner)
			}
		}
	})

	t.Run("a restore beyond the declared RPO is inconclusive", func(t *testing.T) {
		e := restoreEnv("late", "late")
		makeBucket(t, targetS3, "late")
		got := runCLI(e, append([]string{"restore", "-set", setID, "-max-rpo", "1ns"}, pinArgs...)...)
		outputs = append(outputs, got.stdout, got.stderr)
		out := parseRestore(t, got.stdout)
		if got.code != 1 || got.stderr != "" || out.result != "INCONCLUSIVE" || !slices.Equal(out.problems, []string{"rpo_exceeded"}) {
			t.Fatalf("restore = %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
		}
		if check := evidence.Check(out.runDir, pins(t), time.Now()); check.Classification != evidence.Inconclusive {
			t.Fatalf("evidence = %+v; want INCONCLUSIVE", check)
		}
		report := readReport(t, out.runDir)
		if report.Result != backup.ResultInconclusive || report.MaxRPOSeconds != 0 || report.MaxRTOSeconds != 4*60*60 {
			t.Fatalf("report = %+v", report)
		}
	})

	t.Run("a target that is not clean is refused and left unchanged", func(t *testing.T) {
		e := restoreEnv("dirty", "dirty")
		makeBucket(t, targetS3, "dirty")
		target := openPool(t, e["PEPICANVAS_RESTORE_DATABASE_URL"])
		exec(t, target, "CREATE TABLE intruder (id integer)")
		got := runCLI(e, append([]string{"restore", "-set", setID}, pinArgs...)...)
		outputs = append(outputs, got.stdout, got.stderr)
		out := parseRestore(t, got.stdout)
		if got.code != 1 || got.stderr != "" || out.result != "INCONCLUSIVE" || !slices.Equal(out.problems, []string{"target_not_clean"}) {
			t.Fatalf("restore = %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
		}
		if check := evidence.Check(out.runDir, pins(t), time.Now()); check.Classification != evidence.Inconclusive {
			t.Fatalf("evidence = %+v; want INCONCLUSIVE", check)
		}
		if relations := queryStrings(t, target, "SELECT c.relname::text FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'public'"); !slices.Equal(relations, []string{"intruder"}) {
			t.Fatalf("target relations = %v; want only intruder", relations)
		}
		if keys := bucketKeys(t, targetS3, "dirty"); len(keys) != 0 {
			t.Fatalf("target bucket = %v; want empty", keys)
		}
	})

	t.Run("a tampered set is not restored", func(t *testing.T) {
		tampered := filepath.Join(t.TempDir(), "backups")
		copyTree(t, base["PEPICANVAS_BACKUP_DIR"], tampered)
		dump := filepath.Join(tampered, setID, backup.DumpFile)
		data, err := os.ReadFile(dump)
		if err != nil {
			t.Fatal(err)
		}
		data[len(data)/2] ^= 0xff
		if err := os.WriteFile(dump, data, 0o600); err != nil {
			t.Fatal(err)
		}
		e := restoreEnv("tampered", "tampered").with("PEPICANVAS_BACKUP_DIR", tampered)
		makeBucket(t, targetS3, "tampered")
		got := runCLI(e, append([]string{"restore", "-set", setID}, pinArgs...)...)
		outputs = append(outputs, got.stdout, got.stderr)
		out := parseRestore(t, got.stdout)
		if got.code != 1 || got.stderr != "" || out.result != "INCONCLUSIVE" || !slices.Equal(out.problems, []string{"backup_unverifiable"}) {
			t.Fatalf("restore = %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
		}
		if check := evidence.Check(out.runDir, pins(t), time.Now()); check.Classification != evidence.Inconclusive {
			t.Fatalf("evidence = %+v; want INCONCLUSIVE", check)
		}
		target := openPool(t, e["PEPICANVAS_RESTORE_DATABASE_URL"])
		if err := postgres.CheckEmpty(ctx, target); err != nil {
			t.Fatalf("tampered restore wrote the target database: %v", err)
		}
		if keys := bucketKeys(t, targetS3, "tampered"); len(keys) != 0 {
			t.Fatalf("tampered restore wrote the target bucket: %v", keys)
		}
	})

	t.Run("a restore aimed at the source is refused before anything runs", func(t *testing.T) {
		evidenceDir := filepath.Join(t.TempDir(), "evidence")
		e := base.with(
			"PEPICANVAS_EVIDENCE_DIR", evidenceDir,
			"PEPICANVAS_RESTORE_DATABASE_URL", sourceURL,
			"PEPICANVAS_RESTORE_S3_ENDPOINT", targetS3.Endpoint,
			"PEPICANVAS_RESTORE_S3_BUCKET", "unused",
			"PEPICANVAS_RESTORE_S3_ACCESS_KEY", s3test.AccessKey,
			"PEPICANVAS_RESTORE_S3_SECRET_KEY", s3test.SecretKey,
			"PEPICANVAS_RESTORE_S3_SECURE", "false",
		)
		got := runCLI(e, append([]string{"restore"}, pinArgs...)...)
		outputs = append(outputs, got.stdout, got.stderr)
		want := "backup: PEPICANVAS_RESTORE_DATABASE_URL must not name the source database of PEPICANVAS_DATABASE_URL\n"
		if got.code != 2 || got.stdout != "" || got.stderr != want {
			t.Fatalf("restore = %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
		}
		if _, err := os.Stat(evidenceDir); !os.IsNotExist(err) {
			t.Fatalf("a refused restore created evidence: %v", err)
		}
		if rows := queryStrings(t, source, "SELECT account_id FROM accounts WHERE email = 'late@example.test'"); len(rows) != 1 {
			t.Fatalf("source changed: %v", rows)
		}
	})

	t.Run("a failing dump aborts the new set and keeps the previous one latest", func(t *testing.T) {
		failing := filepath.Join(t.TempDir(), "pg_dump")
		script := "#!/bin/sh\nif [ \"$1\" = --version ]; then exec '" + tools.DumpPath + "' \"$@\"; fi\necho 'dump refused' >&2\nexit 3\n"
		if err := os.WriteFile(failing, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		got := runCLI(base.with("PEPICANVAS_PG_DUMP_PATH", failing), append([]string{"create"}, pinArgs...)...)
		outputs = append(outputs, got.stdout, got.stderr)
		want := "backup: create failed: backup: dump: pgtools: pg_dump: exit status 3: dump refused\n"
		if got.code != 1 || got.stdout != "" || got.stderr != want {
			t.Fatalf("create = %d, stdout %q, stderr %q; want stderr %q", got.code, got.stdout, got.stderr, want)
		}
		repo, err := backup.OpenRepository(base["PEPICANVAS_BACKUP_DIR"], key)
		if err != nil {
			t.Fatal(err)
		}
		sets, err := repo.List()
		if err != nil || len(sets) != 1 || sets[0].ID != setID {
			t.Fatalf("sets = %+v, %v; want only %s", sets, err, setID)
		}
		if latest, err := repo.Latest(); err != nil || latest.ID != setID {
			t.Fatalf("Latest = %s, %v; want %s", latest.ID, err, setID)
		}
	})

	t.Run("prune keeps the only valid set", func(t *testing.T) {
		got := runCLI(base, "prune")
		outputs = append(outputs, got.stdout, got.stderr)
		if got.code != 0 || got.stdout != "pruned 0 sets\npurged 0 evidence runs\n" || got.stderr != "" {
			t.Fatalf("prune = %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
		}
	})
}
