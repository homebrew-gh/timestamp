-- +goose Up
CREATE TABLE IF NOT EXISTS capture_filings (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  token_id    TEXT NOT NULL REFERENCES auth_tokens(id) ON DELETE CASCADE,
  entry_id    TEXT NOT NULL,
  created_utc TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_capture_filings_token_time ON capture_filings(token_id, created_utc);

-- +goose Down
DROP INDEX IF EXISTS idx_capture_filings_token_time;
DROP TABLE IF EXISTS capture_filings;
