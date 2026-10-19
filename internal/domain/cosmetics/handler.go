package cosmetics

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/qwish/backend/internal/domain/points"
	"github.com/qwish/backend/internal/jsonx"
	"github.com/qwish/backend/internal/middleware"
)

type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// GET /api/v1/users/me/cosmetics
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	h.respond(w)(h.svc.Get(r.Context(), middleware.GetUserID(r)))
}

// POST /api/v1/users/me/cosmetics/{id}/purchase
func (h *Handler) Purchase(w http.ResponseWriter, r *http.Request) {
	h.respond(w)(h.svc.Purchase(r.Context(), middleware.GetUserID(r), chi.URLParam(r, "id")))
}

// PUT /api/v1/users/me/cosmetics/equipped  {"border": string|null, "flair": string|null}
func (h *Handler) Equip(w http.ResponseWriter, r *http.Request) {
	var req Equipped
	if err := jsonx.NewDecoder(r.Body).Decode(&req); err != nil {
		middleware.BadRequest(w, "invalid request")
		return
	}
	h.respond(w)(h.svc.Equip(r.Context(), middleware.GetUserID(r), req.Border, req.Flair))
}

func (h *Handler) respond(w http.ResponseWriter) func(*Wardrobe, error) {
	return func(wr *Wardrobe, err error) {
		switch {
		case errors.Is(err, ErrUnknown):
			middleware.Error(w, http.StatusNotFound, "COSMETIC_UNKNOWN", err.Error())
		case errors.Is(err, ErrLocked), errors.Is(err, ErrNotForSale):
			middleware.Error(w, http.StatusForbidden, "COSMETIC_LOCKED", err.Error())
		case errors.Is(err, ErrAlreadyOwned):
			middleware.Error(w, http.StatusConflict, "ALREADY_OWNED", err.Error())
		case errors.Is(err, points.ErrInsufficientPoints):
			middleware.Error(w, http.StatusConflict, "INSUFFICIENT_POINTS", err.Error())
		case err != nil:
			middleware.InternalError(w)
		default:
			middleware.JSON(w, http.StatusOK, wr)
		}
	}
}
