//go:build integration

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func newOpsRetentionTestDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	schema := fmt.Sprintf("ops_zero_retention_%d", time.Now().UnixNano())
	_, err := integrationDB.ExecContext(ctx, "CREATE SCHEMA "+pq.QuoteIdentifier(schema))
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = integrationDB.Exec("DROP SCHEMA " + pq.QuoteIdentifier(schema) + " CASCADE") })
	db := openGroupUsageRollupSchemaDB(t, schema, "UTC")
	_, err = db.ExecContext(ctx, "CREATE TABLE ops_error_logs (LIKE public.ops_error_logs INCLUDING DEFAULTS INCLUDING INDEXES)")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `ALTER TABLE ops_error_logs DROP COLUMN retention_insert_xid, DROP COLUMN retention_insert_boot`)
	require.NoError(t, err)
	insertStamp, err := migrations.FS.ReadFile("278_ops_error_log_insert_xid.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(insertStamp))
	require.NoError(t, err)
	migration, err := migrations.FS.ReadFile("276_channel_monitor_v2_archived_activity.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(migration))
	require.NoError(t, err)

	return db
}

func TestOpsZeroRetentionPreservesConcurrentWriters(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := newOpsRetentionTestDB(t, ctx)

	const insert = `INSERT INTO ops_error_logs(group_id,created_at,client_request_id,error_phase,error_type,status_code)
		VALUES(1,$1,$2,'upstream','upstream_error',502)`
	pending, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = pending.Rollback() }()
	dayAgo := time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Hour).Add(time.Minute)
	// This low ID is still uncommitted when retention starts.
	// A data-only restore can supply the old source cluster's stamps and
	// sequence IDs. Its transaction still must be invisible to this pass.
	_, err = pending.ExecContext(ctx, `INSERT INTO ops_error_logs
		(group_id,created_at,client_request_id,error_phase,error_type,status_code,retention_insert_xid,retention_insert_boot)
		VALUES(1,$1,'pending','upstream','upstream_error',502,'8000000000','-infinity')`, dayAgo.Add(-time.Hour))
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, insert, dayAgo, "visible-at-start")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, insert, dayAgo.Add(time.Second), "second-batch")
	require.NoError(t, err)
	// Updating an existing error does not give it a new insertion identity.
	holdSecond, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = holdSecond.Rollback() }()
	_, err = holdSecond.ExecContext(ctx, "UPDATE ops_error_logs SET resolved=true WHERE client_request_id='second-batch'")
	require.NoError(t, err)
	var pinned int64
	require.NoError(t, pending.QueryRowContext(ctx, `SELECT id FROM ops_error_logs WHERE client_request_id='visible-at-start' FOR UPDATE`).Scan(&pinned))
	var blockerPID int
	require.NoError(t, pending.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&blockerPID))
	var schema string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT current_schema()").Scan(&schema))
	one := openGroupUsageRollupSchemaDB(t, schema, "UTC")
	one.SetMaxOpenConns(1)
	done := startZeroRetention(ctx, one)
	waitForOpsRetentionToBlock(t, ctx, blockerPID)

	// Real batch ingestion, with the same deadline as the log worker. The
	// backdated row must survive even though it sorts before the victim.
	writer, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	group := int64(1)
	queued := one.Stats().WaitCount
	writeDone := make(chan opsCleanupResult, 1)
	go func() {
		n, e := (&opsRepository{db: one}).BatchInsertErrorLogs(writer, []*service.OpsInsertErrorLogInput{{
			GroupID: &group, ClientRequestID: "new-writer", ErrorPhase: "upstream", ErrorType: "upstream_error", Severity: "error",
			StatusCode: 502, CreatedAt: dayAgo.Add(-2 * time.Hour),
		}})
		writeDone <- opsCleanupResult{count: n, err: e}
	}()
	require.Eventually(t, func() bool { return one.Stats().WaitCount > queued }, time.Second, 5*time.Millisecond,
		"writer must be queued for the same pool connection as cleanup")
	require.NoError(t, pending.Commit())
	written := <-writeDone
	require.NoError(t, written.err, "writer must get the connection between batches, while the next row is still locked")
	require.EqualValues(t, 1, written.count)
	require.NoError(t, holdSecond.Commit())
	got := <-done
	require.NoError(t, got.err)
	require.EqualValues(t, 2, got.count)
	var remain []string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT array_agg(client_request_id ORDER BY client_request_id) FROM ops_error_logs`).Scan(pq.Array(&remain)))
	require.Equal(t, []string{"new-writer", "pending"}, remain)
	var archived time.Time
	require.NoError(t, db.QueryRowContext(ctx, `SELECT first_request_at FROM channel_monitor_v2_archived_activity WHERE group_id=1`).Scan(&archived))
	require.True(t, dayAgo.Equal(archived))

	// The next pass clears precisely the two records left above. A pool with
	// one connection must also be sufficient to process its own candidate set.
	n, err := (&opsRepository{db: one}).CleanupErrorLogs(ctx, time.Time{}, 1)
	require.NoError(t, err)
	require.EqualValues(t, 2, n)
}

type opsCleanupResult struct {
	count int64
	err   error
}

func startZeroRetention(ctx context.Context, db *sql.DB) <-chan opsCleanupResult {
	done := make(chan opsCleanupResult, 1)
	go func() {
		n, err := (&opsRepository{db: db}).CleanupErrorLogs(ctx, time.Time{}, 1)
		done <- opsCleanupResult{count: n, err: err}
	}()
	return done
}

func waitForOpsRetentionToBlock(t *testing.T, ctx context.Context, blockerPID int) {
	t.Helper()
	require.Eventually(t, func() bool {
		var blocked bool
		err := integrationDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`, blockerPID).Scan(&blocked)
		return err == nil && blocked
	}, 5*time.Second, 10*time.Millisecond, "cleanup should be waiting on the held row")
}

