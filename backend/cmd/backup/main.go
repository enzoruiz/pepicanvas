// Command backup creates joint encrypted backups of PostgreSQL and the ready
// media assets, restores them into a clean, isolated environment that it
// proves with integrity checks and a reconciliation pass, and prunes old sets
// and expired evidence runs.
//
//	backup create  -manifest <release manifest json> -gomod <go.mod> -lock <package-lock.json>
//	backup restore -manifest <release manifest json> -gomod <go.mod> -lock <package-lock.json> [-set <id>|latest] [-retention-days 90] [-max-rpo 24h] [-max-rto 4h]
//	backup prune   [-retention-days 14]
//
// Every subcommand reads:
//
//	PEPICANVAS_BACKUP_DIR       backup repository, mode 0700 (required)
//	PEPICANVAS_BACKUP_KEY       standard base64 AES-256 key, 32 bytes (secret, required)
//
// create and restore load the release pins from the three files and require
// both PostgreSQL client tools to report the pinned PostgreSQL version:
//
//	PEPICANVAS_PG_DUMP_PATH     pg_dump binary (default pg_dump)
//	PEPICANVAS_PG_RESTORE_PATH  pg_restore binary (default pg_restore)
//
// create reads the source environment of the server, which it only reads:
// PEPICANVAS_DATABASE_URL and PEPICANVAS_S3_ENDPOINT, _BUCKET, _ACCESS_KEY,
// _SECRET_KEY and _SECURE (default true). It prints one line:
//
//	backup <setId> committed: <n> assets, <bytes> bytes, snapshot <RFC 3339 instant>
//
// restore reads the isolated target, PEPICANVAS_RESTORE_DATABASE_URL and
// PEPICANVAS_RESTORE_S3_ENDPOINT, _BUCKET, _ACCESS_KEY, _SECRET_KEY and
// _SECURE (default true), and PEPICANVAS_EVIDENCE_DIR, where it records the
// exercise as a TE-015 run. It refuses a target database or bucket that is
// the source one of PEPICANVAS_DATABASE_URL or PEPICANVAS_S3_ENDPOINT and
// PEPICANVAS_S3_BUCKET. It never serves HTTP. -max-rpo and -max-rto are the
// declared RPO and RTO as positive Go durations; an observed value above its
// bound adds the problem rpo_exceeded or rto_exceeded. It prints:
//
//	restore <setId>: <PASS|INCONCLUSIVE> rpo=<seconds>s rto=<seconds>s evidence <run dir>
//	problem <code>                      (one line per problem)
//
// prune removes sets older than the retention, always keeping the newest
// valid set, and prints "pruned <n> sets". When PEPICANVAS_EVIDENCE_DIR is
// set it also removes the evidence runs whose retention expired and the
// INCOMPLETE runs older than 24 hours, and prints "purged <n> evidence runs".
//
// Exit status is 0 on success, 1 when the work failed or a restore is not
// PASS, and 2 on a usage or configuration error, before anything runs.
// Errors name variables and stages, never their values.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/backup"
	"github.com/enzoruiz/pepicanvas/backend/internal/evidence"
	"github.com/enzoruiz/pepicanvas/backend/internal/latency"
	"github.com/enzoruiz/pepicanvas/backend/internal/media"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/correlation"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/pgtools"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/postgres"
	"github.com/enzoruiz/pepicanvas/backend/internal/platform/s3"
	"github.com/enzoruiz/pepicanvas/backend/internal/secret"
)

const usage = `usage: backup create -manifest <release-manifest.json> -gomod <go.mod> -lock <package-lock.json>
       backup restore -manifest <release-manifest.json> -gomod <go.mod> -lock <package-lock.json> [-set <id>|latest] [-retention-days <days>] [-max-rpo <duration>] [-max-rto <duration>]
       backup prune [-retention-days <days>]`

const (
	// restoreScenario names the restore exercise in its evidence.
	restoreScenario = "backup-restore"
	operatorRole    = "operator"
	latestSet       = "latest"
)

const (
	exitFailed = 1
	exitUsage  = 2
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	c := &command{getenv: getenv, stdout: stdout, stderr: stderr}
	if len(args) == 0 {
		return c.usage()
	}
	switch args[0] {
	case "create":
		return c.create(ctx, args[1:])
	case "restore":
		return c.restore(ctx, args[1:])
	case "prune":
		return c.prune(args[1:])
	default:
		return c.usage()
	}
}

// command holds the output and every secret value read so far, which are
// redacted from any message.
type command struct {
	getenv         func(string) string
	stdout, stderr io.Writer
	secrets        []string
}

func (c *command) usage() int {
	fmt.Fprintln(c.stderr, usage)
	return exitUsage
}

