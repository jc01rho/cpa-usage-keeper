package repository

import (
	"context"
	"fmt"
	"strings"

	"cpa-usage-keeper/internal/entities"
	repositorydto "cpa-usage-keeper/internal/repository/dto"
	"gorm.io/gorm"
	"gorm.io/plugin/dbresolver"
)

// CodexQuotaCycleDeletion 提供本次删除清理队列和当前状态所需的周期归属，清理后即释放。
type CodexQuotaCycleDeletion struct {
	entities.QuotaCycle
	// cycles 按最新观察倒序保存删除前的父行，用于区分校准后时间相邻的周期。
	cycles []entities.QuotaCycle
}

// MatchesObservation 复用写入的最新行优先、其余行按 reset 最近匹配规则。
func (deletion CodexQuotaCycleDeletion) MatchesObservation(observation repositorydto.CodexMainQuotaObservation) bool {
	provider := strings.ToLower(strings.TrimSpace(observation.Provider))
	if provider == "" {
		provider = "codex"
	}
	instanceID := strings.TrimSpace(observation.InstanceID)
	if instanceID == "" {
		instanceID = entities.LegacyCPAInstanceID
	}
	quotaKey, validRole := repositorydto.QuotaWindowKey(provider, observation.WindowRole)
	if !validRole || instanceID != deletion.InstanceID || provider != deletion.Provider || strings.TrimSpace(observation.AuthIndex) != deletion.AuthIndex || quotaKey != deletion.QuotaKey ||
		!quotaCycleMatchesObservation(deletion.QuotaCycle, observation) {
		return false
	}
	if len(deletion.cycles) > 0 && quotaCycleMatchesObservation(deletion.cycles[0], observation) {
		return deletion.cycles[0].ID == deletion.ID
	}
	matched, found := closestMatchingQuotaCycle(deletion.cycles, observation.WindowSeconds, observation.ResetAt)
	return found && matched.ID == deletion.ID
}

// DeleteCodexQuotaCycle 在同一写事务内核对归属并删除百分比段和父周期。
func DeleteCodexQuotaCycle(ctx context.Context, db *gorm.DB, authIndex string, cycleID int64) (CodexQuotaCycleDeletion, error) {
	return DeleteQuotaCycle(ctx, db, "codex", authIndex, cycleID)
}

func DeleteQuotaCycle(ctx context.Context, db *gorm.DB, provider string, authIndex string, cycleID int64) (CodexQuotaCycleDeletion, error) {
	return DeleteQuotaCycleForInstance(ctx, db, entities.LegacyCPAInstanceID, provider, authIndex, cycleID)
}

func DeleteQuotaCycleForInstance(ctx context.Context, db *gorm.DB, instanceID string, provider string, authIndex string, cycleID int64) (CodexQuotaCycleDeletion, error) {
	var deletion CodexQuotaCycleDeletion
	cycle := &deletion.QuotaCycle
	instanceID = strings.TrimSpace(instanceID)
	authIndex = strings.TrimSpace(authIndex)
	provider = strings.ToLower(strings.TrimSpace(provider))
	allowedKeys := repositorydto.AllowedQuotaKeys(provider)
	if db == nil || instanceID == "" || authIndex == "" || cycleID <= 0 || len(allowedKeys) == 0 {
		return deletion, fmt.Errorf("delete codex quota cycle: invalid database, auth_index or cycle_id")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	err := db.WithContext(ctx).Clauses(dbresolver.Write).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("id = ? AND instance_id = ? AND provider = ? AND auth_index = ? AND quota_key IN ?",
			cycleID, instanceID, provider, authIndex, allowedKeys).Take(cycle).Error; err != nil {
			return err
		}
		// 只在低频删除时读取该账号角色的父行身份，不给正常采样增加查询或改变写入接口。
		if err := tx.Select("id", "window_seconds", "reset_at", "last_observed_at").
			Where("instance_id = ? AND provider = ? AND auth_index = ? AND quota_key = ?", cycle.InstanceID, provider, authIndex, cycle.QuotaKey).
			Order("last_observed_at DESC, id DESC").Find(&deletion.cycles).Error; err != nil {
			return err
		}
		if err := tx.Where("cycle_id = ?", cycle.ID).Delete(&entities.QuotaPercentSegment{}).Error; err != nil {
			return err
		}
		if err := tx.Delete(cycle).Error; err != nil {
			return err
		}
		// 删除周期可能恢复更早同角色周期被裁剪的有效右边界，在同事务内一并标脏。
		return markOverlappingSiblingQuotaCyclesDirty(tx, cycle.InstanceID, cycle.Provider, cycle.AuthIndex, cycle.QuotaKey, 0, cycle.WindowStartedAt)
	})
	return deletion, err
}
