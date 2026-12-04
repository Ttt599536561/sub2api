package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// Both card endpoints use the same rate over the selected window. COALESCE
// evaluates the automatic-probe lookup only for cards without eligible usage.
func (r *channelMonitorV2Repository) loadGroupAverageTPS(ctx context.Context, f service.ChannelMonitorV2Filter, cfg service.ChannelMonitorV2Config, ids []int64, asOf time.Time) (map[int64]*float64, error) {
	values := make(map[int64]*float64, len(ids))
	if len(ids) == 0 {
		return values, nil
	}
	platforms := channelMonitorV2EnabledPlatforms(cfg)
	if len(f.Platforms) != 0 {
		platforms = intersectStrings(platforms, f.Platforms)
	}
	args := []any{pq.Array(ids), f.Start, f.End, asOf, pq.Array(platforms)}
	const platformFilter = ` AND ` + channelMonitorV2PlatformSQL + ` = ANY($5)`

	var usageModelFilter, probeJoin, probeModelFilter string
	if len(f.Models) > 0 {
		// Apply the matrix's named-model / __other__ mapping before averaging.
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
		models := `($6::jsonb -> (` + channelMonitorV2PlatformSQL + `))`
		displayFilter := ` AND (CASE WHEN ` + models + ` IS NULL OR ` + models + ` ? %[1]s
			THEN %[1]s ELSE '` + service.ChannelMonitorV2OtherModel + `' END) = ANY($7)`
		usageModelFilter = fmt.Sprintf(displayFilter, channelMonitorV2ModelSQL)
		probeJoin = " JOIN channel_monitor_v2_display_rounds round USING (group_id, round_start)"
		probeModelFilter = fmt.Sprintf(displayFilter, "round.probe_model")
	}

	query := `
	SELECT g.id, round(COALESCE((
		SELECT avg(` + usageOutputTPSSQL + `)
		FROM usage_logs ul
		LEFT JOIN accounts a ON g.platform='composite' AND a.id=ul.account_id
		WHERE ul.group_id=g.id AND ul.created_at >= $2 AND ul.created_at < $3 AND ul.created_at <= $4
		AND ` + usageOutputTPSEligibleSQL + platformFilter + usageModelFilter + `
	),(
		SELECT avg(p.output_tokens * 1000.0 / NULLIF(p.duration_ms, 0))
		FROM channel_monitor_v2_probe_attempts p` + probeJoin + `
		LEFT JOIN accounts a ON g.platform='composite' AND a.id=p.account_id
		WHERE p.group_id=g.id AND p.status='success' AND p.output_tokens>0 AND p.duration_ms>0
		  AND p.started_at >= $2 AND p.started_at < $3 AND p.finished_at <= LEAST($3,$4)
		` + platformFilter + probeModelFilter + `
	)),1)
	FROM groups g WHERE g.id = ANY($1)`
	rows, err := r.readDB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read channel monitor group average TPS: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var avg *float64
		if err := rows.Scan(&id, &avg); err != nil {
			return nil, err
		}
		values[id] = avg
	}
	return values, rows.Err()
}

// A composite group can have several concrete provider rows or, before
// any facts were aggregated, none. All its rows share one group-level TPS.
func (r *channelMonitorV2Repository) matrixGroupAverageTPS(ctx context.Context, f service.ChannelMonitorV2Filter, cfg service.ChannelMonitorV2Config, groups map[int64]channelMonitorV2GroupInfo, accs map[channelMonitorV2MatrixKey]*channelMonitorV2MatrixAccumulator) (map[int64]*float64, error) {
	ids := make([]int64, 0, len(groups))
	represented := make(map[int64]bool, len(groups))
	for k := range accs {
		if !represented[k.groupID] {
			ids = append(ids, k.groupID)
			represented[k.groupID] = true
		}
	}
	for id, group := range groups {
		if group.platform == service.PlatformComposite && !represented[id] {
			ids = append(ids, id)
		}
	}
	averages, err := r.loadGroupAverageTPS(ctx, f, cfg, ids, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	for id, avg := range averages {
		if avg != nil && !represented[id] {
			key := channelMonitorV2MatrixKey{groupID: id, platform: service.PlatformComposite}
			accs[key] = &channelMonitorV2MatrixAccumulator{groupName: groups[id].name, total: newMetricAccumulator()}
		}
	}
	return averages, nil
}
