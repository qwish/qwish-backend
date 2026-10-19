package attempt

// applyBoost multiplies what a quiz earns while the learner's daily window is
// open. Deductions are never multiplied.
func applyBoost(points int64, active bool, multiplier float64) int64 {
	if !active || points <= 0 {
		return points
	}
	return int64(float64(points) * multiplier)
}
