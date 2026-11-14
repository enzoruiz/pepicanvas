package pgtools_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/platform/pgtools"
)

const (
	testPassword = "s3cr3t-Pass"
	testURL      = "postgres://backup:" + testPassword + "@db.internal:5432/pepicanvas?sslmode=disable"
	strippedURL  = "postgres://backup@db.internal:5432/pepicanvas?sslmode=disable"
	testSnapshot = "00000003-0000001B-1"
)

// fake writes an executable shell script that records its argv, environment
// and stdin into dir, then runs body.
func fake(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do printf '%s\\n' \"$a\"; done > '" + dir + "/" + name + ".argv'\n" +
		"env > '" + dir + "/" + name + ".env'\n" +
		body + "\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func setHostileEnv(t *testing.T) {
	t.Setenv("PGPASSWORD", "stale-password")
	t.Setenv("PGHOST", "elsewhere")
	t.Setenv("PGSERVICEFILE", "/nonexistent")
	t.Setenv("PEPICANVAS_DATABASE_URL", "postgres://x:y@z/w")
	t.Setenv("PEPICANVAS_BACKUP_KEY", "key-material")
	t.Setenv("KEEP_ME", "1")
}

func assertChildEnv(t *testing.T, envFile, wantPassword string) {
	t.Helper()
	var password []string
	keep := false
	for _, line := range readLines(t, envFile) {
		name, value, _ := strings.Cut(line, "=")
		switch {
		case name == "PGPASSWORD":
			password = append(password, value)
		case strings.HasPrefix(name, "PG") || strings.HasPrefix(name, "PEPICANVAS_"):
			t.Errorf("child environment keeps %s", name)
		case name == "KEEP_ME":
			keep = value == "1"
		}
	}
	if wantPassword == "" {
		if len(password) != 0 {
			t.Errorf("child PGPASSWORD = %q, want unset", password)
		}
	} else if len(password) != 1 || password[0] != wantPassword {
		t.Errorf("child PGPASSWORD = %q, want [%q]", password, wantPassword)
	}
	if !keep {
		t.Error("child environment lost unrelated variable KEEP_ME")
	}
}

func assertNoSecret(t *testing.T, args []string) {
	t.Helper()
	for _, arg := range args {
		if strings.Contains(arg, testPassword) {
			t.Fatalf("argv %q carries the password", args)
		}
	}
}

func TestDumpPassesSnapshotAndPasswordOnlyThroughEnvironment(t *testing.T) {
	setHostileEnv(t)
	dir := t.TempDir()
	tools := pgtools.Tools{DumpPath: fake(t, dir, "pg_dump", "printf 'ARCHIVE\\000bytes'")}
	var out bytes.Buffer
	if err := tools.Dump(context.Background(), testURL, testSnapshot, &out); err != nil {
		t.Fatalf("Dump: %v", err)
	}
	if out.String() != "ARCHIVE\x00bytes" {
		t.Fatalf("Dump wrote %q, want the tool stdout", out.String())
	}
	args := readLines(t, filepath.Join(dir, "pg_dump.argv"))
	want := []string{"--format=custom", "--no-owner", "--no-acl", "--snapshot=" + testSnapshot, "--dbname=" + strippedURL}
	if strings.Join(args, "\n") != strings.Join(want, "\n") {
		t.Fatalf("argv = %q, want %q", args, want)
	}
	assertNoSecret(t, args)
	assertChildEnv(t, filepath.Join(dir, "pg_dump.env"), testPassword)
}

func TestRestoreStreamsStdinAndPasswordOnlyThroughEnvironment(t *testing.T) {
	setHostileEnv(t)
	dir := t.TempDir()
	tools := pgtools.Tools{RestorePath: fake(t, dir, "pg_restore", "cat > '"+dir+"/stdin'")}
	input := "ARCHIVE\x00bytes\n" + strings.Repeat("x", 1<<16)
	if err := tools.Restore(context.Background(), testURL, strings.NewReader(input)); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "stdin"))
	if err != nil || string(got) != input {
		t.Fatalf("tool stdin = %d bytes (%v), want the %d input bytes", len(got), err, len(input))
	}
	args := readLines(t, filepath.Join(dir, "pg_restore.argv"))
	want := []string{"--no-owner", "--no-acl", "--exit-on-error", "--single-transaction", "--dbname=" + strippedURL}
	if strings.Join(args, "\n") != strings.Join(want, "\n") {
		t.Fatalf("argv = %q, want %q", args, want)
	}
	assertNoSecret(t, args)
	assertChildEnv(t, filepath.Join(dir, "pg_restore.env"), testPassword)
}

