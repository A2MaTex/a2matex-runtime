-- +goose Up
CREATE TABLE product_authorization_mutations (
 request_id TEXT PRIMARY KEY NOT NULL,
 operation TEXT NOT NULL CHECK (operation IN ('RENEW','REAUTHORIZE')),
 run_group_id TEXT NOT NULL REFERENCES run_groups(id) ON DELETE RESTRICT,
 runtime_session_id TEXT NOT NULL,
 lease_family_id TEXT NOT NULL,
 lease_id TEXT NOT NULL,
 lease_sequence INTEGER NOT NULL CHECK (lease_sequence > 0),
 request_fingerprint TEXT NOT NULL,
 created_at INTEGER NOT NULL
) STRICT;

-- +goose Down
CREATE TABLE product_mutation_downgrade_guard (count INTEGER CHECK (count = 0));
INSERT INTO product_mutation_downgrade_guard SELECT count(*) FROM product_authorization_mutations;
DROP TABLE product_mutation_downgrade_guard;
DROP TABLE product_authorization_mutations;
