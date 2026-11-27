package streak

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/qwish/backend/internal/domain/points"
	"github.com/qwish/backend/internal/domain/scoring"
	"github.com/qwish/backend/internal/middleware"
)

// repairUser is a learner without an institute (IST day) with `balance` points.
func repairUser(t *testing.T, balance int64) (*pgxpool.Pool, string) {
	t.Helper()
	pool, id := newStreakUser(t)
	ctx := context.Background()
	t.Cleanup(func() { pool.Exec(ctx, `DELETE FROM points_ledger WHERE user_id=$1`, id) })
	if _, err := pool.Exec(ctx, `UPDATE users SET total_points=$2 WHERE id=$1`, id, balance); err != nil {
		t.Fatal(err)
	}
	return pool, id
}

// playDaysAgo completes a quiz at noon IST `daysAgo` days before today.
func playDaysAgo(t *testing.T, pool *pgxpool.Pool, id string, daysAgo int, cfg *scoring.Config) int {
	t.Helper()
	now := time.Now().In(ist)
	when := time.Date(now.Year(), now.Month(), now.Day()-daysAgo, 12, 0, 0, 0, ist)
	clock = func() time.Time { return when }
	t.Cleanup(func() { clock = time.Now })
	if _, err := NewService(pool).RecordCompletion(context.Background(), id, cfg); err != nil {
		t.Fatal(err)
	}
	var n int
	pool.QueryRow(context.Background(), `SELECT current_streak FROM streaks WHERE user_id=$1`, id).Scan(&n)
	return n
}

// history plays every day from `from` days ago through `to` days ago.
func history(t *testing.T, pool *pgxpool.Pool, id string, from, to int) {
	t.Helper()
	for d := from; d >= to; d-- {
		playDaysAgo(t, pool, id, d, &scoring.Config{})
	}
}

func balanceOf(t *testing.T, pool *pgxpool.Pool, id string) int64 {
	var b int64
	pool.QueryRow(context.Background(), `SELECT total_points FROM users WHERE id=$1`, id).Scan(&b)
	return b
}

// Ten days ending three days ago: the streak died today, the first day of its
// repair window.
func TestRepairRestoresStreak(t *testing.T) {
	pool, id := repairUser(t, 1000)
	history(t, pool, id, 12, 3)
	ctx := context.Background()
	info, err := NewService(pool).Repair(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if info.CurrentStreak != 10 {
		t.Errorf("CurrentStreak = %d, want 10", info.CurrentStreak)
	}
	var streak, userStreak int
	var m7, yesterday bool
	pool.QueryRow(ctx, `SELECT s.current_streak, u.current_streak, s.milestone_7_claimed,
		s.last_completed_date = local_today(NULL) - 1
		FROM streaks s JOIN users u ON u.id=s.user_id WHERE s.user_id=$1`, id).Scan(&streak, &userStreak, &m7, &yesterday)
	if streak != 10 || userStreak != 10 || !m7 || !yesterday {
		t.Errorf("streaks=%d users=%d m7=%v lastIsYesterday=%v", streak, userStreak, m7, yesterday)
	}
	var amount int64
	pool.QueryRow(ctx, `SELECT amount FROM points_ledger WHERE user_id=$1 AND reason='streak_repair'`, id).Scan(&amount)
	if b := balanceOf(t, pool, id); b != 800 || amount != -200 {
		t.Errorf("balance=%d repair row=%d, want 800 -200", b, amount)
	}
}

func TestRepairTwiceUnavailable(t *testing.T) {
	pool, id := repairUser(t, 1000)
	history(t, pool, id, 12, 3)
	svc := NewService(pool)
	if _, err := svc.Repair(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Repair(context.Background(), id); !errors.Is(err, ErrRepairUnavailable) {
		t.Fatalf("second repair err = %v, want ErrRepairUnavailable", err)
	}
	if b := balanceOf(t, pool, id); b != 800 {
		t.Fatalf("balance = %d after second attempt, want 800", b)
	}
}

// Already back on the break day (a fresh 1-day streak): the repair adds the
// old 12 to it, and a second quiz that day changes nothing.
func TestRepairAfterPlayingBreakDay(t *testing.T) {
	pool, id := repairUser(t, 1000)
	history(t, pool, id, 14, 3)
	if n := playDaysAgo(t, pool, id, 0, &scoring.Config{}); n != 1 {
		t.Fatalf("break-day streak = %d, want 1", n)
	}
	info, err := NewService(pool).Repair(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if info.CurrentStreak != 13 {
		t.Fatalf("CurrentStreak = %d, want 13", info.CurrentStreak)
	}
	if n := playDaysAgo(t, pool, id, 0, &scoring.Config{}); n != 13 {
		t.Fatalf("second quiz today moved the streak to %d", n)
	}
}

// A break resets the milestone claims; a repair must restore them, or the
// next quiz pays the 7-day bonus a second time.
func TestRepairNoMilestoneRebonus(t *testing.T) {
	pool, id := repairUser(t, 1000)
	history(t, pool, id, 12, 3)
	svc := NewService(pool)
	if err := svc.DailyReset(context.Background()); err != nil { // clears the claims
		t.Fatal(err)
	}
	if _, err := svc.Repair(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if n := playDaysAgo(t, pool, id, 0, &scoring.Config{StreakBonus7Day: 50, StreakBonus15Day: 100, StreakBonus30Day: 250}); n != 11 {
		t.Fatalf("streak after repair + today = %d, want 11", n)
	}
	var bonuses int
	pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM points_ledger WHERE user_id=$1 AND reason='streak_bonus'`, id).Scan(&bonuses)
	if bonuses != 0 {
		t.Fatalf("%d streak bonus rows after repair, want 0", bonuses)
	}
}

func TestRepairInsufficientPoints(t *testing.T) {
	pool, id := repairUser(t, 50)
	history(t, pool, id, 12, 3)
	svc := NewService(pool)
	if _, err := svc.Repair(context.Background(), id); !errors.Is(err, points.ErrInsufficientPoints) {
		t.Fatalf("err = %v, want ErrInsufficientPoints", err)
	}
	info, _ := svc.GetInfo(context.Background(), id)
	if info.CurrentStreak != 0 || info.Repair == nil {
		t.Fatalf("after a failed repair: streak %d offer %+v, want 0 and still offered", info.CurrentStreak, info.Repair)
	}
}

func TestRepairHandlerNothingToRepair(t *testing.T) {
	pool, id := repairUser(t, 1000)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/users/me/streak/repair", nil)
	r = r.WithContext(context.WithValue(r.Context(), middleware.ContextKeyUserID, id))
	w := httptest.NewRecorder()
	NewHandler(NewService(pool)).Repair(w, r)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "REPAIR_UNAVAILABLE") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}

// The nightly reset zeroes the streak; it must remember what was lost.
func TestRepairAfterDailyReset(t *testing.T) {
	pool, id := repairUser(t, 1000)
	history(t, pool, id, 12, 3)
	svc := NewService(pool)
	if err := svc.DailyReset(context.Background()); err != nil {
		t.Fatal(err)
	}
	info, err := svc.Repair(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if info.CurrentStreak != 10 {
		t.Fatalf("CurrentStreak = %d, want 10", info.CurrentStreak)
	}
}
