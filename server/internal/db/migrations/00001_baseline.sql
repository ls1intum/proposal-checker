-- +goose Up
-- Baseline: the schema the former Next.js server created at runtime
-- (src/lib/db.ts, runSchemaInitialization, commit 737153b). Every statement is
-- idempotent, so this migration is a no-op on the existing production database
-- and creates the full schema on a fresh one.
-- +goose StatementBegin
-- Users directory (normalized user data, populated from auth)
CREATE TABLE IF NOT EXISTS users (
  id TEXT PRIMARY KEY,
  email TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT '',
  role TEXT NOT NULL DEFAULT 'student' CHECK (role IN ('admin', 'phd', 'student')),
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_users_role ON users(role);
CREATE INDEX IF NOT EXISTS idx_users_email ON users(email);

CREATE TABLE IF NOT EXISTS reviews (
  id UUID PRIMARY KEY,
  user_id TEXT NOT NULL,
  user_email TEXT NOT NULL,
  user_name TEXT NOT NULL,
  provider TEXT NOT NULL CHECK (provider IN ('cloud', 'logos-local', 'morpheus')),
  status TEXT NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'done', 'error')),
  file_name TEXT,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  completed_at TIMESTAMPTZ,
  feedback JSONB,
  error_message TEXT
);

CREATE INDEX IF NOT EXISTS idx_reviews_user_created
  ON reviews(user_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_reviews_created
  ON reviews(created_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS role_provider_config (
  role TEXT PRIMARY KEY CHECK (role IN ('admin', 'phd', 'student')),
  providers TEXT[] NOT NULL CHECK (
    cardinality(providers) > 0 AND
    providers <@ ARRAY['cloud', 'logos-local', 'morpheus']::text[]
  ),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Provider rename migrations. They MUST run BEFORE the seed INSERT below so
-- existing DBs with an old CHECK constraint don't reject the new values.
--   April 2026:   'ollama' → 'local'
--   October 2026: 'azure' → 'cloud', 'local'/'ollama' → 'logos-local',
--                 new provider 'morpheus' (off by default: too slow for
--                 parallel reviews; admins can enable it per role)
-- Idempotent: only legacy values are rewritten; on fresh DBs this replaces
-- the just-created constraint with an identical one.
-- Rollback to a pre-October build: scripts/rollback-provider-rename.sql.
DO $migrate$
BEGIN
  ALTER TABLE reviews DROP CONSTRAINT IF EXISTS reviews_provider_check;
  UPDATE reviews
    SET provider = CASE provider WHEN 'azure' THEN 'cloud' ELSE 'logos-local' END
    WHERE provider IN ('azure', 'local', 'ollama');
  ALTER TABLE reviews ADD CONSTRAINT reviews_provider_check
    CHECK (provider IN ('cloud', 'logos-local', 'morpheus'));
END $migrate$;

DO $migrate$
BEGIN
  ALTER TABLE role_provider_config DROP CONSTRAINT IF EXISTS role_provider_config_providers_check;
  -- Rename legacy values. Sorted like updateRoleProviders().
  UPDATE role_provider_config
    SET providers = ARRAY(
          SELECT DISTINCT CASE p
            WHEN 'azure' THEN 'cloud'
            WHEN 'local' THEN 'logos-local'
            WHEN 'ollama' THEN 'logos-local'
            ELSE p
          END
          FROM unnest(providers) AS p
          ORDER BY 1
        ),
        updated_at = NOW()
    WHERE providers && ARRAY['azure', 'local', 'ollama']::text[];
  ALTER TABLE role_provider_config ADD CONSTRAINT role_provider_config_providers_check
    CHECK (cardinality(providers) > 0 AND providers <@ ARRAY['cloud', 'logos-local', 'morpheus']::text[]);
END $migrate$;

-- Seed with current defaults (fresh DBs only)
INSERT INTO role_provider_config (role, providers) VALUES
  ('admin', ARRAY['cloud', 'logos-local']::TEXT[]),
  ('phd', ARRAY['cloud', 'logos-local']::TEXT[]),
  ('student', ARRAY['cloud', 'logos-local']::TEXT[])
ON CONFLICT (role) DO NOTHING;

-- Share links: add share_token column (safe for deployed DB)
ALTER TABLE reviews ADD COLUMN IF NOT EXISTS share_token TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS idx_reviews_share_token
  ON reviews(share_token) WHERE share_token IS NOT NULL;

-- Review mode: proposal (default) or thesis
ALTER TABLE reviews ADD COLUMN IF NOT EXISTS review_mode TEXT DEFAULT 'proposal';

-- Exact model selected for this review (provider is the backend, e.g. cloud).
ALTER TABLE reviews ADD COLUMN IF NOT EXISTS model TEXT;

-- Finding annotations (user actions on individual findings)
ALTER TABLE reviews ADD COLUMN IF NOT EXISTS annotations JSONB;

-- Share link security: expiration and password protection
ALTER TABLE reviews ADD COLUMN IF NOT EXISTS share_expires_at TIMESTAMPTZ;
ALTER TABLE reviews ADD COLUMN IF NOT EXISTS share_password_hash TEXT;

-- Retry support: PDF storage path, selected check groups, retry counter
ALTER TABLE reviews ADD COLUMN IF NOT EXISTS pdf_path TEXT;
ALTER TABLE reviews ADD COLUMN IF NOT EXISTS selected_groups JSONB;
ALTER TABLE reviews ADD COLUMN IF NOT EXISTS retry_count INTEGER NOT NULL DEFAULT 0;

-- Soft delete support
ALTER TABLE reviews ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMPTZ;

-- Content hash for duplicate detection (SHA-256 hex digest)
ALTER TABLE reviews ADD COLUMN IF NOT EXISTS content_hash TEXT;

CREATE INDEX IF NOT EXISTS idx_reviews_content_hash
  ON reviews(content_hash) WHERE content_hash IS NOT NULL;

-- Note: idx_reviews_dup_detect created later (after student_id column exists)

-- Notifications
CREATE TABLE IF NOT EXISTS notifications (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id TEXT NOT NULL,
  review_id UUID NOT NULL REFERENCES reviews(id) ON DELETE CASCADE,
  type TEXT NOT NULL DEFAULT 'comment' CHECK (type IN ('comment')),
  message TEXT NOT NULL,
  read BOOLEAN NOT NULL DEFAULT FALSE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_notifications_user_unread
  ON notifications(user_id, read, created_at DESC);

-- Review templates (admin-configurable presets)
CREATE TABLE IF NOT EXISTS review_templates (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  name TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  check_groups JSONB NOT NULL,
  review_mode TEXT NOT NULL DEFAULT 'proposal' CHECK (review_mode IN ('proposal', 'thesis')),
  created_by TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Pinned reviews (bookmarks for quick access)
CREATE TABLE IF NOT EXISTS pinned_reviews (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id TEXT NOT NULL,
  review_id UUID NOT NULL REFERENCES reviews(id) ON DELETE CASCADE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  UNIQUE(user_id, review_id)
);

CREATE INDEX IF NOT EXISTS idx_pinned_reviews_user
  ON pinned_reviews(user_id);

-- Check group performance metrics
CREATE TABLE IF NOT EXISTS check_performance (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  review_id UUID NOT NULL,
  check_group TEXT NOT NULL,
  duration_ms INTEGER NOT NULL,
  prompt_tokens INTEGER NOT NULL DEFAULT 0,
  completion_tokens INTEGER NOT NULL DEFAULT 0,
  reasoning_tokens INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL CHECK (status IN ('done', 'error')),
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_check_performance_group
  ON check_performance(check_group, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_check_performance_review
  ON check_performance(review_id);

-- Audit log
CREATE TABLE IF NOT EXISTS review_audit_log (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  review_id UUID NOT NULL,
  user_id TEXT,
  user_email TEXT,
  action TEXT NOT NULL,
  details JSONB,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_audit_log_review_created
  ON review_audit_log(review_id, created_at DESC);

-- Audit log: add user_name column for human-readable display
ALTER TABLE review_audit_log ADD COLUMN IF NOT EXISTS user_name TEXT;

-- Annotation history (for conflict detection)
CREATE TABLE IF NOT EXISTS annotation_history (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  review_id UUID NOT NULL,
  finding_index INT NOT NULL,
  user_id TEXT NOT NULL,
  user_name TEXT,
  status TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_annotation_history_review
  ON annotation_history(review_id, finding_index);

-- Review notes (free-text supervisor observations)
CREATE TABLE IF NOT EXISTS review_notes (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  review_id UUID NOT NULL REFERENCES reviews(id) ON DELETE CASCADE,
  user_id TEXT NOT NULL,
  user_name TEXT NOT NULL,
  content TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_review_notes_user_review
  ON review_notes(review_id, user_id);
CREATE INDEX IF NOT EXISTS idx_review_notes_review
  ON review_notes(review_id, created_at ASC);

-- Severity weights (admin-configurable scoring)
CREATE TABLE IF NOT EXISTS severity_config (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  severity TEXT UNIQUE NOT NULL,
  weight INT NOT NULL,
  color TEXT NOT NULL,
  label TEXT NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Seed default severity weights
INSERT INTO severity_config (severity, weight, color, label) VALUES
  ('critical', 10, 'red', 'Critical'),
  ('major', 5, 'orange', 'Major'),
  ('minor', 2, 'yellow', 'Minor'),
  ('suggestion', 1, 'blue', 'Suggestion')
ON CONFLICT (severity) DO NOTHING;

-- Prompt snippets (reusable prompt fragments)
CREATE TABLE IF NOT EXISTS prompt_snippets (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  name TEXT NOT NULL,
  content TEXT NOT NULL,
  category TEXT NOT NULL,
  created_by TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_prompt_snippets_category_name
  ON prompt_snippets(category, name);

-- Custom check group prompts (admin overrides for hardcoded prompts)
CREATE TABLE IF NOT EXISTS custom_prompts (
  check_group TEXT PRIMARY KEY,
  system_prompt TEXT NOT NULL,
  updated_by TEXT NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  is_active BOOLEAN NOT NULL DEFAULT true
);

-- Review tags (user-applied labels for organizing reviews)
CREATE TABLE IF NOT EXISTS review_tags (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  review_id UUID NOT NULL REFERENCES reviews(id) ON DELETE CASCADE,
  tag TEXT NOT NULL,
  created_by TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  UNIQUE(review_id, tag)
);

CREATE INDEX IF NOT EXISTS idx_review_tags_review
  ON review_tags(review_id);
CREATE INDEX IF NOT EXISTS idx_review_tags_tag
  ON review_tags(tag);

-- Check group display order (admin-configurable)
CREATE TABLE IF NOT EXISTS check_group_order (
  check_group TEXT PRIMARY KEY,
  display_order INT NOT NULL,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Seed with default order matching CHECK_GROUP_IDS array index
INSERT INTO check_group_order (check_group, display_order) VALUES
  ('structure', 0),
  ('problem-motivation-objectives', 1),
  ('bibliography', 2),
  ('figures', 3),
  ('writing-style', 4),
  ('writing-structure', 5),
  ('writing-formatting', 6),
  ('ai-transparency', 7),
  ('schedule', 8),
  ('related-work', 9),
  ('methodology', 10),
  ('evaluation', 11)
ON CONFLICT (check_group) DO NOTHING;

-- Review assignments (supervisor assigns reviews to users)
CREATE TABLE IF NOT EXISTS review_assignments (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  review_id UUID NOT NULL REFERENCES reviews(id) ON DELETE CASCADE,
  assigned_to TEXT NOT NULL,
  assigned_by TEXT NOT NULL,
  assigned_by_name TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'in_progress', 'completed')),
  note TEXT,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_review_assignments_review
  ON review_assignments(review_id);
CREATE INDEX IF NOT EXISTS idx_review_assignments_user
  ON review_assignments(assigned_to, created_at DESC);

-- Workflow status for review lifecycle
ALTER TABLE reviews ADD COLUMN IF NOT EXISTS workflow_status TEXT NOT NULL DEFAULT 'draft';

-- Finding resolutions (state machine for tracking action on each finding)
CREATE TABLE IF NOT EXISTS finding_resolutions (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  review_id UUID NOT NULL REFERENCES reviews(id) ON DELETE CASCADE,
  finding_index INT NOT NULL,
  status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'addressing', 'resolved', 'dismissed')),
  changed_by TEXT NOT NULL,
  changed_by_name TEXT,
  comment TEXT,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  UNIQUE(review_id, finding_index, created_at)
);

CREATE INDEX IF NOT EXISTS idx_finding_resolutions_review
  ON finding_resolutions(review_id);

-- Token usage tracking (per-review, per-check-group cost attribution)
CREATE TABLE IF NOT EXISTS token_usage (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  review_id UUID NOT NULL REFERENCES reviews(id) ON DELETE CASCADE,
  check_group TEXT NOT NULL,
  provider TEXT NOT NULL,
  input_tokens INT NOT NULL DEFAULT 0,
  output_tokens INT NOT NULL DEFAULT 0,
  reasoning_tokens INT NOT NULL DEFAULT 0,
  estimated_cost_usd NUMERIC(10,6) NOT NULL DEFAULT 0,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- October 2026 provider rename (see reviews_provider_check above).
UPDATE token_usage
  SET provider = CASE provider WHEN 'azure' THEN 'cloud' ELSE 'logos-local' END
  WHERE provider IN ('azure', 'local', 'ollama');

CREATE INDEX IF NOT EXISTS idx_token_usage_review
  ON token_usage(review_id);
CREATE INDEX IF NOT EXISTS idx_token_usage_created
  ON token_usage(created_at);

-- Review versions (link reviews as sequential versions of the same document)
CREATE TABLE IF NOT EXISTS review_versions (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  group_id UUID NOT NULL,
  review_id UUID NOT NULL REFERENCES reviews(id) ON DELETE CASCADE,
  version_number INT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  UNIQUE(group_id, version_number),
  UNIQUE(review_id)
);

CREATE INDEX IF NOT EXISTS idx_review_versions_group
  ON review_versions(group_id);
CREATE INDEX IF NOT EXISTS idx_review_versions_review
  ON review_versions(review_id);

-- Finding SLA deadlines (supervisor-set deadlines for finding resolutions)
CREATE TABLE IF NOT EXISTS finding_sla (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  review_id UUID NOT NULL REFERENCES reviews(id) ON DELETE CASCADE,
  finding_index INT NOT NULL,
  deadline TIMESTAMPTZ NOT NULL,
  severity TEXT NOT NULL DEFAULT 'medium',
  set_by TEXT NOT NULL,
  set_by_name TEXT,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  UNIQUE(review_id, finding_index)
);

CREATE INDEX IF NOT EXISTS idx_finding_sla_review
  ON finding_sla(review_id);
CREATE INDEX IF NOT EXISTS idx_finding_sla_deadline
  ON finding_sla(deadline);

-- Finding patterns (recurring issue detection across reviews)
CREATE TABLE IF NOT EXISTS finding_patterns (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  pattern_text TEXT NOT NULL,
  category TEXT NOT NULL,
  occurrence_count INT NOT NULL DEFAULT 1,
  example_review_ids TEXT[] DEFAULT '{}',
  suggested_template TEXT,
  is_template BOOLEAN NOT NULL DEFAULT false,
  created_by TEXT,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_finding_patterns_category ON finding_patterns(category);

-- Severity overrides (supervisor reclassification audit trail)
CREATE TABLE IF NOT EXISTS severity_overrides (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  review_id UUID NOT NULL REFERENCES reviews(id) ON DELETE CASCADE,
  finding_index INT NOT NULL,
  original_severity TEXT NOT NULL,
  new_severity TEXT NOT NULL,
  reason TEXT,
  changed_by TEXT NOT NULL,
  changed_by_name TEXT,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_severity_overrides_review
  ON severity_overrides(review_id);

-- Proposal relationships (links between related proposals)
CREATE TABLE IF NOT EXISTS proposal_relationships (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  source_review_id UUID NOT NULL REFERENCES reviews(id) ON DELETE CASCADE,
  target_review_id UUID NOT NULL REFERENCES reviews(id) ON DELETE CASCADE,
  relationship_type TEXT NOT NULL CHECK (relationship_type IN ('similar_topic', 'shared_advisor', 'builds_upon', 'contradicts', 'related')),
  notes TEXT,
  created_by TEXT NOT NULL,
  created_by_name TEXT,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  UNIQUE(source_review_id, target_review_id, relationship_type)
);

CREATE INDEX IF NOT EXISTS idx_proposal_rel_source ON proposal_relationships(source_review_id);
CREATE INDEX IF NOT EXISTS idx_proposal_rel_target ON proposal_relationships(target_review_id);

-- Readiness checklists (pre-submission self-assessment)
CREATE TABLE IF NOT EXISTS readiness_checklists (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id TEXT NOT NULL,
  file_name TEXT,
  checks JSONB NOT NULL DEFAULT '[]',
  passed_count INT NOT NULL DEFAULT 0,
  total_count INT NOT NULL DEFAULT 0,
  completed BOOLEAN NOT NULL DEFAULT false,
  review_id UUID REFERENCES reviews(id) ON DELETE SET NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_readiness_user ON readiness_checklists(user_id);

-- Finding approvals (advisor approval workflow for individual findings)
CREATE TABLE IF NOT EXISTS finding_approvals (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  review_id UUID NOT NULL REFERENCES reviews(id) ON DELETE CASCADE,
  finding_index INT NOT NULL,
  status TEXT NOT NULL CHECK (status IN ('approved', 'disputed', 'needs_action')),
  advisor_comment TEXT,
  approved_by TEXT NOT NULL,
  approved_by_name TEXT,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_finding_approvals_review ON finding_approvals(review_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_finding_approvals_unique ON finding_approvals(review_id, finding_index);

-- Submission deadlines (calendar & risk analysis)
CREATE TABLE IF NOT EXISTS submission_deadlines (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  title TEXT NOT NULL,
  deadline TIMESTAMPTZ NOT NULL,
  description TEXT,
  created_by TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_deadlines_date ON submission_deadlines(deadline);

-- Peer review pairings (complementary strength matching)
CREATE TABLE IF NOT EXISTS peer_pairings (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  student_a_id TEXT NOT NULL,
  student_b_id TEXT NOT NULL,
  rationale TEXT NOT NULL,
  strength_area TEXT NOT NULL,
  weakness_area TEXT NOT NULL,
  score NUMERIC(5,2) NOT NULL DEFAULT 0,
  status TEXT NOT NULL DEFAULT 'suggested' CHECK (status IN ('suggested', 'accepted', 'rejected')),
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  UNIQUE(student_a_id, student_b_id)
);
CREATE INDEX IF NOT EXISTS idx_peer_pairings_students ON peer_pairings(student_a_id, student_b_id);

-- Revision summaries (change summaries between two review versions)
CREATE TABLE IF NOT EXISTS revision_summaries (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  old_review_id UUID NOT NULL REFERENCES reviews(id) ON DELETE CASCADE,
  new_review_id UUID NOT NULL REFERENCES reviews(id) ON DELETE CASCADE,
  fixed_count INT NOT NULL DEFAULT 0,
  new_count INT NOT NULL DEFAULT 0,
  persistent_count INT NOT NULL DEFAULT 0,
  summary JSONB NOT NULL DEFAULT '{}',
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  UNIQUE(old_review_id, new_review_id)
);
CREATE INDEX IF NOT EXISTS idx_revision_summaries_new ON revision_summaries(new_review_id);

-- Comment reactions (emoji reactions on discussion thread comments)
CREATE TABLE IF NOT EXISTS comment_reactions (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  comment_id UUID NOT NULL,
  user_id TEXT NOT NULL,
  user_name TEXT NOT NULL,
  reaction TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  UNIQUE(comment_id, user_id, reaction)
);

CREATE INDEX IF NOT EXISTS idx_comment_reactions_comment
  ON comment_reactions(comment_id);

-- Supervisor / student assignment columns
ALTER TABLE reviews ADD COLUMN IF NOT EXISTS supervisor_id TEXT;
ALTER TABLE reviews ADD COLUMN IF NOT EXISTS student_id TEXT;
CREATE INDEX IF NOT EXISTS idx_reviews_supervisor ON reviews(supervisor_id, created_at DESC) WHERE supervisor_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_reviews_student ON reviews(student_id, created_at DESC) WHERE student_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_reviews_unassigned ON reviews(created_at DESC) WHERE supervisor_id IS NULL AND student_id IS NULL AND deleted_at IS NULL;

-- Duplicate detection composite index (depends on student_id + content_hash columns above)
CREATE INDEX IF NOT EXISTS idx_reviews_dup_detect
  ON reviews(content_hash, review_mode, COALESCE(student_id, user_id))
  WHERE status = 'done' AND deleted_at IS NULL;

-- Ensure supervisor_id and student_id are always set together (both null or both non-null)
DO $$ BEGIN
  ALTER TABLE reviews ADD CONSTRAINT chk_supervisor_student_pair
    CHECK ((supervisor_id IS NULL AND student_id IS NULL) OR (supervisor_id IS NOT NULL AND student_id IS NOT NULL));
EXCEPTION WHEN duplicate_object THEN NULL;
END $$;

-- Review schedules (recurring review reminders)
CREATE TABLE IF NOT EXISTS review_schedules (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  title TEXT NOT NULL,
  description TEXT,
  cron_expression TEXT NOT NULL,
  target_users TEXT[] DEFAULT '{}',
  provider TEXT NOT NULL DEFAULT 'cloud',
  is_active BOOLEAN DEFAULT true,
  last_run_at TIMESTAMPTZ,
  next_run_at TIMESTAMPTZ,
  created_by TEXT NOT NULL,
  created_at TIMESTAMPTZ DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_review_schedules_active
  ON review_schedules(is_active, next_run_at);

-- October 2026 provider rename (see reviews_provider_check above).
ALTER TABLE review_schedules ALTER COLUMN provider SET DEFAULT 'cloud';
UPDATE review_schedules
  SET provider = CASE provider WHEN 'azure' THEN 'cloud' ELSE 'logos-local' END
  WHERE provider IN ('azure', 'local', 'ollama');

-- Backfill the users directory from reviews and the audit log (ported from the
-- former runtime schema init in src/lib/db.ts; no-op on an up-to-date DB).
UPDATE users SET name = r.name
FROM (SELECT DISTINCT ON (user_id) user_id, user_email AS email,
         COALESCE(user_name, '') AS name, updated_at
  FROM reviews
  WHERE user_id IS NOT NULL AND user_id != ''
  ORDER BY user_id, updated_at DESC) r
WHERE users.id = r.user_id AND users.name = '' AND r.name != '';

UPDATE users SET email = c.email
FROM (
  SELECT DISTINCT ON (r.email) r.user_id, r.email
  FROM (SELECT DISTINCT ON (user_id) user_id, user_email AS email,
         COALESCE(user_name, '') AS name, updated_at
  FROM reviews
  WHERE user_id IS NOT NULL AND user_id != ''
  ORDER BY user_id, updated_at DESC) r
  JOIN users u ON u.id = r.user_id AND u.email = ''
  WHERE r.email != ''
    AND NOT EXISTS (SELECT 1 FROM users o WHERE o.email = r.email)
  ORDER BY r.email, r.updated_at DESC
) c
WHERE users.id = c.user_id AND users.email = '';

INSERT INTO users (id, email, name)
SELECT user_id, email, name FROM (SELECT DISTINCT ON (user_id) user_id, user_email AS email,
         COALESCE(user_name, '') AS name, updated_at
  FROM reviews
  WHERE user_id IS NOT NULL AND user_id != ''
  ORDER BY user_id, updated_at DESC) latest
ORDER BY updated_at DESC
ON CONFLICT DO NOTHING;

INSERT INTO users (id, email, name)
SELECT user_id, user_email, user_name FROM (
  SELECT DISTINCT ON (user_id) user_id, COALESCE(user_email, '') AS user_email,
         COALESCE(user_name, '') AS user_name, created_at
  FROM review_audit_log
  WHERE user_id IS NOT NULL AND user_id != ''
  ORDER BY user_id, created_at DESC
) latest
ORDER BY created_at DESC
ON CONFLICT DO NOTHING;

-- Merge users that share an email (the same person with different Keycloak
-- subjects) before the unique index: keep the most recently updated row and
-- move reviews and audit entries to it (ported from src/lib/db.ts).
CREATE TEMP TABLE pc_user_merge ON COMMIT DROP AS
SELECT id AS old_id, keep_id FROM (
  SELECT id, first_value(id) OVER (PARTITION BY email ORDER BY updated_at DESC, id) AS keep_id
  FROM users WHERE email != ''
) ranked
WHERE id <> keep_id;
UPDATE reviews SET user_id = m.keep_id FROM pc_user_merge m WHERE reviews.user_id = m.old_id;
UPDATE reviews SET student_id = m.keep_id FROM pc_user_merge m WHERE reviews.student_id = m.old_id;
UPDATE reviews SET supervisor_id = m.keep_id FROM pc_user_merge m WHERE reviews.supervisor_id = m.old_id;
UPDATE review_audit_log SET user_id = m.keep_id FROM pc_user_merge m WHERE review_audit_log.user_id = m.old_id;
DELETE FROM users USING pc_user_merge m WHERE users.id = m.old_id;

CREATE UNIQUE INDEX IF NOT EXISTS idx_users_email_unique ON users(email) WHERE email != '';
-- +goose StatementEnd

-- +goose Down
-- The baseline cannot be rolled back.
SELECT 1;
