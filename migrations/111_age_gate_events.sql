-- Pre-entry and sign-up age-gate verification analytics.
-- Privacy-first: records only outcome, age bucket, client, and source — never
-- raw dates of birth or device identifiers for anonymous or rejected checks.
CREATE TABLE IF NOT EXISTS age_gate_events (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    client      TEXT        NOT NULL DEFAULT 'numpie',
    source      TEXT        NOT NULL DEFAULT 'pre_entry'
                            CHECK (source IN ('pre_entry', 'create_profile')),
    outcome     TEXT        NOT NULL
                            CHECK (outcome IN ('allowed', 'restricted')),
    age_bucket  TEXT        NOT NULL
                            CHECK (age_bucket IN ('under_13', '13_17', '18_24', '25_34', '35_plus')),
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_age_gate_events_created_at
    ON age_gate_events (created_at DESC);

CREATE INDEX IF NOT EXISTS idx_age_gate_events_outcome_created
    ON age_gate_events (outcome, created_at DESC);

ALTER TABLE age_gate_events ENABLE ROW LEVEL SECURITY;
REVOKE ALL ON age_gate_events FROM anon, authenticated;
