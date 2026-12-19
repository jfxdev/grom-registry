package migrations

import (
	"context"
	"fmt"

	"github.com/uptrace/bun"
)

func init() {
	Collection.MustRegister(addOIDCSignIn, preventOIDCSignInRollback)
}

// addOIDCSignIn stores OpenID Connect links, short-lived authorization
// attempts, administrator-managed group mappings, and the origin of every
// installation role and project membership, so that a group sync only ever
// revokes what a group mapping granted.
func addOIDCSignIn(ctx context.Context, db *bun.DB) error {
	columns := []struct{ table, column, definition string }{
		{"users", "system_role_source", "TEXT NOT NULL DEFAULT 'manual' CHECK (system_role_source IN ('manual', 'oidc_group'))"},
		{"project_memberships", "source", "TEXT NOT NULL DEFAULT 'manual' CHECK (source IN ('manual', 'oidc_group'))"},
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
		`CREATE TABLE IF NOT EXISTS user_oidc_identities (
			id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL UNIQUE,
			issuer TEXT NOT NULL,
			subject TEXT NOT NULL,
			last_groups TEXT NOT NULL DEFAULT '[]',
			linked_at TIMESTAMP NOT NULL,
			last_login_at TIMESTAMP NULL,
			UNIQUE (issuer, subject)
		)`,
		`CREATE TABLE IF NOT EXISTS oidc_login_attempts (
			id TEXT PRIMARY KEY,
			state_hash TEXT NOT NULL UNIQUE,
			browser_hash TEXT NOT NULL,
			nonce_hash TEXT NOT NULL,
			code_verifier TEXT NOT NULL,
			redirect_path TEXT NOT NULL,
			intent TEXT NOT NULL CHECK (intent IN ('login', 'link')),
			user_id TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMP NOT NULL,
			expires_at TIMESTAMP NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_oidc_login_attempts_expires ON oidc_login_attempts(expires_at)`,
		`CREATE TABLE IF NOT EXISTS oidc_group_mappings (
			id TEXT PRIMARY KEY,
			group_name TEXT NOT NULL,
			target TEXT NOT NULL CHECK (target IN ('administrator', 'viewer', 'project')),
			project_id TEXT NOT NULL DEFAULT '',
			project_role TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMP NOT NULL,
			UNIQUE (group_name, target, project_id),
			CHECK (
				(target = 'project' AND project_id <> '' AND project_role IN ('reader', 'writer', 'admin'))
				OR (target <> 'project' AND project_id = '' AND project_role = '')
			)
		)`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("create OpenID Connect sign-in state: %w", err)
		}
	}
	return nil
}

// Rolling back would forget which roles and memberships a group mapping
// granted, so later syncs could no longer revoke them; restore a backup instead.
func preventOIDCSignInRollback(context.Context, *bun.DB) error {
	return fmt.Errorf("OpenID Connect sign-in migration cannot be rolled back")
}
