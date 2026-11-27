-- ============================================================================
-- Migration 111: point lots — spends use the soonest-expiring points first
-- ============================================================================
-- Expiry used to deduct each expiring credit's full amount, capped only by
-- the balance. A spend never "used up" a credit, so a student with 500 old and
-- 500 new points who spent 500 then lost their new 500 to expiry.
--
-- Each credit now carries `remaining`. Triggers keep it right for every writer
-- (quiz, streak bonus, admin, spends) without touching their code; the expiry
-- job expires `remaining`. From here on a user's SUM(remaining) equals
-- users.total_points.
-- ============================================================================

ALTER TABLE points_ledger ADD COLUMN IF NOT EXISTS remaining BIGINT;

ALTER TABLE points_ledger DROP CONSTRAINT IF EXISTS points_ledger_reason_check;
ALTER TABLE points_ledger ADD CONSTRAINT points_ledger_reason_check CHECK (reason IN (
  'quiz_attempt','streak_bonus','expiry','manual_adjustment','badge_bonus',
  'streak_repair','cosmetic_purchase'));

CREATE INDEX IF NOT EXISTS points_ledger_open_lots
  ON points_ledger (user_id, expires_at) WHERE remaining > 0;

CREATE OR REPLACE FUNCTION points_ledger_set_remaining() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.amount > 0 THEN NEW.remaining := NEW.amount; END IF;
  RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS points_ledger_set_remaining ON points_ledger;
CREATE TRIGGER points_ledger_set_remaining BEFORE INSERT ON points_ledger
  FOR EACH ROW EXECUTE FUNCTION points_ledger_set_remaining();

-- Debits consume the soonest-expiring credits first (never-expiring last).
-- The open lots are locked before they are read: not every writer holds the
-- users row lock (admin AdjustPoints doesn't), and without this a second
-- concurrent debit re-applied its stale reading to the first one's result
-- and drove a lot below zero. Each statement here gets a fresh snapshot, so
-- the read below sees whatever the lock waited for.
CREATE OR REPLACE FUNCTION points_ledger_consume() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  PERFORM 1 FROM points_ledger
   WHERE user_id = NEW.user_id AND remaining > 0
   ORDER BY id
     FOR UPDATE;
  WITH lots AS (
    SELECT id, remaining,
           SUM(remaining) OVER (ORDER BY expires_at NULLS LAST, created_at, id) - remaining AS before
      FROM points_ledger
     WHERE user_id = NEW.user_id AND remaining > 0)
  UPDATE points_ledger p
     SET remaining = p.remaining - LEAST(l.remaining, -NEW.amount - l.before)
    FROM lots l
   WHERE p.id = l.id AND l.before < -NEW.amount;
  RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS points_ledger_consume ON points_ledger;
CREATE TRIGGER points_ledger_consume AFTER INSERT ON points_ledger
  FOR EACH ROW WHEN (NEW.amount < 0 AND NEW.reason <> 'expiry')
  EXECUTE FUNCTION points_ledger_consume();

-- Existing data: hand each user's current balance to their credits,
-- latest-expiring first (never-expiring first of all). Whatever was spent
-- before lots existed is taken to have used the oldest points.
CREATE OR REPLACE FUNCTION backfill_point_lots() RETURNS void
LANGUAGE sql AS $$
  WITH open AS (
    SELECT pl.id, pl.amount, u.total_points,
           COALESCE(SUM(pl.amount) OVER (
             PARTITION BY pl.user_id
             ORDER BY pl.expires_at DESC NULLS FIRST, pl.created_at DESC, pl.id DESC
             ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING), 0) AS ahead
      FROM points_ledger pl
      JOIN users u ON u.id = pl.user_id
     WHERE pl.amount > 0
       AND NOT EXISTS (SELECT 1 FROM points_ledger e
                        WHERE e.reference_id = pl.id AND e.reason = 'expiry'))
  UPDATE points_ledger p
     SET remaining = CASE WHEN o.id IS NULL THEN 0
                          ELSE GREATEST(0, LEAST(o.amount, o.total_points - o.ahead)) END
    FROM points_ledger p2 LEFT JOIN open o ON o.id = p2.id
   WHERE p.id = p2.id AND p2.amount > 0;
$$;

SELECT backfill_point_lots();
