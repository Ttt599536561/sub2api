package repository

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// The public directory, config, watermark and every measurement in a response
// must describe one committed database snapshot.
type channelMonitorV2ReadDB interface {
	sqlQueryer
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (r *channelMonitorV2Repository) readDB() channelMonitorV2ReadDB {
	if r.snapshot != nil {
		return r.snapshot
	}
	return r.db
}

// Take ordinary reader locks before PostgreSQL fixes the transaction snapshot.
// Keep a concurrent partition drop or TRUNCATE from hiding raw rows
// while building a published summary from that snapshot.
func (r *channelMonitorV2Repository) beginReadSnapshot(ctx context.Context) (*sql.Tx, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, "LOCK TABLE ONLY usage_logs, ONLY ops_error_logs IN ACCESS SHARE MODE"); err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("lock channel monitor activity sources: %w", err)
	}
	return tx, nil
}

func (r *channelMonitorV2Repository) GetGroupSummaries(ctx context.Context, f service.ChannelMonitorV2Filter, asOf time.Time) (*service.ChannelMonitorV2GroupSummaries, error) {
	tx, err := r.beginReadSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	reader := channelMonitorV2Repository{snapshot: tx}
	cfg, err := reader.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	if !cfg.Enabled {
		return nil, service.ErrChannelMonitorDisabled
	}
	result := &service.ChannelMonitorV2GroupSummaries{
		Mode: "legacy", Range: f.Range, RequestedStart: f.Start, RequestedEnd: f.End,
		ComputedAt: asOf, BucketSeconds: int(f.Bucket.Seconds()), RefreshIntervalSeconds: cfg.RefreshIntervalSeconds, Items: []service.ChannelMonitorV2GroupSummary{},
	}
	if policy := cfg.LowTrafficDisplay; policy != nil && policy.Enabled {
		result.Mode = "published"
		if err := reader.populateGroupSummaries(ctx, f, *cfg, asOf, result); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

type summaryEvidence struct {
	real    *metricAccumulator
	ignored int64
	input   service.ChannelMonitorV2SummaryInput
}

func (e *summaryEvidence) result(th service.ChannelMonitorV2HealthThresholds, minimumRealRequests int64) (service.ChannelMonitorV2SummaryMetrics, string, service.ChannelMonitorV2SummaryHealth) {
	if e.real != nil {
		e.input.Real = e.real.metric(1, false)
		applyIgnoredErrors(&e.input.Real, e.ignored)
	}
	if e.input.MinimumRealRequests > 0 {
		minimumRealRequests = e.input.MinimumRealRequests
	}
	e.input.MinimumRealRequests = minimumRealRequests
	return service.ChannelMonitorV2SummaryValues(e.input, th)
}
func (e *summaryEvidence) accumulator() *metricAccumulator {
	if e.real == nil {
		e.real = newMetricAccumulator()
	}
	return e.real
}

type summaryGroup struct {
	info              channelMonitorV2GroupInfo
	total             summaryEvidence
	buckets           []summaryEvidence
	latestRoundStart  time.Time
	latestProbeStatus string
}
type summaryGroups map[int64]*summaryGroup

func (g summaryGroups) forPeriod(id int64, start time.Time, f service.ChannelMonitorV2Filter, update func(*summaryEvidence)) {
	group := g[id]
	if group == nil || start.Before(f.Start) || !start.Before(f.End) {
		return
	}
	index := int(start.Sub(f.Start) / f.Bucket)
	update(&group.total)
	update(&group.buckets[index])
}

func (r *channelMonitorV2Repository) populateGroupSummaries(ctx context.Context, f service.ChannelMonitorV2Filter, cfg service.ChannelMonitorV2Config, asOf time.Time, result *service.ChannelMonitorV2GroupSummaries) error {
	ids := make([]int64, 0, len(cfg.LowTrafficDisplay.PublishedGroups))
	for _, p := range cfg.LowTrafficDisplay.PublishedGroups {
		ids = append(ids, p.GroupID)
	}
	// Set the restricted bit even for []: the old configured scope treats [] as "all".
	f.RestrictGroups, f.AllowedGroupIDs = true, ids
	ids, empty := channelMonitorV2ScopedGroupIDs(f, cfg)
	platforms := channelMonitorV2EnabledPlatforms(cfg)
	if empty || len(platforms) == 0 {
		return nil
	}
	info, err := r.loadChannelMonitorV2GroupInfo(ctx, ids)
	if err != nil {
		return err
	}
	groups := summaryGroups{}
	activeIDs := make([]int64, 0, len(info))
	for id, i := range info {
		// Composite groups route to concrete providers. Their facts are still
		// limited to enabled concrete platforms by channelMonitorV2Where.
		if i.platform != service.PlatformComposite && !containsString(platforms, i.platform) {
			continue
		}
		groups[id] = &summaryGroup{info: i, buckets: make([]summaryEvidence, int(f.End.Sub(f.Start)/f.Bucket))}
		activeIDs = append(activeIDs, id)
	}
	if len(activeIDs) == 0 {
		return nil
	}
	sort.Slice(activeIDs, func(i, j int) bool { return activeIDs[i] < activeIDs[j] })
	f.AllowedGroupIDs = activeIDs
	coverage, err := r.loadCoverage(ctx, f)
	if err != nil {
		return err
	}
	source := channelMonitorV2CommonCoverageFilter(f, *coverage)
	if source.End.After(asOf) {
		source.End = asOf
	}
	if source.Start.Before(source.End) {
		if err := r.readSummaryReal(ctx, source, f, cfg, groups); err != nil {
			return err
		}
	}
	if err := r.readSummaryRounds(ctx, f, asOf, activeIDs, groups); err != nil {
		return err
	}
	if err := r.readSummaryProbes(ctx, f, asOf, activeIDs, groups); err != nil {
		return err
	}
	if err := r.readLatestSummaryProbes(ctx, asOf, activeIDs, groups); err != nil {
		return err
	}
	averages, err := r.loadGroupAverageTPS(ctx, f, cfg, activeIDs, asOf)
	if err != nil {
		return err
	}
	for _, id := range activeIDs {
		g := groups[id]
		m, h, signals := g.total.result(cfg.HealthThresholds, cfg.LowTrafficDisplay.MinimumRealRequests)
		// Keep overall health based on the original evidence, but never use
		// the window average as a substitute for a missing interval.
		m.Availability = nil
		signals.Availability = "no-data"
		m.AverageTPS = averages[id].average
		m.ReferenceTPS = averages[id].reference
		if g.total.input.Real.RequestCount == 0 {
			switch g.latestProbeStatus {
			case "success":
				h = "healthy"
			case "failure":
				h = "critical"
			default:
				h = "no-data"
			}
		}
		row := service.ChannelMonitorV2GroupSummary{GroupID: id, Name: g.info.name, Platform: g.info.platform, Metrics: m, Health: h, MetricHealth: signals, Buckets: make([]service.ChannelMonitorV2SummaryBucket, len(g.buckets))}
		for i := range g.buckets {
			at := f.Start.Add(time.Duration(i) * f.Bucket)
			metrics, health, bucketSignals := g.buckets[i].result(cfg.HealthThresholds, cfg.LowTrafficDisplay.MinimumRealRequests)
			bucket := service.ChannelMonitorV2SummaryBucket{Start: at, End: at.Add(f.Bucket), Health: g.buckets[i].input.BucketHealth(health), ChannelMonitorV2SummaryMetrics: metrics}
			row.Buckets[i] = bucket
			// A measured zero is an outage. Later empty intervals must not
			// erase it or fall back to an older successful interval.
			if bucket.Availability != nil {
				row.Metrics.Availability = bucket.Availability
				row.MetricHealth.Availability = bucketSignals.Availability
			}
			// Buckets are chronological. Use the same value as the latest recorded
			// bucket's tooltip, keeping the saved round draw for a wholly idle window.
			if bucket.Health != "no-data" {
				row.Metrics.CacheRate = bucket.CacheRate
				row.MetricHealth.Cache = bucketSignals.Cache
			}
		}
		result.Items = append(result.Items, row)
	}
	return nil
}

func (r *channelMonitorV2Repository) readSummaryReal(ctx context.Context, source, display service.ChannelMonitorV2Filter, cfg service.ChannelMonitorV2Config, groups summaryGroups) error {
	// 12h/1d fixed rollups close only at their boundary. Use hourly rollups for
	// those views. Coverage can start or end inside any rollup, so use exact
	// minute facts for the partial edges to avoid losing or overcounting them.
	rollup := min(source.Bucket, time.Hour)
	rollupStart := source.Start.Truncate(rollup)
	if rollupStart.Before(source.Start) {
		rollupStart = rollupStart.Add(rollup)
	}
	if rollupStart.After(source.End) {
		rollupStart = source.End
	}
	rollupEnd := source.End.Truncate(rollup)
	if rollupEnd.Before(rollupStart) {
		rollupEnd = rollupStart
	}
	for _, span := range []struct {
		start, end time.Time
		bucket     time.Duration
	}{
		{source.Start, rollupStart, time.Minute},
		{rollupStart, rollupEnd, rollup},
		{rollupEnd, source.End, time.Minute},
	} {
		if !span.start.Before(span.end) {
			continue
		}
		filter := source
		filter.Start, filter.End, filter.Bucket = span.start, span.end, span.bucket
		if err := r.readSummaryRealSpan(ctx, filter, display, cfg, groups); err != nil {
			return err
		}
	}
	return nil
}

func (r *channelMonitorV2Repository) readSummaryRealSpan(ctx context.Context, source, display service.ChannelMonitorV2Filter, cfg service.ChannelMonitorV2Config, groups summaryGroups) error {
	facts, err := r.loadFacts(ctx, source, cfg, true)
	if err != nil {
		return err
	}
	for _, f := range facts {
		at, err := time.Parse(time.RFC3339Nano, f.BucketStart)
		if err != nil {
			return err
		}
		groups.forPeriod(f.GroupID, at, display, func(p *summaryEvidence) { p.accumulator().addFact(f) })
	}
	hist, err := r.loadHistograms(ctx, source, cfg, 0, true)
	if err != nil {
		return err
	}
	for _, h := range hist {
		if h.Metric != "ttft" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, h.BucketStart)
		if err != nil {
			return err
		}
		groups.forPeriod(h.GroupID, at, display, func(p *summaryEvidence) { p.accumulator().addHistogram(h) })
	}
	ignored, _, err := r.loadIgnoredErrorCountsByMatrixKey(ctx, source, cfg, service.ChannelMonitorV2GroupByPlatformGroup)
	if err != nil {
		return err
	}
	for key, buckets := range ignored {
		for start, n := range buckets {
			at, err := time.Parse(time.RFC3339Nano, start)
			if err != nil {
				return err
			}
			groups.forPeriod(key.groupID, at, display, func(p *summaryEvidence) { p.ignored += n })
		}
	}
	return nil
}

func (r *channelMonitorV2Repository) readSummaryRounds(ctx context.Context, f service.ChannelMonitorV2Filter, asOf time.Time, ids []int64, groups summaryGroups) error {
	// Each displayed bucket needs only its latest round. The bounded lookup
	// can walk the (group_id, round_start) primary key backwards.
	rows, err := r.readDB().QueryContext(ctx, `
 SELECT published.group_id, bucket.start_at, latest.round_start, latest.minimum_real_requests, latest.cache_tenths, latest.ttft_ms
 FROM unnest($2::bigint[]) AS published(group_id)
 CROSS JOIN generate_series($3::timestamptz, $4::timestamptz - $1::interval, $1::interval) AS bucket(start_at)
 CROSS JOIN LATERAL (
   SELECT round_start, minimum_real_requests, cache_tenths, ttft_ms
   FROM channel_monitor_v2_display_rounds
   WHERE group_id = published.group_id
     AND round_start >= bucket.start_at AND round_start < bucket.start_at + $1::interval
     AND round_start <= $5
   ORDER BY round_start DESC
   LIMIT 1
 ) latest`, fmt.Sprintf("%d seconds", int(f.Bucket.Seconds())), pq.Array(ids), f.Start, f.End, asOf)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, minimumRealRequests, ms int64
		var bucket, roundStart time.Time
		var cache int
		if err := rows.Scan(&id, &bucket, &roundStart, &minimumRealRequests, &cache, &ms); err != nil {
			return err
		}
		g := groups[id]
		p := &g.buckets[int(bucket.Sub(f.Start)/f.Bucket)]
		p.input.MinimumRealRequests = minimumRealRequests
		p.input.CacheTenths, p.input.DisplayTTFTMs = &cache, &ms
		if g.latestRoundStart.IsZero() || roundStart.After(g.latestRoundStart) {
			g.latestRoundStart = roundStart
			g.total.input.CacheTenths, g.total.input.DisplayTTFTMs = &cache, &ms
		}
	}
	return rows.Err()
}

