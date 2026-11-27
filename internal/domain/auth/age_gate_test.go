package auth

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseDateOfBirth(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

	if _, err := ParseDateOfBirth("", now); err == nil {
		t.Fatal("expected error for empty DOB")
	}
	if _, err := ParseDateOfBirth("2005-02-31", now); err == nil {
		t.Fatal("expected error for invalid calendar date")
	}
	if _, err := ParseDateOfBirth("2026-11-27", now); err == nil {
		t.Fatal("expected error for future date")
	}
	if _, err := ParseDateOfBirth("1900-01-01", now); err == nil {
		t.Fatal("expected error for >120 years ago")
	}

	got, err := ParseDateOfBirth("2008-11-26", now)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.Year() != 2008 || got.Month() != time.November || got.Day() != 26 {
		t.Fatalf("unexpected parsed date: %v", got)
	}
}

func TestEvaluateAgeGate(t *testing.T) {
	now := time.Date(2026, 11, 26, 15, 0, 0, 0, time.UTC)

	exact18 := EvaluateAgeGate(time.Date(2008, 11, 26, 0, 0, 0, 0, time.UTC), now)
	if !exact18.Allowed || exact18.Outcome != "allowed" || exact18.AgeYears != 18 || exact18.AgeBucket != "18_24" {
		t.Fatalf("exact 18th birthday evaluation mismatch: %+v", exact18)
	}

	dayBefore := EvaluateAgeGate(time.Date(2008, 11, 27, 0, 0, 0, 0, time.UTC), now)
	if dayBefore.Allowed || dayBefore.Outcome != "restricted" || dayBefore.AgeYears != 17 || dayBefore.AgeBucket != "13_17" {
		t.Fatalf("day before 18th birthday evaluation mismatch: %+v", dayBefore)
	}

	child := EvaluateAgeGate(time.Date(2016, 1, 1, 0, 0, 0, 0, time.UTC), now)
	if child.Allowed || child.Outcome != "restricted" || child.AgeBucket != "under_13" {
		t.Fatalf("under-13 evaluation mismatch: %+v", child)
	}

	leapBefore := EvaluateAgeGate(time.Date(2008, 2, 29, 0, 0, 0, 0, time.UTC), time.Date(2026, 2, 28, 0, 0, 0, 0, time.UTC))
	if leapBefore.Allowed {
		t.Fatalf("expected Feb 28 before leap anniversary to be under 18: %+v", leapBefore)
	}
	leapAfter := EvaluateAgeGate(time.Date(2008, 2, 29, 0, 0, 0, 0, time.UTC), time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
	if !leapAfter.Allowed {
		t.Fatalf("expected Mar 1 after leap anniversary to be 18: %+v", leapAfter)
	}
}

func TestVerifyAgeGateHandler(t *testing.T) {
	h := NewHandler(&Service{})

	t.Run("rejects invalid date with 400", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/age-gate", bytes.NewBufferString(`{"date_of_birth":"2005-02-31"}`))
		rec := httptest.NewRecorder()
		h.VerifyAgeGate(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("allows adult DOB", func(t *testing.T) {
		adultDOB := time.Now().UTC().AddDate(-20, 0, 0).Format(time.DateOnly)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/age-gate", bytes.NewBufferString(`{"date_of_birth":"`+adultDOB+`"}`))
		rec := httptest.NewRecorder()
		h.VerifyAgeGate(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var env struct {
			Success bool `json:"success"`
			Data    struct {
				Allowed       bool   `json:"allowed"`
				MinimumAge    int    `json:"minimum_age"`
				AgeRestricted bool   `json:"age_restricted"`
				AgeBucket     string `json:"age_bucket"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if !env.Success || !env.Data.Allowed || env.Data.AgeRestricted || env.Data.MinimumAge != 18 || env.Data.AgeBucket != "18_24" {
			t.Fatalf("unexpected response: %+v", env)
		}
	})

	t.Run("restricts under-18 DOB", func(t *testing.T) {
		minorDOB := time.Now().UTC().AddDate(-16, 0, 0).Format(time.DateOnly)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/age-gate", bytes.NewBufferString(`{"date_of_birth":"`+minorDOB+`"}`))
		rec := httptest.NewRecorder()
		h.VerifyAgeGate(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var env struct {
			Success bool `json:"success"`
			Data    struct {
				Allowed       bool   `json:"allowed"`
				MinimumAge    int    `json:"minimum_age"`
				AgeRestricted bool   `json:"age_restricted"`
				Reason        string `json:"reason"`
				AgeBucket     string `json:"age_bucket"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if !env.Success || env.Data.Allowed || !env.Data.AgeRestricted || env.Data.Reason != "UNDER_MINIMUM_AGE" || env.Data.AgeBucket != "13_17" {
			t.Fatalf("unexpected response: %+v", env)
		}
	})
}

func TestCreateProfileRejectsUnder18(t *testing.T) {
	h := NewHandler(&Service{})
	minorDOB := time.Now().UTC().AddDate(-15, 0, 0).Format(time.DateOnly)
	req := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/auth/create-profile",
		bytes.NewBufferString(`{"full_name":"Minor User","date_of_birth":"`+minorDOB+`"}`),
	)
	rec := httptest.NewRecorder()
	h.CreateProfile(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 AGE_RESTRICTED, got %d: %s", rec.Code, rec.Body.String())
	}
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	if env.Error.Code != "AGE_RESTRICTED" {
		t.Fatalf("expected AGE_RESTRICTED, got %q", env.Error.Code)
	}
}
