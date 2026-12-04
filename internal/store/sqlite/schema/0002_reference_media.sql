-- Phase 1: reference media metadata (NEWTON_ARCHITECTURE.md §7.2).
--
-- The v1 reference table (§5.3) keeps the load-bearing, queryable facts:
-- duration, rational fps, dimensions, status. Probe output that is never a
-- predicate — rotation, container start PTS, codecs, channels, bit rate, VFR —
-- lives in one JSON column, the same pattern as project.tokens_json. Adding a
-- column per codec would grow the row without making a query possible.
ALTER TABLE reference ADD COLUMN media_json TEXT;

-- Listing a project's references newest-first is the common read.
CREATE INDEX reference_project_created ON reference(project_id, created_at);
