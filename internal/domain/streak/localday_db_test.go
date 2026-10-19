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
