package test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"cpa-usage-keeper/internal/entities"
	"cpa-usage-keeper/internal/repository"
	"cpa-usage-keeper/internal/repository/dto"
	"cpa-usage-keeper/internal/service"
)

func TestProcessRedisUsageInboxPreservesHeaderInstance(t *testing.T) {
	db := openSyncTestDatabase(t)
	instances := []string{
		"018f0000-0000-7000-8000-000000000001",
		"018f0000-0000-7000-8000-000000000002",
	}
	for index, instanceID := range instances {
		instance := entities.CPAInstance{ID: instanceID, DisplayName: fmt.Sprintf("instance-%d", index), Enabled: true}
		if err := db.Create(&instance).Error; err != nil {
			t.Fatalf("seed instance %s: %v", instanceID, err)
		}
		message := fmt.Sprintf(`{
			"timestamp":"2026-06-22T11:10:43Z",
			"provider":"codex",
			"auth_type":"oauth",
			"auth_index":"shared",
			"model":"gpt-5.5",
			"execution_id":"execution-%d",
			"request_id":"request-%d",
			"tokens":{"input_tokens":1,"output_tokens":2},
			"response_headers":{
				"X-Codex-Primary-Used-Percent":["4"],
				"X-Codex-Primary-Window-Minutes":["300"],
				"X-Codex-Primary-Reset-After-Seconds":["60"]
			}
		}`, index, index)
		if _, err := repository.InsertRedisUsageInboxMessagesForInstance(db, instanceID, []dto.RedisInboxInsert{{
			Source: redisUsageInboxTestSource, RawMessage: message, PoppedAt: time.Date(2026, 6, 22, 11, 10, 43, 0, time.UTC),
		}}); err != nil {
			t.Fatalf("seed inbox for %s: %v", instanceID, err)
		}
	}
	appender := &recordingUsageHeaderQuotaAppender{allowed: true}
	syncService := service.NewSyncServiceWithOptions(db, service.SyncServiceOptions{
		PricingCatalog: emptyPricingCatalogForTest(), BaseURL: "https://cpa.example.com",
		UsageAggregationNotifier: appender, UsageHeaderQuota: appender,
	})

	for range instances {
		if _, err := syncService.ProcessRedisUsageInbox(context.Background()); err != nil {
			t.Fatalf("process instance inbox: %v", err)
		}
	}

	if len(appender.snapshots) != len(instances) {
		t.Fatalf("expected %d snapshots, got %d", len(instances), len(appender.snapshots))
	}
	for index, snapshot := range appender.snapshots {
		if snapshot.InstanceID != instances[index] {
			t.Fatalf("snapshot %d instance = %q, want %q", index, snapshot.InstanceID, instances[index])
		}
		if len(snapshot.MainQuotaObservations) != 1 || snapshot.MainQuotaObservations[0].InstanceID != instances[index] {
			t.Fatalf("snapshot %d history attribution: %+v", index, snapshot.MainQuotaObservations)
		}
	}
}
