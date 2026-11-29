-- +goose Up
CREATE INDEX execution_events_node_attempt_id ON execution_events (node_attempt_id);

-- +goose Down
DROP INDEX execution_events_node_attempt_id;
