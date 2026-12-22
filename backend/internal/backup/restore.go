package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/enzoruiz/pepicanvas/backend/internal/media"
)

const (
	// ResultPass and ResultInconclusive are the only results of a restore:
	// any problem makes the exercise not valid.
	ResultPass         = "PASS"
	ResultInconclusive = "INCONCLUSIVE"
	// ReportFile is the evidence artifact of a restore, of kind ReportKind.
	ReportFile = "restore-report.json"
	ReportKind = "restore-report"
)

// Problem codes of a restore. A per-table or per-check problem appends ":"
// and the table or check name.
const (
	ProblemUnverifiable    = "backup_unverifiable"
	ProblemTargetNotClean  = "target_not_clean"
	ProblemAssetRestore    = "asset_restore_failed"
	ProblemPostgresRestore = "postgres_restore_failed"
	ProblemFingerprints    = "fingerprints_failed"
	ProblemTableMismatch   = "table_mismatch"
	ProblemMigrate         = "migrate_failed"
	ProblemIntegrityFailed = "integrity_failed"
	ProblemIntegrity       = "integrity"
	ProblemReadyMismatch   = "ready_asset_mismatch"
	ProblemNotConverged    = "reconcile_not_converged"
	ProblemReadyLost       = "ready_asset_lost"
	ProblemPendingOutbox   = "pending_outbox_failed"
	ProblemEvidence        = "evidence_failed"
	ProblemRPOExceeded     = "rpo_exceeded"
	ProblemRTOExceeded     = "rto_exceeded"
	accessOwnerOnly        = "owner-only"
	encryptionAES256GCM    = "aes-256-gcm"
)

// RestoreConfig configures Restore. Every field is required, and
// RetentionDays, MaxRPO and MaxRTO must be positive.
type RestoreConfig struct {
	Repository *Repository
	SetID      string
	Target     Target
	// Objects is the bucket of the isolated target environment.
	Objects media.ObjectStore
	// Reconcile runs one TE-013 reconciliation pass over the target.
	Reconcile     func(ctx context.Context) (media.Report, error)
	Evidence      Evidence
	Now           func() time.Time
	RetentionDays int
	// MaxRPO and MaxRTO are the declared recovery point and time objectives;
	// an observed value above its bound makes the restore INCONCLUSIVE.
	MaxRPO, MaxRTO time.Duration
}

// TableResult is one restored table: its row count in the set and whether its
// fingerprint matched.
type TableResult struct {
	Name  string `json:"name"`
	Rows  int64  `json:"rows"`
	Match bool   `json:"match"`
}

// Reconciliation holds the counters of the reconciliation pass.
type Reconciliation struct {
	Purged         int  `json:"purged"`
	OrphansDeleted int  `json:"orphansDeleted"`
	Unowned        int  `json:"unowned"`
	Young          int  `json:"young"`
	Claimed        int  `json:"claimed"`
	MissingReady   int  `json:"missingReady"`
	Failures       int  `json:"failures"`
	Complete       bool `json:"complete"`
}

// Report is the outcome of a restore exercise, recorded as its evidence. It
// holds counts, table and check names only, and never a storage key or a
// tenant, account, canvas or asset identifier.
type Report struct {
	Result         string         `json:"result"`
	Problems       []string       `json:"problems"`
	SetID          string         `json:"setId"`
	SnapshotAt     time.Time      `json:"snapshotAt"`
	StartedAt      time.Time      `json:"startedAt"`
	FinishedAt     time.Time      `json:"finishedAt"`
	RPOSeconds     int64          `json:"rpoSeconds"`
	RTOSeconds     int64          `json:"rtoSeconds"`
	MaxRPOSeconds  int64          `json:"maxRpoSeconds"`
	MaxRTOSeconds  int64          `json:"maxRtoSeconds"`
	Tables         []TableResult  `json:"tables"`
	Checks         []Check        `json:"checks"`
	Assets         int            `json:"assets"`
	AssetBytes     int64          `json:"assetBytes"`
	PendingOutbox  int64          `json:"pendingOutbox"`
	Reconciliation Reconciliation `json:"reconciliation"`
	Access         string         `json:"access"`
	Encryption     string         `json:"encryption"`
	RetentionDays  int            `json:"retentionDays"`
}

