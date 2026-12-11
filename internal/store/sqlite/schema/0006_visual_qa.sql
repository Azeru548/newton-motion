-- Phase 5: deterministic QA, typed refinement and production validation.
--
-- Reports are immutable after finalisation and bind the exact render output
-- digest plus storyboard content hash. Findings are duplicated as rows so a
-- report can be audited and filtered without decoding the canonical JSON.
CREATE TABLE qa_report (
  id             TEXT PRIMARY KEY,
  project_id     TEXT NOT NULL REFERENCES project(id) ON DELETE CASCADE,
  render_id      TEXT NOT NULL REFERENCES render(id),
  storyboard_id  TEXT NOT NULL REFERENCES storyboard(id),
  storyboard_hash TEXT NOT NULL,
  render_hash    TEXT NOT NULL,
  profile        TEXT NOT NULL,
  status         TEXT NOT NULL,
  report_json    TEXT NOT NULL,
  created_at     INTEGER NOT NULL,
  updated_at     INTEGER NOT NULL
);

CREATE INDEX qa_report_project_created ON qa_report(project_id, created_at);
CREATE INDEX qa_report_render ON qa_report(render_id, created_at);
CREATE INDEX qa_report_storyboard ON qa_report(storyboard_id, created_at);

CREATE TABLE qa_finding (
  report_id   TEXT NOT NULL REFERENCES qa_report(id) ON DELETE CASCADE,
  ordinal     INTEGER NOT NULL,
  code        TEXT NOT NULL,
  check_name  TEXT NOT NULL,
  severity    TEXT NOT NULL,
  scene_id    TEXT,
  layer_id    TEXT,
  frame       INTEGER NOT NULL,
  time_ms     INTEGER NOT NULL,
  message     TEXT NOT NULL,
  evidence_json TEXT NOT NULL,
  PRIMARY KEY (report_id, ordinal)
);

CREATE INDEX qa_finding_severity ON qa_finding(severity, report_id);

CREATE TABLE refinement (
  id                 TEXT PRIMARY KEY,
  project_id         TEXT NOT NULL REFERENCES project(id) ON DELETE CASCADE,
  qa_report_id       TEXT NOT NULL REFERENCES qa_report(id),
  base_storyboard_id TEXT NOT NULL REFERENCES storyboard(id),
  base_hash          TEXT NOT NULL,
  new_storyboard_id  TEXT NOT NULL REFERENCES storyboard(id),
  new_hash           TEXT NOT NULL,
  structural         INTEGER NOT NULL,
  auto_approved      INTEGER NOT NULL,
  patch_json         TEXT NOT NULL,
  affected_json      TEXT NOT NULL,
  created_at         INTEGER NOT NULL
);

CREATE INDEX refinement_project_created ON refinement(project_id, created_at);
CREATE INDEX refinement_report ON refinement(qa_report_id, created_at);

CREATE TABLE qa_validation (
  id              TEXT PRIMARY KEY,
  project_id      TEXT NOT NULL REFERENCES project(id) ON DELETE CASCADE,
  render_id       TEXT NOT NULL REFERENCES render(id),
  qa_report_id    TEXT REFERENCES qa_report(id),
  storyboard_hash TEXT NOT NULL,
  render_hash     TEXT NOT NULL,
  valid           INTEGER NOT NULL,
  reason          TEXT NOT NULL,
  created_at      INTEGER NOT NULL
);

CREATE INDEX qa_validation_project_created ON qa_validation(project_id, created_at);
CREATE INDEX qa_validation_render ON qa_validation(render_id, created_at);
