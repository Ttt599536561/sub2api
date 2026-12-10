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
	platforms []string
}

// All rates are sums of individual requests' speeds, rounded only after selecting
// the preferred source. A single statement keeps the edge reads and totals in
// one snapshot even as attempts finish or retention removes old usage logs.
var channelMonitorV2GroupTPSBucketsSQL = `
WITH buckets AS MATERIALIZED (
	SELECT h.*,
		bucket_start >= $2 AND bucket_start + interval '1 hour' <= $3
		AND max(latest_finish) OVER (PARTITION BY group_id, bucket_start, source) <= LEAST($3, $4) AS complete
	FROM channel_monitor_v2_tps_1h h
	WHERE group_id = ANY($1) AND bucket_start >= date_trunc('hour', $2::timestamptz, 'UTC')
		AND bucket_start < $3 AND bucket_start <= $4
), edges AS (
	SELECT DISTINCT group_id, bucket_start, source FROM buckets WHERE NOT complete
), samples AS (
	SELECT group_id, account_id, model, source, rate_sum, sample_count FROM buckets WHERE complete
	UNION ALL
	SELECT e.group_id, u.account_id, u.model, e.source, u.rate_sum, u.sample_count
	FROM edges e
	CROSS JOIN LATERAL (
		SELECT COALESCE(ul.account_id, 0) AS account_id, ` + channelMonitorV2ModelSQL + ` AS model,
			sum(` + usageOutputTPSSQL + `) AS rate_sum, count(*) AS sample_count
		FROM usage_logs ul
		WHERE ul.group_id = e.group_id AND ul.created_at >= GREATEST($2, e.bucket_start)
			AND ul.created_at < LEAST($3, e.bucket_start + interval '1 hour') AND ul.created_at <= $4
			AND ` + usageOutputTPSEligibleSQL + `
		GROUP BY 1, 2
	) u WHERE e.source = 'usage'
	UNION ALL
	SELECT e.group_id, p.account_id, p.model, e.source, p.rate_sum, p.sample_count
	FROM edges e
	CROSS JOIN LATERAL (
		SELECT COALESCE(a.account_id, 0) AS account_id, r.probe_model AS model,
			sum(a.output_tokens * 1000.0 / NULLIF(a.duration_ms, 0)) AS rate_sum, count(*) AS sample_count
		FROM channel_monitor_v2_probe_attempts a
		JOIN channel_monitor_v2_display_rounds r USING (group_id, round_start)
		WHERE a.group_id = e.group_id AND a.started_at >= GREATEST($2, e.bucket_start)
			AND a.started_at < LEAST($3, e.bucket_start + interval '1 hour')
			AND a.finished_at <= LEAST($3, $4) AND a.status = 'success' AND a.output_tokens > 0 AND a.duration_ms > 0
		GROUP BY 1, 2
	) p WHERE e.source = 'probe'
), scoped AS (
	SELECT s.*, ` + channelMonitorV2PlatformSQL + ` AS platform
	FROM samples s JOIN groups g ON g.id = s.group_id
	LEFT JOIN accounts a ON g.platform = 'composite' AND a.id = s.account_id
)
SELECT DISTINCT ON (group_id) group_id, round(sum(rate_sum) / sum(sample_count), 1),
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
	query += ` GROUP BY group_id, source ORDER BY group_id, (source = 'usage') DESC`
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
	return values, rows.Err()
}

// Dimension facts may lag behind a metered request or probe. Materialize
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
	averages, err := r.loadGroupAverageTPS(ctx, f, cfg, ids, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	for id, result := range averages {
		group := groups[id]
		if group.platform != service.PlatformComposite {
			continue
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
