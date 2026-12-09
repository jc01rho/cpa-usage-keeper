package test

import (
	"context"
	"testing"

	"cpa-usage-keeper/internal/entities"
	"cpa-usage-keeper/internal/helper"
	"cpa-usage-keeper/internal/repository/migration"
)

const tieredCacheWritePricingVersion = "20261208_tiered_cache_write_pricing"

// The migration must not switch a Claude model to tiered pricing unless it already has a
// long cache-write price: a short-only tier makes every 1h cache-write event unpriceable.
func TestTieredCacheWritePricingKeepsLonglessClaudeModelsFlat(t *testing.T) {
	db := openTenDimensionMigrationFixture(t)
	if err := migration.Run(db, migration.RunOptions{BeforeDestructiveMigration: func(context.Context, string) error { return nil }}); err != nil {
		t.Fatalf("run pending migrations: %v", err)
	}
	mergeFixtureExec(t, db, "DELETE FROM schema_migrations WHERE version = ?", tieredCacheWritePricingVersion)

	longPrice := 30.0
	seed := []entities.ModelPriceSetting{
		{Model: "claude-with-long", PricingStyle: entities.ModelPricingStyleClaude, CacheWritePricePer1M: 3.75, CacheWriteLongPricePer1M: &longPrice},
		{Model: "claude-without-long", PricingStyle: entities.ModelPricingStyleClaude, CacheWritePricePer1M: 3.75},
		{Model: "openai-flat", PricingStyle: entities.ModelPricingStyleOpenAI, CacheWritePricePer1M: 3.75},
	}
	for index := range seed {
		if err := db.Create(&seed[index]).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := migration.Run(db); err != nil {
		t.Fatalf("run %s: %v", tieredCacheWritePricingVersion, err)
	}

	stored := map[string]entities.ModelPriceSetting{}
	for _, model := range []string{"claude-with-long", "claude-without-long", "openai-flat"} {
		var row entities.ModelPriceSetting
		if err := db.Where("model = ?", model).First(&row).Error; err != nil {
			t.Fatalf("load %s: %v", model, err)
		}
		stored[model] = row
	}

	withLong := stored["claude-with-long"]
	if withLong.CacheWriteDefaultTier == nil || *withLong.CacheWriteDefaultTier != entities.CacheWriteTierShort {
		t.Fatalf("Claude model with a long price must start tiered as short: %+v", withLong.CacheWriteDefaultTier)
	}
	for _, model := range []string{"claude-without-long", "openai-flat"} {
		if row := stored[model]; row.CacheWriteDefaultTier != nil {
			t.Fatalf("%s has no long price and must stay flat: %+v", model, *row.CacheWriteDefaultTier)
		}
	}

	short, long := int64(0), int64(1000)
	tokens := helper.UsageTokenCostInput{CacheCreationTokens: 1000, CacheCreationShortTokens: &short, CacheCreationLongTokens: &long}
	if _, available := helper.CalculateUsageTokenCostWithAvailability(tokens, withLong); !available {
		t.Fatal("tiered Claude model with a long price must price 1h cache writes")
	}
	flat := stored["claude-without-long"]
	if cost, priced := helper.CalculateUsageTokenCostWithAvailability(tokens, flat); !priced || cost <= 0 {
		t.Fatalf("flat Claude model must keep pricing every cache-write token: %v %v", cost, priced)
	}
}
