package migrations

import (
	"context"
	"fmt"

	"github.com/uptrace/bun"
)

func init() {
	Collection.MustRegister(ensureAPITokenLifecycleConfigColumn, preventAPITokenLifecycleConfigRollback)
}

func ensureAPITokenLifecycleConfigColumn(ctx context.Context, db *bun.DB) error {
	exists, err := tableColumnExists(ctx, db, "api_tokens", "lifecycle_config")
	if err != nil || exists {
		return err
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE api_tokens ADD COLUMN lifecycle_config BOOLEAN NOT NULL DEFAULT FALSE
		CHECK (NOT lifecycle_config OR (access = 'metadata' AND principal_kind = 'service_account'))`)
	if err != nil {
		return fmt.Errorf("add api token lifecycle configuration grant: %w", err)
	}
	return nil
}

func preventAPITokenLifecycleConfigRollback(context.Context, *bun.DB) error {
	return fmt.Errorf("api token lifecycle configuration migration cannot be rolled back")
}
