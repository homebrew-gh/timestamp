-- +goose Up
-- [disk: entry.json "body_format"] How to read an entry's body (SCHEMA §11.8): 'html' for TimeStamp rich text v1, else NULL (plain text).
-- goose runs this inside its own transaction, so the column and the version row commit together.
ALTER TABLE entries ADD COLUMN body_format TEXT;

-- +goose Down
ALTER TABLE entries DROP COLUMN body_format;
