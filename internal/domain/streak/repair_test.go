package streak

import (
	"fmt"
	"testing"
	"time"

	"github.com/qwish/backend/internal/domain/scoring"
)

var repairCfg = &scoring.Config{StreakRepairCostPerDay: 20, StreakRepairMinCost: 100, StreakRepairMaxCost: 1500}

func TestRepairCost(t *testing.T) {
	for lost, want := range map[int]int64{3: 100, 10: 200, 50: 1000, 200: 1500} {
		if got := repairCost(lost, repairCfg); got != want {
			t.Errorf("repairCost(%d) = %d, want %d", lost, got, want)
		}
	}
}

func TestRepairOfferWindow(t *testing.T) {
	L := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	day := func(n int) time.Time { return L.AddDate(0, 0, n) }
	ago := func(days int) *time.Time { t := now.AddDate(0, 0, -days); return &t }

	if repairOffer(2, 0, L, day(3), nil, now, repairCfg) != nil {
		t.Error("a 2-day streak should not be repairable")
	}
	if repairOffer(10, 0, L, day(3), nil, now, repairCfg) == nil {
		t.Error("L+3 should be repairable")
	}
	o := repairOffer(10, 0, L, day(5), nil, now, repairCfg)
	if o == nil || o.ExpiresOn != "2026-10-06" || o.DaysLeft != 0 {
		t.Errorf("L+5 offer = %+v, want expires 2026-10-06 with 0 days left", o)
	}
	// Days left are counted in the learner's local day, not the phone's.
	if o := repairOffer(10, 0, L, day(3), nil, now, repairCfg); o == nil || o.DaysLeft != 2 {
		t.Errorf("L+3 offer = %+v, want 2 days left", o)
	}
	if repairOffer(10, 0, L, day(6), nil, now, repairCfg) != nil {
		t.Error("L+6 should be past the window")
	}
	if repairOffer(10, 0, L, day(3), ago(29), now, repairCfg) != nil {
		t.Error("a repair 29 days ago should block another")
	}
	if repairOffer(10, 0, L, day(3), ago(31), now, repairCfg) == nil {
		t.Error("a repair 31 days ago should not block")
	}
	if o := repairOffer(12, 1, L, day(3), nil, now, repairCfg); o == nil || o.RestoresTo != 13 || o.LostStreak != 12 || o.Cost != 240 {
		t.Errorf("offer = %+v, want lost 12 restores 13 cost 240", o)
	}
}

func TestStreakBadges(t *testing.T) {
	if got := fmt.Sprint(streakBadges(30)); got != "[warming_up on_a_roll locked_in unstoppable]" {
		t.Errorf("streakBadges(30) = %s", got)
	}
}
