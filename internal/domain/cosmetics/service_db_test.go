package cosmetics

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/qwish/backend/internal/domain/points"
)

func learner(t *testing.T, balance int64, longest int) (*Service, *pgxpool.Pool, string) {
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
	if err := db.QueryRow(ctx, `INSERT INTO users (supabase_uid, full_name, display_name, email, role, total_points, longest_streak)
		VALUES (gen_random_uuid(),'C','C',$1,'student',$2,$3) RETURNING id`,
		fmt.Sprintf("cos-%d@example.test", time.Now().UnixNano()), balance, longest).Scan(&id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Exec(ctx, `DELETE FROM points_ledger WHERE user_id=$1`, id)
		db.Exec(ctx, `DELETE FROM users WHERE id=$1`, id)
	})
	return NewService(db), db, id
}

func str(s string) *string { return &s }

func TestPurchaseAndEquip(t *testing.T) {
	svc, db, id := learner(t, 1000, 0)
	ctx := context.Background()
	w, err := svc.Purchase(ctx, id, "ocean")
	if err != nil {
		t.Fatal(err)
	}
	var amount int64
	db.QueryRow(ctx, `SELECT amount FROM points_ledger WHERE user_id=$1 AND reason='cosmetic_purchase'`, id).Scan(&amount)
	if w.Balance != 200 || amount != -800 {
		t.Fatalf("balance %d, ledger %d; want 200, -800", w.Balance, amount)
	}
	w, err = svc.Equip(ctx, id, str("ocean"), nil)
	if err != nil {
		t.Fatal(err)
	}
	var border *string
	db.QueryRow(ctx, `SELECT equipped_border FROM users WHERE id=$1`, id).Scan(&border)
	if border == nil || *border != "ocean" || w.Equipped.Border == nil || *w.Equipped.Border != "ocean" {
		t.Fatalf("equipped border = %v / %v", border, w.Equipped.Border)
	}
	for _, it := range w.Items {
		if it.ID == "ocean" && (!it.Owned || !it.Unlocked || !it.Equipped) {
			t.Fatalf("ocean view = %+v", it)
		}
	}
}

func TestPurchaseTwice(t *testing.T) {
	svc, _, id := learner(t, 2000, 0)
	ctx := context.Background()
	if _, err := svc.Purchase(ctx, id, "ocean"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Purchase(ctx, id, "ocean"); !errors.Is(err, ErrAlreadyOwned) {
		t.Fatalf("err = %v, want ErrAlreadyOwned", err)
	}
	if w, _ := svc.Get(ctx, id); w.Balance != 1200 {
		t.Fatalf("balance %d, want 1200", w.Balance)
	}
}

func TestPurchaseInsufficient(t *testing.T) {
	svc, _, id := learner(t, 500, 0)
	if _, err := svc.Purchase(context.Background(), id, "ocean"); !errors.Is(err, points.ErrInsufficientPoints) {
		t.Fatalf("err = %v, want ErrInsufficientPoints", err)
	}
	if w, _ := svc.Get(context.Background(), id); w.Balance != 500 {
		t.Fatalf("balance %d, want 500", w.Balance)
	}
	for _, it := range mustGet(t, svc, id).Items {
		if it.ID == "ocean" && it.Owned {
			t.Fatal("ocean owned after a failed purchase")
		}
	}
}

func mustGet(t *testing.T, svc *Service, id string) *Wardrobe {
	w, err := svc.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestEquipLocked(t *testing.T) {
	svc, _, id := learner(t, 0, 5)
	if _, err := svc.Equip(context.Background(), id, str("bronze"), nil); !errors.Is(err, ErrLocked) {
		t.Fatalf("err = %v, want ErrLocked", err)
	}
}

func TestEquipKindMismatch(t *testing.T) {
	svc, _, id := learner(t, 0, 200)
	if _, err := svc.Equip(context.Background(), id, nil, str("gold")); !errors.Is(err, ErrLocked) {
		t.Fatalf("err = %v, want ErrLocked", err)
	}
}

func TestPurchaseEarnedItem(t *testing.T) {
	svc, _, id := learner(t, 5000, 0)
	if _, err := svc.Purchase(context.Background(), id, "bronze"); !errors.Is(err, ErrNotForSale) {
		t.Fatalf("err = %v, want ErrNotForSale", err)
	}
	if _, err := svc.Purchase(context.Background(), id, "nope"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("err = %v, want ErrUnknown", err)
	}
}

func TestEquipNullClears(t *testing.T) {
	svc, _, id := learner(t, 0, 30)
	ctx := context.Background()
	if _, err := svc.Equip(ctx, id, str("silver"), str("streak_30")); err != nil {
		t.Fatal(err)
	}
	w, err := svc.Equip(ctx, id, nil, str("streak_30"))
	if err != nil {
		t.Fatal(err)
	}
	if w.Equipped.Border != nil || w.Equipped.Flair == nil || *w.Equipped.Flair != "streak_30" {
		t.Fatalf("equipped = %+v", w.Equipped)
	}
}
