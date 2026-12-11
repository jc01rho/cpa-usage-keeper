package quota

import (
	"context"
	"time"

	"cpa-usage-keeper/internal/entities"
	"cpa-usage-keeper/internal/repository"
	"cpa-usage-keeper/internal/repository/dto"
)

// GetSubscriptionQuotaAnalysis 复制已完成任务的套餐，供尚无持久化套餐的身份使用。
func (s *Service) GetSubscriptionQuotaAnalysis(ctx context.Context) (dto.SubscriptionQuotaAnalysis, error) {
	return s.GetSubscriptionQuotaAnalysisForInstance(ctx, "")
}

func (s *Service) GetSubscriptionQuotaAnalysisForInstance(ctx context.Context, instanceID string) (dto.SubscriptionQuotaAnalysis, error) {
	now := time.Now()
	cached := make(map[dto.SubscriptionQuotaIdentityKey]SubscriptionInfo)
	s.refreshMu.Lock()
	for _, task := range s.refreshTasks {
		if task.Status == RefreshTaskStatusCompleted && task.Quota != nil && task.Quota.Subscription != nil {
			instance := task.InstanceID
			if instance == "" {
				instance = entities.LegacyCPAInstanceID
			}
			key := dto.SubscriptionQuotaIdentityKey{InstanceID: instance, AuthIndex: task.AuthIndex}
			cached[key] = *task.Quota.Subscription
		}
	}
	s.refreshMu.Unlock()
	return repository.BuildSubscriptionQuotaAnalysisForInstance(ctx, s.db, now, cached, instanceID)
}
