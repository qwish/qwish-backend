package points

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func testDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	db, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

// pointsUser is a learner with the given balance; ledger rows are removed on cleanup.
func pointsUser(t *testing.T, db *pgxpool.Pool, balance int64) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := db.QueryRow(ctx, `INSERT INTO users (supabase_uid, full_name, display_name, email, role, total_points)
		VALUES (gen_random_uuid(),'P','P',$1,'student',$2) RETURNING id`,
		fmt.Sprintf("points-%d@example.test", time.Now().UnixNano()), balance).Scan(&id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Exec(ctx, `DELETE FROM points_ledger WHERE user_id=$1`, id)
		db.Exec(ctx, `DELETE FROM users WHERE id=$1`, id)
	})
	return id
}

// remainings inserts one credit per expiry (nil = never), runs the backfill,
// and returns each credit's remaining in insertion order.
func remainings(t *testing.T, db *pgxpool.Pool, balance int64, expiries ...*time.Time) []int64 {
	t.Helper()
	ctx := context.Background()
	id := pointsUser(t, db, balance)
	for i, e := range expiries {
		if _, err := db.Exec(ctx, `INSERT INTO points_ledger (user_id, amount, reason, balance_after, expires_at, created_at)
			VALUES ($1,300,'quiz_attempt',0,$2, now() + $3 * interval '1 second')`, id, e, i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(ctx, `SELECT backfill_point_lots()`); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(ctx, `SELECT remaining FROM points_ledger WHERE user_id=$1 ORDER BY created_at`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var r int64
		rows.Scan(&r)
		out = append(out, r)
	}
	return out
}

// The balance is handed to the latest-expiring credits first: whatever was
// spent before lots existed is assumed to have used the oldest points.
func TestLotBackfill(t *testing.T) {
	db := testDB(t)
	soon, later := time.Now().AddDate(0, 1, 0), time.Now().AddDate(0, 5, 0)
	got := remainings(t, db, 400, &soon, &later, nil)
	if fmt.Sprint(got) != "[0 100 300]" {
		t.Fatalf("remaining = %v, want [0 100 300]", got)
	}
	got = remainings(t, db, 2000, &soon, &later, nil)
	if fmt.Sprint(got) != "[300 300 300]" {
		t.Fatalf("balance above credits: remaining = %v, want [300 300 300]", got)
	}
}

// Admin AdjustPoints writes its ledger row without holding the users lock, so
// two debits can reach the consume trigger at once. The second must see what
// the first left, not drive a lot below zero.
func TestConcurrentDebitsNeverOverdrawALot(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	id := pointsUser(t, db, 500)
	if _, err := db.Exec(ctx, `INSERT INTO points_ledger (user_id, amount, reason, balance_after, expires_at)
		VALUES ($1,500,'quiz_attempt',500, now() + interval '30 days')`, id); err != nil {
		t.Fatal(err)
	}
	debit := `INSERT INTO points_ledger (user_id, amount, reason, balance_after) VALUES ($1,-300,'manual_adjustment',0)`
	tx1, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx1.Rollback(ctx)
	if _, err := tx1.Exec(ctx, debit, id); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		tx2, err := db.Begin(ctx)
		if err != nil {
			done <- err
			return
		}
		defer tx2.Rollback(ctx)
		if _, err := tx2.Exec(ctx, debit, id); err != nil {
			done <- err
			return
		}
		done <- tx2.Commit(ctx)
	}()
	time.Sleep(300 * time.Millisecond) // let the second debit reach the lot and wait on it
	if err := tx1.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var remaining int64
	if err := db.QueryRow(ctx, `SELECT remaining FROM points_ledger WHERE user_id=$1 AND amount > 0`, id).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("lot remaining = %d after 600 debited from 500, want 0", remaining)
	}
}
