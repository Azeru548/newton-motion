-- Phase 2: motion knowledge. Patterns are extracted evidence; recipes are
-- validated, versioned documents composed from the primitive catalogue.
--
-- The v1 recipe table is extended instead of replaced so Phase 0/1 databases
-- keep their rows. Every document revision is retained in recipe_version;
-- `recipe` holds the current metadata for cheap listing and filtering.

-- One extracted motion behaviour with its citations. segment_id is deliberately
-- not a foreign key: replacing a reference's segment tree during re-analysis
-- must not delete the recipes that cite it, and extraction replaces patterns
-- explicitly per reference.
CREATE TABLE motion_pattern (
  id                TEXT PRIMARY KEY,             -- pat_<derived Crockford>
  project_id        TEXT REFERENCES project(id) ON DELETE CASCADE,
  reference_id      TEXT NOT NULL REFERENCES reference(id) ON DELETE CASCADE,
  segment_id        TEXT NOT NULL,
  kind              TEXT NOT NULL,                -- entrance|exit|transition|...
  behavior          TEXT NOT NULL,                -- camera.pan_l, transition.whip, ...
  citation          TEXT NOT NULL,
  start_ms          INTEGER NOT NULL,
  end_ms            INTEGER NOT NULL,
  confidence        REAL NOT NULL,
  basis             TEXT NOT NULL,                -- observed|inferred
  extractor         TEXT NOT NULL,
  extractor_version TEXT NOT NULL,
  schema_version    INTEGER NOT NULL,
  evidence_json     TEXT NOT NULL,
  created_at        INTEGER NOT NULL,
  CHECK (end_ms >= start_ms)
);
CREATE INDEX motion_pattern_ref      ON motion_pattern(reference_id, start_ms);
CREATE INDEX motion_pattern_kind     ON motion_pattern(kind, behavior);
CREATE INDEX motion_pattern_project  ON motion_pattern(project_id, kind);

-- A persisted snapshot of the code catalogue, so a database can be inspected
-- without the binary that wrote it and a recipe's primitive set is auditable.
CREATE TABLE motion_primitive (
  name            TEXT PRIMARY KEY,
  version         TEXT NOT NULL,
  grp             TEXT NOT NULL,
  definition_json TEXT NOT NULL,
  synced_at       INTEGER NOT NULL
);

ALTER TABLE recipe ADD COLUMN version TEXT NOT NULL DEFAULT '1.0.0';
ALTER TABLE recipe ADD COLUMN category TEXT NOT NULL DEFAULT 'uncategorised';
ALTER TABLE recipe ADD COLUMN status TEXT NOT NULL DEFAULT 'draft';
ALTER TABLE recipe ADD COLUMN content_hash TEXT;
ALTER TABLE recipe ADD COLUMN findings_json TEXT;
ALTER TABLE recipe ADD COLUMN updated_at INTEGER NOT NULL DEFAULT 0;

CREATE INDEX recipe_project_status ON recipe(project_id, status);
CREATE INDEX recipe_category       ON recipe(category, duration_ms);
CREATE INDEX recipe_name           ON recipe(name);

-- Immutable recipe revisions. A re-extraction with a different content hash
-- appends a row and bumps PATCH; an identical hash is a no-op.
CREATE TABLE recipe_version (
  recipe_id     TEXT NOT NULL REFERENCES recipe(id) ON DELETE CASCADE,
  version       TEXT NOT NULL,
  document_json TEXT NOT NULL,
  content_hash  TEXT NOT NULL,
  status        TEXT NOT NULL,
  findings_json TEXT,
  created_at    INTEGER NOT NULL,
  PRIMARY KEY (recipe_id, version)
);
