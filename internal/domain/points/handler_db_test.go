package points

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/qwish/backend/internal/middleware"
)

// "Expiring soon" counts only what is left of each lot: 100 expiring with 60
// already spent is 40 at risk, not 100.
func TestBalanceExpiringSoonCountsRemaining(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	id := pointsUser(t, db, 40)
	for _, amount := range []int{100, -60} {
		if _, err := db.Exec(ctx, `INSERT INTO points_ledger (user_id, amount, reason, balance_after, expires_at)
			VALUES ($1,$2::bigint, CASE WHEN $2::bigint > 0 THEN 'quiz_attempt' ELSE 'manual_adjustment' END, 0,
			        CASE WHEN $2::bigint > 0 THEN now() + interval '10 days' END)`, id, amount); err != nil {
			t.Fatal(err)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/users/me/points", nil)
	r = r.WithContext(context.WithValue(r.Context(), middleware.ContextKeyUserID, id))
	w := httptest.NewRecorder()
	NewHandler(db).GetBalance(w, r)
	var body struct {
		Data struct {
			ExpiringSoon *struct {
				Amount int64 `json:"amount"`
			} `json:"expiring_soon"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Data.ExpiringSoon == nil {
		t.Fatalf("decode %s: %v", w.Body.String(), err)
	}
	if body.Data.ExpiringSoon.Amount != 40 {
		t.Fatalf("expiring_soon.amount = %d, want 40", body.Data.ExpiringSoon.Amount)
	}
}