// Restore restores a set into a clean, isolated target: assets first, then
// PostgreSQL, then it proves the result with fingerprints, migrations,
// integrity checks, asset ownership and a reconciliation pass. Evaluation
// stops at the first failing stage; an observed RPO or RTO above its
// declared bound adds a problem after the stages. The result is PASS only without problems,
// otherwise INCONCLUSIVE, and the report is always completed as evidence. The
// error is non-nil only for an invalid config or failed evidence.
func Restore(ctx context.Context, config RestoreConfig) (Report, error) {
	if config.Repository == nil || config.Target == nil || config.Objects == nil || config.Reconcile == nil ||
		config.Evidence == nil || config.Now == nil || config.RetentionDays <= 0 || config.MaxRPO <= 0 || config.MaxRTO <= 0 {
		return Report{}, fmt.Errorf("%w: incomplete restore config", ErrInvalidSet)
	}
	report := Report{
		Problems: []string{}, Tables: []TableResult{}, Checks: []Check{}, SetID: config.SetID,
		StartedAt: config.Now().UTC(), Access: accessOwnerOnly, Encryption: encryptionAES256GCM,
		RetentionDays: config.RetentionDays,
		MaxRPOSeconds: int64(config.MaxRPO / time.Second), MaxRTOSeconds: int64(config.MaxRTO / time.Second),
	}
	run := restoreRun{config: config, report: &report}
	run.stages(ctx)

	// The declared bounds are checked after the stages, so their problems
	// come last; RPO is known only once the set is loaded.
	report.FinishedAt = config.Now().UTC()
	if !report.SnapshotAt.IsZero() {
		rpo := report.StartedAt.Sub(report.SnapshotAt)
		report.RPOSeconds = int64(rpo / time.Second)
		if rpo > config.MaxRPO {
			report.Problems = append(report.Problems, ProblemRPOExceeded)
		}
	}
	rto := report.FinishedAt.Sub(report.StartedAt)
	report.RTOSeconds = int64(rto / time.Second)
	if rto > config.MaxRTO {
		report.Problems = append(report.Problems, ProblemRTOExceeded)
	}
	report.Result = ResultPass
	if len(report.Problems) > 0 {
		report.Result = ResultInconclusive
	}
	data, err := json.Marshal(report)
	if err == nil {
		err = config.Evidence.Add(ReportFile, ReportKind, data)
	}
	if err == nil {
		err = config.Evidence.Complete(report.Result, report.FinishedAt)
	}
	if err != nil {
		report.Result = ResultInconclusive
		report.Problems = append(report.Problems, ProblemEvidence)
		return report, fmt.Errorf("backup: restore evidence: %w", err)
	}
	return report, nil
}

type restoreRun struct {
	config RestoreConfig
	report *Report
	set    Set
}

func (r *restoreRun) fail(problems ...string) bool {
	r.report.Problems = append(r.report.Problems, problems...)
	return false
}

// stages runs each stage in order until one fails.
func (r *restoreRun) stages(ctx context.Context) {
	for _, stage := range []func(context.Context) bool{
		r.verify, r.checkClean, r.restoreAssets, r.restorePostgres, r.compareTables, r.migrate,
		r.checkIntegrity, r.checkReady, r.reconcile, r.pendingOutbox,
	} {
		if !stage(ctx) {
			return
		}
	}
}

func (r *restoreRun) verify(context.Context) bool {
	set, err := r.config.Repository.Load(r.config.SetID)
	if err != nil || r.config.Repository.Verify(r.config.SetID) != nil {
		return r.fail(ProblemUnverifiable)
	}
	r.set = set
	r.report.SnapshotAt = set.Contents.SnapshotAt.UTC()
	for _, table := range set.Contents.Tables {
		r.report.Tables = append(r.report.Tables, TableResult{Name: table.Name, Rows: table.Rows})
	}
	r.report.Assets = len(set.Contents.Assets)
	for _, asset := range set.Contents.Assets {
		r.report.AssetBytes += asset.Bytes
	}
	return true
}

// checkClean refuses a target database or bucket that holds anything, before
// anything is written to it.
func (r *restoreRun) checkClean(ctx context.Context) bool {
	if r.config.Target.CheckEmpty(ctx) != nil {
		return r.fail(ProblemTargetNotClean)
	}
	objects, err := r.config.Objects.List(ctx, "", 1)
	if err != nil || len(objects) > 0 {
		return r.fail(ProblemTargetNotClean)
	}
	return true
}

func (r *restoreRun) restoreAssets(ctx context.Context) bool {
	for _, asset := range r.set.Contents.Assets {
		if r.putAsset(ctx, asset) != nil {
			return r.fail(ProblemAssetRestore)
		}
	}
	return true
}

func (r *restoreRun) putAsset(ctx context.Context, asset Asset) error {
	body, err := r.config.Repository.Open(r.set.ID, asset.File)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	return r.config.Objects.Put(ctx, asset.StorageKey, ownerOf(asset), body, asset.Bytes)
}

