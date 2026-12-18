package migrations

import (
	"context"
	"testing"
	"time"

	"github.com/uptrace/bun"
)

func TestAddScheduledMaintenance(t *testing.T) {
	ctx := context.Background()
	check := func(t *testing.T, db *bun.DB, table string) {
		t.Helper()
		for _, statement := range []string{
			table + " registry_repositories (id TEXT PRIMARY KEY)",
			table + " lifecycle_runs (id TEXT PRIMARY KEY)",
			table + " registry_manifests (id TEXT PRIMARY KEY, deleted_at TIMESTAMP NULL)",
			"INSERT INTO registry_repositories VALUES ('legacy')",
			"INSERT INTO lifecycle_runs VALUES ('legacy-run')",
		} {
			if _, err := db.ExecContext(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		for range 2 {
			if err := addScheduledMaintenance(ctx, db); err != nil {
				t.Fatal(err)
			}
		}
		var schedule struct {
			Enabled      bool `bun:"retention_schedule_enabled"`
			MaxDeletions int  `bun:"retention_schedule_max_deletions"`
		}
		if err := db.NewRaw("SELECT retention_schedule_enabled, retention_schedule_max_deletions FROM registry_repositories WHERE id = 'legacy'").Scan(ctx, &schedule); err != nil {
			t.Fatal(err)
		}
		if schedule.Enabled || schedule.MaxDeletions != 50 {
			t.Fatalf("legacy repository schedule = %+v, want disabled with 50 deletions", schedule)
		}
		var trigger string
		if err := db.NewRaw("SELECT trigger_kind FROM lifecycle_runs WHERE id = 'legacy-run'").Scan(ctx, &trigger); err != nil || trigger != "manual" {
			t.Fatalf("legacy lifecycle trigger = %q, %v", trigger, err)
		}
		if _, err := db.ExecContext(ctx, "UPDATE registry_repositories SET retention_schedule_max_deletions = 0"); err == nil {
			t.Fatal("a zero deletion limit was accepted")
		}
		if _, err := db.ExecContext(ctx, "UPDATE lifecycle_runs SET trigger_kind = 'cron'"); err == nil {
			t.Fatal("an unknown trigger was accepted")
		}
		now := time.Now().UTC()
		if _, err := db.NewRaw("INSERT INTO automation_jobs (job_key, status, updated_at) VALUES ('garbage_collection', 'waiting', ?)", now).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := db.NewRaw("INSERT INTO garbage_collection_runs (id, trigger_kind, actor_id, status, started_at) VALUES ('run', 'scheduled', 'grom', 'running', ?)", now).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := db.NewRaw("INSERT INTO garbage_collection_runs (id, trigger_kind, actor_id, status, started_at) VALUES ('bad', 'cron', 'grom', 'running', ?)", now).Exec(ctx); err == nil {
			t.Fatal("an unknown garbage-collection trigger was accepted")
		}
	}
	t.Run("sqlite", func(t *testing.T) { check(t, openSQLiteMigrationTestDB(t), "CREATE TABLE") })
	t.Run("postgres", func(t *testing.T) {
		db := openPostgresMigrationTestDB(t, ctx)
		if _, err := db.ExecContext(ctx, "SET search_path TO pg_temp"); err != nil {
			t.Fatal(err)
		}
		check(t, db, "CREATE TEMP TABLE")
	})
}

func TestScheduledMaintenanceRollbackIsRefused(t *testing.T) {
	if err := preventScheduledMaintenanceRollback(context.Background(), nil); err == nil {
		t.Fatal("rollback was allowed")
	}
}
