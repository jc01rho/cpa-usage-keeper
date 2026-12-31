package test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	api "cpa-usage-keeper/internal/api"
	"cpa-usage-keeper/internal/entities"
	"cpa-usage-keeper/internal/repository"
	"cpa-usage-keeper/internal/service"
)

func TestUsageEventsLiveFiltersMatchListAndCheckpointUnmatchedIDs(t *testing.T) {
	db := openAPITestDatabase(t)
	now := time.Now()
	if err := repository.SyncCPAAPIKeys(db, []string{"sk-live-keep", "sk-live-other"}, now); err != nil {
		t.Fatal(err)
	}
	liveTestInsert(t, db, []entities.UsageEvent{
		{Timestamp: now.Add(-time.Minute), APIGroupKey: "sk-live-keep", Model: "match", AuthIndex: "identity-a", AuthType: "oauth", Failed: true},
		{Timestamp: now.Add(-time.Minute), APIGroupKey: "sk-live-keep", Model: "match", AuthIndex: "identity-b", AuthType: "oauth", Failed: true},
		{Timestamp: now.Add(-time.Minute), APIGroupKey: "sk-live-other", Model: "match", AuthIndex: "identity-a", AuthType: "oauth", Failed: true},
		{Timestamp: now.Add(-time.Minute), APIGroupKey: "sk-live-keep", Model: "match", AuthIndex: "identity-a", AuthType: "oauth", Failed: false},
		{Timestamp: now.Add(-time.Minute), APIGroupKey: "sk-live-keep", Model: "match", AuthIndex: "identity-a", AuthType: "apikey", Failed: true},
		{Timestamp: now.Add(-25 * time.Hour), APIGroupKey: "sk-live-keep", Model: "match", AuthIndex: "identity-a", AuthType: "oauth", Failed: true},
	})
	notifier := service.NewUsageEventsNotifier()
	provider := service.NewUsageService(db, emptyPricingCatalogForTest())
	keys := service.NewCPAAPIKeyService(db)
	router := api.NewRouter(nil, nil, provider, nil, api.AuthConfig{}, nil, "", api.OptionalProviders{UsageEventsLive: notifier, CPAAPIKeys: keys})
	server := httptest.NewServer(router)
	defer server.Close()
	query := "?range=24h&page_size=20&cursor_mode=true&api_key_id=1&model=match&source=identity-a&auth_type=1&result=failed"
	listed := serveAPIGet(router, "/api/v1/usage/events"+query)
	if listed.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", listed.Code, listed.Body.String())
	}
	var list struct {
		Events []map[string]any `json:"events"`
	}
	if err := json.Unmarshal(listed.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	resp, reader := liveTestConnect(t, &http.Client{Timeout: 5 * time.Second}, server.URL+"/api/v1/usage/events/live"+query, nil)
	defer resp.Body.Close()
	snap := liveTestReadKind(t, reader, "snapshot")
	liveEvents, _ := json.Marshal(snap.data["events"])
	listEvents, _ := json.Marshal(list.Events)
	if len(list.Events) != 1 || string(liveEvents) != string(listEvents) || strings.Contains(string(liveEvents), "sk-live-keep") {
		t.Fatalf("live/list filter or redaction mismatch: live=%s list=%s", liveEvents, listEvents)
	}
	unmatched := liveTestInsert(t, db, []entities.UsageEvent{{Timestamp: now.Add(-time.Minute), APIGroupKey: "sk-live-keep", Model: "other", AuthIndex: "identity-a", AuthType: "oauth", Failed: true}})
	notifier.NotifyUsageEventsCommitted(unmatched)
	for {
		frame := readLiveTestFrame(t, reader)
		if frame.kind == "append" {
			t.Fatalf("unmatched event sent as append: %+v", frame)
		}
		if frame.kind == "checkpoint" {
			break
		}
	}
	matched := liveTestInsert(t, db, []entities.UsageEvent{{Timestamp: now.Add(-time.Minute), APIGroupKey: "sk-live-keep", Model: "match", AuthIndex: "identity-a", AuthType: "oauth", Failed: true}})
	notifier.NotifyUsageEventsCommitted(matched)
	frame := liveTestReadKind(t, reader, "append")
	rows := frame.data["events"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["id"] != fmt.Sprint(matched[0].ID) {
		t.Fatalf("filtered checkpoint did not advance to matched event: %+v", frame.data)
	}
}

// Appends are served from the in-memory ring, which must honor the same fork scopes as the database path.
func TestUsageEventsLiveAppendsKeepInstanceProviderAndExcludedKeyScopes(t *testing.T) {
	const remoteInstanceID = "0198aa10-4d88-7a20-8f4e-8c8de4a9cb22"
	for _, tc := range []struct {
		name, query string
		want        []string
	}{
		{"all instances", "", []string{"main-keep", "main-other", "remote-keep"}},
		{"one instance", "&instance_id=" + remoteInstanceID, []string{"remote-keep"}},
		{"excluded key", "&exclude_api_key_id=2", []string{"main-keep", "remote-keep"}},
		{"provider", "&provider=xai", []string{"main-other"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openAPITestDatabase(t)
			now := time.Now()
			if err := db.Create(&entities.CPAInstance{ID: remoteInstanceID, DisplayName: "Remote", Enabled: true, CreatedAt: now, UpdatedAt: now}).Error; err != nil {
				t.Fatal(err)
			}
			if err := repository.SyncCPAAPIKeys(db, []string{"sk-live-keep", "sk-live-other"}, now); err != nil {
				t.Fatal(err)
			}
			if err := repository.SyncCPAAPIKeysForInstance(db, remoteInstanceID, []string{"sk-live-keep"}, now); err != nil {
				t.Fatal(err)
			}
			// The same key carries a different alias in each instance.
			labels := map[string]string{"main-keep": "Main alias", "remote-keep": "Remote alias"}
			for instanceID, alias := range map[string]string{entities.LegacyCPAInstanceID: labels["main-keep"], remoteInstanceID: labels["remote-keep"]} {
				if err := db.Model(&entities.CPAAPIKey{}).Where("instance_id = ? AND api_key = ?", instanceID, "sk-live-keep").Update("key_alias", alias).Error; err != nil {
					t.Fatal(err)
				}
			}
			notifier := service.NewUsageEventsNotifier()
			router := api.NewRouter(nil, nil, service.NewUsageService(db, emptyPricingCatalogForTest()), nil, api.AuthConfig{}, nil, "", api.OptionalProviders{UsageEventsLive: notifier, CPAAPIKeys: service.NewCPAAPIKeyService(db)})
			server := httptest.NewServer(router)
			defer server.Close()
			resp, reader := liveTestConnect(t, &http.Client{Timeout: 5 * time.Second}, server.URL+"/api/v1/usage/events/live?range=24h&page_size=20&cursor_mode=true"+tc.query, nil)
			defer resp.Body.Close()
			liveTestReadKind(t, reader, "snapshot")

			inserted := liveTestInsert(t, db, []entities.UsageEvent{
				{Timestamp: now.Add(-time.Minute), APIGroupKey: "sk-live-keep", Model: "main-keep", Provider: "codex"},
				{Timestamp: now.Add(-time.Minute), APIGroupKey: "sk-live-other", Model: "main-other", Provider: "xai"},
				{Timestamp: now.Add(-time.Minute), APIGroupKey: "sk-live-keep", Model: "remote-keep", Provider: "codex", InstanceID: remoteInstanceID},
			})
			instances := make(map[string]string, len(inserted))
			for _, event := range inserted {
				instances[event.Model] = event.InstanceID
			}
			notifier.NotifyUsageEventsCommitted(inserted)

			got := make([]string, 0, len(tc.want))
			for _, row := range liveTestReadKind(t, reader, "append").data["events"].([]any) {
				event := row.(map[string]any)
				model := event["model"].(string)
				if event["instance_id"] != instances[model] {
					t.Errorf("%s instance_id = %v, want %s", model, event["instance_id"], instances[model])
				}
				if want, ok := labels[model]; ok && event["api_key"] != want {
					t.Errorf("%s api_key = %v, want %s", model, event["api_key"], want)
				}
				got = append(got, model)
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("appended models = %v, want %v", got, tc.want)
			}
		})
	}
}
