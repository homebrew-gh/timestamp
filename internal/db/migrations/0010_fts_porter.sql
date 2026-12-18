-- +goose Up
-- [derived] Full-text search stems words (SCHEMA §11.10): "farm" matches "farms" and "farming".
-- The stored rows are copied into a new entries_fts with the porter tokenizer; nothing is re-read
-- from disk. The old table is renamed aside first, so the new one is created under its own name.
-- goose runs this inside its own transaction, so the swap and the version row commit together.
ALTER TABLE entries_fts RENAME TO entries_fts_old;
CREATE VIRTUAL TABLE entries_fts USING fts5(
  entry_id UNINDEXED,
  archive_id UNINDEXED,
  title,
  body,
  caption,
  transcript_text,
  location_label,
  tags_text,
  world_text,
  tokenize = 'porter unicode61'
);
INSERT INTO entries_fts (entry_id, archive_id, title, body, caption, transcript_text, location_label, tags_text, world_text)
  SELECT entry_id, archive_id, title, body, caption, transcript_text, location_label, tags_text, world_text FROM entries_fts_old;
DROP TABLE entries_fts_old;

-- +goose Down
ALTER TABLE entries_fts RENAME TO entries_fts_old;
CREATE VIRTUAL TABLE entries_fts USING fts5(
  entry_id UNINDEXED,
  archive_id UNINDEXED,
  title,
  body,
  caption,
  transcript_text,
  location_label,
  tags_text,
  world_text
);
INSERT INTO entries_fts (entry_id, archive_id, title, body, caption, transcript_text, location_label, tags_text, world_text)
  SELECT entry_id, archive_id, title, body, caption, transcript_text, location_label, tags_text, world_text FROM entries_fts_old;
DROP TABLE entries_fts_old;
