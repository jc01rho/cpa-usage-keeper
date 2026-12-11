package test

import (
	"context"
	"testing"
	"time"

	"cpa-usage-keeper/internal/entities"
	"cpa-usage-keeper/internal/repository"
	repositorydto "cpa-usage-keeper/internal/repository/dto"
)

func TestQuotaCycleUsageSeparatesInstancesWithMatchingAuthIndex(t *testing.T) {
	db := openQuotaAggregationTestDB(t)
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	instances := []string{
		"018f0000-0000-7000-8000-000000000001",
		"018f0000-0000-7000-8000-000000000002",
	}
	for index, instanceID := range instances {
		if err := db.Create(&entities.CPAInstance{ID: instanceID, DisplayName: instanceID, Enabled: true}).Error; err != nil {
			t.Fatalf("seed instance: %v", err)
		}
		observation := codexQuotaHistoryObservation("shared", "primary", 18000, now.Add(time.Hour), 90, now.Add(-time.Hour))
		observation.InstanceID = instanceID
		if err := repository.WriteCodexMainQuotaObservations(context.Background(), db, []repositorydto.CodexMainQuotaObservation{observation}); err != nil {
			t.Fatalf("seed quota history: %v", err)
		}
		cost := float64(index + 1)
		available := true
		event := entities.UsageEvent{InstanceID: instanceID, EventKey: instanceID, Provider: "codex", AuthType: "oauth",
			AuthIndex: "shared", Model: "gpt-5", Timestamp: now.Add(-30 * time.Minute),
			TotalTokens: int64((index + 1) * 100), CostUSD: &cost, CostAvailable: &available}
		if err := db.Create(&event).Error; err != nil {
			t.Fatalf("seed usage event: %v", err)
		}
	}
	old := codexQuotaHistoryObservation("shared", "primary", 18000, now.Add(time.Hour), 90, now.Add(-time.Hour))
	if err := repository.WriteCodexMainQuotaObservations(context.Background(), db, []repositorydto.CodexMainQuotaObservation{old}); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&entities.QuotaCycle{}).Where("instance_id = ?", entities.LegacyCPAInstanceID).Update("instance_id", "").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&entities.QuotaCycle{}).Where("auth_index = ?", "shared").Update("dirty", false).Error; err != nil {
		t.Fatal(err)
	}
	scan, err := repository.AdvanceQuotaHistoryDirtyCursor(context.Background(), db, now, 100)
	if err != nil || scan.ScannedEvents != 2 || scan.DirtyCyclesMarked != 2 {
		t.Fatalf("instance-scoped dirty scan: %+v err=%v", scan, err)
	}
	var unattributed entities.QuotaCycle
	if err := db.Where("instance_id = ?", "").Take(&unattributed).Error; err != nil || unattributed.Dirty {
		t.Fatalf("unattributed history changed by scan: %+v err=%v", unattributed, err)
	}

	for index, instanceID := range instances {
		var cycle entities.QuotaCycle
		if err := db.Where("instance_id = ? AND auth_index = ?", instanceID, "shared").Take(&cycle).Error; err != nil {
			t.Fatalf("load quota cycle: %v", err)
		}
		result, err := repository.ComputeQuotaCyclePersistedUsage(context.Background(), db, cycle, now, 0)
		if err != nil {
			t.Fatalf("compute quota usage: %v", err)
		}
		if result.Usage.TotalTokens != int64((index+1)*100) || result.Usage.CostUSD != float64(index+1) {
			t.Fatalf("instance %s included unrelated usage: %+v", instanceID, result.Usage)
		}
	}
}
