package database

import (
	"context"
	"database/sql"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appmigrations "github.com/jfxdev/grom/backend/migrations"
)

func TestMigratePropagatesMigrationFailureWithoutMarkingItApplied(t *testing.T) {
	ctx := context.Background()
	db, kind, err := Open(ctx, "sqlite://file:migration-failure-test?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if _, err := db.ExecContext(ctx, "CREATE TABLE users (id TEXT PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}

	err = Migrate(ctx, db, kind, time.Second, slog.Default())
	if err == nil {
		t.Fatal("expected migration failure")
	}

	var count int
	if err := db.NewSelect().Table("bun_migrations").ColumnExpr("count(*)").Scan(ctx, &count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("failed migration was marked as applied: %d", count)
	}
}

func TestSQLiteMigrationLockPathSkipsMemoryDSNsAfterFilePrefixNormalization(t *testing.T) {
	for _, databaseURL := range []string{
		"sqlite://:memory:",
		"sqlite://file::memory:",
		"sqlite://file:migration-failure-test?mode=memory&cache=shared",
	} {
		if path := sqliteMigrationLockPath(databaseURL); path != "" {
			t.Fatalf("%s: expected no lock path, got %q", databaseURL, path)
		}
	}
	if path := sqliteMigrationLockPath("sqlite:///var/lib/grom/grom.db"); path != "/var/lib/grom/grom.db.migration.lock" {
		t.Fatalf("unexpected file-backed lock path %q", path)
	}
}

func TestSQLiteFileMigrationLockSerializesAndTimesOut(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "grom.db.migration.lock")
	unlock, err := sqliteFileMigrationLock(context.Background(), lockPath, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()

	_, err = sqliteFileMigrationLock(context.Background(), lockPath, 10*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "migration lock timeout") {
		t.Fatalf("expected lock timeout, got %v", err)
	}

	unlock()
	unlock = nil
	secondUnlock, err := sqliteFileMigrationLock(context.Background(), lockPath, time.Second)
	if err != nil {
		t.Fatalf("expected lock acquisition after release: %v", err)
	}
	secondUnlock()
}

func TestCheckpointAllowsSQLiteReadersWhoseWALFramesWillBeArchived(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "grom.db")
	db, kind, err := Open(ctx, "sqlite://"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode = WAL"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE recovery_points (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO recovery_points (id) VALUES (1)"); err != nil {
		t.Fatal(err)
	}

	reader, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback() }()
	var id int
	if err := reader.QueryRowContext(ctx, "SELECT id FROM recovery_points").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO recovery_points (id) VALUES (2)"); err != nil {
		t.Fatal(err)
	}

	if err := Checkpoint(ctx, db, kind); err != nil {
		t.Fatalf("checkpoint with an active reader: %v", err)
	}
}

func TestCheckpointDoesNotRequirePostgresAdministrativePrivileges(t *testing.T) {
	if err := Checkpoint(context.Background(), nil, Postgres); err != nil {
		t.Fatalf("postgres checkpoint preparation: %v", err)
	}
}

func TestCheckpointReportsSQLiteExecutionFailure(t *testing.T) {
	db, kind, err := Open(context.Background(), "sqlite://file:checkpoint-failure?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	err = Checkpoint(context.Background(), db, kind)
	if err == nil || !strings.Contains(err.Error(), "checkpoint sqlite database") {
		t.Fatalf("expected checkpoint failure, got %v", err)
	}
}

func TestInspectReportsCurrentPendingAndUnavailableSQLite(t *testing.T) {
	ctx := context.Background()
	db, kind, err := Open(ctx, "sqlite://file:diagnostics-test?mode=memory&cache=shared")
	if err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, db, kind, time.Second, slog.Default()); err != nil {
		t.Fatal(err)
	}

	current := Inspect(ctx, db, kind)
	if !current.Available || current.Kind != SQLite || current.Migration.Status != MigrationCurrent || current.Migration.AppliedVersion == "" || current.Migration.AppliedAt == nil {
		t.Fatalf("unexpected current diagnostics: %#v", current)
	}
	if expected := len(appmigrations.Collection.Sorted()); current.Migration.AppliedCount != expected {
		t.Fatalf("expected %d applied migrations, got %d", expected, current.Migration.AppliedCount)
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM bun_migrations WHERE name = ?", current.Migration.AppliedVersion); err != nil {
		t.Fatal(err)
	}
	pending := Inspect(ctx, db, kind)
	if !pending.Available || pending.Migration.Status != MigrationPending {
		t.Fatalf("unexpected pending diagnostics: %#v", pending)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	unavailable := Inspect(ctx, db, kind)
	if unavailable.Available || unavailable.Migration.Status != MigrationUnavailable {
		t.Fatalf("unexpected unavailable diagnostics: %#v", unavailable)
	}
}

func TestInspectReadsPostgresMigrationStateWithoutSharedTables(t *testing.T) {
	databaseURL := os.Getenv("GROM_TEST_POSTGRES_URL")
	if databaseURL == "" {
		if os.Getenv("GROM_REQUIRE_POSTGRES_TESTS") == "1" {
			t.Fatal("GROM_TEST_POSTGRES_URL is required when PostgreSQL tests are enabled")
		}
		t.Skip("GROM_TEST_POSTGRES_URL is not configured")
	}
	ctx := context.Background()
	db, kind, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, "CREATE TEMP TABLE bun_migrations (id BIGINT NOT NULL, name TEXT NOT NULL, group_id BIGINT NOT NULL, migrated_at TIMESTAMPTZ NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	for index, migration := range appmigrations.Collection.Sorted() {
		if _, err := db.ExecContext(ctx, "INSERT INTO bun_migrations (id, name, group_id, migrated_at) VALUES (?, ?, ?, now())", index+1, migration.Name, 1); err != nil {
			t.Fatal(err)
		}
	}

	state := Inspect(ctx, db, kind)
	if !state.Available || state.Kind != Postgres || state.Migration.Status != MigrationCurrent || state.Migration.AppliedVersion == "" || state.Migration.AppliedAt == nil {
		t.Fatalf("unexpected postgres diagnostics: %#v", state)
	}
	if expected := len(appmigrations.Collection.Sorted()); state.Migration.AppliedCount != expected {
		t.Fatalf("expected %d applied migrations, got %d", expected, state.Migration.AppliedCount)
	}
}

func TestPostgresMigrationLockSerializesAndRecovers(t *testing.T) {
	databaseURL := os.Getenv("GROM_TEST_POSTGRES_URL")
	if databaseURL == "" {
		if os.Getenv("GROM_REQUIRE_POSTGRES_TESTS") == "1" {
			t.Fatal("GROM_TEST_POSTGRES_URL is required when PostgreSQL tests are enabled")
		}
		t.Skip("GROM_TEST_POSTGRES_URL is not configured")
	}

	ctx := context.Background()
	db, kind, err := Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if kind != Postgres {
		t.Fatalf("expected postgres kind, got %s", kind)
	}

	unlock, err := migrationLock(ctx, db, kind, databaseURL, time.Second)
	if err != nil {
		t.Fatalf("acquire first postgres migration lock: %v", err)
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()

	_, err = migrationLock(ctx, db, kind, databaseURL, time.Second)
	if err == nil || !strings.Contains(err.Error(), "migration lock timeout") {
		t.Fatalf("expected postgres migration lock timeout, got %v", err)
	}

	unlock()
	unlock = nil
	secondUnlock, err := migrationLock(ctx, db, kind, databaseURL, time.Second)
	if err != nil {
		t.Fatalf("expected postgres migration lock acquisition after release: %v", err)
	}
	secondUnlock()
}
