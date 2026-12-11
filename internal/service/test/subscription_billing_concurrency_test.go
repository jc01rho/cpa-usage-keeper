package test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"cpa-usage-keeper/internal/entities"
	"cpa-usage-keeper/internal/service"
	"cpa-usage-keeper/internal/timeutil"

	"gorm.io/gorm"
)

func TestConcurrentInitialSubscriptionWritesDoNotOverwrite(t *testing.T) {
	db := openSyncTestDatabase(t)
	identity := entities.UsageIdentity{AuthType: entities.UsageIdentityAuthTypeCredential, Identity: "shared", Name: "shared", Type: "codex"}
	if err := db.Create(&identity).Error; err != nil {
		t.Fatal(err)
	}
	manager := service.NewUsageIdentityService(db).(service.UsageIdentitySubscriptionBillingManager)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	callback := "test:concurrent_initial_subscription"
	if err := db.Callback().Update().Before("gorm:begin_transaction").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table != "usage_identities" {
			return
		}
		select {
		case entered <- struct{}{}:
		case <-ctx.Done():
			return
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(callback) })
	results := make(chan error, 2)
	for index := range 2 {
		go func(index int) {
			_, err := manager.SetUsageIdentitySubscriptionBilling(ctx, identity.ID, service.SubscriptionBillingInput{
				Interval: service.SubscriptionBillingIntervalMonth, IntervalCount: 1,
				PeriodEnd: time.Date(2027, 1, 20+index, 12, 0, 0, 0, time.UTC),
			})
			results <- err
		}(index)
	}
	for range 2 {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("subscription writes did not reach the update barrier")
		}
	}
	releaseOnce.Do(func() { close(release) })
	var succeeded, conflicted int
	for range 2 {
		select {
		case err := <-results:
			switch {
			case err == nil:
				succeeded++
			case errors.Is(err, service.ErrSubscriptionBillingConflict):
				conflicted++
			default:
				t.Fatalf("unexpected subscription write error: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("subscription writes did not finish")
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("initial writes overwrote each other: succeeded=%d conflicted=%d", succeeded, conflicted)
	}
}

func TestConcurrentSubscriptionClearDoesNotEraseRenewal(t *testing.T) {
	db := openSyncTestDatabase(t)
	oldEnd := time.Date(2027, 1, 20, 12, 0, 0, 0, time.UTC)
	newEnd := oldEnd.AddDate(0, 1, 0)
	identity := entities.UsageIdentity{
		AuthType: entities.UsageIdentityAuthTypeCredential, Identity: "shared", Name: "shared", Type: "codex",
		SubscriptionBillingAutoRenew: new(false), SubscriptionBillingInterval: new("month"), SubscriptionBillingIntervalCount: new(1),
		SubscriptionBillingAnchorDay: new(20), SubscriptionBillingPeriodEnd: &oldEnd,
	}
	if err := db.Create(&identity).Error; err != nil {
		t.Fatal(err)
	}
	manager := service.NewUsageIdentityService(db).(service.UsageIdentitySubscriptionBillingManager)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	callback := "test:concurrent_subscription_clear"
	if err := db.Callback().Update().Before("gorm:begin_transaction").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table != "usage_identities" {
			return
		}
		select {
		case entered <- struct{}{}:
		case <-ctx.Done():
			return
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(callback) })
	result := make(chan error, 1)
	go func() {
		_, err := manager.ClearUsageIdentitySubscriptionBilling(ctx, identity.ID)
		result <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("subscription clear did not reach the update barrier")
	}
	if err := db.WithContext(ctx).Exec(`UPDATE usage_identities SET subscription_billing_period_end = ? WHERE id = ?`,
		timeutil.FormatSortableStorageTime(newEnd), identity.ID).Error; err != nil {
		t.Fatal(err)
	}
	releaseOnce.Do(func() { close(release) })
	select {
	case err := <-result:
		if !errors.Is(err, service.ErrSubscriptionBillingConflict) {
			t.Fatalf("stale clear was not rejected: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("subscription clear did not finish")
	}
	var stored entities.UsageIdentity
	if err := db.First(&stored, identity.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.SubscriptionBillingPeriodEnd == nil || !stored.SubscriptionBillingPeriodEnd.Equal(newEnd) {
		t.Fatalf("concurrent renewal was lost: %v", stored.SubscriptionBillingPeriodEnd)
	}
}

func TestConcurrentSubscriptionEditsWithSameEndDoNotOverwrite(t *testing.T) {
	db := openSyncTestDatabase(t)
	end := time.Date(2027, 1, 20, 12, 0, 0, 0, time.UTC)
	identity := entities.UsageIdentity{
		AuthType: entities.UsageIdentityAuthTypeCredential, Identity: "shared", Name: "shared", Type: "codex",
		SubscriptionBillingAutoRenew: new(false), SubscriptionBillingInterval: new("month"), SubscriptionBillingIntervalCount: new(1),
		SubscriptionBillingAnchorDay: new(20), SubscriptionBillingPeriodEnd: &end,
	}
	if err := db.Create(&identity).Error; err != nil {
		t.Fatal(err)
	}
	manager := service.NewUsageIdentityService(db).(service.UsageIdentitySubscriptionBillingManager)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	callback := "test:concurrent_subscription_edits"
	if err := db.Callback().Update().Before("gorm:begin_transaction").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table != "usage_identities" {
			return
		}
		select {
		case entered <- struct{}{}:
		case <-ctx.Done():
			return
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(callback) })
	results := make(chan error, 2)
	for index := range 2 {
		go func(index int) {
			_, err := manager.SetUsageIdentitySubscriptionBilling(ctx, identity.ID, service.SubscriptionBillingInput{
				Interval: service.SubscriptionBillingIntervalMonth, IntervalCount: index + 2,
				PeriodEnd: end, ExpectedPeriodEnd: &end,
			})
			results <- err
		}(index)
	}
	for range 2 {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("subscription edits did not reach the update barrier")
		}
	}
	releaseOnce.Do(func() { close(release) })
	var succeeded, conflicted int
	for range 2 {
		select {
		case err := <-results:
			switch {
			case err == nil:
				succeeded++
			case errors.Is(err, service.ErrSubscriptionBillingConflict):
				conflicted++
			default:
				t.Fatalf("unexpected subscription edit error: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("subscription edits did not finish")
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("same-end edits overwrote each other: succeeded=%d conflicted=%d", succeeded, conflicted)
	}
}

func TestSubscriptionEditRejectsConcurrentAccountChange(t *testing.T) {
	db := openSyncTestDatabase(t)
	end := time.Date(2027, 1, 20, 12, 0, 0, 0, time.UTC)
	identity := entities.UsageIdentity{
		AuthType: entities.UsageIdentityAuthTypeCredential, Identity: "shared", Name: "shared", Type: "codex", AccountID: new("old-account"),
		SubscriptionBillingAutoRenew: new(false), SubscriptionBillingInterval: new("month"), SubscriptionBillingIntervalCount: new(1),
		SubscriptionBillingAnchorDay: new(20), SubscriptionBillingPeriodEnd: &end,
	}
	if err := db.Create(&identity).Error; err != nil {
		t.Fatal(err)
	}
	manager := service.NewUsageIdentityService(db).(service.UsageIdentitySubscriptionBillingManager)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	callback := "test:subscription_account_change"
	if err := db.Callback().Update().Before("gorm:begin_transaction").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table != "usage_identities" {
			return
		}
		select {
		case entered <- struct{}{}:
		case <-ctx.Done():
			return
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Callback().Update().Remove(callback) })
	result := make(chan error, 1)
	go func() {
		_, err := manager.SetUsageIdentitySubscriptionBilling(ctx, identity.ID, service.SubscriptionBillingInput{
			AutoRenew: true, Interval: service.SubscriptionBillingIntervalMonth, IntervalCount: 1,
			PeriodEnd: end, ExpectedPeriodEnd: &end,
		})
		result <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("subscription edit did not reach the update barrier")
	}
	if err := db.WithContext(ctx).Exec(`UPDATE usage_identities SET account_id = ? WHERE id = ?`, "new-account", identity.ID).Error; err != nil {
		t.Fatal(err)
	}
	releaseOnce.Do(func() { close(release) })
	select {
	case err := <-result:
		if !errors.Is(err, service.ErrSubscriptionBillingConflict) {
			t.Fatalf("stale account edit was not rejected: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("subscription edit did not finish")
	}
	var stored entities.UsageIdentity
	if err := db.First(&stored, identity.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.AccountID == nil || *stored.AccountID != "new-account" || stored.SubscriptionBillingAutoRenew == nil || *stored.SubscriptionBillingAutoRenew {
		t.Fatalf("subscription edit crossed account change: %+v", stored)
	}
}