var channelMonitorV2RawProbeCounts = `
 SELECT group_id,` + channelMonitorV2DateBinExpr("started_at") + `,COUNT(*) FILTER (WHERE status='success'),COUNT(*) FILTER (WHERE status='failure'),NULL::bigint[]
 FROM channel_monitor_v2_all_probe_attempts WHERE group_id=ANY($2) AND started_at >= $3 AND started_at < $4
 AND finished_at <= $5 AND status IN ('success','failure') GROUP BY 1,2`

// An hourly total is exact as soon as all of its terminal rows have become
// visible at asOf. Partial edge hours and hours with a later completion use raw rows.
var channelMonitorV2HourlyProbeCounts = `
WITH hours AS (
 SELECT group_id,bucket_start,successes,failures,
        latest_finish <= $5 AND bucket_start >= $3 AND bucket_start + interval '1 hour' <= $4 AS complete
 FROM channel_monitor_v2_probe_totals_1h
 WHERE group_id=ANY($2) AND bucket_start >= date_trunc('hour',$3::timestamptz,'UTC') AND bucket_start < $4
   AND earliest_finish <= $5
)
SELECT group_id,` + channelMonitorV2DateBinExpr("bucket_start") + `,
       COALESCE(sum(successes) FILTER (WHERE complete),0),COALESCE(sum(failures) FILTER (WHERE complete),0),
       array_agg(extract(epoch from bucket_start)::bigint) FILTER (WHERE NOT complete)
FROM hours GROUP BY 1,2`

