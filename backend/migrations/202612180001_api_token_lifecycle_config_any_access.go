package migrations

import (
	"context"
	"fmt"
	"strings"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect"
)

func init() {
	Collection.MustRegister(allowAPITokenLifecycleConfigWithRegistryAccess, preventAPITokenLifecycleConfigAccessRollback)
}

// allowAPITokenLifecycleConfigWithRegistryAccess lets the lifecycle
// configuration grant accompany a registry key as well as a metadata key. The
// grant stays restricted to service-account keys. SQLite cannot alter a
// column constraint, so the column is rebuilt in place on both engines while
// every existing grant is preserved.
func allowAPITokenLifecycleConfigWithRegistryAccess(ctx context.Context, db *bun.DB) error {
	return db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		restricted, err := apiTokenLifecycleConfigRequiresMetadata(ctx, tx, db.Dialect().Name())
		if err != nil || !restricted {
			return err
		}
		for _, statement := range []string{
			`ALTER TABLE api_tokens ADD COLUMN lifecycle_config_grant BOOLEAN NOT NULL DEFAULT FALSE
				CHECK (NOT lifecycle_config_grant OR principal_kind = 'service_account')`,
			`UPDATE api_tokens SET lifecycle_config_grant = lifecycle_config`,
			`ALTER TABLE api_tokens DROP COLUMN lifecycle_config`,
			`ALTER TABLE api_tokens RENAME COLUMN lifecycle_config_grant TO lifecycle_config`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("allow api token lifecycle configuration grant with registry access: %w", err)
			}
		}
		return nil
	})
}

// apiTokenLifecycleConfigRequiresMetadata reports whether the column still
// carries the original constraint that tied the grant to metadata access.
func apiTokenLifecycleConfigRequiresMetadata(ctx context.Context, tx bun.Tx, name dialect.Name) (bool, error) {
	switch name {
	case dialect.PG:
		var count int
		if err := tx.NewRaw(`
			SELECT COUNT(*)
			FROM pg_constraint
			WHERE conrelid = to_regclass('api_tokens')
			  AND contype = 'c'
			  AND pg_get_constraintdef(oid) LIKE '%lifecycle_config%'
			  AND pg_get_constraintdef(oid) LIKE '%metadata%'
		`).Scan(ctx, &count); err != nil {
			return false, fmt.Errorf("inspect api token lifecycle configuration constraint: %w", err)
		}
		return count > 0, nil
	default:
		var definition string
		if err := tx.NewRaw(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'api_tokens'`).Scan(ctx, &definition); err != nil {
			return false, fmt.Errorf("inspect api token lifecycle configuration constraint: %w", err)
		}
		_, grant, found := strings.Cut(definition, "lifecycle_config")
		return found && strings.Contains(grant, "'metadata'"), nil
	}
}

// A rollback would invalidate registry keys that already carry the grant.
func preventAPITokenLifecycleConfigAccessRollback(context.Context, *bun.DB) error {
	return fmt.Errorf("api token lifecycle configuration access migration cannot be rolled back")
}
