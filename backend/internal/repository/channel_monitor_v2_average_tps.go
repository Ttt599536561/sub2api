package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

type channelMonitorV2GroupTPS struct {
	average   *float64
	reference *float64
	platforms []string
}

// Cards measure real user requests only. Use the retained hourly sums when the
// whole bucket is visible and read raw usage only for a partial edge.
var channelMonitorV2GroupTPSBucketsSQL = `
WITH buckets AS MATERIALIZED (
	SELECT h.*,
		bucket_start >= $2 AND bucket_start + interval '1 hour' <= $3
		AND max(latest_finish) OVER (PARTITION BY group_id, bucket_start) <= LEAST($3, $4) AS complete
	FROM channel_monitor_v2_tps_1h h
	WHERE source = 'usage' AND group_id = ANY($1) AND bucket_start >= date_trunc('hour', $2::timestamptz, 'UTC')
		AND bucket_start < $3 AND bucket_start <= $4
), edges AS (
	SELECT DISTINCT group_id, bucket_start FROM buckets WHERE NOT complete
), samples AS (
	SELECT group_id, account_id, model, rate_sum, sample_count FROM buckets WHERE complete
	UNION ALL
	SELECT e.group_id, u.account_id, u.model, u.rate_sum, u.sample_count
	FROM edges e
	CROSS JOIN LATERAL (
		SELECT COALESCE(ul.account_id, 0) AS account_id, ` + channelMonitorV2ModelSQL + ` AS model,
			sum(` + usageOutputTPSSQL + `) AS rate_sum, count(*) AS sample_count
		FROM usage_logs ul
		WHERE ul.group_id = e.group_id AND ul.created_at >= GREATEST($2, e.bucket_start)
			AND ul.created_at < LEAST($3, e.bucket_start + interval '1 hour') AND ul.created_at <= $4
			AND ` + usageOutputTPSEligibleSQL + `
		GROUP BY 1, 2
	) u
), scoped AS (
	SELECT s.*, ` + channelMonitorV2PlatformSQL + ` AS platform
	FROM samples s JOIN groups g ON g.id = s.group_id
	LEFT JOIN accounts a ON g.platform = 'composite' AND a.id = s.account_id
)
SELECT group_id, round(sum(rate_sum) / sum(sample_count), 1),
	array_agg(DISTINCT platform ORDER BY platform)
FROM scoped WHERE platform = ANY($5)`

func (r *channelMonitorV2Repository) loadGroupAverageTPS(ctx context.Context, f service.ChannelMonitorV2Filter, cfg service.ChannelMonitorV2Config, ids []int64, asOf time.Time) (map[int64]channelMonitorV2GroupTPS, error) {
	values := make(map[int64]channelMonitorV2GroupTPS, len(ids))
	if len(ids) == 0 {
		return values, nil
	}
	platforms := channelMonitorV2EnabledPlatforms(cfg)
	if len(f.Platforms) != 0 {
		platforms = intersectStrings(platforms, f.Platforms)
	}
	if len(platforms) == 0 {
		return values, nil
	}
	args := []any{pq.Array(ids), f.Start, f.End, asOf, pq.Array(platforms)}
	query := channelMonitorV2GroupTPSBucketsSQL
	if len(f.Models) > 0 {
		lists := make(map[string][]string)
		for _, p := range cfg.Platforms {
			if len(p.Models) > 0 {
				lists[p.Platform] = p.Models
			}
		}
		encoded, err := json.Marshal(lists)
		if err != nil {
			return nil, err
		}
		args = append(args, string(encoded), pq.Array(f.Models))
		query += ` AND (CASE WHEN ($6::jsonb -> platform) IS NULL OR ($6::jsonb -> platform) ? model
			THEN model ELSE '` + service.ChannelMonitorV2OtherModel + `' END) = ANY($7)`
	}
	query += ` GROUP BY group_id`
	rows, err := r.readDB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read channel monitor group average TPS: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var result channelMonitorV2GroupTPS
		if err := rows.Scan(&id, &result.average, pq.Array(&result.platforms)); err != nil {
			return nil, err
		}
		values[id] = result
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Decide from this query's filtered samples alone. A measured rate that
	// rounds to zero still takes precedence over the group's reference.
	for _, id := range ids {
		if interval, ok := cfg.TPSReferenceRanges[id]; ok && values[id].average == nil {
			values[id] = channelMonitorV2GroupTPS{reference: new(interval.Draw(id, asOf, cfg.RefreshIntervalSeconds))}
		}
	}
	return values, nil
}

// Dimension facts may lag behind a metered request. Materialize
// the contributing provider rows even while a composite group has no facts.
func (r *channelMonitorV2Repository) matrixGroupAverageTPS(ctx context.Context, f service.ChannelMonitorV2Filter, cfg service.ChannelMonitorV2Config, groups map[int64]channelMonitorV2GroupInfo, accs map[channelMonitorV2MatrixKey]*channelMonitorV2MatrixAccumulator) (map[int64]channelMonitorV2GroupTPS, error) {
	ids := make([]int64, 0, len(groups))
	seen := make(map[int64]bool, len(groups))
	for key := range accs {
		if !seen[key.groupID] {
			ids = append(ids, key.groupID)
			seen[key.groupID] = true
		}
	}
	for id, group := range groups {
		if group.platform == service.PlatformComposite && !seen[id] {
			ids = append(ids, id)
		}
	}
	asOf := f.AsOf
	if asOf.IsZero() {
		asOf = time.Now().UTC()
	}
	averages, err := r.loadGroupAverageTPS(ctx, f, cfg, ids, asOf)
	if err != nil {
		return nil, err
	}
	for id, result := range averages {
		group := groups[id]
		if group.platform != service.PlatformComposite {
			continue
		}
		// Without provider rows, only the unfiltered composite card can show
		// a reference. A range alone cannot match a platform or model filter.
		if result.reference != nil && !seen[id] && len(result.platforms) == 0 && len(f.Platforms) == 0 && len(f.Models) == 0 {
			key := channelMonitorV2MatrixKey{groupID: id, platform: service.PlatformComposite}
			accs[key] = &channelMonitorV2MatrixAccumulator{groupName: group.name, total: newMetricAccumulator()}
		}
		for _, platform := range result.platforms {
			key := channelMonitorV2MatrixKey{groupID: id, platform: platform}
			if accs[key] == nil {
				accs[key] = &channelMonitorV2MatrixAccumulator{groupName: group.name, total: newMetricAccumulator()}
			}
		}
	}
	return averages, nil
}