func TestPasswordInQueryMovesToEnvironment(t *testing.T) {
	setHostileEnv(t)
	dir := t.TempDir()
	tools := pgtools.Tools{DumpPath: fake(t, dir, "pg_dump", "")}
	url := "postgresql://backup@db.internal/pepicanvas?password=" + testPassword + "&sslmode=require"
	if err := tools.Dump(context.Background(), url, testSnapshot, &bytes.Buffer{}); err != nil {
		t.Fatalf("Dump: %v", err)
	}
	args := readLines(t, filepath.Join(dir, "pg_dump.argv"))
	assertNoSecret(t, args)
	if last := args[len(args)-1]; last != "--dbname=postgresql://backup@db.internal/pepicanvas?sslmode=require" {
		t.Fatalf("dbname argument = %q", last)
	}
	assertChildEnv(t, filepath.Join(dir, "pg_dump.env"), testPassword)
}

func TestURLWithoutPasswordLeavesPGPASSWORDUnset(t *testing.T) {
	setHostileEnv(t)
	dir := t.TempDir()
	tools := pgtools.Tools{DumpPath: fake(t, dir, "pg_dump", "")}
	if err := tools.Dump(context.Background(), strippedURL, testSnapshot, &bytes.Buffer{}); err != nil {
		t.Fatalf("Dump: %v", err)
	}
	assertChildEnv(t, filepath.Join(dir, "pg_dump.env"), "")
}

func TestRejectsNonPostgresURLsAndBadSnapshots(t *testing.T) {
	dir := t.TempDir()
	tools := pgtools.Tools{DumpPath: fake(t, dir, "pg_dump", ""), RestorePath: fake(t, dir, "pg_restore", "")}
	for _, url := range []string{
		"host=db.internal user=backup password=" + testPassword,
		"mysql://backup:" + testPassword + "@db.internal/pepicanvas",
		"",
	} {
		err := tools.Dump(context.Background(), url, testSnapshot, &bytes.Buffer{})
		if !errors.Is(err, pgtools.ErrInvalidURL) {
			t.Errorf("Dump(%q) error = %v, want ErrInvalidURL", url, err)
		}
		if err != nil && strings.Contains(err.Error(), testPassword) {
			t.Errorf("Dump(%q) error %q leaks the password", url, err)
		}
		if err := tools.Restore(context.Background(), url, strings.NewReader("")); !errors.Is(err, pgtools.ErrInvalidURL) {
			t.Errorf("Restore(%q) error = %v, want ErrInvalidURL", url, err)
		}
	}
	for _, snapshot := range []string{"", "--create", "00000003-0000001B-1 x"} {
		if err := tools.Dump(context.Background(), testURL, snapshot, &bytes.Buffer{}); err == nil {
			t.Errorf("Dump with snapshot %q succeeded", snapshot)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "pg_dump.argv")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a rejected call ran the tool (stat: %v)", err)
	}
}

