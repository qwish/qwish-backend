-- ============================================================================
-- Migration 115: remember that the daily 2x window doubled an attempt
-- ============================================================================
-- The completion response already says so; storing it lets a result opened
-- later from history show the same "2x" tag. Existing attempts predate the
-- boost, so false is true of all of them.
-- ============================================================================

ALTER TABLE quiz_attempts ADD COLUMN IF NOT EXISTS boost_applied BOOLEAN NOT NULL DEFAULT false;
