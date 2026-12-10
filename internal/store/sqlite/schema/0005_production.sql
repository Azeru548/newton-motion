-- Phase 4: deterministic production metadata.
--
-- The v1 render table already carries identity, state and manifest. Phase 4
-- adds the exact storyboard hash, the validated spec, the output blob and
-- terminal error text so a run can be inspected and exported without reading
-- an unrelated job row.
ALTER TABLE render ADD COLUMN content_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE render ADD COLUMN spec_json TEXT NOT NULL DEFAULT '{}';
ALTER TABLE render ADD COLUMN output_json TEXT;
ALTER TABLE render ADD COLUMN output_blob TEXT;
ALTER TABLE render ADD COLUMN output_bytes INTEGER;
ALTER TABLE render ADD COLUMN error_text TEXT;
ALTER TABLE render ADD COLUMN updated_at INTEGER NOT NULL DEFAULT 0;

CREATE INDEX render_project_created ON render(project_id, created_at);
CREATE INDEX render_state ON render(state, created_at);