// fail prints one error line and returns code.
func (c *command) fail(code int, format string, args ...any) int {
	message := fmt.Sprintf(format, args...)
	for _, value := range c.secrets {
		if value != "" {
			message = strings.ReplaceAll(message, value, "[REDACTED]")
		}
	}
	fmt.Fprintln(c.stderr, "backup: "+secret.Scrub(message))
	return code
}

// require returns the values of names, or the first missing name.
func (c *command) require(names ...string) (map[string]string, string) {
	values := map[string]string{}
	for _, name := range names {
		value := c.getenv(name)
		if value == "" {
			return nil, name
		}
		values[name] = value
	}
	return values, ""
}

// secret records a secret value, and the passwords of a URL (in its userinfo
// or its password query parameter), for redaction.
func (c *command) secret(value string) {
	c.secrets = append(c.secrets, value)
	parsed, err := url.Parse(value)
	if err != nil {
		return
	}
	if parsed.User != nil {
		if password, ok := parsed.User.Password(); ok && password != "" {
			c.secrets = append(c.secrets, password)
		}
	}
	if password := parsed.Query().Get("password"); password != "" {
		c.secrets = append(c.secrets, password)
	}
}

// pinFlags are the release pin files of create and restore.
type pinFlags struct {
	manifest, goMod, lock *string
}

func addPinFlags(flags *flag.FlagSet) pinFlags {
	return pinFlags{
		manifest: flags.String("manifest", "", "release manifest JSON"),
		goMod:    flags.String("gomod", "", "backend go.mod"),
		lock:     flags.String("lock", "", "frontend package-lock.json"),
	}
}

func (p pinFlags) set() bool { return *p.manifest != "" && *p.goMod != "" && *p.lock != "" }

func newFlags(name string) *flag.FlagSet {
	flags := flag.NewFlagSet("backup "+name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	return flags
}

func validRetention(days int) bool { return days >= 1 && days <= evidence.MaxRetentionDays }

// positiveDuration parses a Go duration that must be above zero.
func positiveDuration(value string) (time.Duration, bool) {
	duration, err := time.ParseDuration(value)
	return duration, err == nil && duration > 0
}

// repositoryKey reads the common repository variables.
func (c *command) repositoryKey() (string, backup.Key, int) {
	values, missing := c.require("PEPICANVAS_BACKUP_DIR", "PEPICANVAS_BACKUP_KEY")
	if missing != "" {
		return "", backup.Key{}, c.fail(exitUsage, "%s is required", missing)
	}
	c.secret(values["PEPICANVAS_BACKUP_KEY"])
	key, err := backup.ParseKey(values["PEPICANVAS_BACKUP_KEY"])
	if err != nil {
		return "", backup.Key{}, c.fail(exitUsage, "PEPICANVAS_BACKUP_KEY must be 32 bytes in standard base64")
	}
	return values["PEPICANVAS_BACKUP_DIR"], key, 0
}

// storageConfig reads one bucket configuration from the variables of prefix.
func (c *command) storageConfig(prefix string) (s3.Config, int) {
	values, missing := c.require(prefix+"ENDPOINT", prefix+"BUCKET", prefix+"ACCESS_KEY", prefix+"SECRET_KEY")
	if missing != "" {
		return s3.Config{}, c.fail(exitUsage, "%s is required", missing)
	}
	c.secret(values[prefix+"ACCESS_KEY"])
	c.secret(values[prefix+"SECRET_KEY"])
	secure := true
	switch c.getenv(prefix + "SECURE") {
	case "", "true":
	case "false":
		secure = false
	default:
		return s3.Config{}, c.fail(exitUsage, "%sSECURE must be true or false", prefix)
	}
	return s3.Config{
		Endpoint:  values[prefix+"ENDPOINT"],
		Bucket:    values[prefix+"BUCKET"],
		AccessKey: secret.New(secret.KindPassword, values[prefix+"ACCESS_KEY"]),
		SecretKey: secret.New(secret.KindPassword, values[prefix+"SECRET_KEY"]),
		Secure:    secure,
	}, 0
}

// databaseURL reads a required PostgreSQL URL; pg_dump and pg_restore take
// only URLs, so their password can be moved out of argv.
func (c *command) databaseURL(name string) (string, int) {
	value, missing := c.require(name)
	if missing != "" {
		return "", c.fail(exitUsage, "%s is required", missing)
	}
	c.secret(value[name])
	parsed, err := url.Parse(value[name])
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") || parsed.Opaque != "" {
		return "", c.fail(exitUsage, "%s must be a postgres:// or postgresql:// URL", name)
	}
	return value[name], 0
}

