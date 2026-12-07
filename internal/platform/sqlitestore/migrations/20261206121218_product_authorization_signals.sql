-- +goose Up
ALTER TABLE product_run_provenance ADD COLUMN authorization_state TEXT NOT NULL DEFAULT 'ENDED'
    CHECK (authorization_state IN ('ACTIVE','RENEWAL_REQUIRED','EXPIRED','ENDED'));
ALTER TABLE product_run_provenance ADD COLUMN renewal_reason TEXT CHECK (
    (authorization_state = 'RENEWAL_REQUIRED' AND renewal_reason IS NOT NULL AND renewal_reason IN ('SCHEDULED','ATTEMPT_BUDGET'))
    OR (authorization_state <> 'RENEWAL_REQUIRED' AND renewal_reason IS NULL));
CREATE TABLE execution_events_next (
    cursor INTEGER PRIMARY KEY CHECK (cursor > 0),
    event_type TEXT NOT NULL CHECK (event_type IN ('RUN_GROUP_STATE_CHANGED','DEVICE_EXECUTION_STATE_CHANGED','NODE_ATTEMPT_STATE_CHANGED','NODE_RETRY_SCHEDULED','PUBLISHER_MESSAGE','AUTHORIZATION_STATE_CHANGED','AUTHORIZATION_RENEWAL_REQUIRED')),
    run_group_id TEXT NOT NULL REFERENCES run_groups(id) ON DELETE RESTRICT,
    device_execution_id TEXT REFERENCES device_executions(id) ON DELETE RESTRICT,
    node_attempt_id TEXT REFERENCES node_attempts(id) ON DELETE RESTRICT,
    node_id TEXT,
    occurred_at INTEGER NOT NULL,
    payload_json TEXT NOT NULL CHECK (json_valid(payload_json) AND json_type(payload_json) = 'object'),
    CHECK ((event_type IN ('RUN_GROUP_STATE_CHANGED','AUTHORIZATION_STATE_CHANGED','AUTHORIZATION_RENEWAL_REQUIRED')) = (device_execution_id IS NULL)),
    CHECK ((event_type IN ('NODE_ATTEMPT_STATE_CHANGED','NODE_RETRY_SCHEDULED')) = (node_attempt_id IS NOT NULL)),
    CHECK ((node_attempt_id IS NULL) = (node_id IS NULL))
) STRICT;
INSERT INTO execution_events_next(cursor,event_type,run_group_id,device_execution_id,node_attempt_id,node_id,occurred_at,payload_json) SELECT cursor,event_type,run_group_id,device_execution_id,node_attempt_id,node_id,occurred_at,payload_json FROM execution_events;
DROP TABLE execution_events;
ALTER TABLE execution_events_next RENAME TO execution_events;
CREATE INDEX execution_events_node_attempt_id ON execution_events (node_attempt_id);


-- +goose Down
-- Never discard retained authorization state or reclassify Product history.
CREATE TABLE product_signals_downgrade_guard (count INTEGER CHECK (count = 0));
INSERT INTO product_signals_downgrade_guard SELECT count(*) FROM product_run_provenance;
INSERT INTO product_signals_downgrade_guard SELECT count(*) FROM execution_events
 WHERE event_type IN ('AUTHORIZATION_STATE_CHANGED','AUTHORIZATION_RENEWAL_REQUIRED');
DROP TABLE product_signals_downgrade_guard;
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
INSERT INTO execution_events_next(cursor,event_type,run_group_id,device_execution_id,node_attempt_id,node_id,occurred_at,payload_json) SELECT cursor,event_type,run_group_id,device_execution_id,node_attempt_id,node_id,occurred_at,payload_json FROM execution_events;
DROP TABLE execution_events;
ALTER TABLE execution_events_next RENAME TO execution_events;
CREATE INDEX execution_events_node_attempt_id ON execution_events (node_attempt_id);


ALTER TABLE product_run_provenance DROP COLUMN renewal_reason;
ALTER TABLE product_run_provenance DROP COLUMN authorization_state;
