package streak

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/qwish/backend/internal/domain/scoring"
)

var boostCfg = &scoring.Config{DailyBoostMinutes: 30, DailyBoostMultiplier: 2}

func boostUntil(t *testing.T, pool *pgxpool.Pool, id string) *time.Time {
	t.Helper()
	var until *time.Time
	if err := pool.QueryRow(context.Background(), `SELECT boost_until FROM streaks WHERE user_id=$1`, id).Scan(&until); err != nil {
		t.Fatal(err)
	}
	return until
}

// The first quiz of the local day opens a 30-minute window; a second quiz the
// same day doesn't extend it.
func TestFirstCompletionStartsBoost(t *testing.T) {
	pool, id := newStreakUser(t)
	ctx := context.Background()
	start := time.Now().Add(-5 * time.Minute).Truncate(time.Second)
	svc := NewService(pool)
	t.Cleanup(func() { clock = time.Now })

	clock = func() time.Time { return start }
	if _, err := svc.RecordCompletion(ctx, id, boostCfg); err != nil {
		t.Fatal(err)
	}
	if u := boostUntil(t, pool, id); u == nil || !u.Equal(start.Add(30*time.Minute)) {
		t.Fatalf("boost_until = %v, want %v", u, start.Add(30*time.Minute))
	}
	clock = func() time.Time { return start.Add(time.Minute) }
	if _, err := svc.RecordCompletion(ctx, id, boostCfg); err != nil {
		t.Fatal(err)
	}
	if u := boostUntil(t, pool, id); u == nil || !u.Equal(start.Add(30*time.Minute)) {
		t.Fatalf("second quiz moved boost_until to %v", u)
	}

	info, err := svc.GetInfo(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if info.Boost.ActiveUntil == nil || !info.Boost.ActiveUntil.Equal(start.Add(30*time.Minute)) || info.Boost.AvailableToday {
		t.Fatalf("Boost = %+v, want active until %v and not available", info.Boost, start.Add(30*time.Minute))
	}
}

func TestBoostAvailableBeforeFirstQuiz(t *testing.T) {
	pool, id := newStreakUser(t)
	info, err := NewService(pool).GetInfo(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if info.Boost.ActiveUntil != nil || !info.Boost.AvailableToday {
		t.Fatalf("Boost = %+v, want none active and available today", info.Boost)
	}
}