// prepare loads the pins and checks the client tools against them.
func (c *command) prepare(ctx context.Context, pins pinFlags) (latency.Pins, pgtools.Tools, int) {
	loaded, err := latency.LoadPins(*pins.manifest, *pins.goMod, *pins.lock)
	if err != nil {
		return latency.Pins{}, pgtools.Tools{}, c.fail(exitUsage, "%v", err)
	}
	tools := pgtools.Tools{
		DumpPath:    valueOr(c.getenv("PEPICANVAS_PG_DUMP_PATH"), "pg_dump"),
		RestorePath: valueOr(c.getenv("PEPICANVAS_PG_RESTORE_PATH"), "pg_restore"),
	}
	if err := tools.CheckVersion(ctx, loaded.PostgreSQL); err != nil {
		return latency.Pins{}, pgtools.Tools{}, c.fail(exitUsage, "PostgreSQL client tools: %v", err)
	}
	return loaded, tools, 0
}

func (c *command) create(ctx context.Context, args []string) int {
	flags := newFlags("create")
	pins := addPinFlags(flags)
	if err := flags.Parse(args); err != nil || !pins.set() || flags.NArg() != 0 {
		return c.usage()
	}
	dir, key, code := c.repositoryKey()
	if code != 0 {
		return code
	}
	databaseURL, code := c.databaseURL("PEPICANVAS_DATABASE_URL")
	if code != 0 {
		return code
	}
	storageConfig, code := c.storageConfig("PEPICANVAS_S3_")
	if code != 0 {
		return code
	}
	loaded, tools, code := c.prepare(ctx, pins)
	if code != 0 {
		return code
	}

	repo, err := backup.OpenRepository(dir, key)
	if err != nil {
		return c.fail(exitFailed, "backup repository: %v", err)
	}
	pool, err := postgres.Open(ctx, databaseURL)
	if err != nil {
		return c.fail(exitFailed, "source database: %v", err)
	}
	defer pool.Close()
	storage, err := s3.Open(ctx, storageConfig)
	if err != nil {
		return c.fail(exitFailed, "source bucket: %v", err)
	}
	set, err := backup.Create(ctx, backup.CreateConfig{
		Repository: repo, Source: source{pool: pool}, Dumper: dumper{tools: tools, databaseURL: databaseURL},
		Objects: storage, Release: loaded.Release, PostgreSQL: loaded.PostgreSQL, Now: time.Now,
	})
	if err != nil {
		return c.fail(exitFailed, "create failed: %v", err)
	}
	var total int64
	for _, asset := range set.Contents.Assets {
		total += asset.Bytes
	}
	fmt.Fprintf(c.stdout, "backup %s committed: %d assets, %d bytes, snapshot %s\n",
		set.ID, len(set.Contents.Assets), total, set.Contents.SnapshotAt.UTC().Format(time.RFC3339Nano))
	return 0
}

