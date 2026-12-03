package service

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/lib/pq"
)

func enabledMonitorProbePlatforms(cfg *ChannelMonitorV2Config) []string {
	var platforms []string
	for _, setting := range cfg.Platforms {
		if setting.Enabled {
			platforms = append(platforms, setting.Platform)
		}
	}
	return platforms
}

func effectiveMonitorProbeGroups(cfg *ChannelMonitorV2Config) (map[int64]ChannelMonitorV2PublishedGroup, []int64) {
	selected := make(map[int64]ChannelMonitorV2PublishedGroup)
	var ids []int64
	if cfg == nil || !cfg.Enabled || cfg.LowTrafficDisplay == nil || !cfg.LowTrafficDisplay.Enabled {
		return selected, ids
	}
	for _, group := range cfg.LowTrafficDisplay.PublishedGroups {
		if len(cfg.GroupIDs) > 0 && !slices.Contains(cfg.GroupIDs, group.GroupID) {
			continue
		}
		selected[group.GroupID] = group
		ids = append(ids, group.GroupID)
	}
	slices.Sort(ids)
	return selected, ids
}

func (w *ChannelMonitorV2ProbeWorker) plan(ctx context.Context, tx *sql.Tx, cfg *ChannelMonitorV2Config, now time.Time, period time.Duration) error {
	groups, ids := effectiveMonitorProbeGroups(cfg)
	platforms := enabledMonitorProbePlatforms(cfg)
	if len(ids) == 0 || len(platforms) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `
 SELECT g.id,GREATEST($2::timestamptz,prior.round_end)
 FROM groups g LEFT JOIN LATERAL (
   SELECT round_end FROM channel_monitor_v2_display_rounds WHERE group_id=g.id ORDER BY round_start DESC LIMIT 1
 ) prior ON TRUE
 WHERE g.id=ANY($1) AND g.deleted_at IS NULL AND g.status='active'
   AND (g.platform=ANY($4) OR g.platform=$5)
   AND (prior.round_end IS NULL OR prior.round_end <= $3)`, pq.Array(ids), now.Truncate(period), now, pq.Array(platforms), PlatformComposite)
	if err != nil {
		return err
	}
	type planned struct {
		group ChannelMonitorV2PublishedGroup
		start time.Time
	}
	var rounds []planned
	for rows.Next() {
		var id int64
		var start time.Time
		if err := rows.Scan(&id, &start); err != nil {
			_ = rows.Close()
			return err
		}
		rounds = append(rounds, planned{group: groups[id], start: start})
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return err
	}
	for _, round := range rounds {
		group := round.group
		if group.ProbesPerRound < 1 || group.ProbesPerRound > 60 || group.CacheMinTenths > group.CacheMaxTenths || group.TTFTMinMs > group.TTFTMaxMs {
			continue
		}
		_, err := tx.ExecContext(ctx, `
 INSERT INTO channel_monitor_v2_display_rounds
   (group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT DO NOTHING`,
			group.GroupID, round.start, round.start.Truncate(period).Add(period), cfg.Version,
			cfg.LowTrafficDisplay.MinimumRealRequests, group.ProbesPerRound,
			monitorRangeDraw(group.CacheMinTenths, group.CacheMaxTenths),
			monitorRangeDraw(group.TTFTMinMs, group.TTFTMaxMs), group.ProbeModel)
		if err != nil {
			return err
		}
	}
	return nil
}

