package sqlitestore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/pressly/goose/v3"
)

func migrationFiles(t *testing.T, omit ...string) fstest.MapFS {
	t.Helper()
	files := fstest.MapFS{}
	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := "migrations/" + entry.Name()
		if slices.Contains(omit, name) {
			continue
		}
		data, err := fs.ReadFile(migrations, name)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = &fstest.MapFile{Data: data}
	}
	return files
}

func TestJ13MigrationPreservesMessagesAndGuardsDown(t *testing.T) {
	const filename = "migrations/20261206121218_product_authorization_signals.sql"
	for _, product := range []bool{false, true} {
		t.Run(map[bool]string{false: "Development round trip", true: "Product history guard"}[product], func(t *testing.T) {
			db, err := openDatabase(t.Context(), filepath.Join(t.TempDir(), databaseName))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			old := migrationFiles(t, "migrations/20261217093853_device_reports.sql")
			delete(old, filename)
			if _, err = migrate(t.Context(), db, old); err != nil {
				t.Fatal(err)
			}
			seedMigrationHistory(t, db)
			if !product {
				migrationExec(t, db, `DELETE FROM product_authorization_mutations`)
				migrationExec(t, db, `DELETE FROM product_run_provenance`)
				migrationExec(t, db, `UPDATE run_groups SET execution_kind='DEVELOPMENT'`)
			}
			migrationExec(t, db, `INSERT INTO execution_events VALUES(2,'PUBLISHER_MESSAGE','g','d',NULL,NULL,3,'{"outcome":"SUCCESS","message":"Đã hoàn thành"}')`)
			migrationExec(t, db, `UPDATE event_stream_state SET last_committed_cursor=2`)
			before := migrationHistory(t, db)
			broken := migrationFiles(t, "migrations/20261217093853_device_reports.sql")
			text := strings.Replace(string(broken[filename].Data), "CREATE INDEX execution_events_node_attempt_id ON execution_events (node_attempt_id);", "SELECT nonexistent_column FROM execution_events;", 1)
			broken[filename] = &fstest.MapFile{Data: []byte(text)}
			if _, err = migrate(t.Context(), db, broken); err == nil {
				t.Fatal("failed rebuild committed")
			}
			if !reflect.DeepEqual(before, migrationHistory(t, db)) {
				t.Fatal("failed migration changed history")
			}
			if _, err = migrate(t.Context(), db, migrationFiles(t, "migrations/20261217093853_device_reports.sql")); err != nil {
				t.Fatal(err)
			}
			assertForeignKeys(t, db)
			if !reflect.DeepEqual(before, migrationHistory(t, db)) {
				t.Fatal("Up changed original rows/cursors")
			}
			if product {
				var phase string
				var reason sql.NullString
				if err = db.QueryRow(`SELECT authorization_state,renewal_reason FROM product_run_provenance`).Scan(&phase, &reason); err != nil || phase != "ENDED" || reason.Valid {
					t.Fatal("legacy permission default", phase, reason, err)
				}
			}
			source, _ := fs.Sub(migrationFiles(t, "migrations/20261217093853_device_reports.sql"), "migrations")
			provider, err := goose.NewProvider(goose.DialectSQLite3, db, source, goose.WithDisableGlobalRegistry(true))
			if err != nil {
				t.Fatal(err)
			}
			_, err = provider.Down(t.Context())
			if product != (err != nil) {
				t.Fatal("Down guard", err)
			}
			assertForeignKeys(t, db)
			if !reflect.DeepEqual(before, migrationHistory(t, db)) {
				t.Fatal("Down changed retained bytes")
			}
		})
	}
}

