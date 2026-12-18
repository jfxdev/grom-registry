package migrations

import (
	"context"
	"fmt"

	"github.com/uptrace/bun"
)

func init() {
	Collection.MustRegister(addScheduledMaintenance, preventScheduledMaintenanceRollback)
}

// addScheduledMaintenance stores the opt-in retention schedule with the
// versioned repository policy set, records how each lifecycle run was
// triggered, and adds the database state that keeps background maintenance
// idempotent per window across restarts and replicas.
func addScheduledMaintenance(ctx context.Context, db *bun.DB) error {
	columns := []struct{ table, column, definition string }{
		{"registry_repositories", "retention_schedule_enabled", "BOOLEAN NOT NULL DEFAULT FALSE"},
		{"registry_repositories", "retention_schedule_max_deletions", "INTEGER NOT NULL DEFAULT 50 CHECK (retention_schedule_max_deletions BETWEEN 1 AND 1000)"},
		{"lifecycle_runs", "trigger_kind", "TEXT NOT NULL DEFAULT 'manual' CHECK (trigger_kind IN ('manual', 'scheduled'))"},
	}
	for _, column := range columns {
		exists, err := tableColumnExists(ctx, db, column.table, column.column)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		if _, err := db.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", column.table, column.column, column.definition)); err != nil {
			return fmt.Errorf("add %s.%s: %w", column.table, column.column, err)
		}
	}
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS automation_jobs (
			job_key TEXT PRIMARY KEY,
			window_at TIMESTAMP NULL,
			status TEXT NOT NULL,
			message TEXT NOT NULL DEFAULT '',
			run_id TEXT NOT NULL DEFAULT '',
			started_at TIMESTAMP NULL,
			completed_at TIMESTAMP NULL,
			updated_at TIMESTAMP NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS garbage_collection_runs (
			id TEXT PRIMARY KEY,
			trigger_kind TEXT NOT NULL CHECK (trigger_kind IN ('manual', 'scheduled')),
			actor_id TEXT NOT NULL,
			status TEXT NOT NULL,
			message TEXT NOT NULL DEFAULT '',
			started_at TIMESTAMP NOT NULL,
			completed_at TIMESTAMP NULL,
			bytes_before BIGINT NULL,
			bytes_after BIGINT NULL,
			reclaimed_bytes BIGINT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_garbage_collection_runs_started ON garbage_collection_runs(started_at)`,
		`CREATE INDEX IF NOT EXISTS idx_registry_manifests_deleted_at ON registry_manifests(deleted_at)`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("create scheduled maintenance state: %w", err)
		}
	}
	return nil
}

// Rolling back would silently re-enable deletion paths without their
// recorded schedule state; restore a backup instead.
func preventScheduledMaintenanceRollback(context.Context, *bun.DB) error {
	return fmt.Errorf("scheduled maintenance migration cannot be rolled back")
}
