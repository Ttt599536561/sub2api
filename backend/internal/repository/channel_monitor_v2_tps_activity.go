package repository

import (
	"context"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

const monitorUsageActivityPredicate = "coalesce(request_type,0) BETWEEN 0 AND 5"

// Only configured, visible groups reach this query. Activity is group-wide:
// a failed user request or a success without output still rules out "no requests".
func (r *channelMonitorV2Repository) hasChannelMonitorV2TPSActivity(ctx context.Context, ids []int64, f service.ChannelMonitorV2Filter, asOf time.Time) (map[int64]bool, error) {
	active := make(map[int64]bool)
	if len(ids) == 0 {
		return active, nil
	}
	const beijingOffset = 8 * time.Hour
	start := asOf.UTC().Add(beijingOffset).Truncate(24 * time.Hour).Add(-beijingOffset)
	if (f.Range == "7d" || f.Range == "30d") && f.Start.Before(start) {
		start = f.Start
	}

	// Retained hourly facts cover expired source logs. Keep the live fallbacks
	// as per-group LIMIT 1 lookups: a hashed EXISTS plan could scan other
	// groups' raw history when checking a larger directory of mostly idle groups.
	rows, err := r.readDB().QueryContext(ctx, `
SELECT g.id FROM unnest($1::bigint[]) AS g(id)
WHERE EXISTS (
	SELECT FROM channel_monitor_v2_archived_activity h
	WHERE h.group_id=g.id AND h.bucket_start >= $2 AND h.bucket_start <= $3 AND h.first_request_at <= $3
) OR EXISTS (
	SELECT FROM channel_monitor_v2_metrics_rollup m
	WHERE m.group_id=g.id AND m.bucket_seconds=3600 AND m.bucket_start >= $2
	  AND m.bucket_start <= $3::timestamptz - interval '1 hour'
	  -- Hourly facts are grouped only from actual usage_logs rows (request
	  -- types 0..5) or terminal Ops errors. An unmetered usage can generate
	  -- a real fact even with every counter zero. Probe data lives separately.
) OR EXISTS (
	SELECT FROM channel_monitor_v2_tps_1h h
	WHERE h.group_id=g.id AND h.source='usage' AND h.bucket_start >= $2
	  AND h.bucket_start <= $3 AND h.latest_finish <= $3 AND h.sample_count>0
) OR (
	SELECT true FROM usage_logs ul
	WHERE ul.group_id=g.id AND ul.created_at >= $2 AND ul.created_at <= $3
	  -- A normal user request can finish without billed tokens, cost or an
	  -- accompanying Ops error. Presence does not require a success sample.
	  AND `+monitorUsageActivityPredicate+`
	LIMIT 1
) OR (
	SELECT true FROM ops_error_logs current_error
	WHERE current_error.group_id=g.id AND current_error.created_at >= $2 AND current_error.created_at <= $3
	  AND `+channelMonitorV2FinalErrorSQL+`
	LIMIT 1
)`, pq.Array(ids), start, asOf)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		active[id] = true
	}
	return active, rows.Err()
}
