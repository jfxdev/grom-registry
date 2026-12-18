package migrations

import (
	"context"
	"testing"

	"github.com/uptrace/bun"
)

func TestAddLifecyclePreviewChildren(t *testing.T) {
	ctx := context.Background()
	check := func(t *testing.T, db *bun.DB, table string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, table+" lifecycle_preview_items (id TEXT PRIMARY KEY)"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO lifecycle_preview_items VALUES ('old')"); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := addLifecyclePreviewChildren(ctx, db); err != nil {
				t.Fatal(err)
			}
		}
		var children string
		if err := db.NewRaw("SELECT child_digests_json FROM lifecycle_preview_items WHERE id = 'old'").Scan(ctx, &children); err != nil || children != "[]" {
			t.Fatalf("legacy child set = %q, %v", children, err)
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
