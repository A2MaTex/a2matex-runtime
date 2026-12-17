-- +goose Up
ALTER TABLE run_groups ADD COLUMN report_schema_json TEXT
    CHECK (report_schema_json IS NULL OR
        (json_valid(report_schema_json) AND json_type(report_schema_json) = 'array'));
ALTER TABLE device_executions ADD COLUMN report_values_json TEXT
    CHECK (report_values_json IS NULL OR
        (json_valid(report_values_json) AND json_type(report_values_json) = 'object'));
ALTER TABLE device_executions ADD COLUMN report_sequence INTEGER
    CHECK (report_sequence IS NULL OR report_sequence > 0);
ALTER TABLE device_executions ADD COLUMN report_updated_at INTEGER
    CHECK (
        (report_values_json IS NULL AND report_sequence IS NULL AND report_updated_at IS NULL)
        OR
        (report_values_json IS NOT NULL AND report_sequence IS NOT NULL AND report_updated_at IS NOT NULL)
    );

-- +goose Down
CREATE TABLE device_reports_downgrade_guard (count INTEGER CHECK (count = 0));
INSERT INTO device_reports_downgrade_guard SELECT count(*) FROM run_groups
    WHERE report_schema_json IS NOT NULL;
INSERT INTO device_reports_downgrade_guard SELECT count(*) FROM device_executions
    WHERE report_values_json IS NOT NULL OR report_sequence IS NOT NULL OR report_updated_at IS NOT NULL;
DROP TABLE device_reports_downgrade_guard;
ALTER TABLE device_executions DROP COLUMN report_updated_at;
ALTER TABLE device_executions DROP COLUMN report_sequence;
ALTER TABLE device_executions DROP COLUMN report_values_json;
ALTER TABLE run_groups DROP COLUMN report_schema_json;
