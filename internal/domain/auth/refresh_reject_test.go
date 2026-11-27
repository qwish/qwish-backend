package auth

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestRefreshTokenRejected(t *testing.T) {
	cases := map[string]struct {
		err  error
		want bool
	}{
		"invalid grant":   {&supabaseStatusError{Status: 400}, true},
		"unauthorized":    {&supabaseStatusError{Status: 401}, true},
		"wrapped 400":     {fmt.Errorf("refresh: %w", &supabaseStatusError{Status: 400}), true},
		"rate limited":    {&supabaseStatusError{Status: 429}, false},
		"supabase down":   {&supabaseStatusError{Status: 503}, false},
		"timeout":         {context.DeadlineExceeded, false},
		"network failure": {errors.New("dial tcp: connection refused"), false},
	}
	for name, c := range cases {
		if got := refreshTokenRejected(c.err); got != c.want {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}