func claimMonitorProbes(ctx context.Context, tx *sql.Tx, cfg *ChannelMonitorV2Config, now time.Time) ([]monitorProbeJob, error) {
	_, ids := effectiveMonitorProbeGroups(cfg)
	platforms := enabledMonitorProbePlatforms(cfg)
	if len(ids) == 0 || len(platforms) == 0 {
		return nil, nil
	}
	day, dayStart := monitorProbeBudgetDay(now)
	if _, err := tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_probe_budget_days(budget_date) VALUES ($1::date) ON CONFLICT DO NOTHING`, day); err != nil {
		return nil, err
	}
	var used int
	var nextAllowed sql.NullTime
	if err := tx.QueryRowContext(ctx, `SELECT used_attempts,next_allowed_at FROM channel_monitor_v2_probe_budget_days WHERE budget_date=$1::date FOR UPDATE`, day).Scan(&used, &nextAllowed); err != nil {
		return nil, err
	}
	var next time.Time
	if nextAllowed.Valid {
		next = nextAllowed.Time
	}
	if !monitorProbeBudgetAllowed(used, next, now) {
		return nil, nil
	}
	var running int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_monitor_v2_all_probe_attempts WHERE status='running'`).Scan(&running); err != nil {
		return nil, err
	}
	if running >= monitorProbeConcurrency {
		return nil, nil
	}

	var job monitorProbeJob
	var plannedAt time.Time
	// A cadence change can shorten the active display round. The demand gate
	// still looks at the last full UTC interval of the configured length.
	period := time.Duration(cfg.RefreshIntervalSeconds) * time.Second
	sampleEnd := now.UTC().Truncate(period)
	sampleStart := sampleEnd.Add(-period)
	// Hash the group's round and slot so every replica agrees on the jitter
	// without materializing candidates that may never get a budget reservation.
	err := tx.QueryRowContext(ctx, `
 WITH eligible AS (
   SELECT r.group_id, r.round_start, r.round_end, r.probe_model, r.probes_per_round,
          COALESCE(MAX(a.ordinal),0) AS last_ordinal,
          COUNT(a.ordinal) FILTER (WHERE a.status IS DISTINCT FROM 'abandoned' OR a.reason IS DISTINCT FROM 'not_dispatched') AS round_attempts
   FROM channel_monitor_v2_display_rounds r
   JOIN groups g ON g.id=r.group_id AND g.status='active' AND g.deleted_at IS NULL
   JOIN channel_monitor_v2_watermarks w ON w.id=1 AND w.data_through>=$7
     AND w.usage_coverage_start<=$6
     AND w.error_coverage_start<=$6
   LEFT JOIN channel_monitor_v2_probe_attempts a
     ON a.group_id=r.group_id AND a.round_start=r.round_start
   WHERE r.group_id=ANY($2) AND r.round_start<=$1 AND r.round_end>$1
     AND r.config_version=$5
     AND (g.platform=ANY($4) OR g.platform=$8)
     AND NOT EXISTS (SELECT 1 FROM channel_monitor_v2_all_probe_attempts running
       WHERE running.group_id=r.group_id AND running.status='running')
     AND NOT EXISTS (SELECT 1 FROM channel_monitor_v2_probe_attempts preflight
       WHERE preflight.group_id=r.group_id AND preflight.round_start=r.round_start
         AND preflight.status='abandoned' AND preflight.reason='not_dispatched'
         AND preflight.started_at > $1::timestamptz - interval '30 seconds')
     AND COALESCE((SELECT SUM(m.success_requests+m.error_requests)
       FROM channel_monitor_v2_metrics_1m m WHERE m.group_id=r.group_id AND m.platform=ANY($4)
       AND m.bucket_start>=$6 AND m.bucket_start<$7),0)<r.minimum_real_requests
   GROUP BY r.group_id,r.round_start
   HAVING COUNT(a.ordinal) FILTER (WHERE a.status IS DISTINCT FROM 'abandoned' OR a.reason IS DISTINCT FROM 'not_dispatched')<r.probes_per_round
 ), candidates AS (
   SELECT e.*,
          LEAST(round_end - interval '1 second', round_start + (round_end-round_start) *
            ((round_attempts + (((hashtextextended(CONCAT_WS(':', group_id, EXTRACT(EPOCH FROM round_start), round_attempts),0)
                & 2147483647) % 1000)::double precision / 1000)) / probes_per_round)) AS planned_at
   FROM eligible e
 )
 SELECT c.group_id, c.round_start, c.round_end, c.probe_model, c.last_ordinal, c.planned_at
 FROM candidates c
 LEFT JOIN LATERAL (
   SELECT COUNT(*) AS daily_attempts FROM channel_monitor_v2_probe_attempts
   WHERE group_id=c.group_id AND started_at >= $3 AND started_at < $3::timestamptz + interval '24 hours'
     AND NOT (status='abandoned' AND reason='not_dispatched')
 ) d ON TRUE
 LEFT JOIN LATERAL (
   SELECT started_at FROM channel_monitor_v2_probe_attempts
   WHERE group_id=c.group_id AND started_at IS NOT NULL
     AND NOT (status='abandoned' AND reason='not_dispatched')
   ORDER BY round_start DESC, ordinal DESC LIMIT 1
 ) previous ON TRUE
 WHERE c.planned_at <= $1
 ORDER BY d.daily_attempts, previous.started_at NULLS FIRST, c.group_id
 LIMIT 1`, now, pq.Array(ids), dayStart, pq.Array(platforms), cfg.Version, sampleStart, sampleEnd, PlatformComposite).
		Scan(&job.groupID, &job.round, &job.roundEnd, &job.model, &job.ordinal, &plannedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	job.configVersion = cfg.Version
	job.ordinal++
	res, err := tx.ExecContext(ctx, `
 INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,planned_at,started_at,status)
 VALUES ($1,$2,$3,$4,$5,'running') ON CONFLICT DO NOTHING`, job.groupID, job.round, job.ordinal, plannedAt, now)
	if err != nil {
		return nil, err
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if inserted != 1 {
		return nil, nil
	}
	nextAt := monitorProbeNextAllowedAt(now)
	res, err = tx.ExecContext(ctx, `
 UPDATE channel_monitor_v2_probe_budget_days
 SET used_attempts=used_attempts+1,next_allowed_at=$2,updated_at=NOW()
 WHERE budget_date=$1::date AND used_attempts < $3`, day, nextAt, monitorProbeDailyLimit)
	if err != nil {
		return nil, err
	}
	reserved, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if reserved != 1 {
		return nil, fmt.Errorf("probe budget reservation was lost")
	}
	return []monitorProbeJob{job}, nil
}

func monitorProbeBudgetDay(now time.Time) (string, time.Time) {
	zone := time.FixedZone("Asia/Shanghai", 8*60*60)
	local := now.In(zone)
	start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, zone)
	return local.Format("2006-01-02"), start.UTC()
}

func monitorProbeBudgetAllowed(used int, nextAllowed, now time.Time) bool {
	return used < monitorProbeDailyLimit && (nextAllowed.IsZero() || !now.Before(nextAllowed))
}

func monitorProbeNextAllowedAt(now time.Time) time.Time {
	return now.Add(monitorProbeBudgetInterval)
}
