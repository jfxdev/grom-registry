package migrations

import (
	"context"
	"fmt"

	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect"
)

func init() {
	Collection.MustRegister(ensureAPITokenAccessColumn, preventAPITokenAccessRollback)
}

// ensureAPITokenAccessColumn records what each access key may authenticate.
// Every key created before this migration keeps full registry access.
func ensureAPITokenAccessColumn(ctx context.Context, db *bun.DB) error {
	exists, err := apiTokenColumnExists(ctx, db, "access")
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	if _, err := db.ExecContext(ctx, "ALTER TABLE api_tokens ADD COLUMN access TEXT NOT NULL DEFAULT 'registry' CHECK (access IN ('registry', 'metadata'))"); err != nil {
		return fmt.Errorf("add api token access column: %w", err)
	}
	return nil
}

func apiTokenColumnExists(ctx context.Context, db *bun.DB, column string) (bool, error) {
	var count int
	switch db.Dialect().Name() {
	case dialect.PG:
		if err := db.NewRaw(`
			SELECT COUNT(*)
			FROM pg_attribute
			WHERE attrelid = to_regclass('api_tokens')
			  AND attname = ?
			  AND NOT attisdropped
		`, column).Scan(ctx, &count); err != nil {
			return false, fmt.Errorf("inspect api token %s column: %w", column, err)
		}
	default:
		if err := db.NewRaw(`
			SELECT COUNT(*)
			FROM pragma_table_info('api_tokens')
			WHERE name = ?
		`, column).Scan(ctx, &count); err != nil {
			return false, fmt.Errorf("inspect api token %s column: %w", column, err)
		}
	}
	return count > 0, nil
}

// A rollback would turn metadata-only keys back into registry credentials.
func preventAPITokenAccessRollback(context.Context, *bun.DB) error {
	return fmt.Errorf("api token access migration cannot be rolled back")
}
