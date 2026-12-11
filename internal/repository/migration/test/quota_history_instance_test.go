package test

import "testing"

func TestQuotaHistoryInstanceMigrationPreservesUnattributedHistory(t *testing.T) {
	const version = "20261211_quota_history_instance_scope"
	db := openUnmigratedTestDatabase(t)
	for _, statement := range []string{
		`CREATE TABLE quota_cycles (
			id INTEGER PRIMARY KEY, provider TEXT NOT NULL, auth_index TEXT NOT NULL,
			quota_key TEXT NOT NULL, window_seconds INTEGER NOT NULL, reset_at TEXT NOT NULL
		)`,
		`CREATE UNIQUE INDEX uniq_quota_cycles_identity
			ON quota_cycles(provider, auth_index, quota_key, window_seconds, reset_at)`,
		`CREATE TABLE quota_percent_segments (id INTEGER PRIMARY KEY, cycle_id INTEGER NOT NULL, remaining_percent INTEGER NOT NULL)`,
		`INSERT INTO quota_cycles VALUES (1, 'codex', 'shared', 'primary', 18000, '2026-12-11T12:00:00Z')`,
		`INSERT INTO quota_percent_segments VALUES (1, 1, 75)`,
	} {
		if err := db.Exec(statement).Error; err != nil {
			t.Fatalf("prepare legacy history: %v", err)
		}
	}

	runOnlyMigration(t, db, version)

	var owner string
	if err := db.Raw(`SELECT instance_id FROM quota_cycles WHERE id = 1`).Scan(&owner).Error; err != nil {
		t.Fatalf("load legacy history ownership: %v", err)
	}
	if owner != "" {
		t.Fatalf("legacy history must remain unattributed, got instance %q", owner)
	}
	for _, instanceID := range []string{"instance-a", "instance-b"} {
		if err := db.Exec(`INSERT INTO quota_cycles
			(instance_id, provider, auth_index, quota_key, window_seconds, reset_at)
			VALUES (?, 'codex', 'shared', 'primary', 18000, '2026-12-11T12:00:00Z')`, instanceID).Error; err != nil {
			t.Fatalf("insert history for %s: %v", instanceID, err)
		}
	}

	runOnlyMigration(t, db, version)

	var cycles, segments int64
	if err := db.Raw(`SELECT COUNT(*) FROM quota_cycles`).Scan(&cycles).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Raw(`SELECT COUNT(*) FROM quota_percent_segments WHERE cycle_id = 1 AND remaining_percent = 75`).Scan(&segments).Error; err != nil {
		t.Fatal(err)
	}
	if cycles != 3 || segments != 1 {
		t.Fatalf("migration lost history: cycles=%d legacy segments=%d", cycles, segments)
	}
}
