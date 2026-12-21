-- Phase 6B: durable orchestration tasks, audit history and accepted artifacts.
--
-- The task body is stored as canonical JSON in task_json; identity, project,
-- type and status are duplicated as columns for filtering. Every state change
-- appends an immutable event row. Accepted artifacts are only written after an
-- explicit human acceptance, and only installed asset paths enter Newton's
-- trusted asset store.
CREATE TABLE orchestration_task (
  id          TEXT PRIMARY KEY,
  project_id  TEXT NOT NULL REFERENCES project(id) ON DELETE CASCADE,
  type        TEXT NOT NULL,
  status      TEXT NOT NULL,
  created_at  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL,
  task_json   TEXT NOT NULL
);

CREATE INDEX orchestration_task_project_created ON orchestration_task(project_id, created_at);
CREATE INDEX orchestration_task_status ON orchestration_task(status, created_at);

CREATE TABLE orchestration_event (
  task_id     TEXT NOT NULL REFERENCES orchestration_task(id) ON DELETE CASCADE,
  seq         INTEGER NOT NULL,
  at          INTEGER NOT NULL,
  kind        TEXT NOT NULL,
  message     TEXT NOT NULL,
  detail_json TEXT,
  PRIMARY KEY (task_id, seq)
);

CREATE TABLE orchestration_artifact (
  task_id        TEXT NOT NULL REFERENCES orchestration_task(id) ON DELETE CASCADE,
  project_id     TEXT NOT NULL REFERENCES project(id) ON DELETE CASCADE,
  asset_id       TEXT NOT NULL DEFAULT '',
  kind           TEXT NOT NULL,
  workspace_path TEXT NOT NULL,
  installed_path TEXT NOT NULL DEFAULT '',
  sha256         TEXT NOT NULL,
  bytes          INTEGER NOT NULL,
  accepted_at    INTEGER NOT NULL,
  PRIMARY KEY (task_id, workspace_path)
);

CREATE INDEX orchestration_artifact_project ON orchestration_artifact(project_id, accepted_at);
