-- +goose Up
-- [disk: entry.json "hidden_from_agents"] 1 when the owner hid the entry from every agent and program (SCHEMA §12.5), or the value on disk is unreadable (fail closed); else 0.
-- goose runs this inside its own transaction, so the column and the version row commit together.
ALTER TABLE entries ADD COLUMN hidden_from_agents INTEGER NOT NULL DEFAULT 0 CHECK (hidden_from_agents IN (0, 1));

-- +goose Down
ALTER TABLE entries DROP COLUMN hidden_from_agents;
