package auth

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/qwish/backend/internal/jsonx"
	"github.com/qwish/backend/internal/middleware"
)

// MinimumAgeYears is the minimum completed age required to access the app.
const MinimumAgeYears = 18

var ErrInvalidDateOfBirth = errors.New("date_of_birth must be a real past date (YYYY-MM-DD)")

type AgeGateEvaluation struct {
	AgeYears  int    `json:"-"`
	AgeBucket string `json:"age_bucket"`
	Allowed   bool   `json:"allowed"`
	Outcome   string `json:"-"`
}

// ParseDateOfBirth parses a YYYY-MM-DD date string and rejects future dates or
// dates older than 120 years relative to now (in UTC date terms).
func ParseDateOfBirth(raw string, now time.Time) (time.Time, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, ErrInvalidDateOfBirth
	}
	d, err := time.Parse(time.DateOnly, trimmed)
	if err != nil {
		return time.Time{}, ErrInvalidDateOfBirth
	}
	today := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	if d.After(today) || d.Before(today.AddDate(-120, 0, 0)) {
		return time.Time{}, ErrInvalidDateOfBirth
	}
	return d, nil
}

// CalculateAgeYears returns completed years of age for dob as of now (UTC).
func CalculateAgeYears(dob, now time.Time) int {
	u := now.UTC()
	age := u.Year() - dob.Year()
	if u.Month() < dob.Month() || (u.Month() == dob.Month() && u.Day() < dob.Day()) {
		age--
	}
	return age
}

// AgeBucket collapses an age in years into a coarse, non-identifying cohort.
func AgeBucket(age int) string {
	switch {
	case age < 13:
		return "under_13"
	case age < 18:
		return "13_17"
	case age < 25:
		return "18_24"
	case age < 35:
		return "25_34"
	default:
		return "35_plus"
	}
}

// EvaluateAgeGate checks whether dob meets MinimumAgeYears as of now.
func EvaluateAgeGate(dob, now time.Time) AgeGateEvaluation {
	age := CalculateAgeYears(dob, now)
	allowed := age >= MinimumAgeYears
	outcome := "restricted"
	if allowed {
		outcome = "allowed"
	}
	return AgeGateEvaluation{
		AgeYears:  age,
		AgeBucket: AgeBucket(age),
		Allowed:   allowed,
		Outcome:   outcome,
	}
}

// NormalizeClientHeader extracts a bounded, safe client tag from X-Qwish-Client.
func NormalizeClientHeader(raw string) string {
	clean := strings.ToLower(strings.TrimSpace(raw))
	if clean == "" {
		return "numpie"
	}
	var b strings.Builder
	for _, r := range clean {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
			if b.Len() >= 32 {
				break
			}
		}
	}
	if b.Len() == 0 {
		return "numpie"
	}
	return b.String()
}

func normalizeAgeGateSource(raw string) string {
	switch strings.TrimSpace(raw) {
	case "create_profile":
		return "create_profile"
	default:
		return "pre_entry"
	}
}

// RecordAgeGateEvent stores an anonymized verification metric row.
func (s *Service) RecordAgeGateEvent(ctx context.Context, client, source string, eval AgeGateEvaluation) error {
	if s == nil || s.db == nil {
		return nil
	}
	_, err := s.db.Exec(ctx,
		`INSERT INTO age_gate_events (client, source, outcome, age_bucket)
		 VALUES ($1, $2, $3, $4)`,
		NormalizeClientHeader(client),
		normalizeAgeGateSource(source),
		eval.Outcome,
		eval.AgeBucket,
	)
	return err
}

// VerifyAgeGate checks whether the submitted date of birth meets the minimum
// age requirement and records an anonymous analytics event.
// POST /api/v1/auth/age-gate
func (h *Handler) VerifyAgeGate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DateOfBirth string `json:"date_of_birth"`
		Source      string `json:"source"`
	}
	if err := jsonx.NewDecoder(r.Body).Decode(&req); err != nil {
		middleware.BadRequest(w, "invalid request body")
		return
	}
	dob, err := ParseDateOfBirth(req.DateOfBirth, time.Now().UTC())
	if err != nil {
		middleware.BadRequest(w, ErrInvalidDateOfBirth.Error())
		return
	}

	eval := EvaluateAgeGate(dob, time.Now().UTC())
	if err := h.svc.RecordAgeGateEvent(r.Context(), r.Header.Get("X-Qwish-Client"), req.Source, eval); err != nil {
		log.Printf("auth: record age_gate_event failed: %v", err)
	}

	resp := map[string]any{
		"allowed":        eval.Allowed,
		"minimum_age":    MinimumAgeYears,
		"age_restricted": !eval.Allowed,
		"age_bucket":     eval.AgeBucket,
	}
	if !eval.Allowed {
		resp["reason"] = "UNDER_MINIMUM_AGE"
	}
	middleware.JSON(w, http.StatusOK, resp)
}
