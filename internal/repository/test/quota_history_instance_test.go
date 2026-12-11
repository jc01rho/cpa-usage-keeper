package test

import (
	"context"
	"testing"
	"time"

	"cpa-usage-keeper/internal/entities"
	"cpa-usage-keeper/internal/repository"
	repositorydto "cpa-usage-keeper/internal/repository/dto"
)

func TestQuotaHistorySeparatesMatchingAuthIndexesByInstance(t *testing.T) {
	db := openTestDatabase(t)
	resetAt := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	unattributed := codexQuotaHistoryObservation("shared", "primary", 18000, resetAt, 75, resetAt.Add(-time.Hour))
	first := codexQuotaHistoryObservation("shared", "primary", 18000, resetAt, 90, resetAt.Add(-time.Hour))
	first.InstanceID = "instance-a"
	second := codexQuotaHistoryObservation("shared", "primary", 18000, resetAt, 50, resetAt.Add(-time.Hour))
	second.InstanceID = "instance-b"

	if err := repository.WriteCodexMainQuotaObservations(context.Background(), db, []repositorydto.CodexMainQuotaObservation{unattributed}); err != nil {
		t.Fatalf("seed old history: %v", err)
	}
	if err := db.Model(&entities.QuotaCycle{}).Where("auth_index = ?", "shared").Update("instance_id", "").Error; err != nil {
		t.Fatalf("mark old history unattributed: %v", err)
	}
	if err := repository.WriteQuotaHistoryObservations(context.Background(), db, []repositorydto.CodexMainQuotaObservation{first, second}); err != nil {
		t.Fatalf("write instance observations: %v", err)
	}

	var rows []struct {
		InstanceID       string
		RemainingPercent int
	}
	if err := db.Raw(`SELECT c.instance_id, s.remaining_percent FROM quota_cycles c
		JOIN quota_percent_segments s ON s.cycle_id = c.id
		WHERE c.auth_index = ? ORDER BY c.instance_id`, "shared").Scan(&rows).Error; err != nil {
		t.Fatalf("load instance histories: %v", err)
	}
	if len(rows) != 3 || rows[0].InstanceID != "" || rows[0].RemainingPercent != 75 ||
		rows[1].InstanceID != "instance-a" || rows[1].RemainingPercent != 90 ||
		rows[2].InstanceID != "instance-b" || rows[2].RemainingPercent != 50 {
		t.Fatalf("expected independent instance histories, got %+v", rows)
	}
	for _, expected := range []struct {
		instanceID string
		remaining  int
	}{{"instance-a", 90}, {"instance-b", 50}} {
		state, err := repository.LoadLatestQuotaHistoryStateForInstance(context.Background(), db, expected.instanceID, "codex", "shared", "primary")
		if err != nil {
			t.Fatalf("load history for %s: %v", expected.instanceID, err)
		}
		if !state.Found || !state.HasTail || state.TailRemainingPercent != expected.remaining {
			t.Fatalf("unexpected recovered history for %s: %+v", expected.instanceID, state)
		}
	}
}

func TestScopedQuotaHistoryRejectsMissingInstance(t *testing.T) {
	db := openTestDatabase(t)
	resetAt := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	observation := codexQuotaHistoryObservation("shared", "primary", 18000, resetAt, 90, resetAt.Add(-time.Hour))

	err := repository.WriteQuotaHistoryObservations(context.Background(), db, []repositorydto.CodexMainQuotaObservation{observation})

	var count int64
	if dbErr := db.Model(&entities.QuotaCycle{}).Count(&count).Error; dbErr != nil {
		t.Fatal(dbErr)
	}
	if err == nil || count != 0 {
		t.Fatalf("unscoped new history was accepted: err=%v cycles=%d", err, count)
	}
}

