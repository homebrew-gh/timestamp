-- +goose Up
DROP INDEX IF EXISTS idx_entries_external_id;
CREATE UNIQUE INDEX idx_entries_external_id
    ON entries (archive_id, owner_user_id, external_id)
 WHERE external_id IS NOT NULL AND deleted_utc IS NULL;

ALTER TABLE users ADD COLUMN pending_email TEXT;

UPDATE auth_tokens
   SET expires_utc = strftime('%Y-%m-%dT%H:%M:%SZ', created_utc, '+30 days')
 WHERE kind = 'session' AND expires_utc IS NULL;

-- +goose Down
DROP INDEX IF EXISTS idx_entries_external_id;
CREATE UNIQUE INDEX idx_entries_external_id
    ON entries (archive_id, external_id)
 WHERE external_id IS NOT NULL AND deleted_utc IS NULL;