func (c *command) restore(ctx context.Context, args []string) int {
	flags := newFlags("restore")
	pins := addPinFlags(flags)
	setID := flags.String("set", latestSet, "set ID, or latest")
	retentionDays := flags.Int("retention-days", 90, "evidence retention in days")
	maxRPOFlag := flags.String("max-rpo", "24h", "declared recovery point objective")
	maxRTOFlag := flags.String("max-rto", "4h", "declared recovery time objective")
	if err := flags.Parse(args); err != nil || !pins.set() || flags.NArg() != 0 || *setID == "" {
		return c.usage()
	}
	if !validRetention(*retentionDays) {
		return c.fail(exitUsage, "-retention-days must be between 1 and %d", evidence.MaxRetentionDays)
	}
	maxRPO, ok := positiveDuration(*maxRPOFlag)
	if !ok {
		return c.fail(exitUsage, "-max-rpo must be a positive duration")
	}
	maxRTO, ok := positiveDuration(*maxRTOFlag)
	if !ok {
		return c.fail(exitUsage, "-max-rto must be a positive duration")
	}
	dir, key, code := c.repositoryKey()
	if code != 0 {
		return code
	}
	databaseURL, code := c.databaseURL("PEPICANVAS_RESTORE_DATABASE_URL")
	if code != 0 {
		return code
	}
	storageConfig, code := c.storageConfig("PEPICANVAS_RESTORE_S3_")
	if code != 0 {
		return code
	}
	evidenceDir, missing := c.require("PEPICANVAS_EVIDENCE_DIR")
	if missing != "" {
		return c.fail(exitUsage, "%s is required", missing)
	}
	c.secret(c.getenv("PEPICANVAS_DATABASE_URL"))
	if sameDatabase(databaseURL, c.getenv("PEPICANVAS_DATABASE_URL")) {
		return c.fail(exitUsage, "PEPICANVAS_RESTORE_DATABASE_URL must not name the source database of PEPICANVAS_DATABASE_URL")
	}
	if strings.EqualFold(storageConfig.Endpoint, c.getenv("PEPICANVAS_S3_ENDPOINT")) && storageConfig.Bucket == c.getenv("PEPICANVAS_S3_BUCKET") {
		return c.fail(exitUsage, "PEPICANVAS_RESTORE_S3_ENDPOINT and PEPICANVAS_RESTORE_S3_BUCKET must not name the source bucket of PEPICANVAS_S3_ENDPOINT and PEPICANVAS_S3_BUCKET")
	}
	loaded, tools, code := c.prepare(ctx, pins)
	if code != 0 {
		return code
	}

	repo, err := backup.OpenRepository(dir, key)
	if err != nil {
		return c.fail(exitFailed, "backup repository: %v", err)
	}
	if *setID == latestSet {
		latest, err := repo.Latest()
		if err != nil {
			return c.fail(exitFailed, "no valid backup set: %v", err)
		}
		*setID = latest.ID
	}
	pool, err := postgres.Open(ctx, databaseURL)
	if err != nil {
		return c.fail(exitFailed, "restore database: %v", err)
	}
	defer pool.Close()
	storage, err := s3.Open(ctx, storageConfig)
	if err != nil {
		return c.fail(exitFailed, "restore bucket: %v", err)
	}
	reconciler, err := media.NewReconciler(media.ReconcilerConfig{Store: postgres.NewMediaStore(pool), Storage: storage})
	if err != nil {
		return c.fail(exitFailed, "reconciler: %v", err)
	}
	defer func() { _ = reconciler.Close(context.Background()) }()
	correlationID, err := correlation.New()
	if err != nil {
		return c.fail(exitFailed, "correlation: %v", err)
	}
	// The run begins before anything is restored, so an interrupted restore
	// leaves an INCOMPLETE run.
	run, err := evidence.Begin(evidenceDir["PEPICANVAS_EVIDENCE_DIR"], evidence.Run{
		Scenario: restoreScenario, StartedAt: time.Now(), CorrelationID: correlationID,
		Versions: loaded, Role: operatorRole, RetentionDays: *retentionDays,
	})
	if err != nil {
		return c.fail(exitFailed, "evidence: %v", err)
	}
	report, restoreErr := backup.Restore(ctx, backup.RestoreConfig{
		Repository: repo, SetID: *setID, Target: target{pool: pool, tools: tools, databaseURL: databaseURL},
		Objects: storage,
		Reconcile: func(ctx context.Context) (media.Report, error) {
			return reconciler.Run(ctx, correlationID.String())
		},
		Evidence: run, Now: time.Now, RetentionDays: *retentionDays, MaxRPO: maxRPO, MaxRTO: maxRTO,
	})
	fmt.Fprintf(c.stdout, "restore %s: %s rpo=%ds rto=%ds evidence %s\n",
		*setID, report.Result, report.RPOSeconds, report.RTOSeconds, run.Dir())
	for _, problem := range report.Problems {
		fmt.Fprintf(c.stdout, "problem %s\n", problem)
	}
	if restoreErr != nil {
		return c.fail(exitFailed, "%v", restoreErr)
	}
	if report.Result != backup.ResultPass {
		return exitFailed
	}
	return 0
}

func (c *command) prune(args []string) int {
	flags := newFlags("prune")
	retentionDays := flags.Int("retention-days", 14, "backup retention in days")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return c.usage()
	}
	if !validRetention(*retentionDays) {
		return c.fail(exitUsage, "-retention-days must be between 1 and %d", evidence.MaxRetentionDays)
	}
	dir, key, code := c.repositoryKey()
	if code != 0 {
		return code
	}
	repo, err := backup.OpenRepository(dir, key)
	if err != nil {
		return c.fail(exitFailed, "backup repository: %v", err)
	}
	removed, err := repo.Prune(time.Now(), *retentionDays)
	if err != nil {
		return c.fail(exitFailed, "prune failed after %d sets: %v", removed, err)
	}
	fmt.Fprintf(c.stdout, "pruned %d sets\n", removed)
	evidenceDir := c.getenv("PEPICANVAS_EVIDENCE_DIR")
	if evidenceDir == "" {
		return 0
	}
	purged, err := evidence.Purge(evidenceDir, time.Now())
	if err != nil {
		return c.fail(exitFailed, "evidence purge failed after %d runs: %v", purged, err)
	}
	fmt.Fprintf(c.stdout, "purged %d evidence runs\n", purged)
	return 0
}

// sameDatabase reports whether two PostgreSQL URLs name the same database on
// the same server, whatever their credentials or options.
func sameDatabase(a, b string) bool {
	if b == "" {
		return false
	}
	first, errA := url.Parse(a)
	second, errB := url.Parse(b)
	if errA != nil || errB != nil {
		return a == b
	}
	return databaseName(first) == databaseName(second)
}

func databaseName(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	return strings.ToLower(u.Hostname()) + ":" + port + "/" + strings.TrimPrefix(u.Path, "/")
}

func valueOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
