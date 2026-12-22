package main

import (
	"context"
	"io"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/enzoruiz/pepicanvas/backend/internal/backup"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/pgtools"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres"
)

// source opens snapshots of the source database for backup.Create.
type source struct {
	pool *pgxpool.Pool
}

func (s source) OpenSnapshot(ctx context.Context) (backup.Snapshot, error) {
	opened, err := postgres.OpenSnapshot(ctx, s.pool)
	if err != nil {
		return nil, err
	}
	return snapshot{opened}, nil
}

// snapshot adapts postgres.Snapshot, whose Close cannot fail.
type snapshot struct {
	*postgres.Snapshot
}

func (s snapshot) Close() error {
	s.Snapshot.Close()
	return nil
}

// dumper runs pg_dump against the source database URL.
type dumper struct {
	tools       pgtools.Tools
	databaseURL string
}

func (d dumper) Dump(ctx context.Context, snapshotID string, w io.Writer) error {
	return d.tools.Dump(ctx, d.databaseURL, snapshotID, w)
}

// target is the isolated restore database: pg_restore loads it and the
// postgres backup queries prove it.
type target struct {
	pool        *pgxpool.Pool
	tools       pgtools.Tools
	databaseURL string
}

func (t target) CheckEmpty(ctx context.Context) error { return postgres.CheckEmpty(ctx, t.pool) }

func (t target) Restore(ctx context.Context, r io.Reader) error {
	return t.tools.Restore(ctx, t.databaseURL, r)
}

func (t target) Fingerprints(ctx context.Context) ([]backup.Table, error) {
	return postgres.Fingerprints(ctx, t.pool)
}

func (t target) Migrate(ctx context.Context) error { return postgres.Migrate(ctx, t.pool) }

func (t target) Integrity(ctx context.Context) ([]backup.Check, error) {
	return postgres.Integrity(ctx, t.pool)
}

func (t target) PendingOutbox(ctx context.Context) (int64, error) {
	return postgres.PendingOutbox(ctx, t.pool)
}

func (t target) ReadyAssets(ctx context.Context) ([]backup.Asset, error) {
	return postgres.ReadyAssets(ctx, t.pool)
}
