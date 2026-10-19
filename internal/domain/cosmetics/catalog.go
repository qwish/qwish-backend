// Package cosmetics is the avatar borders and name flair a learner earns
// through streaks or buys with points. The server owns ids and ownership; the
// app owns how each id looks.
package cosmetics

type Item struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"` // "border" or "flair"
	Label        string `json:"label"`
	UnlockStreak int    `json:"unlock_streak"` // earned at this longest streak; 0 = bought
	Price        int64  `json:"price"`         // points; 0 = earned
}

// Catalog: flair is earned only, so it always means a real streak.
var Catalog = []Item{
	{ID: "bronze", Kind: "border", Label: "Bronze", UnlockStreak: 7},
	{ID: "silver", Kind: "border", Label: "Silver", UnlockStreak: 30},
	{ID: "gold", Kind: "border", Label: "Gold", UnlockStreak: 60},
	{ID: "blaze", Kind: "border", Label: "Blaze", UnlockStreak: 100},
	{ID: "ocean", Kind: "border", Label: "Ocean", Price: 800},
	{ID: "neon", Kind: "border", Label: "Neon", Price: 1500},
	{ID: "galaxy", Kind: "border", Label: "Galaxy", Price: 3000},
	{ID: "streak_7", Kind: "flair", Label: "7-day streaker", UnlockStreak: 7},
	{ID: "streak_30", Kind: "flair", Label: "30-day regular", UnlockStreak: 30},
	{ID: "streak_100", Kind: "flair", Label: "100-day legend", UnlockStreak: 100},
}

func Find(id string) (Item, bool) {
	for _, it := range Catalog {
		if it.ID == id {
			return it, true
		}
	}
	return Item{}, false
}

// unlocked: bought items by owning them, earned ones by the longest streak,
// which never drops, so an earned item is never lost to a broken streak.
func unlocked(it Item, longestStreak int, owned map[string]bool) bool {
	if it.Price > 0 {
		return owned[it.ID]
	}
	return longestStreak >= it.UnlockStreak
}
