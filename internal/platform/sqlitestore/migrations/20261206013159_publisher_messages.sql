-- +goose Up
-- Preserve cursor allocation, replay floor and attempt-retention references.
CREATE TABLE execution_events_next (
    cursor INTEGER PRIMARY KEY CHECK (cursor > 0),
    event_type TEXT NOT NULL CHECK (event_type IN ('RUN_GROUP_STATE_CHANGED','DEVICE_EXECUTION_STATE_CHANGED','NODE_ATTEMPT_STATE_CHANGED','NODE_RETRY_SCHEDULED','PUBLISHER_MESSAGE')),
    run_group_id TEXT NOT NULL REFERENCES run_groups(id) ON DELETE RESTRICT,
    device_execution_id TEXT REFERENCES device_executions(id) ON DELETE RESTRICT,
    node_attempt_id TEXT REFERENCES node_attempts(id) ON DELETE RESTRICT,
    node_id TEXT,
    occurred_at INTEGER NOT NULL,
    payload_json TEXT NOT NULL CHECK (json_valid(payload_json) AND json_type(payload_json) = 'object'),
    CHECK ((event_type = 'RUN_GROUP_STATE_CHANGED') = (device_execution_id IS NULL)),
    CHECK ((event_type IN ('NODE_ATTEMPT_STATE_CHANGED','NODE_RETRY_SCHEDULED')) = (node_attempt_id IS NOT NULL)),
    CHECK ((node_attempt_id IS NULL) = (node_id IS NULL))
) STRICT;
INSERT INTO execution_events_next SELECT * FROM execution_events;
DROP TABLE execution_events;
ALTER TABLE execution_events_next RENAME TO execution_events;
CREATE INDEX execution_events_node_attempt_id ON execution_events (node_attempt_id);

-- +goose Down
-- Refuse a destructive downgrade while retained messages need the fifth type.
CREATE TABLE publisher_message_downgrade_guard (count INTEGER CHECK (count = 0));
INSERT INTO publisher_message_downgrade_guard
    SELECT count(*) FROM execution_events WHERE event_type = 'PUBLISHER_MESSAGE';
DROP TABLE publisher_message_downgrade_guard;
CREATE TABLE execution_events_next (
    cursor INTEGER PRIMARY KEY CHECK (cursor > 0),
    event_type TEXT NOT NULL CHECK (event_type IN ('RUN_GROUP_STATE_CHANGED','DEVICE_EXECUTION_STATE_CHANGED','NODE_ATTEMPT_STATE_CHANGED','NODE_RETRY_SCHEDULED')),
    run_group_id TEXT NOT NULL REFERENCES run_groups(id) ON DELETE RESTRICT,
    device_execution_id TEXT REFERENCES device_executions(id) ON DELETE RESTRICT,
    node_attempt_id TEXT REFERENCES node_attempts(id) ON DELETE RESTRICT,
    node_id TEXT,
    occurred_at INTEGER NOT NULL,
    payload_json TEXT NOT NULL CHECK (json_valid(payload_json) AND json_type(payload_json) = 'object'),
    CHECK ((event_type = 'RUN_GROUP_STATE_CHANGED') = (device_execution_id IS NULL)),
    CHECK ((event_type IN ('NODE_ATTEMPT_STATE_CHANGED','NODE_RETRY_SCHEDULED')) = (node_attempt_id IS NOT NULL)),
    CHECK ((node_attempt_id IS NULL) = (node_id IS NULL))
) STRICT;
INSERT INTO execution_events_next SELECT * FROM execution_events;
DROP TABLE execution_events;
ALTER TABLE execution_events_next RENAME TO execution_events;
CREATE INDEX execution_events_node_attempt_id ON execution_events (node_attempt_id);
