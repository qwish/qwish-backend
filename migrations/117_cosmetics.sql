-- ============================================================================
-- Migration 114: avatar borders and name flair
-- ============================================================================
-- The catalog is fixed in code (internal/domain/cosmetics). Streak-earned
-- items unlock from users.longest_streak and need no row; only purchases are
-- stored here. users.equipped_* is what profiles and leaderboards show.
-- ============================================================================

CREATE TABLE IF NOT EXISTS user_cosmetics (
  user_id     UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  item_id     TEXT        NOT NULL,
  acquired_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, item_id)
);
ALTER TABLE user_cosmetics ENABLE ROW LEVEL SECURITY;

ALTER TABLE users ADD COLUMN IF NOT EXISTS equipped_border TEXT;
ALTER TABLE users ADD COLUMN IF NOT EXISTS equipped_flair  TEXT;
