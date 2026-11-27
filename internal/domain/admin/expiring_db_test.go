package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

// The console must agree with the learner's own balance screen: of 100
// expiring points with 60 already spent, 40 are at risk.
func TestStudentProfileExpiringCountsRemaining(t *testing.T) {
	pool := openTestDB(t)
	ctx := context.Background()
	var id string
	if err := pool.QueryRow(ctx, `INSERT INTO users (supabase_uid, full_name, display_name, email, role, total_points)
		VALUES (gen_random_uuid(),'E','E',$1,'student',40) RETURNING id`,
		fmt.Sprintf("exp-%d@example.test", time.Now().UnixNano())).Scan(&id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Exec(ctx, `DELETE FROM points_ledger WHERE user_id=$1`, id)
		pool.Exec(ctx, `DELETE FROM users WHERE id=$1`, id)
	})
	for _, q := range []string{
		`INSERT INTO points_ledger (user_id, amount, reason, balance_after, expires_at) VALUES ($1,100,'quiz_attempt',100, now() + interval '10 days')`,
		`INSERT INTO points_ledger (user_id, amount, reason, balance_after) VALUES ($1,-60,'manual_adjustment',40)`,
	} {
		if _, err := pool.Exec(ctx, q, id); err != nil {
			t.Fatal(err)
		}
	}
	rc := chi.NewRouteContext()
	rc.URLParams.Add("userId", id)
	r := httptest.NewRequest(http.MethodGet, "/api/v1/admin/students/"+id, nil)
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rc))
	w := httptest.NewRecorder()
	(&Handler{db: pool}).StudentProfile(w, r)
	var body struct {
		Data struct {
			Expiring int64 `json:"points_expiring_30d"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if body.Data.Expiring != 40 {
		t.Fatalf("points_expiring_30d = %d, want 40", body.Data.Expiring)
	}
}
