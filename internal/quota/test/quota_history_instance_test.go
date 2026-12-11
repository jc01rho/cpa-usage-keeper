package test

import (
	"context"
	"errors"
	"testing"
	"time"

	"cpa-usage-keeper/internal/entities"
	"cpa-usage-keeper/internal/quota"
)

func TestQuotaHistoryRunnerSeparatesInstancesWithMatchingAuthIndex(t *testing.T) {
	db := openQuotaTestDatabase(t)
	firstIdentity := codexHistoryUsageIdentity("shared")
	firstIdentity.InstanceID = "instance-a"
	seedUsageIdentity(t, db, firstIdentity)
	secondIdentity := codexHistoryUsageIdentity("shared")
	secondIdentity.InstanceID = "instance-b"
	seedUsageIdentity(t, db, secondIdentity)
	service := newCodexHistoryService(db, nil)
	observedAt := time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC)
	resetAt := observedAt.Add(time.Hour)
	first := codexHistoryPrimarySnapshot("shared", observedAt, 90, resetAt)
	first.InstanceID = "instance-a"
	first.MainQuotaObservations[0].InstanceID = first.InstanceID
	second := codexHistoryPrimarySnapshot("shared", observedAt, 50, resetAt)
	second.InstanceID = "instance-b"
	second.MainQuotaObservations[0].InstanceID = second.InstanceID

	if !service.TryAppendUsageHeaderSnapshots(usageHeaderSnapshotPointers(first, second)) {
		service.StopRefreshTasks()
		t.Fatal("expected both instance snapshots to be accepted")
	}
	service.StopRefreshTasks()
	restarted := newCodexHistoryService(db, nil)
	firstAfterRestart := codexHistoryPrimarySnapshot("shared", observedAt.Add(time.Minute), 80, resetAt)
	firstAfterRestart.InstanceID = "instance-a"
	firstAfterRestart.MainQuotaObservations[0].InstanceID = firstAfterRestart.InstanceID
	secondAfterRestart := codexHistoryPrimarySnapshot("shared", observedAt.Add(time.Minute), 40, resetAt)
	secondAfterRestart.InstanceID = "instance-b"
	secondAfterRestart.MainQuotaObservations[0].InstanceID = secondAfterRestart.InstanceID
	if !restarted.TryAppendUsageHeaderSnapshots(usageHeaderSnapshotPointers(firstAfterRestart, secondAfterRestart)) {
		restarted.StopRefreshTasks()
		t.Fatal("expected both restarted instance snapshots to be accepted")
	}
	restarted.StopRefreshTasks()

	var rows []struct {
		InstanceID       string
		RemainingPercent int
	}
	if err := db.Raw(`SELECT c.instance_id, s.remaining_percent FROM quota_cycles c
		JOIN quota_percent_segments s ON s.cycle_id = c.id
		WHERE c.auth_index = ? ORDER BY c.instance_id, s.first_observed_at`, "shared").Scan(&rows).Error; err != nil {
		t.Fatalf("load instance histories: %v", err)
	}
	if len(rows) != 4 || rows[0].InstanceID != "instance-a" || rows[0].RemainingPercent != 90 ||
		rows[1].InstanceID != "instance-a" || rows[1].RemainingPercent != 80 ||
		rows[2].InstanceID != "instance-b" || rows[2].RemainingPercent != 50 ||
		rows[3].InstanceID != "instance-b" || rows[3].RemainingPercent != 40 {
		t.Fatalf("expected independent runner histories, got %+v", rows)
	}
}

func TestAutomaticRefreshDoesNotUseLegacyClientForRemoteInstance(t *testing.T) {
	db := openQuotaTestDatabase(t)
	identity := codexHistoryUsageIdentity("remote-auth")
	identity.InstanceID = "instance-remote"
	seedUsageIdentity(t, db, identity)
	handler := &refreshHandlerStub{}
	service := newQuotaServiceWithRegistry(t, db, quota.NewProviderRegistry(map[string]quota.ProviderHandler{"codex": handler}))

	if err := service.RunAutoRefresh(context.Background()); err != nil {
		t.Fatalf("run automatic refresh: %v", err)
	}
	service.WaitRefreshTasks()

	if _, err := service.GetRefreshTaskByAuthIndex(context.Background(), "remote-auth"); !errors.Is(err, quota.ErrTaskNotFound) {
		t.Fatalf("remote identity was sent through legacy refresh: %v", err)
	}
}

