package postgres

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/enzoruiz/pepicanvas/backend/internal/backup"
)

// readSettings fix the text form of every value, so the same rows give the
// same fingerprint on the source and on the restored database.
const readSettings = `SET LOCAL TimeZone = 'UTC';
SET LOCAL DateStyle = 'ISO';
SET LOCAL IntervalStyle = 'postgres';
SET LOCAL extra_float_digits = 1`

// integrityChecks run in this order; each counts the rows that break one
// invariant between domain, quota and outbox.
var integrityChecks = []struct{ name, query string }{
	{"usage_used_matches_ready", `SELECT count(*) FROM media_usage u
WHERE u.used_bytes <> (SELECT coalesce(sum(a.declared_bytes), 0) FROM media_assets a
  WHERE a.tenant_id = u.tenant_id AND a.canvas_id = u.canvas_id AND a.state = 'ready')`},
	{"usage_reserved_matches_pending", `SELECT count(*) FROM media_usage u
WHERE u.reserved_bytes <> (SELECT coalesce(sum(a.declared_bytes), 0) FROM media_assets a
  WHERE a.tenant_id = u.tenant_id AND a.canvas_id = u.canvas_id AND a.state = 'pending')`},
	{"reference_targets_ready", `SELECT count(*) FROM media_references r
JOIN media_assets a USING (tenant_id, canvas_id, asset_id)
WHERE a.state <> 'ready'`},
	{"outbox_revision_not_ahead", `SELECT count(*) FROM canvas_outbox o
LEFT JOIN canvases c USING (tenant_id, canvas_id)
WHERE o.kind <> 'media_usage' AND (c.revision IS NULL OR o.revision > c.revision)`},
	{"outbox_usage_version_not_ahead", `SELECT count(*) FROM canvas_outbox o
LEFT JOIN media_usage u USING (tenant_id, canvas_id)
WHERE o.kind = 'media_usage' AND (u.version IS NULL OR (o.mutation ->> 'version')::bigint > u.version)`},
}

// Snapshot is a read-only repeatable read transaction whose snapshot is
// exported for pg_dump. It holds one connection until Close and is not safe
// for concurrent use.
type Snapshot struct {
	tx            pgx.Tx
	id            string
	takenAt       time.Time
	serverVersion string
}

// OpenSnapshot starts the transaction and exports its snapshot.
func OpenSnapshot(ctx context.Context, pool *pgxpool.Pool) (*Snapshot, error) {
	tx, err := beginRead(ctx, pool)
	if err != nil {
		return nil, err
	}
	s := &Snapshot{tx: tx}
	err = tx.QueryRow(ctx, `SELECT pg_export_snapshot(), transaction_timestamp(), current_setting('server_version')`).
		Scan(&s.id, &s.takenAt, &s.serverVersion)
	if err != nil {
		_ = tx.Rollback(context.Background())
		return nil, fmt.Errorf("postgres: export snapshot: %w", err)
	}
	s.takenAt = s.takenAt.UTC()
	return s, nil
}

// ID is the exported snapshot to pass to pg_dump --snapshot.
func (s *Snapshot) ID() string { return s.id }

// TakenAt is the start of the snapshot transaction, in UTC.
func (s *Snapshot) TakenAt() time.Time { return s.takenAt }

// ServerVersion is the server_version setting of the source.
func (s *Snapshot) ServerVersion() string { return s.serverVersion }

// Tables fingerprints every base table of schema public at the snapshot.
func (s *Snapshot) Tables(ctx context.Context) ([]backup.Table, error) {
	return tables(ctx, s.tx)
}

// ReadyAssets lists the ready assets at the snapshot.
func (s *Snapshot) ReadyAssets(ctx context.Context) ([]backup.Asset, error) {
	return readyAssets(ctx, s.tx)
}

// Close ends the transaction; the snapshot ID is invalid afterwards.
func (s *Snapshot) Close() { _ = s.tx.Rollback(context.Background()) }

