package migrations

import (
	"context"
	"fmt"

	"github.com/uptrace/bun"
)

func init() {
	Collection.MustRegister(addLifecyclePreviewChildren, preventLifecyclePreviewChildrenRollback)
}

func addLifecyclePreviewChildren(ctx context.Context, db *bun.DB) error {
	exists, err := tableColumnExists(ctx, db, "lifecycle_preview_items", "child_digests_json")
	if err != nil || exists {
		return err
	}
	if _, err := db.ExecContext(ctx, "ALTER TABLE lifecycle_preview_items ADD COLUMN child_digests_json TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return fmt.Errorf("add lifecycle preview child digests: %w", err)
	}
	return nil
}

func preventLifecyclePreviewChildrenRollback(context.Context, *bun.DB) error {
	return fmt.Errorf("lifecycle preview child digests migration cannot be rolled back")
}
