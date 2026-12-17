package sqlitestore

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
	xerror "github.com/A2MaTex/a2matex-runtime/pkg/x-error"
)

//go:embed migrations/*.sql
var migrations embed.FS

const repeatedNodeVisitsMigration = "20261129114432_repeated_node_visits.sql"
const productAuthorizationSignalsVersion int64 = 20261206121218
const deviceReportsVersion int64 = 20261217093853

type AppliedMigration struct {
	Version  int64
	Filename string
	Duration time.Duration
}

type MigrationReport struct {
	Applied []AppliedMigration
	Version int64
}

// MigrateUp applies the embedded migrations to the local execution store.
func MigrateUp(ctx context.Context) (MigrationReport, error) {
	store := New()
	if err := store.Start(ctx); err != nil {
		return MigrationReport{}, err
	}
	return store.migrationReport, store.Shutdown(ctx)
}

func migrate(ctx context.Context, db *sql.DB, files fs.FS) (MigrationReport, error) {
	source, err := fs.Sub(files, "migrations")
	if err != nil {
		return MigrationReport{}, storeFailure("open_embedded_migrations", "open embedded execution migrations", err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, source, goose.WithDisableGlobalRegistry(true))
	if err != nil {
		return MigrationReport{}, storeFailure("initialize_migrations", "initialize execution migrations", err)
	}
	sources := provider.ListSources()
	versions := make([]int64, len(sources)+1)
	for index, source := range sources {
		versions[index+1] = source.Version
	}
	if err := checkHistory(ctx, db, versions); err != nil {
		return MigrationReport{}, err
	}
	status, err := provider.Status(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return MigrationReport{}, xerror.WithOperation("read_pending_migrations", ctx.Err())
		}
		return MigrationReport{}, storeFailure("read_pending_migrations", "read pending execution migrations", err)
	}
	results := make([]*goose.MigrationResult, 0, len(status))
	for _, migration := range status {
		if migration.State != goose.StatePending {
			continue
		}
		apply := func() (*goose.MigrationResult, error) { return provider.UpByOne(ctx) }
		var result *goose.MigrationResult
		if filepath.Base(migration.Source.Path) == repeatedNodeVisitsMigration {
			result, err = rebuildMigration(ctx, db, apply)
		} else {
			result, err = apply()
		}
		if err != nil {
			if ctx.Err() != nil {
				return MigrationReport{}, xerror.WithOperation("apply_migrations", ctx.Err())
			}
			return MigrationReport{}, storeFailure("apply_migrations", "apply execution database migrations", err)
		}
		results = append(results, result)
	}
	version, err := provider.GetDBVersion(ctx)
	if err != nil || version != versions[len(versions)-1] {
		return MigrationReport{}, storeFailure("verify_migration_version", "verify execution database migration version", err)
	}
	if err := verifySchema(ctx, db, version); err != nil {
		return MigrationReport{}, err
	}
	report := MigrationReport{Version: version, Applied: make([]AppliedMigration, 0, len(results))}
	for _, result := range results {
		report.Applied = append(report.Applied, AppliedMigration{Version: result.Source.Version,
			Filename: filepath.Base(result.Source.Path), Duration: result.Duration})
	}
	return report, nil
}

// rebuildMigration runs only at exclusive startup with one open/idle connection.
// Release each pooled operation before Goose acquires that same connection.
func rebuildMigration(ctx context.Context, db *sql.DB, apply func() (*goose.MigrationResult, error)) (result *goose.MigrationResult, err error) {
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), constants.StoreMigrationCleanupTimeout)
		defer cancel()
		if restoreErr := migrationForeignKeys(cleanup, db, true); restoreErr != nil {
			err = errors.Join(err, restoreErr, db.Close())
		}
	}()
	if err := migrationForeignKeys(ctx, db, false); err != nil {
		return nil, err
	}
	return apply()
}