// CheckEmpty fails with backup.ErrTargetNotEmpty when schema public holds any
// relation.
func CheckEmpty(ctx context.Context, pool *pgxpool.Pool) error {
	var relations int64
	err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'public'`).Scan(&relations)
	if err != nil {
		return fmt.Errorf("postgres: count target relations: %w", err)
	}
	if relations > 0 {
		return fmt.Errorf("%w: schema public has %d relations", backup.ErrTargetNotEmpty, relations)
	}
	return nil
}

// Fingerprints fingerprints every base table of schema public as Tables does.
func Fingerprints(ctx context.Context, pool *pgxpool.Pool) ([]backup.Table, error) {
	return inRead(ctx, pool, tables)
}

// ReadyAssets lists the ready assets of the database.
func ReadyAssets(ctx context.Context, pool *pgxpool.Pool) ([]backup.Asset, error) {
	return inRead(ctx, pool, readyAssets)
}

// Integrity runs every integrity check on one snapshot of the database.
func Integrity(ctx context.Context, pool *pgxpool.Pool) ([]backup.Check, error) {
	return inRead(ctx, pool, func(ctx context.Context, tx pgx.Tx) ([]backup.Check, error) {
		checks := make([]backup.Check, 0, len(integrityChecks))
		for _, check := range integrityChecks {
			var violations int64
			if err := tx.QueryRow(ctx, check.query).Scan(&violations); err != nil {
				return nil, fmt.Errorf("postgres: integrity check %s: %w", check.name, err)
			}
			checks = append(checks, backup.Check{Name: check.name, Violations: violations})
		}
		return checks, nil
	})
}

// PendingOutbox counts the outbox rows not settled yet; they stay retryable
// after a restore.
func PendingOutbox(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	var pending int64
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM canvas_outbox WHERE settled_at IS NULL`).Scan(&pending); err != nil {
		return 0, fmt.Errorf("postgres: count pending outbox: %w", err)
	}
	return pending, nil
}

func beginRead(ctx context.Context, pool *pgxpool.Pool) (pgx.Tx, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("postgres: begin read: %w", err)
	}
	if _, err := tx.Exec(ctx, readSettings); err != nil {
		_ = tx.Rollback(context.Background())
		return nil, fmt.Errorf("postgres: read settings: %w", err)
	}
	return tx, nil
}

func inRead[T any](ctx context.Context, pool *pgxpool.Pool, read func(context.Context, pgx.Tx) (T, error)) (T, error) {
	tx, err := beginRead(ctx, pool)
	if err != nil {
		var zero T
		return zero, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	return read(ctx, tx)
}

// tables digests each table as the hex SHA-256 of its rows in text form,
// sorted bytewise and joined by newlines; an empty table digests "".
func tables(ctx context.Context, tx pgx.Tx) ([]backup.Table, error) {
	rows, err := tx.Query(ctx, `SELECT table_name FROM information_schema.tables
WHERE table_schema = 'public' AND table_type = 'BASE TABLE'`)
	if err != nil {
		return nil, fmt.Errorf("postgres: list tables: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("postgres: list tables: %w", err)
	}
	slices.Sort(names)
	result := make([]backup.Table, 0, len(names))
	for _, name := range names {
		table := backup.Table{Name: name}
		query := `SELECT count(*), encode(sha256(convert_to(coalesce(string_agg(t::text, E'\n' ORDER BY t::text COLLATE "C"), ''), 'UTF8')), 'hex') FROM ` +
			pgx.Identifier{"public", name}.Sanitize() + ` AS t`
		if err := tx.QueryRow(ctx, query).Scan(&table.Rows, &table.Digest); err != nil {
			return nil, fmt.Errorf("postgres: fingerprint %s: %w", name, err)
		}
		result = append(result, table)
	}
	return result, nil
}

func readyAssets(ctx context.Context, tx pgx.Tx) ([]backup.Asset, error) {
	rows, err := tx.Query(ctx, `SELECT tenant_id, canvas_id, asset_id, kind, storage_key, declared_bytes
FROM media_assets WHERE state = 'ready'
ORDER BY tenant_id COLLATE "C", canvas_id COLLATE "C", asset_id COLLATE "C"`)
	if err != nil {
		return nil, fmt.Errorf("postgres: list ready assets: %w", err)
	}
	assets, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (backup.Asset, error) {
		var a backup.Asset
		err := row.Scan(&a.TenantID, &a.CanvasID, &a.AssetID, &a.Kind, &a.StorageKey, &a.Bytes)
		return a, err
	})
	if err != nil {
		return nil, fmt.Errorf("postgres: list ready assets: %w", err)
	}
	return assets, nil
}
