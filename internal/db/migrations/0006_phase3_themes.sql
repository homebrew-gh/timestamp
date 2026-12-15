-- +goose Up
-- [db] Personal uploaded themes under themes/user/<user_id>/<theme_id>/ served via serve_key.
CREATE TABLE user_themes (
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  theme_id TEXT NOT NULL,
  name TEXT NOT NULL,
  version TEXT NOT NULL,
  entry TEXT NOT NULL,
  serve_key TEXT NOT NULL UNIQUE,
  tokens_json TEXT NOT NULL DEFAULT '{}',
  updated_utc TEXT NOT NULL,
  PRIMARY KEY (user_id, theme_id)
);

CREATE INDEX idx_user_themes_serve_key ON user_themes (serve_key);

-- +goose Down
DROP INDEX IF EXISTS idx_user_themes_serve_key;
DROP TABLE IF EXISTS user_themes;