func TestActiveQuotaServiceRejectsRemoteInstance(t *testing.T) {
	db := openQuotaTestDatabase(t)
	for _, instanceID := range []string{entities.LegacyCPAInstanceID, "instance-remote"} {
		identity := codexHistoryUsageIdentity("shared")
		identity.InstanceID = instanceID
		seedUsageIdentity(t, db, identity)
	}
	handler := &refreshHandlerStub{}
	service := newQuotaServiceWithRegistry(t, db, quota.NewProviderRegistry(map[string]quota.ProviderHandler{"codex": handler}))

	_, checkErr := service.Check(context.Background(), quota.CheckRequest{InstanceID: "instance-remote", AuthIndex: "shared"})
	_, resetErr := service.Reset(context.Background(), quota.ResetRequest{InstanceID: "instance-remote", AuthIndex: "shared"})
	_, creditsErr := service.GetResetCredits(context.Background(), quota.ResetCreditsRequest{InstanceID: "instance-remote", AuthIndex: "shared"})
	_, grantsErr := service.GetClaudeResetGrantsForInstance(context.Background(), "instance-remote", "shared")

	if !errors.Is(checkErr, quota.ErrInstanceUnsupported) || !errors.Is(resetErr, quota.ErrInstanceUnsupported) ||
		!errors.Is(creditsErr, quota.ErrInstanceUnsupported) || !errors.Is(grantsErr, quota.ErrInstanceUnsupported) || handler.callCount() != 0 {
		t.Fatalf("remote operation reached legacy provider: check=%v reset=%v credits=%v grants=%v calls=%d", checkErr, resetErr, creditsErr, grantsErr, handler.callCount())
	}
	_, checkErr = service.Check(context.Background(), quota.CheckRequest{AuthIndex: "shared"})
	_, resetErr = service.Reset(context.Background(), quota.ResetRequest{AuthIndex: "shared"})
	_, creditsErr = service.GetResetCredits(context.Background(), quota.ResetCreditsRequest{AuthIndex: "shared"})
	if !errors.Is(checkErr, quota.ErrInstanceAmbiguous) || !errors.Is(resetErr, quota.ErrInstanceAmbiguous) ||
		!errors.Is(creditsErr, quota.ErrInstanceAmbiguous) || handler.callCount() != 0 {
		t.Fatalf("ambiguous operation reached legacy provider: check=%v reset=%v credits=%v calls=%d", checkErr, resetErr, creditsErr, handler.callCount())
	}
	refresh, err := service.Refresh(context.Background(), quota.RefreshRequest{AuthIndexes: []string{"shared"}})
	if err != nil || refresh.Accepted != 0 || len(refresh.Rejected) != 1 || refresh.Rejected[0].Error != "instance_ambiguous" {
		t.Fatalf("ambiguous refresh was not rejected: response=%+v err=%v", refresh, err)
	}
	if _, err := service.Check(context.Background(), quota.CheckRequest{InstanceID: entities.LegacyCPAInstanceID, AuthIndex: "shared"}); err != nil || handler.callCount() != 1 {
		t.Fatalf("explicit legacy operation failed: err=%v calls=%d", err, handler.callCount())
	}
}

