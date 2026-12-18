package migrations

import (
	"context"
	"testing"

	"github.com/uptrace/bun"
)

func TestEnsureAPITokenLifecycleConfigColumn(t *testing.T) {
	ctx := context.Background()
	check := func(t *testing.T, db *bun.DB, table string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, table+" api_tokens (id TEXT PRIMARY KEY, access TEXT, principal_kind TEXT)"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO api_tokens VALUES ('old', 'metadata', 'service_account')"); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := ensureAPITokenLifecycleConfigColumn(ctx, db); err != nil {
				t.Fatal(err)
			}
		}
		var granted bool
		if err := db.NewRaw("SELECT lifecycle_config FROM api_tokens WHERE id = 'old'").Scan(ctx, &granted); err != nil || granted {
			t.Fatalf("legacy key grant = %v, %v", granted, err)
		}
		for _, candidate := range []struct{ access, kind string }{{"registry", "service_account"}, {"metadata", "user"}} {
			if _, err := db.ExecContext(ctx, "INSERT INTO api_tokens VALUES ('invalid', ?, ?, TRUE)", candidate.access, candidate.kind); err == nil {
				t.Fatalf("unexpected grant for %s %s", candidate.kind, candidate.access)
			}
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO api_tokens VALUES ('granted', 'metadata', 'service_account', TRUE)"); err != nil {
			t.Fatal(err)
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
