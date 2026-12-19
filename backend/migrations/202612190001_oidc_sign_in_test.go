package migrations

import (
	"context"
	"testing"
	"time"

	"github.com/uptrace/bun"
)

func TestAddOIDCSignIn(t *testing.T) {
	ctx := context.Background()
	check := func(t *testing.T, db *bun.DB, table string) {
		t.Helper()
		for _, statement := range []string{
			table + " users (id TEXT PRIMARY KEY, is_system_admin BOOLEAN NOT NULL DEFAULT FALSE)",
			table + " project_memberships (project_id TEXT NOT NULL, principal_id TEXT NOT NULL, role TEXT NOT NULL)",
			"INSERT INTO users (id, is_system_admin) VALUES ('legacy-admin', TRUE)",
			"INSERT INTO project_memberships VALUES ('project', 'legacy-admin', 'admin')",
		} {
			if _, err := db.ExecContext(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		for range 2 {
			if err := addOIDCSignIn(ctx, db); err != nil {
				t.Fatal(err)
			}
		}
		var source string
		if err := db.NewRaw("SELECT system_role_source FROM users WHERE id = 'legacy-admin'").Scan(ctx, &source); err != nil || source != "manual" {
			t.Fatalf("legacy administrator role source = %q, %v", source, err)
		}
		if err := db.NewRaw("SELECT source FROM project_memberships WHERE principal_id = 'legacy-admin'").Scan(ctx, &source); err != nil || source != "manual" {
			t.Fatalf("legacy membership source = %q, %v", source, err)
		}
		for _, rejected := range []string{
			"UPDATE users SET system_role_source = 'ldap'",
			"UPDATE project_memberships SET source = 'ldap'",
		} {
			if _, err := db.ExecContext(ctx, rejected); err == nil {
				t.Fatalf("%s was accepted", rejected)
			}
		}
		now := time.Now().UTC()
		if _, err := db.NewRaw("INSERT INTO user_oidc_identities (id, user_id, issuer, subject, linked_at) VALUES ('a', 'u1', 'https://id', 'sub', ?)", now).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := db.NewRaw("INSERT INTO user_oidc_identities (id, user_id, issuer, subject, linked_at) VALUES ('b', 'u2', 'https://id', 'sub', ?)", now).Exec(ctx); err == nil {
			t.Fatal("a provider subject was linked to two users")
		}
		if _, err := db.NewRaw("INSERT INTO user_oidc_identities (id, user_id, issuer, subject, linked_at) VALUES ('c', 'u1', 'https://id', 'other', ?)", now).Exec(ctx); err == nil {
			t.Fatal("a user was linked twice")
		}
		if _, err := db.NewRaw("INSERT INTO oidc_login_attempts (id, state_hash, browser_hash, nonce_hash, code_verifier, redirect_path, intent, created_at, expires_at) VALUES ('x', 's', 'b', 'n', 'v', '/', 'other', ?, ?)", now, now).Exec(ctx); err == nil {
			t.Fatal("an unknown attempt intent was accepted")
		}
		valid := []string{
			"INSERT INTO oidc_group_mappings (id, group_name, target, created_at) VALUES ('m1', 'grom-admins', 'administrator', ?)",
			"INSERT INTO oidc_group_mappings (id, group_name, target, project_id, project_role, created_at) VALUES ('m2', 'team', 'project', 'p1', 'writer', ?)",
		}
		for _, statement := range valid {
			if _, err := db.NewRaw(statement, now).Exec(ctx); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		invalid := []string{
			"INSERT INTO oidc_group_mappings (id, group_name, target, created_at) VALUES ('m3', 'team', 'project', ?)",
			"INSERT INTO oidc_group_mappings (id, group_name, target, project_id, project_role, created_at) VALUES ('m4', 'x', 'administrator', 'p1', 'admin', ?)",
			"INSERT INTO oidc_group_mappings (id, group_name, target, project_id, project_role, created_at) VALUES ('m5', 'team', 'project', 'p1', 'reader', ?)",
			"INSERT INTO oidc_group_mappings (id, group_name, target, project_id, project_role, created_at) VALUES ('m6', 'team', 'project', 'p2', 'owner', ?)",
			"INSERT INTO oidc_group_mappings (id, group_name, target, created_at) VALUES ('m7', 'g', 'superuser', ?)",
		}
		for _, statement := range invalid {
			if _, err := db.NewRaw(statement, now).Exec(ctx); err == nil {
				t.Fatalf("%s was accepted", statement)
			}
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

func TestOIDCSignInRollbackIsRefused(t *testing.T) {
	if err := preventOIDCSignInRollback(context.Background(), nil); err == nil {
		t.Fatal("rollback was allowed")
	}
}