func TestFailureReportsToolAndScrubbedBoundedStderr(t *testing.T) {
	dir := t.TempDir()
	noise := strings.Repeat("e", 2000)
	body := "echo 'pg_dump: error: connection to " + testURL + " failed' >&2\n" +
		"echo 'password " + testPassword + " rejected' >&2\n" +
		"echo '" + noise + "' >&2\nexit 3"
	tools := pgtools.Tools{DumpPath: fake(t, dir, "pg_dump", body), RestorePath: fake(t, dir, "pg_restore", body)}
	for name, run := range map[string]func() error{
		"pg_dump": func() error {
			return tools.Dump(context.Background(), testURL, testSnapshot, &bytes.Buffer{})
		},
		"pg_restore": func() error { return tools.Restore(context.Background(), testURL, strings.NewReader("")) },
	} {
		err := run()
		if err == nil {
			t.Fatalf("%s: failing tool returned nil", name)
		}
		text := err.Error()
		if !strings.Contains(text, name) || !strings.Contains(text, "exit status 3") {
			t.Errorf("%s error %q does not name the tool and exit status", name, text)
		}
		if strings.Contains(text, testPassword) || strings.Contains(text, testURL) || strings.Contains(text, strippedURL) {
			t.Errorf("%s error %q leaks the URL or password", name, text)
		}
		if !strings.Contains(text, "pg_dump: error: connection to") {
			t.Errorf("%s error %q lost the stderr text", name, text)
		}
		if strings.Contains(text, noise[:600]) || len(text) > 512+200 {
			t.Errorf("%s error is %d bytes, want stderr bounded to 512 bytes", name, len(text))
		}
	}
}

func TestCancelStopsTheToolProcessGroup(t *testing.T) {
	dir := t.TempDir()
	tools := pgtools.Tools{DumpPath: fake(t, dir, "pg_dump", "sleep 30 &\nsleep 30\n")}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	started := time.Now()
	err := tools.Dump(ctx, testURL, testSnapshot, &bytes.Buffer{})
	if err == nil || time.Since(started) > 10*time.Second {
		t.Fatalf("Dump after cancel = %v in %s, want a prompt error", err, time.Since(started))
	}
}

func TestVersionParsesBothTools(t *testing.T) {
	dir := t.TempDir()
	tools := pgtools.Tools{
		DumpPath:    fake(t, dir, "pg_dump", "echo 'pg_dump (PostgreSQL) 17.4'"),
		RestorePath: fake(t, dir, "pg_restore", "echo 'pg_restore (PostgreSQL) 17.4 (Debian 17.4-1.pgdg120+2)'"),
	}
	version, err := tools.Version(context.Background())
	if err != nil || version != "17.4" {
		t.Fatalf("Version = %q, %v; want 17.4", version, err)
	}
	if got := readLines(t, filepath.Join(dir, "pg_dump.argv")); strings.Join(got, " ") != "--version" {
		t.Fatalf("pg_dump argv = %q, want [--version]", got)
	}
	if err := tools.CheckVersion(context.Background(), "17.4"); err != nil {
		t.Fatalf("CheckVersion(17.4): %v", err)
	}
	if err := tools.CheckVersion(context.Background(), "17.5"); !errors.Is(err, pgtools.ErrVersionMismatch) {
		t.Fatalf("CheckVersion(17.5) = %v, want ErrVersionMismatch", err)
	}
}

func TestVersionRejectsMismatchedOrUnparsableTools(t *testing.T) {
	dir := t.TempDir()
	for name, tools := range map[string]pgtools.Tools{
		"different versions": {
			DumpPath:    fake(t, dir, "pg_dump", "echo 'pg_dump (PostgreSQL) 17.4'"),
			RestorePath: fake(t, dir, "pg_restore", "echo 'pg_restore (PostgreSQL) 16.6'"),
		},
		"wrong tool": {
			DumpPath:    fake(t, dir, "dump_as_restore", "echo 'pg_restore (PostgreSQL) 17.4'"),
			RestorePath: fake(t, dir, "restore_ok", "echo 'pg_restore (PostgreSQL) 17.4'"),
		},
		"garbage": {
			DumpPath:    fake(t, dir, "garbage", "echo 'hello'"),
			RestorePath: fake(t, dir, "restore_ok2", "echo 'pg_restore (PostgreSQL) 17.4'"),
		},
	} {
		if version, err := tools.Version(context.Background()); err == nil {
			t.Errorf("%s: Version = %q, want an error", name, version)
		}
		if err := tools.CheckVersion(context.Background(), "17.4"); err == nil {
			t.Errorf("%s: CheckVersion(17.4) succeeded", name)
		}
	}
}