func TestSubscriptionQuotaAnalysisDoesNotMixInstancesOrUnattributedHistory(t *testing.T) {
	db := openTestDatabase(t)
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	for _, instanceID := range []string{"instance-a", "instance-b"} {
		if err := db.Create(&entities.CPAInstance{ID: instanceID, DisplayName: instanceID, Enabled: true}).Error; err != nil {
			t.Fatalf("seed instance %s: %v", instanceID, err)
		}
	}
	identities := []entities.UsageIdentity{
		{InstanceID: "instance-a", Identity: "shared", Name: "A", Type: "claude", AuthType: entities.UsageIdentityAuthTypeCredential, SubscriptionPlan: new("pro")},
		{InstanceID: "instance-b", Identity: "shared", Name: "B", Type: "claude", AuthType: entities.UsageIdentityAuthTypeCredential, SubscriptionPlan: new("pro")},
	}
	if err := db.Create(&identities).Error; err != nil {
		t.Fatalf("seed instance identities: %v", err)
	}
	start, end := now.Add(-6*24*time.Hour), now.Add(24*time.Hour)
	first := seedSubscriptionQuotaCycle(t, db, "claude", "shared", "seven_day", start, end, nil, 100, 90, 1, 10, false, true)
	if err := db.Model(&entities.QuotaCycle{}).Where("id = ?", first).Update("instance_id", "instance-a").Error; err != nil {
		t.Fatal(err)
	}
	second := seedSubscriptionQuotaCycle(t, db, "claude", "shared", "seven_day", start, end, nil, 100, 80, 2, 20, false, true)
	if err := db.Model(&entities.QuotaCycle{}).Where("id = ?", second).Update("instance_id", "instance-b").Error; err != nil {
		t.Fatal(err)
	}
	unattributed := seedSubscriptionQuotaCycle(t, db, "claude", "shared", "seven_day", start, end, nil, 100, 70, 3, 30, false, true)
	if err := db.Model(&entities.QuotaCycle{}).Where("id = ?", unattributed).Update("instance_id", "").Error; err != nil {
		t.Fatal(err)
	}

	result, err := repository.BuildSubscriptionQuotaAnalysis(context.Background(), db, now, nil)
	if err != nil {
		t.Fatalf("build subscription quota analysis: %v", err)
	}
	expected := map[int64]int64{identities[0].ID: first, identities[1].ID: second}
	if len(result.Items) != len(expected) {
		t.Fatalf("expected two instance accounts, got %+v", result.Items)
	}
	for _, account := range result.Items {
		cycleID, ok := expected[account.IdentityID]
		if !ok || len(account.Pools) != 1 || len(account.Pools[0].Cycles) != 1 || account.Pools[0].Cycles[0].ID != cycleID {
			t.Fatalf("account received another instance or unattributed history: %+v", account)
		}
	}
	scoped, err := repository.BuildSubscriptionQuotaAnalysisForInstance(context.Background(), db, now, nil, "instance-a")
	if err != nil {
		t.Fatalf("build scoped subscription quota analysis: %v", err)
	}
	if len(scoped.Items) != 1 || scoped.Items[0].IdentityID != identities[0].ID ||
		scoped.Items[0].InstanceID != "instance-a" || len(scoped.Items[0].Pools) != 1 ||
		len(scoped.Items[0].Pools[0].Cycles) != 1 || scoped.Items[0].Pools[0].Cycles[0].ID != first {
		t.Fatalf("unexpected scoped subscription analysis: %+v", scoped.Items)
	}
	if err := db.Model(&entities.UsageIdentity{}).Where("identity = ?", "shared").Update("subscription_plan", nil).Error; err != nil {
		t.Fatal(err)
	}
	cached := map[repositorydto.SubscriptionQuotaIdentityKey]repositorydto.SubscriptionInfo{
		{InstanceID: "instance-a", AuthIndex: "shared"}: {Provider: "claude", Plan: "pro"},
	}
	cachedResult, err := repository.BuildSubscriptionQuotaAnalysis(context.Background(), db, now, cached)
	if err != nil || len(cachedResult.Items) != 1 || cachedResult.Items[0].IdentityID != identities[0].ID {
		t.Fatalf("subscription cache crossed instances: result=%+v err=%v", cachedResult.Items, err)
	}
}

func TestSubscriptionQuotaAnalysisSeparatesProvidersAcrossInstances(t *testing.T) {
	db := openTestDatabase(t)
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	const remote = "018f0000-0000-7000-8000-000000000002"
	if err := db.Create(&entities.CPAInstance{ID: remote, DisplayName: "remote", Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	identities := []entities.UsageIdentity{
		{InstanceID: entities.LegacyCPAInstanceID, Identity: "shared", Name: "Claude", Type: "claude", AuthType: entities.UsageIdentityAuthTypeCredential, SubscriptionPlan: new("pro")},
		{InstanceID: remote, Identity: "shared", Name: "Codex", Type: "codex", AuthType: entities.UsageIdentityAuthTypeCredential, SubscriptionPlan: new("pro-20x")},
	}
	if err := db.Create(&identities).Error; err != nil {
		t.Fatal(err)
	}
	start, end := now.Add(-6*24*time.Hour), now.Add(24*time.Hour)
	claude := seedSubscriptionQuotaCycle(t, db, "claude", "shared", "seven_day", start, end, nil, 100, 90, 1, 10, false, true)
	codex := seedSubscriptionQuotaCycle(t, db, "codex", "shared", "rate_limit.secondary_window", start, end, nil, 100, 80, 2, 20, false, true)
	if err := db.Model(&entities.QuotaCycle{}).Where("id = ?", codex).Update("instance_id", remote).Error; err != nil {
		t.Fatal(err)
	}

	result, err := repository.BuildSubscriptionQuotaAnalysis(context.Background(), db, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	expected := map[int64]int64{identities[0].ID: claude, identities[1].ID: codex}
	if len(result.Items) != len(expected) {
		t.Fatalf("expected both providers, got %+v", result.Items)
	}
	for _, item := range result.Items {
		cycleID, ok := expected[item.IdentityID]
		if !ok || len(item.Pools) != 1 || len(item.Pools[0].Cycles) != 1 || item.Pools[0].Cycles[0].ID != cycleID {
			t.Fatalf("provider received another provider history: %+v", item)
		}
	}
}
