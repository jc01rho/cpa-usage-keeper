package test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"cpa-usage-keeper/internal/entities"
	"cpa-usage-keeper/internal/repository"
)

func TestCredentialSharingStaysOnMainInstance(t *testing.T) {
	db := openTestDatabase(t)
	seedFutureInstance(t, db)
	const file = entities.UsageIdentityAuthTypeCredential
	key := entities.CPAAPIKey{APIKey: "viewer"}
	if err := db.Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	rows := []entities.UsageIdentity{
		{Name: "main", Identity: "shared-index", AuthType: file, Type: "codex"},
		{InstanceID: futureInstanceID, Name: "remote", Identity: "shared-index", AuthType: file, Type: "codex"},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	options, err := repository.CredentialOptions(db)
	if err != nil || len(options) != 1 || options[0].ID != rows[0].ID {
		t.Fatalf("options = %+v, %v; want only the main instance file", options, err)
	}
	accounts := map[int64]repository.CredentialAccount{}
	for _, row := range rows {
		accounts[row.ID] = repository.CredentialAccountSnapshot(row)
	}
	remote := repository.CredentialAccess{IdentityIDs: []int64{rows[1].ID}}
	if err := repository.ReplaceCredentialAccess(db, key.ID, repository.CredentialAccess{}, remote, accounts); !errors.Is(err, repository.ErrCredentialAccessConflict) {
		t.Fatalf("granting a remote file: %v, want conflict", err)
	}
	// A stray remote grant must not become readable either.
	if err := db.Create(&entities.CPAAPIKeyIdentity{CPAAPIKeyID: key.ID, UsageIdentityID: rows[1].ID}).Error; err != nil {
		t.Fatal(err)
	}
	if visible, err := repository.HasGrantedCredentials(db, key.ID); err != nil || visible {
		t.Fatalf("remote grant visible = %v, %v", visible, err)
	}
	main := repository.CredentialAccess{IdentityIDs: []int64{rows[0].ID}}
	if err := repository.ReplaceCredentialAccess(db, key.ID, repository.CredentialAccess{}, main, accounts); err != nil {
		t.Fatal(err)
	}
	// Error events and quota history are keyed by auth_index alone, so another
	// instance's file with the same auth_index blocks them.
	if _, err := repository.GrantedCredential(db, key.ID, rows[0].ID, repository.CredentialHistoryAllInstances); !errors.Is(err, repository.ErrCredentialAccessConflict) {
		t.Fatalf("all-instance guard: %v, want conflict", err)
	}
	if _, err := repository.GrantedCredential(db, key.ID, rows[0].ID, repository.CredentialHistoryInstance); err != nil {
		t.Fatalf("instance guard: %v, want nil", err)
	}
	got, err := repository.GetCredentialAccess(db, key.ID)
	if err != nil || !slices.Equal(got.IdentityIDs, main.IdentityIDs) {
		t.Fatalf("access = %+v, %v", got, err)
	}
}

func TestDeleteInstanceRemovesCredentialGrants(t *testing.T) {
	db := openTestDatabase(t)
	seedFutureInstance(t, db)
	keys := []entities.CPAAPIKey{{APIKey: "main"}, {InstanceID: futureInstanceID, APIKey: "remote"}}
	if err := db.Create(&keys).Error; err != nil {
		t.Fatal(err)
	}
	grants := []entities.CPAAPIKeyIdentity{{CPAAPIKeyID: keys[0].ID, UsageIdentityID: 1}, {CPAAPIKeyID: keys[1].ID, UsageIdentityID: 1}}
	if err := db.Create(&grants).Error; err != nil {
		t.Fatal(err)
	}
	if err := repository.NewCPAInstanceRepository(db).Delete(t.Context(), futureInstanceID); err != nil {
		t.Fatal(err)
	}
	var left []entities.CPAAPIKeyIdentity
	if err := db.Find(&left).Error; err != nil || !slices.Equal(left, grants[:1]) {
		t.Fatalf("grants after delete = %+v, %v; want %+v", left, err, grants[:1])
	}
}

func TestLoadUsageIdentityModelsStaysInInstance(t *testing.T) {
	db := openTestDatabase(t)
	seedFutureInstance(t, db)
	start := time.Date(2026, 8, 3, 0, 0, 0, 0, time.Local)
	cost, unavailable := 1.0, int64(0)
	identity := entities.UsageIdentity{AuthType: entities.UsageIdentityAuthTypeCredential, Identity: "shared-index", Name: "main"}
	if err := db.Create(&identity).Error; err != nil {
		t.Fatal(err)
	}
	rows := []entities.UsageOverviewDailyStat{
		{BucketStart: start, AuthIndex: "shared-index", APIGroupKey: "k", Model: "main-model", RequestCount: 1, CostUSD: &cost, UnavailableCostCount: &unavailable},
		{InstanceID: futureInstanceID, BucketStart: start, AuthIndex: "shared-index", APIGroupKey: "k", Model: "remote-model", RequestCount: 5, CostUSD: &cost, UnavailableCostCount: &unavailable},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	got, err := repository.LoadUsageIdentityModels(t.Context(), db, identity.ID, start, start.AddDate(0, 0, 1))
	if err != nil || len(got) != 1 || got[0].Model != "main-model" {
		t.Fatalf("models = %+v, %v; want only main-model", got, err)
	}
}
