package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Process errors in chronological batches so a later terminal error remains
// visible until its earlier attempts have been checked. Selection, deletion
// and the activity upsert share one statement snapshot per batch.
func (r *opsRepository) CleanupErrorLogs(ctx context.Context, cutoff time.Time, batchSize int) (int64, error) {
	if batchSize <= 0 {
		return 0, fmt.Errorf("error log retention batch size must be positive")
	}
	args := []any{"-infinity", int64(0), batchSize}
	filter := "created_at < $4"
	var snapshotBoot time.Time
	if cutoff.IsZero() {
		// Sequence assignment and commit need not happen in the same order.
		// The ID bound alone would include late commits with low IDs. Capture
		// visibility once, then return the connection to the pool after every
		// statement. A fresh backdated error also waits for the next pass.
		var maxID int64
		var snapshot string
		if err := r.db.QueryRowContext(ctx, `SELECT COALESCE(max(id),0),pg_current_snapshot()::text,pg_postmaster_start_time() FROM ops_error_logs`).Scan(&maxID, &snapshot, &snapshotBoot); err != nil {
			return 0, err
		}
		// On a different server start, stored xids may belong to another
		// cluster's logical backup. Such rows were already historical on
		// this server; normal and imported concurrent inserts carry its stamp.
		// A reconnect to a restarted server ends this pass at its last batch.
		filter = `id <= $4 AND pg_postmaster_start_time()=$6
			AND (retention_insert_boot <> $6 OR pg_visible_in_snapshot(retention_insert_xid,$5::pg_snapshot))`
		args = append(args, maxID, snapshot, snapshotBoot)
	} else {
		args = append(args, cutoff)
	}
	query := `WITH victims AS MATERIALIZED (
		SELECT id,created_at FROM ops_error_logs
		WHERE (created_at,id) > ($1::timestamptz,$2::bigint) AND ` + filter + `
		ORDER BY created_at,id LIMIT $3
	), removed AS (
		DELETE FROM ops_error_logs WHERE id IN (SELECT id FROM victims)
		RETURNING id,created_at,group_id,api_key_id,request_id,client_request_id,request_type,is_count_tokens,status_code,error_type
	), archive AS (` + fmt.Sprintf(archiveMonitorActivitySQL, "removed current_error", channelMonitorV2FinalErrorSQL) + `)
	SELECT d.affected, edge.created_at, edge.id, pg_postmaster_start_time()
	FROM (SELECT count(*) AS affected FROM removed) d
	LEFT JOIN (SELECT created_at,id FROM victims ORDER BY created_at DESC,id DESC LIMIT 1) edge ON true`
	var total int64
	for {
		var affected int64
		var serverBoot time.Time
		var lastID sql.NullInt64
		var lastTime sql.NullTime
		if err := r.db.QueryRowContext(ctx, query, args...).Scan(&affected, &lastTime, &lastID, &serverBoot); err != nil {
			return total, err
		}
		if !snapshotBoot.IsZero() && !snapshotBoot.Equal(serverBoot) {
			return total, fmt.Errorf("error log retention snapshot expired after a database restart; retry the cleanup")
		}
		total += affected
		if !lastID.Valid {
			return total, nil
		}
		// Advance past selected IDs, even when another cleaner removed some.
		args[0], args[1] = lastTime.Time, lastID.Int64
	}
}
