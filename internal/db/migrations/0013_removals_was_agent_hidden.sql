-- +goose Up
-- [db] 1 when the entry was already hidden from agents before this removal, so keys never learn
-- a hidden entry was hard-deleted or narrowed (SCHEMA §12.5, INVARIANTS rule 32).
-- goose runs this inside its own transaction, so the column and the version row commit together.
ALTER TABLE entry_removals ADD COLUMN was_agent_hidden INTEGER NOT NULL DEFAULT 0 CHECK (was_agent_hidden IN (0, 1));

-- +goose Down
ALTER TABLE entry_removals DROP COLUMN was_agent_hidden;
