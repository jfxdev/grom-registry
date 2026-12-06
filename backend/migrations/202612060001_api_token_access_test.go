package migrations

import (
	"context"
	"database/sql"
	"testing"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/sqlitedialect"
	"github.com/uptrace/bun/driver/sqliteshim"
)

const legacyAPITokensTable = "(id TEXT PRIMARY KEY, public_id TEXT NOT NULL UNIQUE, principal_kind TEXT NOT NULL, principal_id TEXT NOT NULL, name TEXT NOT NULL, secret_hash TEXT NOT NULL, created_at TIMESTAMP NOT NULL, expires_at TIMESTAMP, last_used_at TIMESTAMP, revoked_at TIMESTAMP)"

func TestEnsureAPITokenAccessColumn(t *testing.T) {
	ctx := context.Background()
	t.Run("sqlite", func(t *testing.T) {
		db := openSQLiteMigrationTestDB(t)
		if _, err := db.ExecContext(ctx, "CREATE TABLE api_tokens "+legacyAPITokensTable); err != nil {
			t.Fatal(err)
		}
		assertAPITokenAccessColumn(t, ctx, db)
	})

	t.Run("postgres", func(t *testing.T) {
		db := openPostgresMigrationTestDB(t, ctx)
		if _, err := db.ExecContext(ctx, "SET search_path TO pg_temp"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "CREATE TEMP TABLE api_tokens "+legacyAPITokensTable); err != nil {
			t.Fatal(err)
		}
		assertAPITokenAccessColumn(t, ctx, db)
	})
}

func openSQLiteMigrationTestDB(t *testing.T) *bun.DB {
	t.Helper()
	sqlDB, err := sql.Open(sqliteshim.ShimName, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	db := bun.NewDB(sqlDB, sqlitedialect.New())
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func assertAPITokenAccessColumn(t *testing.T, ctx context.Context, db *bun.DB) {
	t.Helper()
	if _, err := db.ExecContext(ctx, "INSERT INTO api_tokens (id, public_id, principal_kind, principal_id, name, secret_hash, created_at) VALUES ('legacy', 'pub', 'service_account', 'account', 'ci', 'hash', CURRENT_TIMESTAMP)"); err != nil {
		t.Fatal(err)
	}
	if err := ensureAPITokenAccessColumn(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := ensureAPITokenAccessColumn(ctx, db); err != nil {
		t.Fatal(err)
	}
	var access string
	if err := db.NewRaw("SELECT access FROM api_tokens WHERE id = 'legacy'").Scan(ctx, &access); err != nil {
		t.Fatal(err)
	}
	if access != "registry" {
		t.Fatalf("expected legacy key to keep registry access, got %q", access)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO api_tokens (id, public_id, principal_kind, principal_id, name, secret_hash, created_at, access) VALUES ('bad', 'pub-bad', 'service_account', 'account', 'ci', 'hash', CURRENT_TIMESTAMP, 'push')"); err == nil {
		t.Fatal("api_tokens accepted an unknown access value")
	}
}

func TestAPITokenAccessMigrationFailsWithoutTable(t *testing.T) {
	ctx := context.Background()
	db := openSQLiteMigrationTestDB(t)
	if err := ensureAPITokenAccessColumn(ctx, db); err == nil {
		t.Fatal("migration succeeded without an api_tokens table")
	}
	if err := preventAPITokenAccessRollback(ctx, db); err == nil {
		t.Fatal("api token access migration rollback was allowed")
	}
}
