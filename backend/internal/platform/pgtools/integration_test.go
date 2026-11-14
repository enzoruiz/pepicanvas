package pgtools_test

import (
	"bytes"
	"context"
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres/pgtest"
)

func TestPinnedToolsDumpAndRestoreIntoAnEmptyDatabase(t *testing.T) {
	ctx := context.Background()
	tools := pgtest.ClientTools(t)
	server := pgtest.Start(t)
	version, err := tools.Version(ctx)
	if err != nil || version != "17.4" {
		t.Fatalf("Version = %q, %v; want 17.4", version, err)
	}

	source := server.DSN(t)
	conn, err := pgx.Connect(ctx, source)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `CREATE TABLE notes (id integer PRIMARY KEY, body text NOT NULL);
		INSERT INTO notes VALUES (1, 'one'), (2, 'two'), (3, 'three')`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if _, err := conn.Exec(ctx, "CREATE DATABASE restored"); err != nil {
		t.Fatalf("create database: %v", err)
	}

	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	var snapshot string
	if err := tx.QueryRow(ctx, "SELECT pg_export_snapshot()").Scan(&snapshot); err != nil {
		t.Fatalf("export snapshot: %v", err)
	}
	var archive bytes.Buffer
	if err := tools.Dump(ctx, source, snapshot, &archive); err != nil {
		t.Fatalf("Dump: %v", err)
	}
	_ = tx.Rollback(ctx)

	target, err := url.Parse(source)
	if err != nil {
		t.Fatal(err)
	}
	target.Path = "/restored"
	if err := tools.Restore(ctx, target.String(), &archive); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	restored, err := pgx.Connect(ctx, target.String())
	if err != nil {
		t.Fatalf("connect restored: %v", err)
	}
	defer restored.Close(ctx)
	var got string
	if err := restored.QueryRow(ctx, "SELECT string_agg(id || '=' || body, ',' ORDER BY id) FROM notes").Scan(&got); err != nil {
		t.Fatalf("read restored: %v", err)
	}
	if got != "1=one,2=two,3=three" {
		t.Fatalf("restored notes = %q", got)
	}
}
