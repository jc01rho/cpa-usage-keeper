package test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cpa-usage-keeper/internal/api"
	"cpa-usage-keeper/internal/entities"
	"cpa-usage-keeper/internal/quota"
)

type countingQuotaHandler struct {
	calls atomic.Int32
}

func (h *countingQuotaHandler) Check(context.Context, quota.ProviderInput) (quota.ProviderOutput, error) {
	h.calls.Add(1)
	return quota.ProviderOutput{}, nil
}

func TestQuotaCacheHTTPFiltersInstances(t *testing.T) {
	db := openAPITestDatabase(t)
	instances := []string{
		"018f0000-0000-7000-8000-000000000001",
		"018f0000-0000-7000-8000-000000000002",
	}
	service := quota.NewServiceWithRegistry(db, quota.NewProviderRegistry(nil))
	now := time.Now().UTC().Truncate(time.Second)
	for index, instanceID := range instances {
		if err := db.Create(&entities.CPAInstance{ID: instanceID, DisplayName: instanceID, Enabled: true}).Error; err != nil {
			service.StopRefreshTasks()
			t.Fatalf("seed instance: %v", err)
		}
		identity := entities.UsageIdentity{InstanceID: instanceID, Identity: "shared", Name: instanceID,
			AuthType: entities.UsageIdentityAuthTypeCredential, Type: "codex"}
		if err := db.Create(&identity).Error; err != nil {
			service.StopRefreshTasks()
			t.Fatalf("seed identity: %v", err)
		}
		used := []string{"10", "50"}[index]
		snapshot, ok := quota.BuildUsageHeaderSnapshot(quota.UsageHeaderSnapshotInput{
			AuthType: "oauth", AuthIndex: "shared", Provider: "codex", ObservedAt: now,
			Headers: http.Header{
				"X-Codex-Primary-Used-Percent":        {used},
				"X-Codex-Primary-Window-Minutes":      {"300"},
				"X-Codex-Primary-Reset-After-Seconds": {"3600"},
			},
		})
		if !ok {
			service.StopRefreshTasks()
			t.Fatal("build quota snapshot")
		}
		snapshot.InstanceID = instanceID
		if !service.TryAppendUsageHeaderSnapshots([]*quota.UsageHeaderSnapshot{snapshot}) {
			service.StopRefreshTasks()
			t.Fatal("append quota snapshot")
		}
	}
	service.StopRefreshTasks()
	router := api.NewRouter(nil, nil, nil, nil, api.AuthConfig{}, nil, "", api.OptionalProviders{Quota: service})

	for index, instanceID := range instances {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/api/v1/quota/cache?instance_id="+instanceID, strings.NewReader(`{"auth_indexes":["shared"]}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(requestIntentHeaderName, requestIntentHeaderValueFetch)
		router.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", response.Code, response.Body)
		}
		var payload quota.CacheResponse
		if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		expected := []float64{10, 50}[index]
		if len(payload.Items) != 1 || payload.Items[0].InstanceID != instanceID ||
			payload.Items[0].Quota == nil || len(payload.Items[0].Quota.Quota) != 1 ||
			payload.Items[0].Quota.Quota[0].UsedPercent == nil || *payload.Items[0].Quota.Quota[0].UsedPercent != expected {
			t.Fatalf("instance %s received wrong quota cache: %+v", instanceID, payload.Items)
		}
		taskResponse := httptest.NewRecorder()
		router.ServeHTTP(taskResponse, httptest.NewRequest(http.MethodGet, "/api/v1/quota/refresh/shared?instance_id="+instanceID, nil))
		if taskResponse.Code != http.StatusOK {
			t.Fatalf("instance %s task status = %d, body = %s", instanceID, taskResponse.Code, taskResponse.Body)
		}
		var task quota.RefreshTaskResponse
		if err := json.Unmarshal(taskResponse.Body.Bytes(), &task); err != nil {
			t.Fatal(err)
		}
		if task.Quota == nil || len(task.Quota.Quota) != 1 ||
			task.Quota.Quota[0].UsedPercent == nil || *task.Quota.Quota[0].UsedPercent != expected {
			t.Fatalf("instance %s received wrong refresh task: %+v", instanceID, task)
		}
	}
}

func TestQuotaRefreshHTTPDoesNotUseLegacyClientForRemoteInstance(t *testing.T) {
	db := openAPITestDatabase(t)
	const remote = "018f0000-0000-7000-8000-000000000002"
	if err := db.Create(&entities.CPAInstance{ID: remote, DisplayName: remote, Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	for _, instanceID := range []string{entities.LegacyCPAInstanceID, remote} {
		if err := db.Create(&entities.UsageIdentity{InstanceID: instanceID, Identity: "shared", Name: instanceID,
			AuthType: entities.UsageIdentityAuthTypeCredential, Type: "codex"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	handler := &countingQuotaHandler{}
	service := quota.NewServiceWithRegistry(db, quota.NewProviderRegistry(map[string]quota.ProviderHandler{"codex": handler}))
	t.Cleanup(service.StopRefreshTasks)
	router := api.NewRouter(nil, nil, nil, nil, api.AuthConfig{}, nil, "", api.OptionalProviders{Quota: service})
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/quota/refresh?instance_id="+remote, strings.NewReader(`{"auth_indexes":["shared"]}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(requestIntentHeaderName, requestIntentHeaderValueFetch)

	router.ServeHTTP(response, request)
	service.WaitRefreshTasks()

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body)
	}
	var payload quota.RefreshResponse
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Accepted != 0 || len(payload.Rejected) != 1 || payload.Rejected[0].Error != "instance_unsupported" || handler.calls.Load() != 0 {
		t.Fatalf("remote refresh reached legacy provider: response=%+v calls=%d", payload, handler.calls.Load())
	}
}

func TestQuotaResetHTTPDoesNotUseLegacyClientForRemoteInstance(t *testing.T) {
	provider := &quotaProviderStub{}
	router := api.NewRouter(nil, nil, nil, nil, api.AuthConfig{}, nil, "", api.OptionalProviders{Quota: provider})
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/quota/reset?instance_id=018f0000-0000-7000-8000-000000000002",
		strings.NewReader(`{"auth_index":"shared"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(requestIntentHeaderName, requestIntentHeaderValueFetch)

	router.ServeHTTP(response, request)

	if response.Code != http.StatusBadRequest || provider.resetRequest.AuthIndex != "" {
		t.Fatalf("remote reset reached legacy provider: status=%d request=%+v", response.Code, provider.resetRequest)
	}
}
