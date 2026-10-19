package cosmetics

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/qwish/backend/internal/domain/points"
)

var (
	ErrUnknown      = errors.New("unknown item")
	ErrLocked       = errors.New("item not unlocked")
	ErrNotForSale   = errors.New("item is earned, not sold")
	ErrAlreadyOwned = errors.New("item already owned")
)

type ItemView struct {
	Item
	Owned    bool `json:"owned"`
	Unlocked bool `json:"unlocked"`
	Equipped bool `json:"equipped"`
}

type Equipped struct {
	Border *string `json:"border"`
	Flair  *string `json:"flair"`
}

type Wardrobe struct {
	Balance       int64      `json:"balance"`
	LongestStreak int        `json:"longest_streak"`
	Items         []ItemView `json:"items"`
	Equipped      Equipped   `json:"equipped"`
}

type Service struct {
	db *pgxpool.Pool
}

func NewService(db *pgxpool.Pool) *Service { return &Service{db: db} }

func (s *Service) Get(ctx context.Context, userID string) (*Wardrobe, error) {
	w := &Wardrobe{}
	if err := s.db.QueryRow(ctx, `SELECT total_points, longest_streak, equipped_border, equipped_flair FROM users WHERE id=$1`, userID).
		Scan(&w.Balance, &w.LongestStreak, &w.Equipped.Border, &w.Equipped.Flair); err != nil {
		return nil, err
	}
	owned, err := s.owned(ctx, userID)
	if err != nil {
		return nil, err
	}
	for _, it := range Catalog {
		equipped := w.Equipped.Border
		if it.Kind == "flair" {
			equipped = w.Equipped.Flair
		}
		w.Items = append(w.Items, ItemView{
			Item:     it,
			Owned:    owned[it.ID],
			Unlocked: unlocked(it, w.LongestStreak, owned),
			Equipped: equipped != nil && *equipped == it.ID,
		})
	}
	return w, nil
}

func (s *Service) owned(ctx context.Context, userID string) (map[string]bool, error) {
	rows, err := s.db.Query(ctx, `SELECT item_id FROM user_cosmetics WHERE user_id=$1`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	owned := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		owned[id] = true
	}
	return owned, rows.Err()
}

func (s *Service) Purchase(ctx context.Context, userID, itemID string) (*Wardrobe, error) {
	it, ok := Find(itemID)
	if !ok {
		return nil, ErrUnknown
	}
	if it.Price == 0 {
		return nil, ErrNotForSale
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `INSERT INTO user_cosmetics (user_id, item_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, userID, itemID)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrAlreadyOwned
	}
	if _, err = points.Spend(ctx, tx, userID, it.Price, "cosmetic_purchase", ""); err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.Get(ctx, userID)
}

// Equip sets both slots at once; nil clears a slot.
func (s *Service) Equip(ctx context.Context, userID string, border, flair *string) (*Wardrobe, error) {
	w, err := s.Get(ctx, userID)
	if err != nil {
		return nil, err
	}
	for kind, id := range map[string]*string{"border": border, "flair": flair} {
		if id == nil {
			continue
		}
		it, ok := Find(*id)
		if !ok {
			return nil, ErrUnknown
		}
		if it.Kind != kind || !itemView(w, it.ID).Unlocked {
			return nil, ErrLocked
		}
	}
	if _, err := s.db.Exec(ctx, `UPDATE users SET equipped_border=$2, equipped_flair=$3, updated_at=now() WHERE id=$1`, userID, border, flair); err != nil {
		return nil, err
	}
	return s.Get(ctx, userID)
}

func itemView(w *Wardrobe, id string) ItemView {
	for _, v := range w.Items {
		if v.ID == id {
			return v
		}
	}
	return ItemView{}
}
