-- ============================================================================
-- Migration 112: streak repair — remember a lost streak so it can be restored
-- ============================================================================
-- Written where a streak dies (DailyReset, or a completion after the break);
-- cleared by a repair. last_repair_at enforces one repair per 30 days.
-- ============================================================================

ALTER TABLE streaks ADD COLUMN IF NOT EXISTS lost_streak    INT;
ALTER TABLE streaks ADD COLUMN IF NOT EXISTS lost_last_date DATE;
ALTER TABLE streaks ADD COLUMN IF NOT EXISTS last_repair_at TIMESTAMPTZ;
