-- Newton schema v1 (NEWTON_ARCHITECTURE.md §5.3, decision A14).
--
-- This file creates the full v1 base schema, not only the tables Phase 0
-- reads. Derived structures (search_doc, vec_d{dim}) are deliberately absent:
-- they belong to the index adapters and are dropped and rebuilt freely.
--
-- Migrations are forward-only. Each file is applied inside one transaction
-- together with its schema_version row (see migrate.go), so a failed migration
-- leaves no partial schema. A newer database is refused rather than downgraded;
-- recovery from a bad migration is restore-from-backup, not a down migration.
--
-- Soft delete is banned (§5.2): rows are removed explicitly, and derived
-- indexes are updated in the same transaction.

CREATE TABLE IF NOT EXISTS schema_version (
  version    INTEGER NOT NULL,
  applied_at INTEGER NOT NULL
);

CREATE TABLE project (
  id          TEXT PRIMARY KEY,
  name        TEXT NOT NULL,
  fps_num     INTEGER NOT NULL,          -- usually 30/1 or 30000/1001
  fps_den     INTEGER NOT NULL,
  width       INTEGER NOT NULL,
  height      INTEGER NOT NULL,
  tokens_json TEXT NOT NULL,             -- Theme / design tokens
  brief_json  TEXT,                      -- CreativeBrief, NULL until Phase 4
  status      TEXT NOT NULL,             -- draft|directing|approved|producing|done|failed
  lease_owner TEXT,
  lease_until INTEGER,
  created_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL
);

-- Decision A19: two projects may not share a name. Without this, `--project
-- <name>` becomes ambiguous forever; NOCASE matches the case-insensitive
-- lookup `newton init` and OpenProject use.
CREATE UNIQUE INDEX project_name_uq ON project(name COLLATE NOCASE);

CREATE TABLE reference (
  id          TEXT PRIMARY KEY,
  project_id  TEXT REFERENCES project(id) ON DELETE CASCADE,  -- NULL = library-global
  kind        TEXT NOT NULL,             -- video|image|audio|text|url
  source_uri  TEXT,
  sha256      TEXT NOT NULL,
  bytes       INTEGER NOT NULL,
  duration_ms INTEGER,                   -- NULL for stills
  fps_num     INTEGER,
  fps_den     INTEGER,
  width       INTEGER,
  height      INTEGER,
  status      TEXT NOT NULL,             -- registered|probing|analyzing|ready|failed|rejected
  rights_json TEXT NOT NULL,
  created_at  INTEGER NOT NULL,
  UNIQUE (project_id, sha256)
);

CREATE TABLE segment (
  id           TEXT PRIMARY KEY,
  reference_id TEXT NOT NULL REFERENCES reference(id) ON DELETE CASCADE,
  parent_id    TEXT REFERENCES segment(id) ON DELETE CASCADE,
  kind         TEXT NOT NULL,            -- root|scene|shot|subshot|speech|silence
  ordinal      INTEGER NOT NULL,         -- editorial order, independent of time
  start_ms     INTEGER NOT NULL,
  end_ms       INTEGER NOT NULL,
  CHECK (end_ms > start_ms)
);
CREATE INDEX segment_ref_time   ON segment(reference_id, start_ms, end_ms);
CREATE INDEX segment_parent_ord ON segment(parent_id, ordinal);

CREATE TABLE observation (
  id                INTEGER PRIMARY KEY,
  segment_id        TEXT NOT NULL REFERENCES segment(id) ON DELETE CASCADE,
  kind              TEXT NOT NULL,       -- cut|camera_motion|motion_energy|palette|
                                         -- text_overlay|beat|transcript|caption|composition
  schema_version    INTEGER NOT NULL,
  payload_json      TEXT NOT NULL,
  confidence        REAL NOT NULL,
  extractor         TEXT NOT NULL,       -- "shot", "palette", "vision.caption"
  extractor_version TEXT NOT NULL,
  created_at        INTEGER NOT NULL,
  UNIQUE (segment_id, kind, extractor, extractor_version)
);
CREATE INDEX observation_lookup ON observation(segment_id, kind);

