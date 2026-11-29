-- +goose Up
CREATE INDEX artifacts_created_at_id ON artifacts (created_at, id);

-- +goose Down
DROP INDEX artifacts_created_at_id;
