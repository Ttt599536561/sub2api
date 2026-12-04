package service

import (
	"cmp"
	"context"
	"database/sql"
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
	monitored := make(map[int64]bool, len(cfg.GroupIDs))
	for _, id := range cfg.GroupIDs {
		monitored[id] = true
	}
	for _, group := range cfg.LowTrafficDisplay.PublishedGroups {
		if len(monitored) > 0 && !monitored[group.GroupID] {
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
	var roundIDs, offsets []int64
	var targets, cache, ttft []int
	var models []string
	start := now.Truncate(period)
	for rows.Next() {
		var id int64
		var roundStart time.Time
		if err := rows.Scan(&id, &roundStart); err != nil {
			_ = rows.Close()
			return err
		}
		group := groups[id]
		if group.ProbesPerRound < 1 || group.ProbesPerRound > 60 || group.CacheMinTenths > group.CacheMaxTenths || group.TTFTMinMs > group.TTFTMaxMs {
			continue
		}
		roundIDs = append(roundIDs, id)
		// A cadence change can leave a shorter round inside the same UTC period.
		offsets = append(offsets, roundStart.Sub(start).Microseconds())
		targets = append(targets, group.ProbesPerRound)
		cache = append(cache, monitorRangeDraw(group.CacheMinTenths, group.CacheMaxTenths))
		ttft = append(ttft, monitorRangeDraw(group.TTFTMinMs, group.TTFTMaxMs))
		models = append(models, group.ProbeModel)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil || len(roundIDs) == 0 {
		return err
	}
	// Create a whole set of display rounds in one round-trip, before activating
	// the common cadence. Saving a configuration never redraws an existing round.
	_, err = tx.ExecContext(ctx, `
 INSERT INTO channel_monitor_v2_display_rounds
   (group_id, round_start, round_end, config_version, minimum_real_requests, probes_per_round, cache_tenths, ttft_ms, probe_model)
 SELECT id,$1::timestamptz+offset_us*interval '1 microsecond',$2,$3,$4,target,cache,ttft,model
 FROM unnest($5::bigint[], $6::bigint[], $7::integer[], $8::integer[], $9::integer[], $10::text[]) AS d(id,offset_us,target,cache,ttft,model)
 ON CONFLICT DO NOTHING`, start, start.Add(period), cfg.Version, cfg.LowTrafficDisplay.MinimumRealRequests,
		pq.Array(roundIDs), pq.Array(offsets), pq.Array(targets), pq.Array(cache), pq.Array(ttft), pq.Array(models))
	return err
}

type monitorCadenceSlot struct {
	groupID      int64
	slot         int
	coverageRank int
	plannedAt    time.Time
}

const monitorDispatchMargin = 2 * time.Second

// Interleave each group's slots according to its configured share of the round.
func monitorCadenceOrder(groups map[int64]int, ids []int64, start time.Time, period time.Duration) []monitorCadenceSlot {
	type entry struct {
		monitorCadenceSlot
		target   int
		position int64
	}
	var entries []entry
	rotation := int(start.Unix() / int64(period/time.Second) % int64(len(ids)))
	for i, id := range ids {
		target := groups[id]
		phase := (i + rotation) % len(ids)
		for slot := 1; slot <= target; slot++ {
			position := int64(2*len(ids)*(slot-1) + 2*phase + 1)
			entries = append(entries, entry{monitorCadenceSlot: monitorCadenceSlot{groupID: id, slot: slot, coverageRank: slot}, target: target, position: position})
		}
	}
	slices.SortFunc(entries, func(a, b entry) int {
		if c := cmp.Compare(a.position*int64(b.target), b.position*int64(a.target)); c != 0 {
			return c
		}
		return cmp.Compare(a.groupID, b.groupID)
	})
	slots := make([]monitorCadenceSlot, len(entries))
	for i, entry := range entries {
		slots[i] = entry.monitorCadenceSlot
	}
	return slots
}

// Moderate lateness can be absorbed by the remaining round. The configured
// density itself bounds acceleration (at most twice normal), so a late
// watermark cannot squeeze a whole minute's demand into the last few seconds.
// Keep first observations across groups before extra observations when time runs out.
func spaceMonitorCadence(slots []monitorCadenceSlot, anchor, end time.Time, minGap time.Duration) {
	if len(slots) == 0 {
		return
	}
	available := end.Add(-monitorDispatchMargin).Sub(anchor)
	minGap = minGap.Truncate(time.Microsecond)
	if minGap < time.Microsecond {
		minGap = time.Microsecond
	}
	capacity := 0
	if available >= 0 {
		capacity = min(len(slots), 1+int(available/minGap))
	} else if anchor.Before(end) {
		// Even inside the preparation margin a single timely dispatch can fit.
		capacity = 1
	}
	if capacity < len(slots) {
		// Order by projected coverage to choose which slots fit, retaining their
		// original interleaving when assigning times below.
		priority := make([]int, len(slots))
		for i := range priority {
			priority[i] = i
		}
		slices.SortStableFunc(priority, func(a, b int) int { return cmp.Compare(slots[a].coverageRank, slots[b].coverageRank) })
		for _, i := range priority[capacity:] {
			slots[i].plannedAt = end
		}
	}
	if capacity == 0 {
		return
	}
	gap := (available / time.Duration(capacity)).Truncate(time.Microsecond)
	if gap < minGap {
		gap = minGap
	}
	next := anchor
	for i := range slots {
		if slots[i].plannedAt.Equal(end) {
			continue
		}
		slots[i].plannedAt = next
		next = next.Add(gap)
	}
}

func claimMonitorProbes(ctx context.Context, tx *sql.Tx, cfg *ChannelMonitorV2Config, now time.Time) ([]monitorProbeJob, error) {
	// The expiry index bounds catch-up work after a long shutdown. A task that
	// never reached a worker contributes no availability observation.
	if _, err := tx.ExecContext(ctx, `WITH expired AS (
  SELECT group_id,round_start,ordinal FROM channel_monitor_v2_probe_attempts
  WHERE status='pending' AND plan_expires_at <= $1 ORDER BY plan_expires_at LIMIT 2048
 ) UPDATE channel_monitor_v2_probe_attempts a SET status='abandoned',reason='round_expired',finished_at=$1
 FROM expired e WHERE a.group_id=e.group_id AND a.round_start=e.round_start AND a.ordinal=e.ordinal AND a.status='pending'`, now); err != nil {
		return nil, err
	}
	groups, ids := effectiveMonitorProbeGroups(cfg)
	platforms := enabledMonitorProbePlatforms(cfg)
	if len(ids) == 0 || len(platforms) == 0 {
		return nil, nil
	}
	period := time.Duration(cfg.RefreshIntervalSeconds) * time.Second
	if period != time.Minute && period != 5*time.Minute {
		return nil, ErrChannelMonitorV2InvalidConfig
	}
	now = now.UTC().Truncate(time.Microsecond)
	start := now.Truncate(period)
	end := start.Add(period)
	// Old and new replicas use this same round ownership marker. Retire the
	// previous cursor once the durable queue takes over, so mixed versions
	// cannot concurrently plan a different set of slots.
	total := 0
	for _, g := range groups {
		total += g.ProbesPerRound
	}
	var coverage bool
	err := tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT FROM channel_monitor_v2_watermarks w JOIN channel_monitor_v2_config c ON c.id=1
 WHERE w.id=1 AND c.version=$1 AND w.data_through >= $2 AND w.usage_coverage_start <= $3 AND w.error_coverage_start <= $3)`, cfg.Version, start, start.Add(-period)).Scan(&coverage)
	if err != nil || !coverage {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `
WITH took_over AS (
 UPDATE channel_monitor_v2_probe_cadences SET next_rank=$4
 WHERE config_version=$1 AND round_start=$2 AND next_rank<$4
)
INSERT INTO channel_monitor_v2_probe_cadences(config_version,round_start,ready_at,next_rank)
VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, cfg.Version, start, now, total)
	if err != nil {
		return nil, err
	}
	added, err := planMonitorCadence(ctx, tx, cfg, ids, platforms, start, now, period)
	if err != nil {
		return nil, err
	}
	// A known-unsent attempt remains retryable within its own round, even
	// after all replicas have been stopped longer than one scheduler tick.
	result, err := tx.ExecContext(ctx, `
INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,cadence_slot,planned_at,plan_expires_at,status)
SELECT a.group_id,a.round_start,60+a.ordinal,a.cadence_slot,$3,r.round_end,'pending'
FROM channel_monitor_v2_probe_attempts a
JOIN channel_monitor_v2_display_rounds r USING(group_id,round_start)
WHERE a.round_start >= $1 AND a.round_start <= $3 AND a.group_id=ANY($2)
 AND r.round_end > $3 AND r.config_version=$4 AND r.probe_plan_eligible
 AND a.status='abandoned' AND a.reason='not_dispatched' AND a.ordinal=a.cadence_slot
 AND a.finished_at <= $3::timestamptz-interval '1 second'
 AND NOT EXISTS(SELECT FROM channel_monitor_v2_probe_attempts b
 WHERE b.group_id=a.group_id AND b.round_start=a.round_start AND b.ordinal=60+a.ordinal)
ON CONFLICT DO NOTHING`, start, pq.Array(ids), now, cfg.Version)
	if err != nil {
		return nil, err
	}
	retries, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if err = respaceMonitorCadence(ctx, tx, cfg.Version, ids, platforms, start, now, end, added || retries != 0); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `
WITH claimed AS (
 UPDATE channel_monitor_v2_probe_attempts a SET status='running',started_at=a.planned_at,lease_fenced=TRUE
 FROM channel_monitor_v2_display_rounds r JOIN groups g ON g.id=r.group_id
 WHERE a.group_id=r.group_id AND a.round_start=r.round_start
 AND a.group_id=ANY($1) AND a.round_start >= $2 AND a.round_start <= $3
 AND r.config_version=$4 AND r.round_end>$3 AND a.status='pending' AND a.cadence_slot IS NOT NULL
 AND a.planned_at BETWEEN $3 AND $5 AND a.planned_at<r.round_end
 AND g.status='active' AND g.deleted_at IS NULL AND (g.platform=ANY($6) OR g.platform=$7)
 RETURNING a.group_id,a.round_start,r.round_end,a.ordinal,r.probe_model,a.started_at,r.previous_period_empty
) SELECT * FROM claimed ORDER BY started_at,group_id,ordinal`, pq.Array(ids), start, now, cfg.Version, now.Add(monitorProbeTick), pq.Array(platforms), PlatformComposite)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var jobs []monitorProbeJob
	for rows.Next() {
		job := monitorProbeJob{cadenceRound: start, configVersion: cfg.Version, enabledPlatforms: platforms}
		var previousPeriodEmpty bool
		if err := rows.Scan(&job.groupID, &job.round, &job.roundEnd, &job.ordinal, &job.model, &job.notBefore, &previousPeriodEmpty); err != nil {
			return nil, err
		}
		if group := groups[job.groupID]; previousPeriodEmpty && group.CustomPromptEnabled {
			job.CustomPrompt = group.CustomPrompt
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

// Decide eligibility once for each display round, after coverage. A group
// switching from a one-minute round can therefore join when its own new
// five-minute transition round exists, independent of earlier scheduler ticks.
func planMonitorCadence(ctx context.Context, tx *sql.Tx, cfg *ChannelMonitorV2Config, ids []int64, platforms []string, start, now time.Time, period time.Duration) (bool, error) {
	result, err := tx.ExecContext(ctx, `
WITH decided AS (
 UPDATE channel_monitor_v2_display_rounds r SET previous_period_empty=(traffic.requests=0), probe_plan_eligible=(
   (g.platform=ANY($5) OR g.platform=$6) AND g.deleted_at IS NULL AND g.status='active'
   AND NOT EXISTS (SELECT FROM channel_monitor_v2_probe_attempts a
                   WHERE a.group_id=r.group_id AND a.round_start=r.round_start AND a.cadence_slot IS NULL)
   AND traffic.requests<r.minimum_real_requests)
 FROM groups g CROSS JOIN LATERAL (
   SELECT COALESCE(SUM(m.success_requests+m.error_requests),0) AS requests FROM channel_monitor_v2_metrics_1m m
   WHERE m.group_id=g.id AND m.platform=ANY($5) AND m.bucket_start >= $7 AND m.bucket_start < $2
 ) traffic WHERE r.group_id=g.id AND r.group_id=ANY($1) AND r.round_start >= $2 AND r.round_start <= $3
 AND r.round_end > $3 AND r.config_version=$4 AND r.probe_plan_eligible IS NULL
 RETURNING r.group_id,r.round_start,r.round_end,r.probes_per_round,r.probe_plan_eligible
)
INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,cadence_slot,planned_at,plan_expires_at,status)
SELECT d.group_id,d.round_start,slot,slot,$3,d.round_end,'pending'
FROM decided d CROSS JOIN LATERAL generate_series(1,d.probes_per_round) slot
WHERE d.probe_plan_eligible ON CONFLICT DO NOTHING`, pq.Array(ids), start, now, cfg.Version, pq.Array(platforms), PlatformComposite, start.Add(-period))
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count > 0, err
}

func respaceMonitorCadence(ctx context.Context, tx *sql.Tx, version int, ids []int64, platforms []string, start, now, end time.Time, force bool) error {
	if !force {
		var overdue bool
		err := tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT FROM channel_monitor_v2_probe_attempts a JOIN channel_monitor_v2_display_rounds r USING(group_id,round_start) JOIN groups g ON g.id=r.group_id
 WHERE a.status='pending' AND a.cadence_slot IS NOT NULL AND a.group_id=ANY($1)
 AND a.round_start >= $2 AND a.round_start <= $3 AND r.config_version=$4 AND r.round_end>$3 AND a.planned_at<$3 AND g.status='active' AND g.deleted_at IS NULL AND (g.platform=ANY($5) OR g.platform=$6))`, pq.Array(ids), start, now, version, pq.Array(platforms), PlatformComposite).Scan(&overdue)
		if err != nil || !overdue {
			return err
		}
	}
	// The eligible rates add across groups. Half the nominal inter-start
	// interval permits moderate catch-up without a fixed sitewide quota.
	var gapUS int64
	err := tx.QueryRowContext(ctx, `
SELECT COALESCE(floor(500000/SUM(probes_per_round/GREATEST(1,EXTRACT(EPOCH FROM round_end-round_start)-2))),1)::bigint
FROM channel_monitor_v2_display_rounds r JOIN groups g ON g.id=r.group_id WHERE group_id=ANY($1) AND round_start >= $2 AND round_start <= $3
 AND config_version=$4 AND round_end>$3 AND probe_plan_eligible AND g.status='active' AND g.deleted_at IS NULL AND (g.platform=ANY($5) OR g.platform=$6)`, pq.Array(ids), start, now, version, pq.Array(platforms), PlatformComposite).Scan(&gapUS)
	if err != nil {
		return err
	}
	if gapUS < 1 {
		gapUS = 1
	}
	// Release the final transport gate from per-tick writes unless the eligible
	// density changed. The dispatcher's independent CAS owns last_transport_at.
	var lastTransport sql.NullTime
	err = tx.QueryRowContext(ctx, `WITH changed AS (
 UPDATE channel_monitor_v2_probe_cadences SET min_gap_us=$3
 WHERE config_version=$1 AND round_start=$2 AND min_gap_us IS DISTINCT FROM $3
 ) SELECT last_transport_at FROM channel_monitor_v2_probe_cadences WHERE config_version=$1 AND round_start=$2`, version, start, gapUS).Scan(&lastTransport)
	if err != nil {
		return err
	}
	minGap := time.Duration(gapUS) * time.Microsecond
	// Count the slots that already have a result or an in-flight owner. An
	// abandoned preflight has no observation, irrespective of its ordinal.
	covered := map[int64]int{}
	anchor := now
	if lastTransport.Valid && lastTransport.Time.Add(minGap).After(anchor) {
		anchor = lastTransport.Time.Add(minGap)
	}
	rows, err := tx.QueryContext(ctx, `SELECT a.group_id,COUNT(*),MAX(a.planned_at)
 FROM channel_monitor_v2_probe_attempts a JOIN channel_monitor_v2_display_rounds r USING(group_id,round_start)
 WHERE a.group_id=ANY($1) AND a.round_start >= $2 AND a.round_start <= $3 AND r.config_version=$4 AND r.round_end>$3
 AND a.cadence_slot IS NOT NULL AND a.status IN ('running','success','failure') GROUP BY a.group_id`, pq.Array(ids), start, now, version)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		var n int
		var last time.Time
		if err := rows.Scan(&id, &n, &last); err != nil {
			_ = rows.Close()
			return err
		}
		covered[id] = n
		if next := last.Add(minGap); next.After(anchor) {
			anchor = next
		}
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return err
	}

	rows, err = tx.QueryContext(ctx, `
SELECT a.group_id,a.ordinal,a.round_start
FROM channel_monitor_v2_probe_attempts a JOIN channel_monitor_v2_display_rounds r USING(group_id,round_start)
JOIN groups g ON g.id=r.group_id
WHERE a.status='pending' AND a.cadence_slot IS NOT NULL AND a.group_id=ANY($1) AND a.round_start >= $2 AND a.round_start <= $3
 AND r.config_version=$4 AND r.round_end>$3 AND g.status='active' AND g.deleted_at IS NULL AND (g.platform=ANY($5) OR g.platform=$6)
ORDER BY a.group_id,a.cadence_slot,a.ordinal`, pq.Array(ids), start, now, version, pq.Array(platforms), PlatformComposite)
	if err != nil {
		return err
	}

	type attempt struct {
		ordinal int
		roundUS int64
	}
	pending := map[int64][]attempt{}
	remaining := map[int64]int{}
	var active []int64
	for rows.Next() {
		var id int64
		var a attempt
		var round time.Time
		if err := rows.Scan(&id, &a.ordinal, &round); err != nil {
			_ = rows.Close()
			return err
		}
		a.roundUS = round.Sub(start).Microseconds()
		if remaining[id] == 0 {
			active = append(active, id)
		}
		pending[id] = append(pending[id], a)
		remaining[id]++
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil || len(active) == 0 {
		return err
	}

	// Interleave the entire remaining queue afresh. Newly joined transition
	// groups must share the remaining time with already scheduled groups.
	slots := monitorCadenceOrder(remaining, active, start, end.Sub(start))
	gids := make([]int64, len(slots))
	roundUS := make([]int64, len(slots))
	ordinals := make([]int, len(slots))
	for i, s := range slots {
		a := pending[s.groupID][s.slot-1]
		gids[i], roundUS[i], ordinals[i] = s.groupID, a.roundUS, a.ordinal
		slots[i].coverageRank += covered[s.groupID]
	}

	spaceMonitorCadence(slots, anchor, end, minGap)
	at := make([]int64, len(slots))
	for i, s := range slots {
		at[i] = s.plannedAt.Sub(start).Microseconds()
	}
	_, err = tx.ExecContext(ctx, `UPDATE channel_monitor_v2_probe_attempts a SET planned_at=$1::timestamptz+d.at*interval '1 microsecond'
 FROM unnest($2::bigint[],$3::bigint[],$4::integer[],$5::bigint[]) d(id,off,ord,at)
 WHERE a.group_id=d.id AND a.round_start=$1::timestamptz+d.off*interval '1 microsecond' AND a.ordinal=d.ord AND a.status='pending'`, start, pq.Array(gids), pq.Array(roundUS), pq.Array(ordinals), pq.Array(at))
	return err
}
