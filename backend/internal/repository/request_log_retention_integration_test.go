//go:build integration

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRequestLogRetention_PartitionBoundaryKeepsRecentRows(t *testing.T) {
	ctx := context.Background()
	tx := testTx(t)
	// Temporary tables shadow the real schema and disappear on rollback.
	_, err := tx.ExecContext(ctx, `
		CREATE TEMP TABLE usage_logs (id bigint, created_at timestamptz, group_id bigint, request_type smallint) PARTITION BY RANGE (created_at);
		CREATE TEMP TABLE retention_july PARTITION OF usage_logs FOR VALUES FROM ('2026-07-01') TO ('2026-08-01');
		CREATE TEMP TABLE retention_august PARTITION OF usage_logs FOR VALUES FROM ('2026-08-01') TO ('2026-09-01');
		INSERT INTO usage_logs VALUES
			(1, '2026-07-17 23:59:59+00'),
			(2, '2026-07-18 00:00:00+00'),
			(3, '2026-08-01 00:00:00+00');
	`)
	require.NoError(t, err)
	var collidingCTIDs bool
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT a.ctid = b.ctid FROM usage_logs a, usage_logs b WHERE a.id = 1 AND b.id = 3`).Scan(&collidingCTIDs))
	require.True(t, collidingCTIDs, "fixture must exercise identical row locations in different partitions")
	repo := newDashboardAggregationRepositoryWithSQL(tx)
	cutoff := time.Date(2026, 7, 18, 0, 0, 0, 0, time.UTC)
	for range 2 {
		require.NoError(t, repo.cleanupUsageLogsBatches(ctx, cutoff))
		rows, err := tx.QueryContext(ctx, `SELECT id FROM usage_logs ORDER BY id`)
		require.NoError(t, err)
		var ids []int64
		for rows.Next() {
			var id int64
			require.NoError(t, rows.Scan(&id))
			ids = append(ids, id)
		}
		require.NoError(t, rows.Err())
		require.NoError(t, rows.Close())
		require.Equal(t, []int64{2, 3}, ids)
	}
}

func TestRequestLogRetention_ShortCurrentReaderAllowsWholePartitionDrop(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	useGroupUsageRepositoryTestTimezone(t, "UTC")
	now := time.Now().UTC()
	for _, tc := range []struct {
		name        string
		at          time.Time
		count       int
		wantArchive bool
	}{
		{"expired_month", truncateToMonthUTC(now).AddDate(0, -3, 0), 110000, false},
		// Same old-looking name, but the real bound reaches the activity window.
		{"recent_bound", now.Truncate(24*time.Hour).AddDate(0, 0, -10), 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := createGroupUsageRollupTriggerTestSchema(t, ctx, true)
			db := openGroupUsageRollupSchemaDB(t, schema, "UTC")
			name := "usage_logs_" + truncateToMonthUTC(now).AddDate(0, -3, 0).Format("200601")
			end := tc.at.AddDate(0, 1, 0)
			if tc.wantArchive {
				end = tc.at.AddDate(0, 0, 1)
			}
			execGroupUsageRollupSQL(t, ctx, db, fmt.Sprintf(`CREATE TABLE %s PARTITION OF usage_logs
				FOR VALUES FROM ('%s') TO ('%s'); INSERT INTO groups(id) VALUES(10);INSERT INTO users(id) VALUES(1)`,
				name, tc.at.Format(time.RFC3339), end.Format(time.RFC3339)))
			_, err := db.ExecContext(ctx, `INSERT INTO usage_logs(id,user_id,group_id,actual_cost,created_at)
				SELECT i,1,10,0,$1 FROM generate_series(1,$2::integer) i`, tc.at, tc.count)
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, "INSERT INTO usage_logs(id,user_id,group_id,actual_cost,created_at) VALUES (0,1,10,0,$1)", now)
			require.NoError(t, err)
			var partitionOID int64
			var outsideWindow bool
			require.NoError(t, db.QueryRowContext(ctx, usageLogsPartitionHorizonSQL, name, now.AddDate(0, 0, -7)).Scan(&partitionOID, &outsideWindow))
			require.Equal(t, !tc.wantArchive, outsideWindow, "classify using the actual partition bound")
			reader, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
			require.NoError(t, err)
			defer func() { _ = reader.Rollback() }()
			var id int
			require.NoError(t, reader.QueryRowContext(ctx, "SELECT id FROM usage_logs WHERE created_at=$1 AND id=0", now).Scan(&id))
			readerDone := make(chan error, 1)
			timer := time.AfterFunc(1600*time.Millisecond, func() { readerDone <- reader.Commit() })
			defer timer.Stop()
			started := time.Now()
			repo := newDashboardAggregationRepositoryWithSQL(db)
			require.NoError(t, repo.CleanupUsageLogs(ctx, now.AddDate(0, 0, -7)))
			require.NoError(t, <-readerDone)
			var dropped bool
			require.NoError(t, db.QueryRowContext(ctx, "SELECT to_regclass($1) IS NULL", name).Scan(&dropped))
			require.True(t, dropped, "short reader must not force row-by-row deletion")
			var archived bool
			require.NoError(t, db.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM channel_monitor_v2_archived_activity WHERE group_id=10 AND first_request_at=$1)", tc.at).Scan(&archived))
			require.Equal(t, tc.wantArchive, archived)
			t.Logf("dropped %d-row leaf with a 1.6 s reader in %v; archived=%v", tc.count, time.Since(started), archived)
		})
	}
}

func TestRequestLogRetention_RoutedWriterSurvivesArchiveContention(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	useGroupUsageRepositoryTestTimezone(t, "UTC")
	schema := createGroupUsageRollupTriggerTestSchema(t, ctx, true)
	db := openGroupUsageRollupSchemaDB(t, schema, "UTC")
	now := time.Now().UTC()
	at := now.Truncate(24*time.Hour).AddDate(0, 0, -10)
	leaf := "usage_logs_" + truncateToMonthUTC(now).AddDate(0, -3, 0).Format("200601")
	execGroupUsageRollupSQL(t, ctx, db, fmt.Sprintf(`CREATE TABLE %s PARTITION OF usage_logs
		FOR VALUES FROM ('%s') TO ('%s'); INSERT INTO users(id) VALUES(1); INSERT INTO groups(id) VALUES(10),(11);`,
		leaf, at.Format(time.DateOnly), at.AddDate(0, 0, 1).Format(time.DateOnly)))
	_, err := db.ExecContext(ctx, `INSERT INTO usage_logs(id,user_id,group_id,actual_cost,created_at) VALUES(1,1,10,0,$1)`, at)
	require.NoError(t, err)
	block, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = block.Rollback() }()
	_, err = block.ExecContext(ctx, "LOCK TABLE channel_monitor_v2_archived_activity IN SHARE MODE")
	require.NoError(t, err)
	repo := newDashboardAggregationRepositoryWithSQL(db)
	cutoff := now.AddDate(0, 0, -7)
	first := make(chan error, 1)
	go func() { first <- repo.CleanupUsageLogs(ctx, cutoff) }()
	waitForBlockedGroupUsageRollupStatement(t, ctx, "INSERT INTO channel_monitor_v2_archived_activity AS h")
	// The parent is already open for this writer, which is waiting on the
	// retiring leaf. Waiting in PostgreSQL for the parent here would deadlock.
	written := make(chan error, 1)
	go func() {
		_, err := db.ExecContext(ctx, `/* late-retention-writer */ INSERT INTO usage_logs(id,user_id,group_id,actual_cost,created_at)
			VALUES(2,1,11,0,$1)`, at)
		written <- err
	}()
	waitForBlockedGroupUsageRollupStatement(t, ctx, "late-retention-writer")
	require.NoError(t, block.Commit())
	require.NoError(t, <-written)
	require.NoError(t, <-first)
	// If the writer committed after the batch snapshot the next cleanup
	// archives it. Either way both groups keep their original evidence.
	require.NoError(t, repo.CleanupUsageLogs(ctx, cutoff))
	var archived int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM channel_monitor_v2_archived_activity WHERE first_request_at=$1 AND group_id IN (10,11)", at).Scan(&archived))
	require.Equal(t, 2, archived)
	var dropped bool
	require.NoError(t, db.QueryRowContext(ctx, "SELECT to_regclass($1) IS NULL", leaf).Scan(&dropped))
	require.True(t, dropped)
}

func TestRequestLogRetention_OldNameWithCrossingBoundKeepsRawRows(t *testing.T) {
	ctx := t.Context()
	useGroupUsageRepositoryTestTimezone(t, "UTC")
	schema := createGroupUsageRollupTriggerTestSchema(t, ctx, true)
	db := openGroupUsageRollupSchemaDB(t, schema, "UTC")
	now := time.Now().UTC()
	cutoff := now.Truncate(24*time.Hour).AddDate(0, 0, -7)
	name := "usage_logs_" + truncateToMonthUTC(now).AddDate(0, -3, 0).Format("200601")
	execGroupUsageRollupSQL(t, ctx, db, fmt.Sprintf(`CREATE TABLE %s PARTITION OF usage_logs
		FOR VALUES FROM ('%s') TO ('%s'); INSERT INTO users(id) VALUES (1); INSERT INTO groups(id) VALUES (10),(11)`,
		name, cutoff.AddDate(0, 0, -1).Format(time.DateOnly), cutoff.AddDate(0, 0, 1).Format(time.DateOnly)))
	early := cutoff.Add(-time.Hour)
	_, err := db.ExecContext(ctx, `INSERT INTO usage_logs(id,user_id,group_id,actual_cost,created_at)
		VALUES (1,1,10,0,$1),(2,1,11,0,$2)`, early, cutoff)
	require.NoError(t, err)
	// A previously shorter retention period may already have advanced the
	// durable floor. Today's cleanup must still honor its own cutoff.
	require.NoError(t, expireGroupUsageRollupsBefore(ctx, db, now))
	repo := newDashboardAggregationRepositoryWithSQL(db)
	require.NoError(t, repo.CleanupUsageLogs(ctx, cutoff))
	var id, remaining int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT min(id),count(*) FROM "+name).Scan(&id, &remaining))
	require.Equal(t, 1, remaining)
	require.Equal(t, 2, id)
	var archived int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM channel_monitor_v2_archived_activity WHERE group_id=10 AND first_request_at=$1", early).Scan(&archived))
	require.Equal(t, 1, archived)
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM channel_monitor_v2_archived_activity WHERE group_id=11").Scan(&archived))
	require.Zero(t, archived)
}
