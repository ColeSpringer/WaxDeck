package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/colespringer/waxdeck/server/internal/db"
	"github.com/colespringer/waxdeck/server/internal/restore"
	"github.com/colespringer/waxdeck/server/internal/service"
	"github.com/colespringer/waxdeck/server/internal/supervise"
)

// stagedRestore is what applying a staged restore did, for the steps that
// settle what it replaced.
type stagedRestore struct {
	applied   bool
	report    *restore.Report
	plan      stagedPlan
	liveMints int64
}

// applyStagedRestore applies the staged restore, when one is marked.
func applyStagedRestore(dataDir, backupDir string, log *slog.Logger) (stagedRestore, error) {
	// A staged restore applies before anything opens a database: the
	// marker survives any failure here, so a crash retries at the next
	// start and a refusing error leaves the operator in charge.
	plan := readStagedPlan(dataDir)
	// Read before the swap: the restored database carries an older count.
	liveMints := service.PeekCatalogMints(dataDir)
	restoreApplied, restoreReport, err := restore.Apply(dataDir, backupDir, log, service.VetRestore)
	if err != nil {
		return stagedRestore{}, fmt.Errorf("applying staged restore: %w", err)
	}
	if restoreApplied {
		log.Info("restore applied", "backup", restoreReport.BackupID, "archive", restoreReport.FileName)
	}
	return stagedRestore{applied: restoreApplied, report: restoreReport, plan: plan, liveMints: liveMints}, nil
}

// settleStore settles what a restore left in the store.
func settleStore(ctx context.Context, store *db.DB, staged stagedRestore) error {
	if !staged.applied {
		return nil
	}
	// Fresh stream generations mint at open; every outstanding client
	// cursor answers sync-reset instead of silently reading the restored
	// history.
	return service.ResetSyncAfterRestore(ctx, store, staged.liveMints)
}

// startBackups settles what a stop or an applied restore left of the
// backups and starts their runner.
func startBackups(ctx context.Context, group *supervise.Group, svc *service.Library, staged stagedRestore, log *slog.Logger) {
	svc.Backups.SweepTempFiles(ctx)
	if staged.applied {
		if err := svc.Backups.PostRestoreSweep(ctx, service.RestoreReportLike{
			BackupID:   staged.report.BackupID,
			FileName:   staged.report.FileName,
			SetAside:   staged.report.SetAside,
			Casualties: staged.plan.SealedCasualties,
			Backup:     staged.plan.Backup,
		}); err != nil {
			log.Warn("post-restore sweep", "err", err)
		}
		svc.Backups.TakeInRestored(ctx)
	}
	// After the restored backup is back as it was: its row was copied
	// while it ran.
	svc.Backups.SettleInterrupted(ctx)
	group.Go(ctx, "backup-runner", svc.Backups.RunQueued)
}

// stagedPlan is what the restore marker says beyond what Apply acts on.
type stagedPlan struct {
	SealedCasualties []service.SealedCasualty `json:"sealedCasualties"`
	Backup           *service.Backup          `json:"backup"`
}

// readStagedPlan reads the marker before Apply removes it, so the
// post-restore sweep can put the backup back in the list and record what
// went pending re-auth.
func readStagedPlan(dataDir string) stagedPlan {
	var plan stagedPlan
	raw, err := os.ReadFile(filepath.Join(dataDir, "restore-staged.json"))
	if err != nil {
		return stagedPlan{}
	}
	if err := json.Unmarshal(raw, &plan); err != nil {
		return stagedPlan{}
	}
	return plan
}
