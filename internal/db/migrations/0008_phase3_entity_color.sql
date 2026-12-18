-- +goose Up
-- [disk: entities.json "color"] A person's colour for themes (SCHEMA §11.6): '#rrggbb' lowercase or NULL.
-- goose runs this inside its own transaction, so the column and the version row commit together.
ALTER TABLE entities ADD COLUMN color TEXT;

-- +goose Down
ALTER TABLE entities DROP COLUMN color;
