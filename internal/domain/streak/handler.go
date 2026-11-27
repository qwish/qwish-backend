package streak

import (
	"errors"
	"net/http"

	"github.com/qwish/backend/internal/domain/points"
	"github.com/qwish/backend/internal/middleware"
)

type Handler struct {
	svc *Service
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// GET /api/v1/users/me/streak
func (h *Handler) GetStreak(w http.ResponseWriter, r *http.Request) {
	info, err := h.svc.GetInfo(r.Context(), middleware.GetUserID(r))
	if err != nil {
		middleware.InternalError(w)
		return
	}
	middleware.JSON(w, http.StatusOK, info)
}

// POST /api/v1/users/me/streak/repair
func (h *Handler) Repair(w http.ResponseWriter, r *http.Request) {
	info, err := h.svc.Repair(r.Context(), middleware.GetUserID(r))
	switch {
	case errors.Is(err, ErrRepairUnavailable):
		middleware.Error(w, http.StatusConflict, "REPAIR_UNAVAILABLE", err.Error())
	case errors.Is(err, points.ErrInsufficientPoints):
		middleware.Error(w, http.StatusConflict, "INSUFFICIENT_POINTS", err.Error())
	case err != nil:
		middleware.InternalError(w)
	default:
		middleware.JSON(w, http.StatusOK, info)
	}
}
