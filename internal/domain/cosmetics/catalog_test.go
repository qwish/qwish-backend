package cosmetics

import "testing"

func TestCatalogIsWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for _, it := range Catalog {
		if seen[it.ID] {
			t.Errorf("duplicate id %q", it.ID)
		}
		seen[it.ID] = true
		if (it.UnlockStreak > 0) == (it.Price > 0) {
			t.Errorf("%q must have exactly one of unlock_streak and price", it.ID)
		}
		if it.Kind != "border" && it.Kind != "flair" {
			t.Errorf("%q has kind %q", it.ID, it.Kind)
		}
	}
	for id, price := range map[string]int64{"ocean": 800, "neon": 1500, "galaxy": 3000} {
		if it, ok := Find(id); !ok || it.Price != price || it.Kind != "border" {
			t.Errorf("Find(%q) = %+v, %v", id, it, ok)
		}
	}
	for id, days := range map[string]int{"bronze": 7, "silver": 30, "gold": 60, "blaze": 100, "streak_7": 7, "streak_30": 30, "streak_100": 100} {
		if it, ok := Find(id); !ok || it.UnlockStreak != days {
			t.Errorf("Find(%q) = %+v, %v", id, it, ok)
		}
	}
	if it, _ := Find("streak_30"); it.Kind != "flair" || it.Label != "30-day regular" {
		t.Errorf("streak_30 = %+v", it)
	}
}

func TestUnlocked(t *testing.T) {
	bronze, _ := Find("bronze")
	ocean, _ := Find("ocean")
	if unlocked(bronze, 6, nil) || !unlocked(bronze, 7, nil) {
		t.Error("bronze unlocks at a 7-day longest streak")
	}
	if unlocked(ocean, 500, nil) || !unlocked(ocean, 0, map[string]bool{"ocean": true}) {
		t.Error("ocean is unlocked only by owning it")
	}
}
