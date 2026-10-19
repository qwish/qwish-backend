package attempt

import "testing"

// The daily window doubles what a quiz earns, never what it deducts.
func TestApplyBoost(t *testing.T) {
	for _, c := range []struct {
		points int64
		active bool
		want   int64
	}{{100, true, 200}, {100, false, 100}, {-40, true, -40}, {0, true, 0}} {
		if got := applyBoost(c.points, c.active, 2); got != c.want {
			t.Errorf("applyBoost(%d, %v, 2) = %d, want %d", c.points, c.active, got, c.want)
		}
	}
}
