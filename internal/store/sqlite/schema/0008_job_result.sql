-- Durable job results for asynchronous MCP tools. Existing ingest jobs leave
-- result_json NULL; their data remains in payload_json and stage_run.
ALTER TABLE job ADD COLUMN result_json TEXT;
CREATE TABLE IF NOT EXISTS vec0_map (
  rowid      INTEGER PRIMARY KEY AUTOINCREMENT,
  owner_kind TEXT NOT NULL,
  owner_id   TEXT NOT NULL,
  UNIQUE(owner_kind, owner_id)
);