func TestLegacyInspectionPreservesRemoteQuotaCache(t *testing.T) {
	db := openQuotaTestDatabase(t)
	identity := codexHistoryUsageIdentity("remote-auth")
	identity.InstanceID = "instance-remote"
	seedUsageIdentity(t, db, identity)
	service := newQuotaServiceWithRegistry(t, db, quota.NewProviderRegistry(nil))
	now := time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC)
	snapshot := codexHistoryPrimarySnapshot("remote-auth", now, 90, now.Add(time.Hour))
	snapshot.InstanceID = identity.InstanceID
	applyUsageHeaderSnapshots(service, context.Background(), []quota.UsageHeaderSnapshot{snapshot})
	request := quota.CacheRequest{InstanceID: identity.InstanceID, AuthIndexes: []string{"remote-auth"}}
	before, err := service.GetCachedQuota(context.Background(), request)
	if err != nil || len(before.Items) != 1 {
		t.Fatalf("seed remote cache: %+v err=%v", before, err)
	}

	status, err := service.StartInspection(context.Background())
	if err != nil {
		t.Fatalf("start legacy inspection: %v", err)
	}
	if status.InstanceID != entities.LegacyCPAInstanceID {
		t.Fatalf("inspection did not report its instance: %+v", status)
	}
	after, err := service.GetCachedQuota(context.Background(), request)
	if err != nil || len(after.Items) != 1 {
		t.Fatalf("legacy inspection removed remote cache: %+v err=%v", after, err)
	}
}

func TestQuotaCacheSeparatesInstancesWithMatchingAuthIndex(t *testing.T) {
	db := openQuotaTestDatabase(t)
	for _, instanceID := range []string{"instance-a", "instance-b"} {
		identity := codexHistoryUsageIdentity("shared")
		identity.InstanceID = instanceID
		seedUsageIdentity(t, db, identity)
	}
	service := newCodexHistoryService(db, nil)
	observedAt := time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC)
	events := []entities.UsageEvent{
		{InstanceID: "instance-a", AuthIndex: "shared", AuthType: "oauth", Model: "model", Timestamp: observedAt.Add(-time.Minute), TotalTokens: 10, CostUSD: floatPtr(1), CostAvailable: boolPtr(true)},
		{InstanceID: "instance-b", AuthIndex: "shared", AuthType: "oauth", Model: "model", Timestamp: observedAt.Add(-time.Minute), TotalTokens: 50, CostUSD: floatPtr(5), CostAvailable: boolPtr(true)},
	}
	if err := db.Create(&events).Error; err != nil {
		service.StopRefreshTasks()
		t.Fatalf("seed instance usage: %v", err)
	}
	resetAt := observedAt.Add(time.Hour)
	first := codexHistoryPrimarySnapshot("shared", observedAt, 90, resetAt)
	first.InstanceID = "instance-a"
	second := codexHistoryPrimarySnapshot("shared", observedAt, 50, resetAt)
	second.InstanceID = "instance-b"
	if !service.TryAppendUsageHeaderSnapshots(usageHeaderSnapshotPointers(first, second)) {
		service.StopRefreshTasks()
		t.Fatal("expected both instance snapshots to be accepted")
	}
	service.StopRefreshTasks()

	for _, expected := range []struct {
		instanceID  string
		usedPercent float64
		tokens      int64
		cost        float64
	}{{"instance-a", 10, 10, 1}, {"instance-b", 50, 50, 5}} {
		result, err := service.GetCachedQuota(context.Background(), quota.CacheRequest{
			InstanceID: expected.instanceID, AuthIndexes: []string{"shared"},
		})
		if err != nil {
			t.Fatalf("load cache for %s: %v", expected.instanceID, err)
		}
		if len(result.Items) != 1 || result.Items[0].Quota == nil || len(result.Items[0].Quota.Quota) != 1 ||
			result.Items[0].Quota.Quota[0].UsedPercent == nil || *result.Items[0].Quota.Quota[0].UsedPercent != expected.usedPercent ||
			result.Items[0].Quota.Quota[0].WindowUsageTokens == nil || *result.Items[0].Quota.Quota[0].WindowUsageTokens != expected.tokens ||
			result.Items[0].Quota.Quota[0].WindowUsageCost == nil || *result.Items[0].Quota.Quota[0].WindowUsageCost != expected.cost {
			t.Fatalf("unexpected cache for %s: %+v", expected.instanceID, result.Items)
		}
	}
}
