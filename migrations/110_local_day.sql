-- ============================================================================
-- Migration 110: the learner's local day, in SQL
-- ============================================================================
-- Streak completion (Go) judges the day in the institution's timezone, IST
-- without one, but the reset, display, alert and nudge queries compared
-- against CURRENT_DATE (UTC), so for part of every day the two disagreed.
-- local_today gives SQL the same answer Go uses. Institution timezones are
-- validated on write so local_today stays a plain, inlinable expression.
-- ============================================================================

CREATE OR REPLACE FUNCTION local_today(tz text) RETURNS date
LANGUAGE sql STABLE AS $$
  SELECT (now() AT TIME ZONE COALESCE(NULLIF(tz, ''), 'Asia/Kolkata'))::date
$$;

UPDATE institutions SET timezone = 'Asia/Kolkata'
 WHERE timezone NOT IN (SELECT name FROM pg_timezone_names);

CREATE OR REPLACE FUNCTION institutions_validate_timezone() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_timezone_names WHERE name = NEW.timezone) THEN
    RAISE EXCEPTION 'invalid timezone: %', NEW.timezone USING ERRCODE = '22023';
  END IF;
  RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS institutions_validate_timezone ON institutions;
CREATE TRIGGER institutions_validate_timezone
  BEFORE INSERT OR UPDATE OF timezone ON institutions
  FOR EACH ROW EXECUTE FUNCTION institutions_validate_timezone();
