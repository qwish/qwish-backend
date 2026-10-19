package scheduler

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ledgerUser is a learner with total_points=balance and the given ledger rows
// (amount, expires_at; nil = never expires) inserted oldest first.
func ledgerUser(t *testing.T, balance int64, rows ...ledgerRow) (*pgxpool.Pool, string) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	db, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	var id string
	if err := db.QueryRow(ctx, `INSERT INTO users (supabase_uid, full_name, display_name, email, role, total_points)
		VALUES (gen_random_uuid(),'L','L',$1,'student',$2) RETURNING id`,
		fmt.Sprintf("lots-%d@example.test", time.Now().UnixNano()), balance).Scan(&id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Exec(ctx, `DELETE FROM points_ledger WHERE user_id=$1`, id)
		db.Exec(ctx, `DELETE FROM users WHERE id=$1`, id)
	})
	for _, r := range rows {
		reason := "quiz_attempt"
		if r.amount < 0 {
			reason = "manual_adjustment"
		}
		if _, err := db.Exec(ctx, `INSERT INTO points_ledger (user_id, amount, reason, balance_after, expires_at)
			VALUES ($1,$2,$3,0,$4)`, id, r.amount, reason, r.expires); err != nil {
			t.Fatal(err)
		}
	}
	return db, id
}

type ledgerRow struct {
	amount  int64
	expires *time.Time
}

func at(d time.Duration) *time.Time { t := time.Now().Add(d); return &t }

// 500 old (expiring) + 500 new, then 500 spent: the spend used the old points,
// so expiry must take nothing. It used to take the student's new 500.
func TestSpendUsesExpiringPointsFirst(t *testing.T) {
	db, id := ledgerUser(t, 500,
		ledgerRow{500, at(-time.Minute)},
		ledgerRow{500, at(6 * 30 * 24 * time.Hour)},
		ledgerRow{-500, nil})
	ctx := context.Background()
	if err := New(db, nil, nil, nil, nil).ExpirePoints(ctx); err != nil {
		t.Fatal(err)
	}
	var balance, newRemaining, expired int64
	db.QueryRow(ctx, `SELECT total_points FROM users WHERE id=$1`, id).Scan(&balance)
	if err := db.QueryRow(ctx, `SELECT remaining FROM points_ledger WHERE user_id=$1 AND amount=500 AND expires_at > now()`, id).Scan(&newRemaining); err != nil {
		t.Fatal(err)
	}
	db.QueryRow(ctx, `SELECT COALESCE(SUM(amount),0) FROM points_ledger WHERE user_id=$1 AND reason='expiry'`, id).Scan(&expired)
	if balance != 500 || newRemaining != 500 || expired != 0 {
		t.Fatalf("balance=%d newRemaining=%d expired=%d, want 500 500 0", balance, newRemaining, expired)
	}
}

// 500 expiring + 300 that never expire, 200 spent: only the 300 still left of
// the expiring credit goes, not its full 500.
func TestExpiryTakesOnlyRemaining(t *testing.T) {
	db, id := ledgerUser(t, 600, ledgerRow{500, at(-time.Minute)}, ledgerRow{300, nil}, ledgerRow{-200, nil})
	ctx := context.Background()
	if err := New(db, nil, nil, nil, nil).ExpirePoints(ctx); err != nil {
		t.Fatal(err)
	}
	var balance, expired int64
	db.QueryRow(ctx, `SELECT total_points FROM users WHERE id=$1`, id).Scan(&balance)
	db.QueryRow(ctx, `SELECT COALESCE(SUM(amount),0) FROM points_ledger WHERE user_id=$1 AND reason='expiry'`, id).Scan(&expired)
	if balance != 300 || expired != -300 {
		t.Fatalf("balance=%d expired=%d, want 300 -300", balance, expired)
	}
	var dated int
	db.QueryRow(ctx, `SELECT COUNT(*) FROM points_ledger WHERE user_id=$1 AND reason='expiry' AND expires_at IS NOT NULL`, id).Scan(&dated)
	if dated != 0 {
		t.Fatalf("%d expiry rows carry an expires_at; a deduction never expires", dated)
	}
}

// During a deploy the old server can run the nightly expiry after the new
// schema is in: it writes the expiry row but leaves the credit's remaining
// untouched. The new job must not expire that credit a second time.
func TestExpirySkipsCreditsAlreadyExpired(t *testing.T) {
	db, id := ledgerUser(t, 300, ledgerRow{500, at(-time.Minute)}, ledgerRow{300, nil})
	ctx := context.Background()
	if _, err := db.Exec(ctx, `INSERT INTO points_ledger (user_id, amount, reason, reference_id, balance_after)
		SELECT user_id, -500, 'expiry', id, 300 FROM points_ledger WHERE user_id=$1 AND amount=500`, id); err != nil {
		t.Fatal(err)
	}
	if err := New(db, nil, nil, nil, nil).ExpirePoints(ctx); err != nil {
		t.Fatal(err)
	}
	var balance, expired, oldRemaining int64
	db.QueryRow(ctx, `SELECT total_points FROM users WHERE id=$1`, id).Scan(&balance)
	db.QueryRow(ctx, `SELECT COALESCE(SUM(amount),0) FROM points_ledger WHERE user_id=$1 AND reason='expiry'`, id).Scan(&expired)
	db.QueryRow(ctx, `SELECT remaining FROM points_ledger WHERE user_id=$1 AND amount=500`, id).Scan(&oldRemaining)
	if balance != 300 || expired != -500 || oldRemaining != 0 {
		t.Fatalf("balance=%d expired=%d old lot remaining=%d, want 300 -500 0", balance, expired, oldRemaining)
	}
}

// A lot whose points the balance no longer holds closes without writing an
// expiry row for 0.
func TestExpiryWritesNoEmptyRows(t *testing.T) {
	db, id := ledgerUser(t, 0, ledgerRow{100, at(-time.Minute)})
	ctx := context.Background()
	if err := New(db, nil, nil, nil, nil).ExpirePoints(ctx); err != nil {
		t.Fatal(err)
	}
	var rows int
	var remaining int64
	db.QueryRow(ctx, `SELECT COUNT(*) FROM points_ledger WHERE user_id=$1 AND reason='expiry'`, id).Scan(&rows)
	db.QueryRow(ctx, `SELECT remaining FROM points_ledger WHERE user_id=$1 AND amount=100`, id).Scan(&remaining)
	if rows != 0 || remaining != 0 {
		t.Fatalf("expiry rows=%d remaining=%d, want 0 0", rows, remaining)
	}
}