func TestOpsZeroRetentionResumesAfterCancellation(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	db := newOpsRetentionTestDB(t, ctx)
	_, err := db.ExecContext(ctx, `INSERT INTO ops_error_logs(group_id,created_at,client_request_id,error_phase,error_type,status_code)
		SELECT 1,now()-interval '4 hours'+i*interval '1 hour','error-'||i,'upstream','upstream_error',502 FROM generate_series(1,3) i`)
	require.NoError(t, err)
	hold, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = hold.Rollback() }()
	var blockerPID int
	require.NoError(t, hold.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM ops_error_logs WHERE client_request_id='error-2' FOR UPDATE`).Scan(&blockerPID))

	cleanupCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := startZeroRetention(cleanupCtx, db)
	waitForOpsRetentionToBlock(t, ctx, blockerPID)
	cancel()
	got := <-done
	require.Error(t, got.err)
	require.EqualValues(t, 1, got.count)
	require.NoError(t, hold.Rollback())
	n, err := (&opsRepository{db: db}).CleanupErrorLogs(ctx, time.Time{}, 1)
	require.NoError(t, err)
	require.EqualValues(t, 2, n)
	var buckets int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM channel_monitor_v2_archived_activity").Scan(&buckets))
	require.Equal(t, 3, buckets)
}

func TestOpsRetentionInsertXIDUpgrade(t *testing.T) {
	ctx := t.Context()
	tx := testTx(t)
	schema := pq.QuoteIdentifier(fmt.Sprintf("ops_insert_xid_upgrade_%d", time.Now().UnixNano()))
	_, err := tx.ExecContext(ctx, "CREATE SCHEMA "+schema+"; SET LOCAL search_path TO "+schema+
		"; CREATE TABLE ops_error_logs(id bigserial PRIMARY KEY); INSERT INTO ops_error_logs DEFAULT VALUES")
	require.NoError(t, err)
	var before, after int64
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT pg_relation_filenode('ops_error_logs'::regclass)::bigint").Scan(&before))
	migration, err := migrations.FS.ReadFile("278_ops_error_log_insert_xid.sql")
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, string(migration))
	require.NoError(t, err)
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT pg_relation_filenode('ops_error_logs'::regclass)::bigint").Scan(&after))
	require.Equal(t, before, after, "existing error logs must not be rewritten")
	var marker, top string
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT retention_insert_xid::text FROM ops_error_logs WHERE id=1").Scan(&marker))
	require.Equal(t, "0", marker)
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT pg_current_xact_id()::text").Scan(&top))
	_, err = tx.ExecContext(ctx, "SAVEPOINT test_subtransaction")
	require.NoError(t, err)
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO ops_error_logs DEFAULT VALUES RETURNING retention_insert_xid::text").Scan(&marker))
	require.Equal(t, top, marker, "snapshot membership must use the top-level transaction ID")
}

func TestOpsZeroRetentionAcceptsLogicalRestore(t *testing.T) {
	ctx := t.Context()
	db := newOpsRetentionTestDB(t, ctx)
	// A full logical restore loads table data before recreating triggers.
	// The source cluster's xid can be far ahead of the destination.
	_, err := db.ExecContext(ctx, `
		ALTER TABLE ops_error_logs DISABLE TRIGGER stamp_ops_error_insertion;
		INSERT INTO ops_error_logs(group_id,error_phase,error_type,status_code,retention_insert_xid,retention_insert_boot)
		VALUES (1,'upstream','upstream_error',502,'8000000000','2020-05-06T12:00:00Z');
		ALTER TABLE ops_error_logs ENABLE ALWAYS TRIGGER stamp_ops_error_insertion;`)
	require.NoError(t, err)
	n, err := (&opsRepository{db: db}).CleanupErrorLogs(ctx, time.Time{}, 5)
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
}
