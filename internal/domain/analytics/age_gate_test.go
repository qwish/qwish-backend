package analytics

import "testing"

func TestResolveAgeGateWindowDays(t *testing.T) {
	cases := map[string]int{
		"":     30,
		"0":    30,
		"-5":   30,
		"abc":  30,
		"400":  30,
		"1":    1,
		"7":    7,
		"90":   90,
		"365":  365,
	}
	for input, want := range cases {
		if got := resolveAgeGateWindowDays(input); got != want {
			t.Errorf("resolveAgeGateWindowDays(%q) = %d, want %d", input, got, want)
		}
	}
}