func migrationForeignKeys(ctx context.Context, db *sql.DB, enabled bool) error {
	statement, expected := "PRAGMA foreign_keys=OFF", 0
	if enabled {
		statement, expected = "PRAGMA foreign_keys=ON", 1
	}
	if _, err := db.ExecContext(ctx, statement); err != nil {
		return storeFailure("set_migration_foreign_keys", "set migration foreign-key enforcement", err)
	}
	var actual int
	if err := db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&actual); err != nil || actual != expected {
		return storeFailure("verify_migration_foreign_keys", "verify migration foreign-key enforcement", err)
	}
	return nil
}

func checkHistory(ctx context.Context, db *sql.DB, versions []int64) error {
	var exists bool
	const ledger = "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='goose_db_version')"
	if err := db.QueryRowContext(ctx, ledger).Scan(&exists); err != nil {
		return storeFailure("read_migration_ledger", "read execution database migration ledger", err)
	}
	if !exists {
		var populated bool
		const objects = "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name NOT LIKE 'sqlite_%')"
		if err := db.QueryRowContext(ctx, objects).Scan(&populated); err != nil || populated {
			return storeFailure("check_unversioned_database", "unversioned execution database is not empty", err)
		}
		return nil
	}
	rows, err := db.QueryContext(ctx, "SELECT version_id, is_applied FROM goose_db_version ORDER BY id")
	if err != nil {
		return storeFailure("read_applied_migrations", "read applied execution migrations", err)
	}
	defer rows.Close()
	index := 0
	for rows.Next() {
		var version int64
		var applied bool
		if err := rows.Scan(&version, &applied); err != nil {
			return storeFailure("decode_applied_migration", "decode applied execution migration", err)
		}
		if index >= len(versions) || version != versions[index] || !applied {
			return storeFailure("verify_migration_history", fmt.Sprintf("unsupported execution database migration history at version %d", version), nil)
		}
		index++
	}
	if err := rows.Err(); err != nil || index == 0 {
		return storeFailure("verify_migration_history", "verify applied execution migrations", err)
	}
	return nil
}

func verifySchema(ctx context.Context, db *sql.DB, version int64) error {
	const objects = `SELECT count(*) FROM sqlite_schema WHERE
		(type='table' AND name IN ('run_groups','device_executions','node_attempts','execution_events','event_stream_state','artifacts','product_authorization_mutations'))
		OR (type='index' AND name IN ('run_groups_one_active','node_attempts_one_running'))`
	var count int
	if err := db.QueryRowContext(ctx, objects).Scan(&count); err != nil || count != 9 {
		return storeFailure("verify_database_schema", "verify execution database schema", err)
	}
	var cursor, floor int64
	if err := db.QueryRowContext(ctx, "SELECT last_committed_cursor, replay_floor FROM event_stream_state WHERE id=1").
		Scan(&cursor, &floor); err != nil || floor < 0 || cursor < floor {
		return storeFailure("verify_event_stream_state", "verify execution database event stream state", err)
	}
	if version >= productAuthorizationSignalsVersion {
		var columns int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('product_run_provenance') WHERE name IN ('authorization_state','renewal_reason')`).Scan(&columns); err != nil || columns != 2 {
			return storeFailure("verify_product_authorization_schema", "verify safe authorization projection columns", err)
		}
		var eventShape bool
		if err := db.QueryRowContext(ctx, `SELECT instr(sql,'AUTHORIZATION_STATE_CHANGED')>0 AND instr(sql,'AUTHORIZATION_RENEWAL_REQUIRED')>0 AND instr(sql,'PUBLISHER_MESSAGE')>0 FROM sqlite_schema WHERE name='execution_events'`).Scan(&eventShape); err != nil || !eventShape {
			return storeFailure("verify_product_event_schema", "verify Product event union", err)
		}
	}
	if version >= deviceReportsVersion {
		var columns int
		const query = `SELECT
			(SELECT count(*) FROM pragma_table_info('run_groups') WHERE name='report_schema_json' AND type='TEXT') +
			(SELECT count(*) FROM pragma_table_info('device_executions') WHERE
				(name='report_values_json' AND type='TEXT') OR
				(name IN ('report_sequence','report_updated_at') AND type='INTEGER'))`
		if err := db.QueryRowContext(ctx, query).Scan(&columns); err != nil || columns != 4 {
			return storeFailure("verify_device_report_schema", "verify execution report columns", err)
		}
	}
	return nil
}
