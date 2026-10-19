package streak

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/qwish/backend/internal/domain/points"
	"github.com/qwish/backend/internal/domain/scoring"
)

var ErrRepairUnavailable = errors.New("no streak to repair")

// RepairOffer is what restoring the learner's last lost streak would cost.
type RepairOffer struct {
	Cost       int64  `json:"cost"`
	LostStreak int    `json:"lost_streak"`
	RestoresTo int    `json:"restores_to"`
	ExpiresOn  string `json:"expires_on"` // last local day the offer stands, YYYY-MM-DD
	// DaysLeft after today in the learner's local day (0 = today is the last),
	// so a phone in another timezone doesn't miscount it.
	DaysLeft int `json:"days_left"`
}

func repairCost(lost int, cfg *scoring.Config) int64 {
	cost := cfg.StreakRepairCostPerDay * float64(lost)
	cost = max(cost, cfg.StreakRepairMinCost)
	cost = min(cost, cfg.StreakRepairMaxCost)
	return int64(cost)
}

// repairOffer decides whether a streak of `lost` days, last completed on
// lostLast, can be restored on local day `today`. A streak dies on L+3 (the
// grace day is L+2) and stays repairable for three days, through L+5, at most
// once per 30 days. Days played since the break (`current`) are kept on top.
func repairOffer(lost, current int, lostLast, today time.Time, lastRepair *time.Time, now time.Time, cfg *scoring.Config) *RepairOffer {
	if lost < 3 {
		return nil
	}
	expires := lostLast.AddDate(0, 0, 5)
	if today.After(expires) {
		return nil
	}
	if lastRepair != nil && now.Sub(*lastRepair) < 30*24*time.Hour {
		return nil
	}
	return &RepairOffer{
		Cost:       repairCost(lost, cfg),
		LostStreak: lost,
		RestoresTo: lost + current,
		ExpiresOn:  expires.Format("2006-01-02"),
		DaysLeft:   int(expires.Sub(today).Hours() / 24),
	}
}

// streakBadges are the badges a streak of n days has earned.
func streakBadges(n int) []string {
	badges := []string{}
	for _, b := range []struct {
		days int
		name string
	}{{3, "warming_up"}, {7, "on_a_roll"}, {14, "locked_in"}, {30, "unstoppable"}, {60, "iron_will"}} {
		if n >= b.days {
			badges = append(badges, b.name)
		}
	}
	return badges
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// streakRow is the learner's stored streak as of their local today.
type streakRow struct {
	current, longest int
	last, lostLast   *time.Time
	lost             *int
	lastRepair       *time.Time
	boostUntil       *time.Time
	today            time.Time
}

func loadStreakRow(ctx context.Context, q rowQuerier, userID string) (streakRow, error) {
	var r streakRow
	err := q.QueryRow(ctx, `
		SELECT COALESCE(s.current_streak, 0), COALESCE(s.longest_streak, 0), s.last_completed_date,
		       s.lost_streak, s.lost_last_date, s.last_repair_at, s.boost_until, local_today(i.timezone)
		  FROM (SELECT $1::uuid AS id) x
		  LEFT JOIN users u ON u.id = x.id
		  LEFT JOIN institutions i ON i.id = u.institution_id
		  LEFT JOIN streaks s ON s.user_id = x.id`, userID).
		Scan(&r.current, &r.longest, &r.last, &r.lost, &r.lostLast, &r.lastRepair, &r.boostUntil, &r.today)
	return r, err
}

// live is the streak as it stands today: the stored value only while the
// last completion is within the grace window. The nightly reset may not have
// run yet, so the stored value alone can still show a dead streak.
func (r streakRow) live() int {
	if r.last != nil && !r.last.Before(r.today.AddDate(0, 0, -2)) {
		return r.current
	}
	return 0
}

func (r streakRow) grace() bool {
	return r.last != nil && r.last.Equal(r.today.AddDate(0, 0, -2))
}

func (r streakRow) offer(now time.Time, cfg *scoring.Config) *RepairOffer {
	switch {
	case r.current > 0 && r.live() == 0: // died, nothing has recorded it yet
		return repairOffer(r.current, 0, *r.last, r.today, r.lastRepair, now, cfg)
	case r.lost != nil && r.lostLast != nil:
		return repairOffer(*r.lost, r.live(), *r.lostLast, r.today, r.lastRepair, now, cfg)
	}
	return nil
}

// Repair restores the learner's last lost streak, paying for it in points.
// The restored streak counts through yesterday, so today still needs a quiz,
// and its milestone claims are restored with it so a repair can never earn
// the same milestone bonus twice.
func (s *Service) Repair(ctx context.Context, userID string) (*StreakInfo, error) {
	cfg, err := scoring.LoadConfig(ctx, s.db)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	// Lock order matches RecordCompletionTx: users, then streaks.
	if _, err = tx.Exec(ctx, `SELECT id FROM users WHERE id=$1 FOR NO KEY UPDATE`, userID); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `SELECT 1 FROM streaks WHERE user_id=$1 FOR NO KEY UPDATE`, userID); err != nil {
		return nil, err
	}
	row, err := loadStreakRow(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	offer := row.offer(time.Now(), cfg)
	if offer == nil {
		return nil, ErrRepairUnavailable
	}
	if _, err = points.Spend(ctx, tx, userID, offer.Cost, "streak_repair", ""); err != nil {
		return nil, err
	}
	n := offer.RestoresTo
	if _, err = tx.Exec(ctx, `
		WITH s AS (
		  UPDATE streaks
		     SET current_streak = $2, longest_streak = GREATEST(longest_streak, $2),
		         last_completed_date = GREATEST(last_completed_date, $3::date - 1),
		         grace_window_active = false,
		         milestone_7_claimed = milestone_7_claimed OR $2 >= 7,
		         milestone_15_claimed = milestone_15_claimed OR $2 >= 15,
		         milestone_30_claimed = milestone_30_claimed OR $2 >= 30,
		         lost_streak = NULL, lost_last_date = NULL, last_repair_at = now(), updated_at = now()
		   WHERE user_id = $1
		  RETURNING longest_streak, last_completed_date
		), u AS (
		  UPDATE users
		     SET current_streak = $2, longest_streak = (SELECT longest_streak FROM s),
		         last_completed_date = (SELECT last_completed_date FROM s), updated_at = now()
		   WHERE id = $1
		)
		INSERT INTO badges (user_id, badge_type)
		SELECT $1, bt FROM unnest($4::text[]) AS bt
		ON CONFLICT DO NOTHING`, userID, n, row.today, streakBadges(n)); err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.GetInfo(ctx, userID)
}
