package points

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

var ErrInsufficientPoints = errors.New("insufficient points")

// Spend deducts amount (> 0) from the learner's balance on tx and records it in
// the ledger under reason, refusing rather than going negative. Spent points
// never expire, and the ledger trigger (migration 111) takes them from the
// learner's soonest-expiring credits. reference is "" or a uuid.
func Spend(ctx context.Context, tx pgx.Tx, userID string, amount int64, reason, reference string) (int64, error) {
	if amount <= 0 {
		return 0, errors.New("spend amount must be positive")
	}
	var balance int64
	err := tx.QueryRow(ctx, `
		WITH bal AS (
		  UPDATE users SET total_points = total_points - $1, updated_at = now()
		   WHERE id = $2 AND total_points >= $1
		  RETURNING total_points)
		INSERT INTO points_ledger (user_id, amount, reason, reference_id, balance_after)
		SELECT $2, -$1, $3, NULLIF($4, '')::uuid, total_points FROM bal
		RETURNING balance_after`, amount, userID, reason, reference).Scan(&balance)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrInsufficientPoints
	}
	return balance, err
}
