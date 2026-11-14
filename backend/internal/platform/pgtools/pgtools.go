// Package pgtools runs the external pg_dump and pg_restore binaries. The
// database password travels only through PGPASSWORD, never through argv, and
// the child sees no other PG* or PEPICANVAS_* variable.
package pgtools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/enzoruiz/pepicanvas/backend/internal/secret"
)

const (
	// maxStderrBytes bounds the tool stderr quoted in an error.
	maxStderrBytes = 512
	// captureStderrBytes is how much stderr is kept before scrubbing, so a
	// URL cut at the bound is still recognized.
	captureStderrBytes = 4096
	// waitDelay bounds how long I/O may outlive a killed tool.
	waitDelay = 5 * time.Second
)

var (
	ErrInvalidURL      = errors.New("pgtools: database URL must be a postgres:// or postgresql:// URL")
	ErrInvalidSnapshot = errors.New("pgtools: invalid snapshot ID")
	ErrVersionMismatch = errors.New("pgtools: client version does not match the pinned PostgreSQL version")

	versionPattern  = regexp.MustCompile(`^(pg_dump|pg_restore) \(PostgreSQL\) ([0-9]+(?:\.[0-9]+)*)(?:\s|$)`)
	snapshotPattern = regexp.MustCompile(`^[0-9A-Fa-f]+-[0-9A-Fa-f]+(?:-[0-9]+)?$`)
)

// Tools holds the paths of the client binaries.
type Tools struct {
	DumpPath    string
	RestorePath string
}

// Version returns the version both tools report; it fails unless they agree.
func (t Tools) Version(ctx context.Context) (string, error) {
	dump, err := toolVersion(ctx, "pg_dump", t.DumpPath)
	if err != nil {
		return "", err
	}
	restore, err := toolVersion(ctx, "pg_restore", t.RestorePath)
	if err != nil {
		return "", err
	}
	if dump != restore {
		return "", fmt.Errorf("%w: pg_dump %s and pg_restore %s differ", ErrVersionMismatch, dump, restore)
	}
	return dump, nil
}

// CheckVersion fails unless both tools report exactly want, the release pin
// of PostgreSQL.
func (t Tools) CheckVersion(ctx context.Context, want string) error {
	got, err := t.Version(ctx)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("%w: tools are %s, release pins %s", ErrVersionMismatch, got, want)
	}
	return nil
}

func toolVersion(ctx context.Context, name, path string) (string, error) {
	var out bytes.Buffer
	if err := run(ctx, name, path, []string{"--version"}, "", nil, &limitedBuffer{buf: &out, limit: 256}); err != nil {
		return "", err
	}
	match := versionPattern.FindStringSubmatch(strings.TrimSpace(out.String()))
	if match == nil || match[1] != name {
		return "", fmt.Errorf("pgtools: %s --version printed an unrecognized version", name)
	}
	return match[2], nil
}

// Dump writes a custom-format archive of the database at the exported
// snapshot snapshotID to w.
func (t Tools) Dump(ctx context.Context, databaseURL, snapshotID string, w io.Writer) error {
	if !snapshotPattern.MatchString(snapshotID) {
		return ErrInvalidSnapshot
	}
	dbname, password, err := splitPassword(databaseURL)
	if err != nil {
		return err
	}
	args := []string{"--format=custom", "--no-owner", "--no-acl", "--snapshot=" + snapshotID, "--dbname=" + dbname}
	return run(ctx, "pg_dump", t.DumpPath, args, password, nil, w)
}

// Restore loads the custom-format archive read from r into the database in
// one transaction, stopping at the first error.
func (t Tools) Restore(ctx context.Context, databaseURL string, r io.Reader) error {
	dbname, password, err := splitPassword(databaseURL)
	if err != nil {
		return err
	}
	args := []string{"--no-owner", "--no-acl", "--exit-on-error", "--single-transaction", "--dbname=" + dbname}
	return run(ctx, "pg_restore", t.RestorePath, args, password, r, nil)
}

// splitPassword removes the password from the userinfo and the query of a
// PostgreSQL URL and returns it separately.
func splitPassword(databaseURL string) (string, string, error) {
	parsed, err := url.Parse(databaseURL)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") || parsed.Opaque != "" {
		return "", "", ErrInvalidURL
	}
	var password string
	if parsed.User != nil {
		password, _ = parsed.User.Password()
		parsed.User = url.User(parsed.User.Username())
	}
	query := parsed.Query()
	if query.Has("password") {
		password = query.Get("password")
		query.Del("password")
		parsed.RawQuery = query.Encode()
	}
	return parsed.String(), password, nil
}

func run(ctx context.Context, name, path string, args []string, password string, stdin io.Reader, stdout io.Writer) error {
	if path == "" {
		return fmt.Errorf("pgtools: %s path is not configured", name)
	}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = childEnv(password)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = &limitedBuffer{buf: &stderr, limit: captureStderrBytes}
	cmd.WaitDelay = waitDelay
	isolate(cmd)
	err := cmd.Run()
	if err == nil {
		return nil
	}
	status := "failed to run"
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		status = ctx.Err().Error()
	case errors.As(err, &exit):
		status = exit.Error()
	case errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission):
		status = "cannot execute " + filepath.Base(path)
	}
	message := fmt.Sprintf("pgtools: %s: %s", name, status)
	if text := scrub(stderr.String(), password); text != "" {
		message += ": " + text
	}
	return errors.New(message)
}

// childEnv is the current environment without any libpq or application
// variable, plus the password when there is one.
func childEnv(password string) []string {
	var env []string
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "PG") || strings.HasPrefix(entry, "PEPICANVAS_") {
			continue
		}
		env = append(env, entry)
	}
	if password != "" {
		env = append(env, "PGPASSWORD="+password)
	}
	return env
}

func scrub(text, password string) string {
	if password != "" {
		text = strings.ReplaceAll(text, password, "[REDACTED]")
	}
	text = strings.TrimSpace(secret.Scrub(text))
	if len(text) > maxStderrBytes {
		text = text[:maxStderrBytes]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	return text
}

// limitedBuffer keeps the first limit bytes and discards the rest, so a
// chatty tool never blocks or grows memory.
type limitedBuffer struct {
	buf   *bytes.Buffer
	limit int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.limit - l.buf.Len(); room > 0 {
		l.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}
