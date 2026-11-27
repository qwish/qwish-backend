-- Support teacher-led class creation metadata cleanly.
-- Track who created a class (teacher or institution admin).
ALTER TABLE groups
  ADD COLUMN IF NOT EXISTS created_by UUID REFERENCES users(id) ON DELETE SET NULL;

CREATE INDEX IF NOT EXISTS groups_created_by ON groups(created_by) WHERE created_by IS NOT NULL;
