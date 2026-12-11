package test

import (
	"context"
	"testing"
	"time"

	"cpa-usage-keeper/internal/entities"
	"cpa-usage-keeper/internal/repository"
)

func TestUsageWindowDoesNotIncludeAnotherInstance(t *testing.T) {
	db := openTestDatabase(t)
	const otherInstance = "018f0000-0000-7000-8000-000000000002"
	if err := db.Create(&entities.CPAInstance{ID: otherInstance, DisplayName: "other", Enabled: true}).Error; err != nil {
		t.Fatalf("seed instance: %v", err)
	}
	start := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	events := []entities.UsageEvent{
		{InstanceID: entities.LegacyCPAInstanceID, AuthIndex: "shared", Model: "model", Timestamp: start.Add(time.Minute), TotalTokens: 10, CostUSD: windowCostPtr(1), CostAvailable: windowAvailablePtr(true)},
		{InstanceID: otherInstance, AuthIndex: "shared", Model: "model", Timestamp: start.Add(time.Minute), TotalTokens: 90, CostUSD: windowCostPtr(9), CostAvailable: windowAvailablePtr(true)},
	}
	if err := db.Create(&events).Error; err != nil {
		t.Fatalf("seed usage events: %v", err)
	}
	calculator, err := repository.NewUsageWindowStatsCalculator(db)
	if err != nil {
		t.Fatal(err)
	}

	stats, err := calculator.SumByAuthIndex(context.Background(), "shared", start, &end)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Tokens != 10 || stats.Cost != 1 {
		t.Fatalf("legacy window included another instance: %+v", stats)
	}
	other, err := repository.NewUsageWindowStatsCalculatorForInstance(db, otherInstance)
	if err != nil {
		t.Fatal(err)
	}
	grouped, err := other.SumGroupsByAuthIndex(context.Background(), "shared", start, &end, func(string) (string, bool) {
		return "group", true
	})
	if err != nil {
		t.Fatal(err)
	}
	if stats := grouped.Groups["group"]; !grouped.Complete || stats.Tokens != 90 || stats.Cost != 9 {
		t.Fatalf("other instance window included unrelated usage: %+v", grouped)
	}
}

func TestLongUsageWindowSeparatesInstancesAcrossRawAndHourlyData(t *testing.T) {
	db := openTestDatabase(t)
	const otherInstance = "018f0000-0000-7000-8000-000000000002"
	if err := db.Create(&entities.CPAInstance{ID: otherInstance, DisplayName: "other", Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)
	end := start.Add(10 * time.Hour)
	for index, instanceID := range []string{entities.LegacyCPAInstanceID, otherInstance} {
		tokens := int64(index + 1)
		cost := float64(index + 1)
		hourly := entities.UsageOverviewHourlyStat{
			InstanceID: instanceID, AuthIndex: "shared", Model: "model",
			BucketStart: start.Add(2 * time.Hour), TotalTokens: tokens * 100, CostUSD: &cost,
			UnavailableCostCount: windowUnavailablePtr(0),
		}
		event := entities.UsageEvent{
			InstanceID: instanceID, AuthIndex: "shared", Model: "model", Timestamp: end.Add(-time.Minute),
			TotalTokens: tokens * 10, CostUSD: &cost, CostAvailable: windowAvailablePtr(true),
		}
		if err := db.Create(&hourly).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&event).Error; err != nil {
			t.Fatal(err)
		}
	}

	for index, instanceID := range []string{entities.LegacyCPAInstanceID, otherInstance} {
		calculator, err := repository.NewUsageWindowStatsCalculatorForInstance(db, instanceID)
		if err != nil {
			t.Fatal(err)
		}
		stats, err := calculator.SumByAuthIndex(context.Background(), "shared", start, &end)
		if err != nil || stats.Tokens != int64(index+1)*110 || stats.Cost != float64(index+1)*2 {
			t.Fatalf("instance %s long window mixed usage: %+v err=%v", instanceID, stats, err)
		}
	}
}
