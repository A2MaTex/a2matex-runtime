-- +goose Up
CREATE TABLE node_attempts_rebuild (
    id TEXT PRIMARY KEY NOT NULL,
    device_execution_id TEXT NOT NULL REFERENCES device_executions(id) ON DELETE RESTRICT,
    sequence INTEGER NOT NULL CHECK (sequence > 0),
    node_id TEXT NOT NULL,
    attempt_number INTEGER NOT NULL CHECK (attempt_number BETWEEN 1 AND 3),
    status TEXT NOT NULL CHECK (status IN ('RUNNING','SUCCEEDED','FAILED','TIMED_OUT','CANCELLED','INTERRUPTED')),
    started_at INTEGER NOT NULL,
    finished_at INTEGER,
    output_json TEXT,
    error_json TEXT,
    UNIQUE (device_execution_id, sequence),
    CHECK ((status = 'RUNNING') = (finished_at IS NULL)),
    CHECK (finished_at IS NULL OR finished_at >= started_at),
    CHECK ((status = 'SUCCEEDED') = (output_json IS NOT NULL)),
    CHECK ((status IN ('FAILED','TIMED_OUT','INTERRUPTED')) = (error_json IS NOT NULL)),
    CHECK (output_json IS NULL OR (json_valid(output_json) AND json_type(output_json) = 'object')),
    CHECK (error_json IS NULL OR (json_valid(error_json) AND json_type(error_json) = 'object'))
) STRICT;

INSERT INTO node_attempts_rebuild (id, device_execution_id, sequence, node_id, attempt_number, status, started_at, finished_at, output_json, error_json)
SELECT id, device_execution_id, sequence, node_id, attempt_number, status, started_at, finished_at, output_json, error_json FROM node_attempts;
DROP TABLE node_attempts;
ALTER TABLE node_attempts_rebuild RENAME TO node_attempts;

CREATE UNIQUE INDEX node_attempts_one_running ON node_attempts (device_execution_id)
    WHERE status = 'RUNNING';

CREATE TEMP TABLE node_visits_fk_guard (violations INTEGER CHECK (violations = 0));
INSERT INTO node_visits_fk_guard SELECT count(*) FROM pragma_foreign_key_check;
DROP TABLE node_visits_fk_guard;

-- +goose Down
CREATE TEMP TABLE node_visits_down_guard (attempts INTEGER CHECK (attempts = 0));
INSERT INTO node_visits_down_guard SELECT count(*) FROM node_attempts;
DROP TABLE node_visits_down_guard;

DROP TABLE node_attempts;
CREATE TABLE node_attempts (
    id TEXT PRIMARY KEY NOT NULL,
    device_execution_id TEXT NOT NULL REFERENCES device_executions(id) ON DELETE RESTRICT,
    sequence INTEGER NOT NULL CHECK (sequence > 0),
    node_id TEXT NOT NULL,
    attempt_number INTEGER NOT NULL CHECK (attempt_number BETWEEN 1 AND 3),
    status TEXT NOT NULL CHECK (status IN ('RUNNING','SUCCEEDED','FAILED','TIMED_OUT','CANCELLED','INTERRUPTED')),
    started_at INTEGER NOT NULL,
    finished_at INTEGER,
    output_json TEXT,
    error_json TEXT,
    UNIQUE (device_execution_id, sequence),
    UNIQUE (device_execution_id, node_id, attempt_number),
    CHECK ((status = 'RUNNING') = (finished_at IS NULL)),
    CHECK (finished_at IS NULL OR finished_at >= started_at),
    CHECK ((status = 'SUCCEEDED') = (output_json IS NOT NULL)),
    CHECK ((status IN ('FAILED','TIMED_OUT','INTERRUPTED')) = (error_json IS NOT NULL)),
    CHECK (output_json IS NULL OR (json_valid(output_json) AND json_type(output_json) = 'object')),
    CHECK (error_json IS NULL OR (json_valid(error_json) AND json_type(error_json) = 'object'))
) STRICT;

CREATE UNIQUE INDEX node_attempts_one_running ON node_attempts (device_execution_id)
    WHERE status = 'RUNNING';
