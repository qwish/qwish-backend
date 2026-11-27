package scoring

import (
	"encoding/json"
	"testing"
)

// Attempts snapshot the config at Start. One started before the daily boost
// shipped has no boost keys; reading them as 0 zeroed its points inside an
// open window and closed the day's window the moment it opened.
func TestConfigFromSnapshotDefaultsMissingKeys(t *testing.T) {
	cfg, err := ConfigFromSnapshot(json.RawMessage(`{"base_points_per_question":12,"streak_bonus_7_day":50}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BasePointsPerQuestion != 12 {
		t.Errorf("snapshot value lost: base = %v", cfg.BasePointsPerQuestion)
	}
	if cfg.DailyBoostMultiplier != 2 || cfg.DailyBoostMinutes != 30 {
		t.Errorf("boost = %vx for %v min, want defaults 2x for 30", cfg.DailyBoostMultiplier, cfg.DailyBoostMinutes)
	}
	if cfg.StreakRepairCostPerDay != 20 || cfg.StreakRepairMinCost != 100 || cfg.StreakRepairMaxCost != 1500 {
		t.Errorf("repair defaults = %v %v %v", cfg.StreakRepairCostPerDay, cfg.StreakRepairMinCost, cfg.StreakRepairMaxCost)
	}
}