func TestPublisherMessageMigrationPreservationAndDowngrade(t *testing.T) {
	const filename = "migrations/20261206013159_publisher_messages.sql"
	publisherFiles := migrationFiles(t, "migrations/20261217093853_device_reports.sql")
	delete(publisherFiles, "migrations/20261206121218_product_authorization_signals.sql")
	for _, hasMessage := range []bool{false, true} {
		t.Run(map[bool]string{false: "round trip", true: "retained message blocks down"}[hasMessage], func(t *testing.T) {
			db, err := openDatabase(t.Context(), filepath.Join(t.TempDir(), databaseName))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			old := migrationFiles(t, "migrations/20261217093853_device_reports.sql")
			delete(old, "migrations/20261206121218_product_authorization_signals.sql")
			delete(old, filename)
			if _, err := migrate(t.Context(), db, old); err != nil {
				t.Fatal(err)
			}
			seedMigrationHistory(t, db)
			before := migrationHistory(t, db)
			if _, err := migrate(t.Context(), db, publisherFiles); err != nil {
				t.Fatal(err)
			}
			assertForeignKeys(t, db)
			if !reflect.DeepEqual(before, migrationHistory(t, db)) {
				t.Fatal("Up rewrote existing data")
			}
			if hasMessage {
				migrationExec(t, db, `INSERT INTO execution_events VALUES(2,'PUBLISHER_MESSAGE','g','d',NULL,NULL,3,'{"outcome":"SUCCESS","message":"public text"}')`)
				migrationExec(t, db, `UPDATE event_stream_state SET last_committed_cursor=2 WHERE id=1`)
			}
			before = migrationHistory(t, db)
			source, err := fs.Sub(publisherFiles, "migrations")
			if err != nil {
				t.Fatal(err)
			}
			provider, err := goose.NewProvider(goose.DialectSQLite3, db, source, goose.WithDisableGlobalRegistry(true))
			if err != nil {
				t.Fatal(err)
			}
			_, err = provider.Down(t.Context())
			if hasMessage != (err != nil) {
				t.Fatal("downgrade guard", err)
			}
			assertForeignKeys(t, db)
			if !reflect.DeepEqual(before, migrationHistory(t, db)) {
				t.Fatal("Down changed retained data")
			}
			var index int
			if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM sqlite_schema WHERE name='execution_events_node_attempt_id'`).Scan(&index); err != nil || index != 1 {
				t.Fatal("attempt index lost", err)
			}
			if !hasMessage {
				if _, err := migrate(t.Context(), db, publisherFiles); err != nil {
					t.Fatal("reapply", err)
				}
			}
		})
	}
}

func oldMigrationStore(t *testing.T) (*sql.DB, fstest.MapFS) {
	t.Helper()
	db, err := openDatabase(t.Context(), filepath.Join(t.TempDir(), databaseName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	files := migrationFiles(t)
	for name := range files {
		if name >= "migrations/"+repeatedNodeVisitsMigration {
			delete(files, name)
		}
	}
	if _, err := migrate(t.Context(), db, files); err != nil {
		t.Fatal(err)
	}
	return db, files
}

func migrationExec(t *testing.T, db *sql.DB, statement string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), statement); err != nil {
		t.Fatal(err)
	}
}

func assertForeignKeys(t *testing.T, db *sql.DB) {
	t.Helper()
	var enabled, violations int
	if err := db.QueryRowContext(t.Context(), "PRAGMA foreign_keys").Scan(&enabled); err != nil || enabled != 1 {
		t.Fatalf("foreign keys=%d: %v", enabled, err)
	}
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM pragma_foreign_key_check").Scan(&violations); err != nil || violations != 0 {
		t.Fatalf("foreign key violations=%d: %v", violations, err)
	}
}

func seedMigrationHistory(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, statement := range []string{
		`INSERT INTO run_groups(id,request_id,status,created_at,execution_kind) VALUES ('g','request','RUNNING',1,'PRODUCT')`,
		`INSERT INTO device_executions(id,run_group_id,adb_serial,admission_ordinal,status,next_node_id,created_at,started_at,finished_at,terminal_error_json) VALUES ('d','g','device',0,'RUNNING','switch',1,1,NULL,NULL)`,
		`INSERT INTO node_attempts VALUES ('a','d',1,'tap',1,'SUCCEEDED',1,2,'{"value":"preserve bytes"}',NULL)`,
		`INSERT INTO execution_events VALUES (1,'NODE_ATTEMPT_STATE_CHANGED','g','d','a','tap',2,'{"status":"SUCCEEDED"}')`,
		`UPDATE event_stream_state SET last_committed_cursor=1 WHERE id=1`,
		`INSERT INTO artifacts VALUES ('image','a','image.png','image/png',100,10,10,'digest',2)`,
		`INSERT INTO product_run_provenance(run_group_id,product_id,release_id,release_version,package_hash,runtime_ir_hash,package_root_hash,runtime_session_id,lease_family_id,lease_sequence,refresh_after,expires_at) VALUES ('g','product','release','1.0.0','package','ir','root','session','family',1,10,20)`,
		`INSERT INTO product_authorization_mutations VALUES ('mutation','RENEW','g','session','family','lease',2,'digest',1)`,
	} {
		migrationExec(t, db, statement)
	}
}

// Compare original columns across historical migrations; J13 projection defaults are checked separately.
func migrationHistory(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	result := map[string]string{}
	for _, table := range []string{"run_groups", "device_executions", "node_attempts", "execution_events", "event_stream_state", "artifacts", "product_run_provenance", "product_authorization_mutations"} {
		columnsToRead := "*"
		if table == "run_groups" {
			columnsToRead = "id,request_id,status,created_at,finished_at,execution_kind"
		}
		if table == "device_executions" {
			columnsToRead = "id,run_group_id,adb_serial,admission_ordinal,status,next_node_id,created_at,started_at,finished_at,terminal_error_json"
		}
		if table == "product_run_provenance" {
			columnsToRead = "run_group_id,product_id,release_id,release_version,package_hash,runtime_ir_hash,package_root_hash,runtime_session_id,lease_family_id,lease_sequence,refresh_after,expires_at"
		}
		rows, err := db.QueryContext(t.Context(), "SELECT "+columnsToRead+" FROM "+table+" ORDER BY 1")
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			rows.Close()
			t.Fatal(err)
		}
		var data [][]any
		for rows.Next() {
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err := rows.Scan(pointers...); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			data = append(data, values)
		}
		err = errors.Join(rows.Err(), rows.Close())
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		result[table] = string(raw)
	}
	return result
}

func TestRepeatedVisitMigrationPreservesHistory(t *testing.T) {
	db, _ := oldMigrationStore(t)
	seedMigrationHistory(t, db)
	before := migrationHistory(t, db)
	report, err := migrate(t.Context(), db, migrations)
	if err != nil || len(report.Applied) == 0 || report.Applied[0].Filename != repeatedNodeVisitsMigration {
		t.Fatalf("upgrade: %+v %v", report, err)
	}
	if after := migrationHistory(t, db); !reflect.DeepEqual(before, after) {
		t.Fatalf("history changed: before=%v after=%v", before, after)
	}
	assertForeignKeys(t, db)
	second, err := migrate(t.Context(), db, migrations)
	if err != nil || len(second.Applied) != 0 || second.Version != report.Version {
		t.Fatalf("reopen: %+v %v", second, err)
	}
	migrationExec(t, db, `INSERT INTO node_attempts VALUES ('second','d',2,'tap',1,'SUCCEEDED',3,4,'{}',NULL)`)
	for _, statement := range []string{
		`DELETE FROM node_attempts WHERE id='a'`,
		`INSERT INTO node_attempts VALUES ('a','d',3,'different',1,'SUCCEEDED',3,4,'{}',NULL)`,
		`INSERT INTO node_attempts VALUES ('duplicate-sequence','d',2,'different',1,'SUCCEEDED',3,4,'{}',NULL)`,
		`INSERT INTO node_attempts VALUES ('missing-parent','missing',1,'tap',1,'RUNNING',3,NULL,NULL,NULL)`,
		`INSERT INTO node_attempts VALUES ('invalid-time','d',3,'tap',1,'SUCCEEDED',4,3,'{}',NULL)`,
		`INSERT INTO node_attempts VALUES ('invalid-json','d',3,'tap',1,'SUCCEEDED',3,4,'[]',NULL)`,
		`INSERT INTO node_attempts VALUES ('invalid-status','d',3,'tap',1,'UNKNOWN',3,4,NULL,NULL)`,
		`INSERT INTO node_attempts VALUES ('invalid-type','d','not-an-integer','tap',1,'RUNNING',3,NULL,NULL,NULL)`,
	} {
		if _, err := db.ExecContext(t.Context(), statement); err == nil {
			t.Fatalf("surviving constraint accepted %s", statement)
		}
	}
	migrationExec(t, db, `INSERT INTO node_attempts VALUES ('running','d',3,'tap',1,'RUNNING',3,NULL,NULL,NULL)`)
	if _, err := db.ExecContext(t.Context(), `INSERT INTO node_attempts VALUES ('also-running','d',4,'switch',1,'RUNNING',4,NULL,NULL,NULL)`); err == nil {
		t.Fatal("two running attempts accepted")
	}
	// The existing device/sequence index still serves latest-state reads.
	rows, err := db.QueryContext(t.Context(), `EXPLAIN QUERY PLAN SELECT max(sequence) FROM node_attempts WHERE device_execution_id='d'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var indexed bool
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		indexed = indexed || strings.Contains(strings.ToUpper(detail), "INDEX")
	}
	if err := rows.Err(); err != nil || !indexed {
		t.Fatalf("latest sequence lookup lost index: %v", err)
	}
}

func TestRepeatedVisitMigrationRollback(t *testing.T) {
	for _, fault := range []string{"copy", "foreign key assertion"} {
		t.Run(fault, func(t *testing.T) {
			db, _ := oldMigrationStore(t)
			seedMigrationHistory(t, db)
			before := migrationHistory(t, db)
			files := migrationFiles(t)
			file := files["migrations/"+repeatedNodeVisitsMigration]
			sql := string(file.Data)
			if fault == "copy" {
				sql = strings.Replace(sql, "SELECT id, device_execution_id, sequence", "SELECT id, device_execution_id, 0", 1)
			} else {
				sql = strings.Replace(sql, "CREATE TEMP TABLE node_visits_fk_guard", `INSERT INTO artifacts VALUES ('broken','missing','x','image/png',1,1,1,'x',1);`+"\nCREATE TEMP TABLE node_visits_fk_guard", 1)
			}
			file.Data = []byte(sql)
			if _, err := migrate(t.Context(), db, files); err == nil {
				t.Fatal("faulty rebuild succeeded")
			}
			if after := migrationHistory(t, db); !reflect.DeepEqual(before, after) {
				t.Fatal("failed rebuild changed history")
			}
			assertForeignKeys(t, db)
			// Original tuple uniqueness and ledger survived; a real retry upgrades once.
			if _, err := db.ExecContext(t.Context(), `INSERT INTO node_attempts VALUES ('second','d',2,'tap',1,'SUCCEEDED',3,4,'{}',NULL)`); err == nil {
				t.Fatal("failed rebuild changed original uniqueness")
			}
			if report, err := migrate(t.Context(), db, migrations); err != nil || len(report.Applied) == 0 || report.Applied[0].Filename != repeatedNodeVisitsMigration {
				t.Fatalf("failed rebuild changed version: %+v %v", report, err)
			}
		})
	}
}

func TestRebuildRestoresForeignKeysAfterCancellationAndFailsClosed(t *testing.T) {
	for _, closeDB := range []bool{false, true} {
		t.Run(map[bool]string{false: "cancel", true: "restore failure"}[closeDB], func(t *testing.T) {
			db, _ := oldMigrationStore(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			_, err := rebuildMigration(ctx, db, func() (*goose.MigrationResult, error) {
				cancel()
				if closeDB {
					return nil, db.Close()
				}
				return nil, ctx.Err()
			})
			if err == nil {
				t.Fatal("failed rebuild returned success")
			}
			if closeDB {
				if db.PingContext(t.Context()) == nil {
					t.Fatal("unsafe connection exposed")
				}
			} else {
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				assertForeignKeys(t, db)
			}
		})
	}
}

func TestRepeatedVisitMigrationOrderingAndGuardedDown(t *testing.T) {
	db, _ := oldMigrationStore(t)
	files := migrationFiles(t)
	files["migrations/20261129114433_verify_enforcement.sql"] = &fstest.MapFile{Data: []byte(`-- +goose Up
CREATE TABLE fk_test (enabled INTEGER CHECK (enabled=1));
INSERT INTO fk_test SELECT foreign_keys FROM pragma_foreign_keys;
-- +goose Down
DROP TABLE fk_test;
`)}
	report, err := migrate(t.Context(), db, files)
	if err != nil || len(report.Applied) < 2 || report.Applied[0].Filename != repeatedNodeVisitsMigration || report.Applied[1].Version != 20261129114433 {
		t.Fatalf("ordered migrations: %+v %v", report, err)
	}
	assertForeignKeys(t, db)
	source, err := fs.Sub(files, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, source, goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.DownTo(t.Context(), 20261129114433); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Down(t.Context()); err != nil { // Test-only enforcement migration.
		t.Fatal(err)
	}
	seedMigrationHistory(t, db)
	before := migrationHistory(t, db)
	if _, err := provider.Down(t.Context()); err == nil {
		t.Fatal("populated downgrade accepted")
	}
	if after := migrationHistory(t, db); !reflect.DeepEqual(before, after) {
		t.Fatal("refused downgrade changed data")
	}
	for _, table := range []string{"artifacts", "execution_events", "node_attempts"} {
		migrationExec(t, db, "DELETE FROM "+table)
	}
	if _, err := provider.Down(t.Context()); err != nil {
		t.Fatal("empty downgrade failed", err)
	}
	migrationExec(t, db, `INSERT INTO node_attempts VALUES ('a','d',1,'tap',1,'SUCCEEDED',1,2,'{}',NULL)`)
	if _, err := db.ExecContext(t.Context(), `INSERT INTO node_attempts VALUES ('second','d',2,'tap',1,'SUCCEEDED',3,4,'{}',NULL)`); err == nil {
		t.Fatal("downgrade did not restore uniqueness")
	}
	assertForeignKeys(t, db)
}

func TestAttemptRetentionIndexMigrationPreservesHistoryAndDown(t *testing.T) {
	db, err := openDatabase(t.Context(), filepath.Join(t.TempDir(), databaseName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	files := migrationFiles(t)
	for name := range files {
		if name > "migrations/20261129192317_execution_attempt_retention.sql" {
			delete(files, name)
		}
	}
	target := migrationFiles(t)
	for name := range target {
		if name > "migrations/20261129192317_execution_attempt_retention.sql" {
			delete(target, name)
		}
	}
	delete(files, "migrations/20261129192317_execution_attempt_retention.sql")
	if _, err := migrate(t.Context(), db, files); err != nil {
		t.Fatal(err)
	}
	seedMigrationHistory(t, db)
	before := migrationHistory(t, db)
	report, err := migrate(t.Context(), db, target)
	if err != nil || len(report.Applied) != 1 || report.Applied[0].Version != 20261129192317 {
		t.Fatal(report, err)
	}
	if !reflect.DeepEqual(before, migrationHistory(t, db)) {
		t.Fatal("index migration changed data")
	}
	assertForeignKeys(t, db)
	source, err := fs.Sub(target, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, source, goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Down(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, migrationHistory(t, db)) {
		t.Fatal("index down changed data")
	}
	var indexes int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM sqlite_schema WHERE name='execution_events_node_attempt_id'").Scan(&indexes); err != nil || indexes != 0 {
		t.Fatal(indexes, err)
	}
	// A failed index migration must roll back its ledger and schema together.
	faulty := migrationFiles(t)
	for name := range faulty {
		if name > "migrations/20261129192317_execution_attempt_retention.sql" {
			delete(faulty, name)
		}
	}
	faulty["migrations/20261129192317_execution_attempt_retention.sql"].Data = []byte("-- +goose Up\nCREATE INDEX execution_events_node_attempt_id ON execution_events(node_attempt_id);\nINVALID SQL;\n")
	if _, err := migrate(t.Context(), db, faulty); err == nil {
		t.Fatal("failed index migration succeeded")
	}
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM sqlite_schema WHERE name='execution_events_node_attempt_id'").Scan(&indexes); err != nil || indexes != 0 {
		t.Fatal("failed migration leaked index", indexes, err)
	}
	if !reflect.DeepEqual(before, migrationHistory(t, db)) {
		t.Fatal("failed index migration changed history")
	}
	if report, err := migrate(t.Context(), db, target); err != nil || len(report.Applied) != 1 {
		t.Fatal("migration retry", report, err)
	}
}

func TestArtifactRetentionIndexMigrationPreservesRowsAndDown(t *testing.T) {
	db, err := openDatabase(t.Context(), filepath.Join(t.TempDir(), databaseName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	target := migrationFiles(t)
	for name := range target {
		if name > "migrations/20261129194743_artifact_retention.sql" {
			delete(target, name)
		}
	}
	files := migrationFiles(t)
	for name := range files {
		if name >= "migrations/20261129194743_artifact_retention.sql" {
			delete(files, name)
		}
	}
	if _, err := migrate(t.Context(), db, files); err != nil {
		t.Fatal(err)
	}
	seedMigrationHistory(t, db)
	before := migrationHistory(t, db)
	report, err := migrate(t.Context(), db, target)
	if err != nil || len(report.Applied) != 1 || report.Applied[0].Version != 20261129194743 {
		t.Fatal(report, err)
	}
	if !reflect.DeepEqual(before, migrationHistory(t, db)) {
		t.Fatal("artifact index migration changed retained rows")
	}
	assertForeignKeys(t, db)
	rows, err := db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN SELECT id FROM artifacts WHERE (created_at,id)>(0,'') ORDER BY created_at,id LIMIT 16")
	if err != nil {
		t.Fatal(err)
	}
	var indexed bool
	for rows.Next() {
		var a, b, c int
		var detail string
		if err := rows.Scan(&a, &b, &c, &detail); err != nil {
			t.Fatal(err)
		}
		indexed = indexed || strings.Contains(detail, "artifacts_created_at_id")
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || !indexed {
		t.Fatal("artifact eviction lost index", err)
	}
	source, err := fs.Sub(target, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, source, goose.WithDisableGlobalRegistry(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Down(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, migrationHistory(t, db)) {
		t.Fatal("artifact index Down discarded data")
	}
}

func TestDeviceReportsMigrationAndGuardedDown(t *testing.T) {
	const filename = "migrations/20261217093853_device_reports.sql"
	for _, mode := range []string{"empty", "schema only", "saved report"} {
		t.Run(mode, func(t *testing.T) {
			db, err := openDatabase(t.Context(), filepath.Join(t.TempDir(), databaseName))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			old := migrationFiles(t, filename)
			if _, err := migrate(t.Context(), db, old); err != nil {
				t.Fatal(err)
			}
			seedMigrationHistory(t, db)
			before := migrationHistory(t, db)
			broken := migrationFiles(t)
			broken[filename].Data = []byte(strings.Replace(string(broken[filename].Data), "-- +goose Down", "SELECT nonexistent_column FROM run_groups;\n-- +goose Down", 1))
			if _, err := migrate(t.Context(), db, broken); err == nil {
				t.Fatal("failed Up committed")
			}
			var columns int
			if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('run_groups') WHERE name='report_schema_json'`).Scan(&columns); err != nil || columns != 0 {
				t.Fatal("partial migration", columns, err)
			}
			result, err := migrate(t.Context(), db, migrations)
			if err != nil || len(result.Applied) != 1 || result.Version != deviceReportsVersion {
				t.Fatal(result, err)
			}
			if !reflect.DeepEqual(before, migrationHistory(t, db)) {
				t.Fatal("Up changed history")
			}
			var schema, values sql.NullString
			var sequence, updated sql.NullInt64
			if err := db.QueryRow(`SELECT g.report_schema_json,d.report_values_json,d.report_sequence,d.report_updated_at FROM run_groups g JOIN device_executions d ON d.run_group_id=g.id`).Scan(&schema, &values, &sequence, &updated); err != nil || schema.Valid || values.Valid || sequence.Valid || updated.Valid {
				t.Fatal("NULL defaults", err)
			}
			if _, err := db.Exec(`UPDATE device_executions SET report_sequence=1 WHERE id='d'`); err == nil {
				t.Fatal("partial tuple accepted")
			}
			if mode != "empty" {
				migrationExec(t, db, `UPDATE run_groups SET report_schema_json='[{"name":"Result","type":"string"}]' WHERE id='g'`)
			}
			if mode == "saved report" {
				migrationExec(t, db, `UPDATE device_executions SET report_values_json='{"Result":"PRIVATE"}',report_sequence=1,report_updated_at=3 WHERE id='d'`)
			}
			source, err := fs.Sub(migrations, "migrations")
			if err != nil {
				t.Fatal(err)
			}
			provider, err := goose.NewProvider(goose.DialectSQLite3, db, source, goose.WithDisableGlobalRegistry(true))
			if err != nil {
				t.Fatal(err)
			}
			_, err = provider.Down(t.Context())
			if (err != nil) != (mode != "empty") {
				t.Fatal("Down guard", mode, err)
			}
			version, err := provider.GetDBVersion(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if (version == deviceReportsVersion) != (mode != "empty") {
				t.Fatal("Down ledger", version)
			}
			if !reflect.DeepEqual(before, migrationHistory(t, db)) {
				t.Fatal("Down changed history")
			}
			assertForeignKeys(t, db)
			if mode != "empty" {
				if err := verifySchema(t.Context(), db, version); err != nil {
					t.Fatal(err)
				}
			} else if _, err := migrate(t.Context(), db, migrations); err != nil {
				t.Fatal(err)
			}
		})
	}
}
