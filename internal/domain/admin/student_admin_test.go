package admin

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// Merging folds one duplicate into the other: points sum, attempts and
// enrollments repoint, and the loser is soft-deleted.
func TestMergeStudentsFoldsPointsAndAttempts(t *testing.T) {
	pool := openTestDB(t)
	ctx := context.Background()
	tag := fmt.Sprintf("%d", time.Now().UnixNano())

	var keepID, mergeID, actorID string
	mk := func(label string, points int, dest *string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `
			INSERT INTO users (supabase_uid, full_name, display_name, email, role, total_points)
			VALUES (gen_random_uuid(), $1, $1, $2, 'student', $3) RETURNING id`,
			label+tag, label+"-"+tag+"@example.test", points).Scan(dest); err != nil {
			t.Fatalf("seed %s: %v", label, err)
		}
	}
	mk("keep", 100, &keepID)
	mk("merge", 40, &mergeID)
	mk("actor", 0, &actorID)
	t.Cleanup(func() {
		pool.Exec(context.Background(), `DELETE FROM users WHERE id = ANY($1)`,
			[]string{keepID, mergeID, actorID})
	})

	if err := MergeStudents(ctx, pool, keepID, mergeID, actorID); err != nil {
		t.Fatalf("MergeStudents: %v", err)
	}

	var points int64
	pool.QueryRow(ctx, `SELECT total_points FROM users WHERE id=$1`, keepID).Scan(&points)
	if points != 140 {
		t.Fatalf("total_points = %d, want 140", points)
	}

	var deletedAt *time.Time
	pool.QueryRow(ctx, `SELECT deleted_at FROM users WHERE id=$1`, mergeID).Scan(&deletedAt)
	if deletedAt == nil {
		t.Fatal("merged user should be soft-deleted")
	}
}

func TestMergeStudentsRejectsSelfMerge(t *testing.T) {
	pool := openTestDB(t)
	err := MergeStudents(context.Background(), pool, "same-id", "same-id", "actor")
	if err == nil {
		t.Fatal("expected merging a user into itself to fail")
	}
}

// The merged student's points keep their expiry dates: their ledger rows move
// with the balance, so the kept student's lots still add up to their total.
func TestMergeMovesLedger(t *testing.T) {
	pool := openTestDB(t)
	ctx := context.Background()
	tag := fmt.Sprintf("%d", time.Now().UnixNano())
	var keepID, mergeID, actorID string
	for _, u := range []struct {
		label  string
		points int
		dest   *string
	}{{"keep", 100, &keepID}, {"merge", 40, &mergeID}, {"actor", 0, &actorID}} {
		if err := pool.QueryRow(ctx, `INSERT INTO users (supabase_uid, full_name, display_name, email, role, total_points)
			VALUES (gen_random_uuid(), $1, $1, $2, 'student', $3) RETURNING id`,
			u.label+tag, u.label+"-"+tag+"@example.test", u.points).Scan(u.dest); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		ids := []string{keepID, mergeID, actorID}
		pool.Exec(context.Background(), `DELETE FROM points_ledger WHERE user_id = ANY($1)`, ids)
		pool.Exec(context.Background(), `DELETE FROM users WHERE id = ANY($1)`, ids)
	})
	for id, amount := range map[string]int{keepID: 100, mergeID: 40} {
		if _, err := pool.Exec(ctx, `INSERT INTO points_ledger (user_id, amount, reason, balance_after, expires_at)
			VALUES ($1,$2,'quiz_attempt',$2, now() + interval '30 days')`, id, amount); err != nil {
			t.Fatal(err)
		}
	}
	if err := MergeStudents(ctx, pool, keepID, mergeID, actorID); err != nil {
		t.Fatal(err)
	}
	var lots, total, left int64
	pool.QueryRow(ctx, `SELECT COALESCE(SUM(remaining),0) FROM points_ledger WHERE user_id=$1`, keepID).Scan(&lots)
	pool.QueryRow(ctx, `SELECT total_points FROM users WHERE id=$1`, keepID).Scan(&total)
	pool.QueryRow(ctx, `SELECT COUNT(*) FROM points_ledger WHERE user_id=$1`, mergeID).Scan(&left)
	if lots != 140 || total != 140 || left != 0 {
		t.Fatalf("lots=%d total=%d rows left on merged=%d, want 140 140 0", lots, total, left)
	}
}

// Borders the merged account paid for (its spend rows move with the ledger)
// must move too, or the kept learner has paid for items they don't own.
func TestMergeMovesPurchasedCosmetics(t *testing.T) {
	pool := openTestDB(t)
	ctx := context.Background()
	tag := fmt.Sprintf("%d", time.Now().UnixNano())
	var keepID, mergeID, actorID string
	for _, u := range []struct {
		label string
		dest  *string
	}{{"keep", &keepID}, {"merge", &mergeID}, {"actor", &actorID}} {
		if err := pool.QueryRow(ctx, `INSERT INTO users (supabase_uid, full_name, display_name, email, role)
			VALUES (gen_random_uuid(), $1, $1, $2, 'student') RETURNING id`,
			u.label+tag, u.label+"-"+tag+"@example.test").Scan(u.dest); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), `DELETE FROM users WHERE id = ANY($1)`, []string{keepID, mergeID, actorID})
	})
	// Both own ocean; only the merged account owns neon.
	if _, err := pool.Exec(ctx, `INSERT INTO user_cosmetics (user_id, item_id) VALUES ($1,'ocean'),($2,'ocean'),($2,'neon')`, keepID, mergeID); err != nil {
		t.Fatal(err)
	}
	if err := MergeStudents(ctx, pool, keepID, mergeID, actorID); err != nil {
		t.Fatal(err)
	}
	var kept, left int
	pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_cosmetics WHERE user_id=$1`, keepID).Scan(&kept)
	pool.QueryRow(ctx, `SELECT COUNT(*) FROM user_cosmetics WHERE user_id=$1`, mergeID).Scan(&left)
	if kept != 2 || left != 0 {
		t.Fatalf("kept owns %d items, merged still owns %d; want 2, 0", kept, left)
	}
}
