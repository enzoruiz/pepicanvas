package backup

import (
	"context"
	"errors"
	"io"
	"time"
)

// ErrTargetNotEmpty reports a restore target that already holds relations; a
// restore only ever loads into a clean, isolated database.
var ErrTargetNotEmpty = errors.New("backup: restore target is not empty")

// Check is one integrity query run on a restored database; any violation
// makes the restore not valid.
type Check struct {
	Name       string `json:"name"`
	Violations int64  `json:"violations"`
}

// Snapshot is one consistent, read-only view of the source database. The dump,
// the table fingerprints and the ready assets of a set all come from it.
type Snapshot interface {
	ID() string
	TakenAt() time.Time
	ServerVersion() string
	Tables(ctx context.Context) ([]Table, error)
	ReadyAssets(ctx context.Context) ([]Asset, error)
	Close() error
}

// Source opens snapshots of the source database.
type Source interface {
	OpenSnapshot(ctx context.Context) (Snapshot, error)
}

// Dumper writes a pg_dump archive taken at the exported snapshot snapshotID.
type Dumper interface {
	Dump(ctx context.Context, snapshotID string, w io.Writer) error
}

// ObjectReader reads source objects by storage key.
type ObjectReader interface {
	Open(ctx context.Context, key string) (io.ReadCloser, error)
}

// Target is the clean, isolated database a set is restored into.
type Target interface {
	// CheckEmpty fails, with ErrTargetNotEmpty when it holds relations,
	// unless the database is empty.
	CheckEmpty(ctx context.Context) error
	Restore(ctx context.Context, r io.Reader) error
	Fingerprints(ctx context.Context) ([]Table, error)
	Migrate(ctx context.Context) error
	Integrity(ctx context.Context) ([]Check, error)
	PendingOutbox(ctx context.Context) (int64, error)
	ReadyAssets(ctx context.Context) ([]Asset, error)
}

// Evidence records the durable manifest of a restore exercise; an
// *evidence.Writer satisfies it.
type Evidence interface {
	Add(name, kind string, data []byte) error
	Complete(result string, completedAt time.Time) error
}
