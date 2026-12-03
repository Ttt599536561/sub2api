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
	groupID   int64
	slot      int
	plannedAt time.Time
}

type monitorCadenceProgress struct {
	anchorAt   time.Time
	anchorRank int
	nextRank   int
}

// Interleave groups by their progression through their own target, then evenly
// space the combined list. Group phases rotate at UTC boundaries. Filtering busy,
// high-traffic or unavailable groups later leaves a gap instead of moving slots.
func monitorCadenceDue(groups map[int64]ChannelMonitorV2PublishedGroup, ids []int64, roundStart time.Time, period time.Duration, progress *monitorCadenceProgress, now time.Time) []monitorCadenceSlot {
	const grace = 3 * time.Second
	const dispatchMargin = 2 * time.Second
	end := roundStart.Add(period)
	if len(ids) == 0 || now.Before(progress.anchorAt) || !now.Before(end) {
		return nil
	}
	type entry struct {
		groupID       int64
		slot, targets int
		position      int64
	}
	var entries []entry
	rotation := int(roundStart.Unix() / int64(period/time.Second) % int64(len(ids)))
	for i, id := range ids {
		n := groups[id].ProbesPerRound
		if n < 1 || n > 60 {
			continue
		}
		phase := (i + rotation) % len(ids)
		for slot := 1; slot <= n; slot++ {
			// The ideal fraction is ((slot-1) + (phase+0.5)/len(ids)) / n.
			pos := int64(2*len(ids)*(slot-1) + 2*phase + 1)
			entries = append(entries, entry{id, slot, n, pos})
		}
	}
	if len(entries) == 0 {
		return nil
	}
	slices.SortFunc(entries, func(a, b entry) int {
		if c := cmp.Compare(a.position*int64(b.targets), b.position*int64(a.targets)); c != 0 {
			return c
		}
		return cmp.Compare(a.groupID, b.groupID)
	})
	total := len(entries)
	if progress.nextRank >= total {
		return nil
	}
	usableEnd := end.Add(-dispatchMargin)
	atRank := func(rank int) time.Time {
		span := usableEnd.Sub(progress.anchorAt)
		if span <= 0 {
			return progress.anchorAt
		}
		offsetUS := span.Microseconds() * int64(rank-progress.anchorRank) / int64(total-progress.anchorRank)
		return progress.anchorAt.Add(time.Duration(offsetUS) * time.Microsecond)
	}
	cutoff := now.Add(-grace)
	if atRank(progress.nextRank).Before(cutoff) && (usableEnd.Sub(now) >= 2*time.Second || total-progress.nextRank == 1) {
		// A tick was delayed. Retain all unprocessed slots and redistribute
		// their starts over the remaining part of this round.
		progress.anchorRank, progress.anchorAt = progress.nextRank, now
	}
	var due []monitorCadenceSlot
	if usableEnd.Sub(progress.anchorAt) < 2*time.Second && total-progress.anchorRank > 1 {
		// A newly activated round too close to its end has no room to space a batch.
		progress.nextRank = total
		return nil
	}
	// Reserve sub-second slots before their due times; the worker waits until
	// each job's notBefore. Do not use the lookahead to assess coverage or lateness.
	horizon := now.Add(monitorProbeTick)
	for progress.nextRank < total {
		at := atRank(progress.nextRank)
		if at.After(horizon) {
			break
		}
		e := entries[progress.nextRank]
		progress.nextRank++
		// On recovery inside the final dispatch margin, only emit timely
		// slots. Compressing the outstanding batch here would create a burst.
		if !at.Before(cutoff) {
			due = append(due, monitorCadenceSlot{e.groupID, e.slot, at})
		}
	}
	return due
}

