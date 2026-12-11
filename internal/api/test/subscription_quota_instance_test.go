package test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"cpa-usage-keeper/internal/api"
	"cpa-usage-keeper/internal/entities"
	"cpa-usage-keeper/internal/quota"
	"cpa-usage-keeper/internal/repository"
	"cpa-usage-keeper/internal/repository/dto"
)

func TestSubscriptionQuotaAnalysisHTTPFiltersInstances(t *testing.T) {
	db := openAPITestDatabase(t)
	instances := []string{
		"018f0000-0000-7000-8000-000000000001",
		"018f0000-0000-7000-8000-000000000002",
	}
	now := time.Now().UTC().Truncate(time.Second)
	for _, instanceID := range instances {
		if err := db.Create(&entities.CPAInstance{ID: instanceID, DisplayName: instanceID, Enabled: true}).Error; err != nil {
			t.Fatalf("seed instance: %v", err)
		}
		identity := entities.UsageIdentity{InstanceID: instanceID, Identity: "shared", Name: instanceID,
			AuthType: entities.UsageIdentityAuthTypeCredential, Type: "antigravity", SubscriptionPlan: new("ultra")}
		if err := db.Create(&identity).Error; err != nil {
			t.Fatalf("seed identity: %v", err)
		}
		observation := dto.CodexMainQuotaObservation{
			InstanceID: instanceID, Provider: "antigravity", AuthIndex: "shared", WindowRole: "gemini_weekly",
			WindowSeconds: 604800, ResetAtSource: "absolute", ResetAt: now.Add(24 * time.Hour),
			FirstObservedAt: now.Add(-time.Minute), LastObservedAt: now.Add(-time.Minute), ObservationCount: 1, RemainingPercent: 80,
		}
		if err := repository.WriteCodexMainQuotaObservations(context.Background(), db, []dto.CodexMainQuotaObservation{observation}); err != nil {
			t.Fatalf("seed quota observation: %v", err)
		}
	}
	quotaService := quota.NewServiceWithRegistry(db, quota.NewProviderRegistry(nil))
	t.Cleanup(quotaService.StopRefreshTasks)
	router := api.NewRouter(nil, nil, nil, nil, api.AuthConfig{}, nil, "", api.OptionalProviders{Quota: quotaService})

	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/usage/analysis/subscription-quotas?instance_id="+instances[0], nil)
	router.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body)
	}
	var payload dto.SubscriptionQuotaAnalysis
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Items) != 1 || payload.Items[0].InstanceID != instances[0] {
		t.Fatalf("expected only requested instance, got %+v", payload.Items)
	}
}

func TestSubscriptionSortOnlyRenewsRequestedInstance(t *testing.T) {
	db := openAPITestDatabase(t)
	instances := []string{
		"018f0000-0000-7000-8000-000000000001",
		"018f0000-0000-7000-8000-000000000002",
	}
	storedEnd := time.Date(2026, 8, 31, 8, 0, 0, 0, time.Local)
	for index, instanceID := range instances {
		if err := db.Create(&entities.CPAInstance{ID: instanceID, DisplayName: instanceID, Enabled: true}).Error; err != nil {
			t.Fatal(err)
		}
		seedSubscriptionBillingAPIRows(t, db, entities.UsageIdentity{
			ID: int64(index + 1), InstanceID: instanceID, AuthType: entities.UsageIdentityAuthTypeCredential,
			Identity: "shared", Name: instanceID, Type: "codex",
			SubscriptionBillingAutoRenew: ptrOf(true), SubscriptionBillingInterval: ptrOf("month"), SubscriptionBillingIntervalCount: ptrOf(1),
			SubscriptionBillingAnchorDay: ptrOf(31), SubscriptionBillingPeriodEnd: &storedEnd,
		})
	}
	router := subscriptionBillingRouterAt(db, time.Date(2026, 11, 15, 12, 0, 0, 0, time.Local))
	status, body := readSubscriptionBillingJSON(t, router, http.MethodGet,
		"/api/v1/usage/identities/page?auth_type=1&sort=subscription_period_end&instance_id="+instances[0], "")
	if status != http.StatusOK {
		t.Fatalf("status %d: %+v", status, body)
	}
	var first, second entities.UsageIdentity
	if err := db.First(&first, 1).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.First(&second, 2).Error; err != nil {
		t.Fatal(err)
	}
	if first.SubscriptionBillingPeriodEnd == nil || first.SubscriptionBillingPeriodEnd.Equal(storedEnd) ||
		second.SubscriptionBillingPeriodEnd == nil || !second.SubscriptionBillingPeriodEnd.Equal(storedEnd) {
		t.Fatalf("renewal crossed instances: first=%v second=%v", first.SubscriptionBillingPeriodEnd, second.SubscriptionBillingPeriodEnd)
	}
}

func TestSubscriptionBillingRejectsOtherInstanceIdentity(t *testing.T) {
	db := openAPITestDatabase(t)
	instances := []string{
		"018f0000-0000-7000-8000-000000000001",
		"018f0000-0000-7000-8000-000000000002",
	}
	for _, instanceID := range instances {
		if err := db.Create(&entities.CPAInstance{ID: instanceID, DisplayName: instanceID, Enabled: true}).Error; err != nil {
			t.Fatal(err)
		}
	}
	end := time.Date(2027, 2, 28, 18, 20, 0, 0, time.UTC)
	seedSubscriptionBillingAPIRows(t, db, entities.UsageIdentity{
		ID: 1, InstanceID: instances[1], AuthType: entities.UsageIdentityAuthTypeCredential, Identity: "shared", Name: "shared", Type: "codex",
		SubscriptionBillingAutoRenew: ptrOf(false), SubscriptionBillingInterval: ptrOf("month"), SubscriptionBillingIntervalCount: ptrOf(1),
		SubscriptionBillingAnchorDay: ptrOf(28), SubscriptionBillingPeriodEnd: &end,
	})
	router := subscriptionBillingRouter(db)

	status, body := readSubscriptionBillingJSON(t, router, http.MethodDelete,
		"/api/v1/usage/identities/1/subscription-billing?instance_id="+instances[0], "")

	var stored entities.UsageIdentity
	if err := db.First(&stored, 1).Error; err != nil {
		t.Fatal(err)
	}
	if status != http.StatusNotFound || stored.SubscriptionBillingPeriodEnd == nil || !stored.SubscriptionBillingPeriodEnd.Equal(end) {
		t.Fatalf("billing change crossed instances: status=%d body=%+v stored=%v", status, body, stored.SubscriptionBillingPeriodEnd)
	}
}
