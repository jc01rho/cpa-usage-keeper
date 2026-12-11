package migration

import (
	"fmt"

	"gorm.io/gorm"
)

func quotaHistoryInstanceScopeMigration(tx *gorm.DB) error {
	if !tx.Migrator().HasColumn("quota_cycles", "instance_id") {
		if err := tx.Exec(`ALTER TABLE quota_cycles ADD COLUMN instance_id TEXT NOT NULL DEFAULT ''`).Error; err != nil {
			return fmt.Errorf("add quota history instance: %w", err)
		}
	}
	if err := tx.Exec(`DROP INDEX IF EXISTS uniq_quota_cycles_identity`).Error; err != nil {
		return fmt.Errorf("drop unscoped quota history index: %w", err)
	}
	if err := tx.Exec(`CREATE UNIQUE INDEX uniq_quota_cycles_identity
		ON quota_cycles(instance_id, provider, auth_index, quota_key, window_seconds, reset_at)`).Error; err != nil {
		return fmt.Errorf("create instance-scoped quota history index: %w", err)
	}
	return nil
}
