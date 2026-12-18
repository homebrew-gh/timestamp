-- +goose Up
-- [db] A removal row for an entry others couldn't see at that moment (time-locked) goes only to its owner
-- (SCHEMA §12.2, PHASE4_PROPOSALS.md P4-4). Earlier rows keep 0, as they were sent before.
-- goose runs this inside its own transaction, so the column and the version row commit together.
ALTER TABLE entry_removals ADD COLUMN was_locked INTEGER NOT NULL DEFAULT 0 CHECK (was_locked IN (0, 1));

-- +goose Down
ALTER TABLE entry_removals DROP COLUMN was_locked;