func claimMonitorProbes(ctx context.Context, tx *sql.Tx, cfg *ChannelMonitorV2Config, now time.Time) ([]monitorProbeJob, error) {
	groups, ids := effectiveMonitorProbeGroups(cfg)
	platforms := enabledMonitorProbePlatforms(cfg)
	if len(ids) == 0 || len(platforms) == 0 {
		return nil, nil
	}
	period := time.Duration(cfg.RefreshIntervalSeconds) * time.Second
	if period != time.Minute && period != 5*time.Minute {
		return nil, ErrChannelMonitorV2InvalidConfig
	}
	// Use the same precision as PostgreSQL timestamps. Rounding ready_at up by
	// a fraction of a microsecond would otherwise skip the first preclaim tick.
	now = now.UTC().Truncate(time.Microsecond)
	start := now.Truncate(period)
	// The persisted cursor advances in the same transaction as the inserts.
	// No other replica can rewind it or redraw an already consumed slot.
	_, err := tx.ExecContext(ctx, `
 INSERT INTO channel_monitor_v2_probe_cadences(config_version,round_start,ready_at)
 SELECT $1,$2,$4 FROM channel_monitor_v2_watermarks w
 WHERE w.id=1 AND w.data_through >= $2 AND w.usage_coverage_start <= $3 AND w.error_coverage_start <= $3
 AND NOT EXISTS(SELECT 1 FROM channel_monitor_v2_probe_cadences WHERE config_version=$1 AND round_start=$2)
 ON CONFLICT DO NOTHING`, cfg.Version, start, start.Add(-period), now)
	if err != nil {
		return nil, err
	}
	var progress monitorCadenceProgress
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(c.anchor_at,c.ready_at),c.anchor_rank,c.next_rank
 FROM channel_monitor_v2_probe_cadences c JOIN channel_monitor_v2_watermarks w ON w.id=1
 WHERE c.config_version=$1 AND c.round_start=$2 AND w.data_through >= $2
 AND w.usage_coverage_start <= $3 AND w.error_coverage_start <= $3
 FOR UPDATE OF c`, cfg.Version, start, start.Add(-period)).Scan(&progress.anchorAt, &progress.anchorRank, &progress.nextRank)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	previous := progress
	due := monitorCadenceDue(groups, ids, start, period, &progress, now)
	if progress != previous {
		_, err = tx.ExecContext(ctx, `UPDATE channel_monitor_v2_probe_cadences SET next_rank=$3,anchor_rank=$4,anchor_at=$5
WHERE config_version=$1 AND round_start=$2`, cfg.Version, start, progress.nextRank, progress.anchorRank, progress.anchorAt)
		if err != nil {
			return nil, err
		}
	}
	dueIDs := make([]int64, len(due))
	slotNumbers := make([]int, len(due))
	offsets := make([]int64, len(due))
	for i, slot := range due {
		dueIDs[i], slotNumbers[i], offsets[i] = slot.groupID, slot.slot, slot.plannedAt.Sub(start).Microseconds()
	}
	rows, err := tx.QueryContext(ctx, `
WITH slots AS (
 SELECT group_id,slot,$1::timestamptz+offset_us*interval '1 microsecond' AS planned_at
 FROM UNNEST($2::bigint[], $3::integer[], $4::bigint[]) d(group_id,slot,offset_us)
 UNION ALL
 -- A preflight can finish after the scheduler has consumed this slot.
 -- Retry a known-unsent first attempt once, without rewinding the cursor.
 SELECT a.group_id,a.cadence_slot,a.planned_at FROM channel_monitor_v2_probe_attempts a
 WHERE a.group_id=ANY($10) AND a.round_start >= $1 AND a.round_start <= $5
 AND a.ordinal=a.cadence_slot AND a.status='abandoned' AND a.reason='not_dispatched'
 AND a.finished_at BETWEEN $5::timestamptz - interval '4 seconds' AND $5::timestamptz - interval '1 second'
), eligible AS MATERIALIZED (
 SELECT r.group_id,r.round_start,r.round_end,r.probe_model,r.probes_per_round
 FROM (SELECT DISTINCT group_id FROM slots) d
 JOIN channel_monitor_v2_display_rounds r ON r.group_id=d.group_id
 JOIN groups g ON g.id=r.group_id AND g.status='active' AND g.deleted_at IS NULL
 WHERE r.round_start <= $5 AND r.round_end > $5 AND r.config_version=$6
 AND (g.platform=ANY($7) OR g.platform=$8)
 -- A rolling upgrade hands this group over at the next round if r8 already
 -- claimed its own jittered slots. A manual test never claims an auto slot.
 AND NOT EXISTS (SELECT 1 FROM channel_monitor_v2_probe_attempts a
                 WHERE a.group_id=r.group_id AND a.round_start=r.round_start AND a.cadence_slot IS NULL)
 AND COALESCE((SELECT SUM(m.success_requests+m.error_requests) FROM channel_monitor_v2_metrics_1m m
               WHERE m.group_id=r.group_id AND m.platform=ANY($7)
               AND m.bucket_start >= $9 AND m.bucket_start < $1),0) < r.minimum_real_requests
), claimed AS (
 INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,cadence_slot,planned_at,started_at,status)
 SELECT e.group_id,e.round_start,
        CASE WHEN first_try.ordinal IS NULL THEN s.slot ELSE 60+s.slot END,
        s.slot,s.planned_at,GREATEST(s.planned_at,$5::timestamptz),'running'
 FROM slots s JOIN eligible e USING(group_id)
 LEFT JOIN channel_monitor_v2_probe_attempts first_try ON first_try.group_id=e.group_id
           AND first_try.round_start=e.round_start AND first_try.ordinal=s.slot
 WHERE s.slot <= e.probes_per_round AND s.planned_at >= e.round_start AND s.planned_at < e.round_end
 AND (first_try.ordinal IS NULL OR (first_try.status='abandoned' AND first_try.reason='not_dispatched'
                                    AND first_try.finished_at <= $5::timestamptz - interval '1 second'))
 ON CONFLICT DO NOTHING RETURNING group_id,round_start,ordinal,started_at
)
SELECT c.group_id,c.round_start,e.round_end,c.ordinal,e.probe_model,c.started_at
FROM claimed c JOIN eligible e USING(group_id,round_start)
ORDER BY c.started_at,c.group_id,c.ordinal
`, start, pq.Array(dueIDs), pq.Array(slotNumbers), pq.Array(offsets), now, cfg.Version, pq.Array(platforms), PlatformComposite, start.Add(-period), pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var jobs []monitorProbeJob
	for rows.Next() {
		job := monitorProbeJob{configVersion: cfg.Version, enabledPlatforms: platforms}
		if err := rows.Scan(&job.groupID, &job.round, &job.roundEnd, &job.ordinal, &job.model, &job.notBefore); err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}