func ownerOf(asset Asset) media.Owner {
	return media.Owner{Key: media.CanvasKey{TenantID: asset.TenantID, CanvasID: asset.CanvasID}, AssetID: asset.AssetID}
}

func (r *restoreRun) restorePostgres(ctx context.Context) bool {
	dump, err := r.config.Repository.Open(r.set.ID, DumpFile)
	if err == nil {
		err = r.config.Target.Restore(ctx, dump)
		_ = dump.Close()
	}
	if err != nil {
		return r.fail(ProblemPostgresRestore)
	}
	return true
}

// compareTables requires the restored tables to equal the set's by name, row
// count and digest, before migrations change anything.
func (r *restoreRun) compareTables(ctx context.Context) bool {
	restored, err := r.config.Target.Fingerprints(ctx)
	if err != nil {
		return r.fail(ProblemFingerprints)
	}
	got := map[string]Table{}
	for _, table := range restored {
		got[table.Name] = table
	}
	mismatched := map[string]bool{}
	for i, table := range r.set.Contents.Tables {
		match, ok := got[table.Name]
		r.report.Tables[i].Match = ok && match == table
		if !r.report.Tables[i].Match {
			mismatched[table.Name] = true
		}
		delete(got, table.Name)
	}
	for name := range got {
		mismatched[name] = true
	}
	if len(mismatched) == 0 {
		return true
	}
	names := make([]string, 0, len(mismatched))
	for name := range mismatched {
		names = append(names, ProblemTableMismatch+":"+name)
	}
	sort.Strings(names)
	return r.fail(names...)
}

func (r *restoreRun) migrate(ctx context.Context) bool {
	if r.config.Target.Migrate(ctx) != nil {
		return r.fail(ProblemMigrate)
	}
	return true
}

func (r *restoreRun) checkIntegrity(ctx context.Context) bool {
	checks, err := r.config.Target.Integrity(ctx)
	if err != nil {
		return r.fail(ProblemIntegrityFailed)
	}
	r.report.Checks = append(r.report.Checks, checks...)
	problems := []string{}
	for _, check := range checks {
		if check.Violations != 0 {
			problems = append(problems, ProblemIntegrity+":"+check.Name)
		}
	}
	return len(problems) == 0 || r.fail(problems...)
}

// checkReady requires the restored ready assets to be exactly the set's, each
// stored under its key with its own owner, so no account sees another's bytes.
func (r *restoreRun) checkReady(ctx context.Context) bool {
	ready, err := r.config.Target.ReadyAssets(ctx)
	if err != nil || len(ready) != len(r.set.Contents.Assets) {
		return r.fail(ProblemReadyMismatch)
	}
	for i, asset := range r.set.Contents.Assets {
		row := ready[i]
		row.File = asset.File
		if row != asset {
			return r.fail(ProblemReadyMismatch)
		}
	}
	if err := r.statReady(ctx); err != nil {
		return r.fail(ProblemReadyMismatch)
	}
	return true
}

var errOwner = errors.New("backup: object owner differs from its asset")

func (r *restoreRun) statReady(ctx context.Context) error {
	for _, asset := range r.set.Contents.Assets {
		object, err := r.config.Objects.Stat(ctx, asset.StorageKey)
		if err != nil {
			return err
		}
		if !object.Owned || object.Owner != ownerOf(asset) {
			return errOwner
		}
	}
	return nil
}

// reconcile runs the TE-013 reconciler, which must converge without deleting
// anything, and then requires every ready object to still be stored.
func (r *restoreRun) reconcile(ctx context.Context) bool {
	result, err := r.config.Reconcile(ctx)
	r.report.Reconciliation = Reconciliation{
		Purged: result.Purged, OrphansDeleted: result.OrphansDeleted, Unowned: result.Unowned,
		Young: result.Young, Claimed: result.Claimed, MissingReady: result.MissingReady,
		Failures: result.Failures, Complete: result.Complete,
	}
	if err != nil || !result.Complete || result.Failures != 0 || result.MissingReady != 0 || result.OrphansDeleted != 0 {
		return r.fail(ProblemNotConverged)
	}
	if r.statReady(ctx) != nil {
		return r.fail(ProblemReadyLost)
	}
	return true
}

func (r *restoreRun) pendingOutbox(ctx context.Context) bool {
	pending, err := r.config.Target.PendingOutbox(ctx)
	if err != nil {
		return r.fail(ProblemPendingOutbox)
	}
	r.report.PendingOutbox = pending
	return true
}
