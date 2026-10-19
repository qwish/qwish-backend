package streak

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// newInstitution creates an institution in tz and returns its id.
func newInstitution(t *testing.T, pool *pgxpool.Pool, tz string) string {
	t.Helper()
	ctx := context.Background()
	tag := fmt.Sprintf("tz%d", time.Now().UnixNano())
	var id string
	if err := pool.QueryRow(ctx, `INSERT INTO institutions(name,type,contact_email,status,student_referral_code,teacher_referral_code,timezone)
		VALUES('S','school',$1,'verified',$2,$3,$4) RETURNING id`, tag+"@s.test", tag+"s", tag+"t", tz).Scan(&id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Exec(ctx, `DELETE FROM institutions WHERE id=$1`, id) })
	return id
}

// zonedStreak gives a fresh learner in tz a 5-day streak whose last completion
// was `daysAgo` local days before their local today.
func zonedStreak(t *testing.T, tz string, daysAgo int) (*pgxpool.Pool, string) {
	t.Helper()
	pool, id := newStreakUser(t)
	ctx := context.Background()
	inst := newInstitution(t, pool, tz)
	t.Cleanup(func() { pool.Exec(ctx, `UPDATE users SET institution_id=NULL WHERE id=$1`, id) })
	if _, err := pool.Exec(ctx, `UPDATE users SET institution_id=$2 WHERE id=$1`, id, inst); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO streaks (user_id, current_streak, longest_streak, last_completed_date)
		VALUES ($1, 5, 5, local_today($2) - $3::int)`, id, tz, daysAgo); err != nil {
		t.Fatal(err)
	}
	return pool, id
}

// Kiritimati (UTC+14) is a calendar day ahead of UTC from 10:00 UTC and Pago
// Pago (UTC−11) a day behind until 11:00 UTC, so at any hour at least one of
// these disagrees with CURRENT_DATE.
func TestDailyResetUsesLocalDay(t *testing.T) {
	ctx := context.Background()
	aheadPool, ahead := zonedStreak(t, "Pacific/Kiritimati", 3) // dead
	_, behind := zonedStreak(t, "Pacific/Pago_Pago", 2)         // grace day
	if err := NewService(aheadPool).DailyReset(ctx); err != nil {
		t.Fatal(err)
	}
	var a, b int
	aheadPool.QueryRow(ctx, `SELECT current_streak FROM streaks WHERE user_id=$1`, ahead).Scan(&a)
	aheadPool.QueryRow(ctx, `SELECT current_streak FROM streaks WHERE user_id=$1`, behind).Scan(&b)
	if a != 0 {
		t.Errorf("Kiritimati streak dead locally but kept at %d", a)
	}
	if b != 5 {
		t.Errorf("Pago Pago streak in its grace day but reset to %d", b)
	}
}

func TestGetInfoUsesLocalDay(t *testing.T) {
	ctx := context.Background()
	pool, ahead := zonedStreak(t, "Pacific/Kiritimati", 3)
	_, behind := zonedStreak(t, "Pacific/Pago_Pago", 2)
	svc := NewService(pool)
	a, err := svc.GetInfo(ctx, ahead)
	if err != nil {
		t.Fatal(err)
	}
	b, err := svc.GetInfo(ctx, behind)
	if err != nil {
		t.Fatal(err)
	}
	if a.CurrentStreak != 0 {
		t.Errorf("Kiritimati: got streak %d, want 0", a.CurrentStreak)
	}
	if b.CurrentStreak != 5 || !b.GraceWindowActive {
		t.Errorf("Pago Pago: got streak %d grace %v, want 5 true", b.CurrentStreak, b.GraceWindowActive)
	}
}

func TestLocalTodayFallsBackToIST(t *testing.T) {
	pool, _ := newStreakUser(t)
	var nullOK, emptyOK, nyOK bool
	if err := pool.QueryRow(context.Background(), `SELECT
		local_today(NULL) = (now() AT TIME ZONE 'Asia/Kolkata')::date,
		local_today('')   = (now() AT TIME ZONE 'Asia/Kolkata')::date,
		local_today('America/New_York') = (now() AT TIME ZONE 'America/New_York')::date`).Scan(&nullOK, &emptyOK, &nyOK); err != nil {
		t.Fatal(err)
	}
	if !nullOK || !emptyOK || !nyOK {
		t.Fatalf("null=%v empty=%v ny=%v", nullOK, emptyOK, nyOK)
	}
}

func TestInstitutionTimezoneRejectsInvalid(t *testing.T) {
	pool, _ := newStreakUser(t)
	inst := newInstitution(t, pool, "Asia/Kolkata")
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE institutions SET timezone='Mars/Olympus' WHERE id=$1`, inst); err == nil {
		t.Fatal("invalid timezone was accepted")
	}
	if _, err := pool.Exec(ctx, `UPDATE institutions SET timezone='Europe/Paris' WHERE id=$1`, inst); err != nil {
		t.Fatalf("valid timezone rejected: %v", err)
	}
}

// A completion locks users then streaks. The reset used to lock a dead
// streak and then its users row, so a learner finishing a quiz as the reset
// ran could deadlock with it and have one side cancelled.
func TestDailyResetLocksUsersBeforeStreaks(t *testing.T) {
	pool, id := zonedStreak(t, "Asia/Kolkata", 3) // dead: the reset will touch it
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE users SET current_streak=5 WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	completion, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer completion.Rollback(ctx)
	if _, err := completion.Exec(ctx, `SELECT id FROM users WHERE id=$1 FOR NO KEY UPDATE`, id); err != nil {
		t.Fatal(err)
	}
	reset := make(chan error, 1)
	go func() { reset <- NewService(pool).DailyReset(ctx) }()
	time.Sleep(300 * time.Millisecond) // let the reset reach this learner's rows
	if _, err := completion.Exec(ctx, `SELECT 1 FROM streaks WHERE user_id=$1 FOR NO KEY UPDATE`, id); err != nil {
		t.Fatalf("completion lost to the reset: %v", err)
	}
	if err := completion.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-reset; err != nil {
		t.Fatalf("reset failed: %v", err)
	}
}