CREATE TABLE embedding (
  id         INTEGER PRIMARY KEY,
  owner_kind TEXT NOT NULL,              -- segment|recipe|beat|reference
  owner_id   TEXT NOT NULL,
  modality   TEXT NOT NULL,              -- text|image
  model      TEXT NOT NULL,
  revision   TEXT NOT NULL,
  dim        INTEGER NOT NULL,
  vector     BLOB NOT NULL,              -- float32 LE, authoritative
  created_at INTEGER NOT NULL,
  UNIQUE (owner_kind, owner_id, modality, model, revision)
);

CREATE TABLE recipe (
  id              TEXT PRIMARY KEY,
  project_id      TEXT REFERENCES project(id) ON DELETE CASCADE,  -- NULL = shared library
  name            TEXT NOT NULL,
  intent_tags     TEXT NOT NULL,         -- JSON array: reveal|emphasis|transition|…
  schema_version  INTEGER NOT NULL,
  document_json   TEXT NOT NULL,         -- validated MotionRecipe
  duration_ms     INTEGER NOT NULL,      -- nominal, after slot resolution defaults
  provenance_json TEXT,                  -- reference/segment ids it was abstracted from
  usage_count     INTEGER NOT NULL DEFAULT 0,
  origin          TEXT NOT NULL,         -- extracted|authored|imported
  created_at      INTEGER NOT NULL
);

CREATE TABLE storyboard (
  id            TEXT PRIMARY KEY,
  project_id    TEXT NOT NULL REFERENCES project(id) ON DELETE CASCADE,
  revision      INTEGER NOT NULL,
  document_json TEXT NOT NULL,
  content_hash  TEXT NOT NULL,           -- hash of document_json, binds approvals
  status        TEXT NOT NULL,           -- draft|approved|superseded
  created_at    INTEGER NOT NULL,
  UNIQUE (project_id, revision)
);

CREATE TABLE approval (
  id            INTEGER PRIMARY KEY,
  storyboard_id TEXT NOT NULL REFERENCES storyboard(id) ON DELETE CASCADE,
  content_hash  TEXT NOT NULL,
  actor         TEXT NOT NULL,           -- human:<id> | agent:<name>
  decision      TEXT NOT NULL,           -- approved|rejected
  notes         TEXT,
  created_at    INTEGER NOT NULL
);

CREATE TABLE render (
  id            TEXT PRIMARY KEY,
  project_id    TEXT NOT NULL REFERENCES project(id) ON DELETE CASCADE,
  storyboard_id TEXT NOT NULL REFERENCES storyboard(id),
  state         TEXT NOT NULL,
  manifest_json TEXT,                    -- written on success
  output_path   TEXT,
  created_at    INTEGER NOT NULL,
  finished_at   INTEGER
);

CREATE TABLE job (
  id              TEXT PRIMARY KEY,
  kind            TEXT NOT NULL,
  project_id      TEXT,
  payload_json    TEXT NOT NULL,
  idempotency_key TEXT UNIQUE,
  state           TEXT NOT NULL,         -- queued|running|succeeded|failed|canceled
  priority        INTEGER NOT NULL DEFAULT 0,
  attempts        INTEGER NOT NULL DEFAULT 0,
  lease_owner     TEXT,
  lease_until     INTEGER,
  progress        REAL NOT NULL DEFAULT 0,
  message         TEXT,
  error_json      TEXT,
  created_at      INTEGER NOT NULL,
  updated_at      INTEGER NOT NULL
);
CREATE INDEX job_ready ON job(state, priority DESC, created_at);

CREATE TABLE stage_run (
  job_id        TEXT NOT NULL REFERENCES job(id) ON DELETE CASCADE,
  stage         TEXT NOT NULL,
  cache_key     TEXT NOT NULL,
  state         TEXT NOT NULL,
  artifact_json TEXT,                    -- typed outputs: paths, hashes, stats
  started_at    INTEGER,
  finished_at   INTEGER,
  PRIMARY KEY (job_id, stage)
);
