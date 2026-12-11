package test

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestQuotaHistoryHTTPScopesReadAndDelete(t *testing.T) {
	db := openAPITestDatabase(t)
	instances := []string{
		"018f0000-0000-7000-8000-000000000001",
		"018f0000-0000-7000-8000-000000000002",
	}
	now := time.Now().UTC().Truncate(time.Second)
	cycleIDs := make([]int64, len(instances))
	for index, instanceID := range instances {
		if err := db.Create(&entities.CPAInstance{ID: instanceID, DisplayName: instanceID, Enabled: true}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&entities.UsageIdentity{InstanceID: instanceID, Identity: "shared", Name: instanceID,
			AuthType: entities.UsageIdentityAuthTypeCredential, Type: "codex"}).Error; err != nil {
			t.Fatal(err)
		}
		observation := dto.CodexMainQuotaObservation{
			InstanceID: instanceID, Provider: "codex", AuthIndex: "shared", WindowRole: "primary",
			WindowSeconds: 18000, ResetAtSource: "absolute", ResetAt: now.Add(time.Hour),
			FirstObservedAt: now.Add(-time.Minute), LastObservedAt: now.Add(-time.Minute), ObservationCount: 1, RemainingPercent: 80,
		}
		if err := repository.WriteQuotaHistoryObservations(context.Background(), db, []dto.CodexMainQuotaObservation{observation}); err != nil {
			t.Fatal(err)
		}
		var cycle entities.QuotaCycle
		if err := db.Where("instance_id = ? AND auth_index = ?", instanceID, "shared").Take(&cycle).Error; err != nil {
			t.Fatal(err)
		}
		cycleIDs[index] = cycle.ID
	}
	service := quota.NewServiceWithRegistry(db, quota.NewProviderRegistry(nil))
	t.Cleanup(service.StopRefreshTasks)
	router := api.NewRouter(nil, nil, nil, nil, api.AuthConfig{}, nil, "", api.OptionalProviders{Quota: service})

	for index, instanceID := range instances {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/quota/history/shared?instance_id="+instanceID, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("instance %s history status=%d body=%s", instanceID, response.Code, response.Body)
		}
		var payload quota.CodexQuotaHistoryResponse
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.Cycles) != 1 || payload.Cycles[0].ID != cycleIDs[index] {
			t.Fatalf("instance %s received another history: %+v", instanceID, payload.Cycles)
		}
	}

	deleteCycle := func(instanceID string, cycleID int64) int {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		request := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/api/v1/quota/history/shared/cycles/%d?instance_id=%s", cycleID, instanceID), nil).WithContext(ctx)
		request.Header.Set(requestIntentHeaderName, requestIntentHeaderValueFetch)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response.Code
	}
	if status := deleteCycle(instances[0], cycleIDs[1]); status != http.StatusNotFound {
		t.Fatalf("cross-instance deletion status=%d, want 404", status)
	}
	if status := deleteCycle(instances[0], cycleIDs[0]); status != http.StatusNoContent {
		t.Fatalf("own-instance deletion status=%d, want 204", status)
	}
	var count int64
	if err := db.Model(&entities.QuotaCycle{}).Where("id = ?", cycleIDs[1]).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("other instance history was changed: count=%d err=%v", count, err)
	}
}
