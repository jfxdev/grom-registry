package migrations

import (
	"context"
	"testing"

	"github.com/uptrace/bun"
)

func TestAllowAPITokenLifecycleConfigWithRegistryAccess(t *testing.T) {
	ctx := context.Background()
	check := func(t *testing.T, db *bun.DB, table string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, table+" api_tokens (id TEXT PRIMARY KEY, access TEXT, principal_kind TEXT)"); err != nil {
			t.Fatal(err)
		}
		if err := ensureAPITokenLifecycleConfigColumn(ctx, db); err != nil {
			t.Fatal(err)
		}
		for _, row := range []string{
			"INSERT INTO api_tokens VALUES ('granted', 'metadata', 'service_account', TRUE)",
			"INSERT INTO api_tokens VALUES ('plain', 'registry', 'service_account', FALSE)",
			"INSERT INTO api_tokens VALUES ('viewer', 'registry', 'user', FALSE)",
		} {
			if _, err := db.ExecContext(ctx, row); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO api_tokens VALUES ('early', 'registry', 'service_account', TRUE)"); err == nil {
			t.Fatal("the original constraint accepted a registry key with the grant")
		}
		for range 2 {
			if err := allowAPITokenLifecycleConfigWithRegistryAccess(ctx, db); err != nil {
				t.Fatal(err)
			}
		}
		for id, want := range map[string]bool{"granted": true, "plain": false, "viewer": false} {
			var granted bool
			if err := db.NewRaw("SELECT lifecycle_config FROM api_tokens WHERE id = ?", id).Scan(ctx, &granted); err != nil || granted != want {
				t.Fatalf("%s grant = %v, %v; want %v", id, granted, err, want)
			}
		}
		for _, candidate := range []struct{ id, access string }{{"registry", "registry"}, {"metadata", "metadata"}} {
			if _, err := db.ExecContext(ctx, "INSERT INTO api_tokens VALUES (?, ?, 'service_account', TRUE)", candidate.id, candidate.access); err != nil {
				t.Fatalf("service-account %s key with the grant: %v", candidate.access, err)
			}
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO api_tokens (id, access, principal_kind) VALUES ('default', 'registry', 'service_account')"); err != nil {
			t.Fatal(err)
		}
		var granted bool
		if err := db.NewRaw("SELECT lifecycle_config FROM api_tokens WHERE id = 'default'").Scan(ctx, &granted); err != nil || granted {
			t.Fatalf("new key grant default = %v, %v", granted, err)
		}
		for _, access := range []string{"registry", "metadata"} {
			if _, err := db.ExecContext(ctx, "INSERT INTO api_tokens VALUES (?, ?, 'user', TRUE)", "user-"+access, access); err == nil {
				t.Fatalf("unexpected grant for a user %s key", access)
			}
		}
		if exists, err := tableColumnExists(ctx, db, "api_tokens", "lifecycle_config_grant"); err != nil || exists {
			t.Fatalf("temporary grant column remained: %v, %v", exists, err)
		}
	}
	t.Run("sqlite", func(t *testing.T) {
		db := openSQLiteMigrationTestDB(t)
		db.SetMaxOpenConns(1)
		check(t, db, "CREATE TABLE")
	})
	t.Run("postgres", func(t *testing.T) {
		db := openPostgresMigrationTestDB(t, ctx)
		if _, err := db.ExecContext(ctx, "SET search_path TO pg_temp"); err != nil {
			t.Fatal(err)
		}
		check(t, db, "CREATE TEMP TABLE")
	})
}

func TestAllowAPITokenLifecycleConfigWithRegistryAccessFailsAtomically(t *testing.T) {
	ctx := context.Background()
	db := openSQLiteMigrationTestDB(t)
	db.SetMaxOpenConns(1)
	if err := allowAPITokenLifecycleConfigWithRegistryAccess(ctx, db); err == nil {
		t.Fatal("expected a missing api_tokens table to fail the migration")
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE api_tokens (id TEXT PRIMARY KEY, access TEXT, principal_kind TEXT)"); err != nil {
		t.Fatal(err)
	}
	if err := ensureAPITokenLifecycleConfigColumn(ctx, db); err != nil {
		t.Fatal(err)
	}
	// An index on the grant prevents SQLite from dropping the column, so the
	// rebuild fails part-way and must leave the original schema untouched.
	if _, err := db.ExecContext(ctx, "CREATE INDEX api_tokens_grant_test ON api_tokens (lifecycle_config)"); err != nil {
		t.Fatal(err)
	}
	if err := allowAPITokenLifecycleConfigWithRegistryAccess(ctx, db); err == nil {
		t.Fatal("expected the column rebuild to fail")
	}
	if exists, err := tableColumnExists(ctx, db, "api_tokens", "lifecycle_config_grant"); err != nil || exists {
		t.Fatalf("failed rebuild left the temporary column: %v, %v", exists, err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO api_tokens VALUES ('registry', 'registry', 'service_account', TRUE)"); err == nil {
		t.Fatal("failed rebuild relaxed the original constraint")
	}
	if err := preventAPITokenLifecycleConfigAccessRollback(ctx, db); err == nil {
		t.Fatal("expected the migration rollback to be refused")
	}
}
