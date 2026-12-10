package repository

import (
	"context"
	"fmt"
	"time"
)

// CleanupErrorLogs archives only terminal user errors. Use chronological batches
// so any later row used by the terminal-error predicate stays visible until all
// its earlier attempts have been removed. DELETE RETURNING and the archive
// share a statement snapshot, including the other errors in the current batch.
func (r *opsRepository) CleanupErrorLogs(ctx context.Context, cutoff time.Time, batchSize int) (int64, error) {
	if cutoff.IsZero() {
		tx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return 0, err
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, "LOCK TABLE ops_error_logs IN ACCESS EXCLUSIVE MODE"); err != nil {
			return 0, err
		}
		var count int64
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM ops_error_logs").Scan(&count); err != nil {
			return 0, err
		}
		if count > 0 {
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(archiveMonitorActivitySQL, "ops_error_logs current_error", channelMonitorV2FinalErrorSQL)); err != nil {
				return 0, err
			}
			if _, err := tx.ExecContext(ctx, "TRUNCATE TABLE ops_error_logs"); err != nil {
				return 0, err
			}
		}
		return count, tx.Commit()
	}
	if batchSize <= 0 {
		return 0, fmt.Errorf("error log retention batch size must be positive")
	}

	query := `WITH victims AS (
		SELECT id FROM ops_error_logs WHERE created_at < $1 ORDER BY created_at,id LIMIT $2
	), removed AS (
		DELETE FROM ops_error_logs WHERE id IN (SELECT id FROM victims)
		RETURNING id,created_at,group_id,api_key_id,request_id,client_request_id,request_type,is_count_tokens,status_code,error_type
	), archive AS (` + fmt.Sprintf(archiveMonitorActivitySQL, "removed current_error", channelMonitorV2FinalErrorSQL) + `)
	SELECT count(*) FROM removed`
	var total int64
	for {
		var affected int64
		if err := r.db.QueryRowContext(ctx, query, cutoff, batchSize).Scan(&affected); err != nil {
			return total, err
		}
		total += affected
		if affected < int64(batchSize) {
			return total, nil
		}
	}
}
