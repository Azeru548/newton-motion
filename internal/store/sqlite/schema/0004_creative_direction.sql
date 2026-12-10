-- Phase 3: creative direction and storyboard revisions.
--
-- The v1 storyboard table already has the load-bearing columns: project,
-- revision, document_json, content_hash, status and created_at. Phase 3 adds
-- the direction lineage and the brief hash it was generated from. Each row is
-- one immutable revision; approvals continue to point at that exact row and
-- content hash.
ALTER TABLE storyboard ADD COLUMN direction_id TEXT NOT NULL DEFAULT '';
ALTER TABLE storyboard ADD COLUMN brief_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE storyboard ADD COLUMN generator TEXT NOT NULL DEFAULT '';
ALTER TABLE storyboard ADD COLUMN updated_at INTEGER NOT NULL DEFAULT 0;

CREATE INDEX storyboard_project_revision ON storyboard(project_id, revision);
CREATE INDEX approval_storyboard_hash ON approval(storyboard_id, content_hash, decision);

-- A direction is a persisted, cited proposal. It is separate from a storyboard
-- because a user may inspect it before generating any board, and because a
-- storyboard records the exact direction revision it came from.
CREATE TABLE creative_direction (
  id            TEXT PRIMARY KEY,           -- dir_<ULID>
  project_id    TEXT NOT NULL REFERENCES project(id) ON DELETE CASCADE,
  brief_hash    TEXT NOT NULL,
  content_hash  TEXT NOT NULL,
  document_json TEXT NOT NULL,
  generator     TEXT NOT NULL,
  created_at    INTEGER NOT NULL
);

CREATE INDEX creative_direction_project ON creative_direction(project_id, created_at);