var channelMonitorV2PartialProbeCounts = `
SELECT h.group_id,` + channelMonitorV2DateBinExpr("to_timestamp(h.start_epoch)") + `,sum(visible.successes),sum(visible.failures),NULL::bigint[]
FROM unnest($2::bigint[], $6::bigint[]) AS h(group_id,start_epoch)
CROSS JOIN LATERAL (
 SELECT count(*) FILTER (WHERE status='success') AS successes,count(*) FILTER (WHERE status='failure') AS failures
 FROM channel_monitor_v2_all_probe_attempts a
 WHERE a.group_id=h.group_id
   AND a.started_at >= GREATEST(to_timestamp(h.start_epoch),$3::timestamptz)
   AND a.started_at < LEAST(to_timestamp(h.start_epoch) + interval '1 hour',$4::timestamptz)
   AND a.status IN ('success','failure') AND a.finished_at <= $5
) visible GROUP BY 1,2`

func (r *channelMonitorV2Repository) readSummaryProbes(ctx context.Context, f service.ChannelMonitorV2Filter, asOf time.Time, ids []int64, groups summaryGroups) error {
	interval := fmt.Sprintf("%d seconds", int(f.Bucket.Seconds()))
	query := channelMonitorV2RawProbeCounts
	if f.Bucket >= time.Hour && f.Bucket%time.Hour == 0 {
		query = channelMonitorV2HourlyProbeCounts
	}
	rows, err := r.readDB().QueryContext(ctx, query, interval, pq.Array(ids), f.Start, f.End, asOf)
	if err != nil {
		return err
	}
	var partialIDs, partialHours []int64
	read := func(rows *sql.Rows) error {
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id, success, failure int64
			var at time.Time
			var hours pq.Int64Array
			if err := rows.Scan(&id, &at, &success, &failure, &hours); err != nil {
				return err
			}
			for _, hour := range hours {
				partialIDs = append(partialIDs, id)
				partialHours = append(partialHours, hour)
			}
			groups.forPeriod(id, at, f, func(p *summaryEvidence) { p.input.ProbeSuccess += success; p.input.ProbeFailure += failure })
		}
		return rows.Err()
	}
	if err := read(rows); err != nil || len(partialIDs) == 0 {
		return err
	}
	// Run detail lookups only for genuinely incomplete hours. Keeping this out
	// of the bulk SUM also avoids a per-hour nested-loop estimate and JIT work
	// in a normal thirty-day read with no incomplete hours.
	rows, err = r.readDB().QueryContext(ctx, channelMonitorV2PartialProbeCounts, interval, pq.Array(partialIDs), f.Start, f.End, asOf, pq.Array(partialHours))
	if err != nil {
		return err
	}
	return read(rows)
}

// Snapshot visibility follows completion time. The latest observation is
// ordered by start time so a slow earlier probe cannot override a newer one.
func (r *channelMonitorV2Repository) readLatestSummaryProbes(ctx context.Context, asOf time.Time, ids []int64, groups summaryGroups) error {
	const currentProbeLifetime = 90 * time.Minute
	rows, err := r.readDB().QueryContext(ctx, `
 SELECT g.id, latest.status FROM unnest($1::bigint[]) AS g(id)
 CROSS JOIN LATERAL (
   SELECT status FROM channel_monitor_v2_all_probe_attempts
   WHERE group_id=g.id AND status IN ('success','failure') AND finished_at <= $2
     AND started_at >= $3 AND started_at <= $2
   ORDER BY started_at DESC, round_start DESC, ordinal DESC, source DESC LIMIT 1
 ) latest`, pq.Array(ids), asOf, asOf.Add(-currentProbeLifetime))
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var status string
		if err := rows.Scan(&id, &status); err != nil {
			return err
		}
		groups[id].latestProbeStatus = status
	}
	return rows.Err()
}
