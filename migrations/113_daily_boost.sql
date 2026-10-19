-- ============================================================================
-- Migration 113: daily 2x window
-- ============================================================================
-- The first quiz of a learner's local day opens a short window in which quiz
-- points are doubled (point_economy_config: daily_boost_minutes,
-- daily_boost_multiplier). Points only: qwish_score and ranks are untouched.
-- ============================================================================

ALTER TABLE streaks ADD COLUMN IF NOT EXISTS boost_until TIMESTAMPTZ;
