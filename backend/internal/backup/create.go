package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// CreateConfig configures Create. Every field is required.
type CreateConfig struct {
	Repository *Repository
	Source     Source
	Dumper     Dumper
	// Objects reads the bytes of each ready asset by storage key.
	Objects ObjectReader
	Release string
	// PostgreSQL is the pinned server version, such as 17.4; the source
	// server must report exactly this version.
	PostgreSQL string
	Now        func() time.Time
}

// Create backs up the source database and its ready assets at one snapshot:
// the dump, the table fingerprints and the asset list all come from it. The
// set is committed last, so any failure aborts the new set and leaves every
// earlier set untouched.
func Create(ctx context.Context, config CreateConfig) (set Set, err error) {
	if config.Repository == nil || config.Source == nil || config.Dumper == nil || config.Objects == nil ||
		config.Release == "" || config.PostgreSQL == "" || config.Now == nil {
		return Set{}, fmt.Errorf("%w: incomplete create config", ErrInvalidSet)
	}
	snapshot, err := config.Source.OpenSnapshot(ctx)
	if err != nil {
		return Set{}, fmt.Errorf("backup: open snapshot: %w", err)
	}
	defer func() {
		if closeErr := snapshot.Close(); closeErr != nil && err == nil {
			set, err = Set{}, fmt.Errorf("backup: close snapshot: %w", closeErr)
		}
	}()
	if version := snapshot.ServerVersion(); version != config.PostgreSQL && !strings.HasPrefix(version, config.PostgreSQL+" ") {
		return Set{}, fmt.Errorf("backup: server version %q is not the pinned %q", version, config.PostgreSQL)
	}

	writer, err := config.Repository.Begin(config.Now())
	if err != nil {
		return Set{}, err
	}
	contents, err := fill(ctx, config, snapshot, writer)
	if err == nil {
		err = writer.Commit(contents, config.Now())
	}
	if err != nil {
		if abortErr := writer.Abort(); abortErr != nil && !errors.Is(abortErr, ErrInvalidSet) {
			err = errors.Join(err, abortErr)
		}
		return Set{}, err
	}
	return config.Repository.Load(writer.ID())
}

// fill writes the dump and every ready asset of the snapshot into the set.
func fill(ctx context.Context, config CreateConfig, snapshot Snapshot, writer *SetWriter) (Contents, error) {
	if err := writeFile(writer, DumpFile, func(w io.Writer) error {
		return config.Dumper.Dump(ctx, snapshot.ID(), w)
	}); err != nil {
		return Contents{}, fmt.Errorf("backup: dump: %w", err)
	}
	tables, err := snapshot.Tables(ctx)
	if err != nil {
		return Contents{}, fmt.Errorf("backup: table fingerprints: %w", err)
	}
	assets, err := snapshot.ReadyAssets(ctx)
	if err != nil {
		return Contents{}, fmt.Errorf("backup: ready assets: %w", err)
	}
	for i := range assets {
		assets[i].File = fmt.Sprintf("asset-%06d", i+1)
		if err := copyAsset(ctx, config.Objects, writer, assets[i]); err != nil {
			return Contents{}, fmt.Errorf("backup: asset %d: %w", i+1, err)
		}
	}
	return Contents{
		SnapshotAt: snapshot.TakenAt().UTC(), Release: config.Release, PostgreSQL: config.PostgreSQL,
		Tables: tables, Assets: assets,
	}, nil
}

func copyAsset(ctx context.Context, objects ObjectReader, writer *SetWriter, asset Asset) error {
	body, err := objects.Open(ctx, asset.StorageKey)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	return writeFile(writer, asset.File, func(w io.Writer) error {
		// One byte past the declared size is enough to detect a longer object.
		copied, err := io.Copy(w, io.LimitReader(body, asset.Bytes+1))
		if err != nil {
			return err
		}
		if copied != asset.Bytes {
			return fmt.Errorf("copied a different byte count than the %d declared", asset.Bytes)
		}
		return nil
	})
}

// writeFile writes one set file; on error the caller aborts the whole set.
func writeFile(writer *SetWriter, name string, write func(io.Writer) error) error {
	file, err := writer.Create(name)
	if err != nil {
		return err
	}
	if err := write(file); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
