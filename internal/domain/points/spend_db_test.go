package points

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func spendTx(t *testing.T, db *pgxpool.Pool, userID string, amount int64) (int64, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	bal, err := Spend(ctx, tx, userID, amount, "streak_repair", "")
	if err == nil {
		err = tx.Commit(ctx)
	}
	return bal, err
}

func ledgerRows(t *testing.T, db *pgxpool.Pool, userID string) int {
	var n int
	db.QueryRow(context.Background(), `SELECT COUNT(*) FROM points_ledger WHERE user_id=$1`, userID).Scan(&n)
	return n
}

func TestSpendExactBalance(t *testing.T) {
	db := testDB(t)
	id := pointsUser(t, db, 300)
	bal, err := spendTx(t, db, id, 300)
	if err != nil || bal != 0 {
		t.Fatalf("Spend = %d, %v; want 0, nil", bal, err)
	}
	var amount, after int64
	var reason string
	var expiresNull bool
	if err := db.QueryRow(context.Background(), `SELECT amount, reason, balance_after, expires_at IS NULL
		FROM points_ledger WHERE user_id=$1`, id).Scan(&amount, &reason, &after, &expiresNull); err != nil {
		t.Fatal(err)
	}
	if amount != -300 || reason != "streak_repair" || after != 0 || !expiresNull {
		t.Fatalf("ledger row %d %s %d expiresNull=%v", amount, reason, after, expiresNull)
	}
}

func TestSpendInsufficient(t *testing.T) {
	db := testDB(t)
	id := pointsUser(t, db, 300)
	if _, err := spendTx(t, db, id, 301); !errors.Is(err, ErrInsufficientPoints) {
		t.Fatalf("err = %v, want ErrInsufficientPoints", err)
	}
	var bal int64
	db.QueryRow(context.Background(), `SELECT total_points FROM users WHERE id=$1`, id).Scan(&bal)
	if bal != 300 || ledgerRows(t, db, id) != 0 {
		t.Fatalf("balance %d, ledger rows %d; want 300, 0", bal, ledgerRows(t, db, id))
	}
}

func TestSpendRejectsNonPositive(t *testing.T) {
	db := testDB(t)
	id := pointsUser(t, db, 300)
	if _, err := spendTx(t, db, id, 0); err == nil {
		t.Fatal("spending 0 succeeded")
	}
	if ledgerRows(t, db, id) != 0 {
		t.Fatal("a ledger row was written")
	}
}
