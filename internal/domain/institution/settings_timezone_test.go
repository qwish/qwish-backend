package institution

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// An unknown zone must be a 400 before any database work; it used to reach
// the UPDATE, which the timezone trigger (migration 110) turns into a 500.
func TestUpdateSettingsRejectsInvalidTimezone(t *testing.T) {
	h := NewHandler(nil, nil, nil, "", "")
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPatch, "/api/v1/institution/settings", strings.NewReader(`{"timezone":"Mars/Olympus"}`))
	h.UpdateSettings(w, r)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid timezone") {
		t.Fatalf("got %d %s", w.Code, w.Body.String())
	}
}
