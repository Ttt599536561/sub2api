//go:build integration

package service

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestChannelMonitorV2ProbeCadence(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		groups, probes           int
		period, aggregationDelay time.Duration
	}{
		{"nine groups over five minutes", 9, 5, 5 * time.Minute, 0},
		{"late aggregation watermark", 9, 5, 5 * time.Minute, 40 * time.Second},
		{"120 targets per minute", 24, 5, time.Minute, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db := testChannelMonitorProbeDB(t)
			period := tc.period
			// Two successive rounds straddle the Shanghai calendar day's boundary.
			start := time.Date(2031, 1, 3, 16, 0, 0, 0, time.UTC).Add(-period)
			end := start.Add(2 * period)
			cfg := cadenceTestConfig(t, db, start, end, tc.groups, tc.probes, period)
			_, err := db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_probe_budget_days(budget_date,used_attempts,next_allowed_at)
VALUES ('2031-01-03',100,$1),('2031-01-04',100,$1)`, end.Add(time.Hour))
			require.NoError(t, err)
			workers := []*ChannelMonitorV2ProbeWorker{{db: db}, {db: db}}
			type run struct {
				job    monitorProbeJob
				finish time.Time
			}
			var held []run
			var peak, claims int
			ticksPerSubwindow := make(map[time.Time]map[time.Time]bool)
			for at := start; at.Before(end); at = at.Add(time.Second) {
				round := at.Truncate(period)
				ready := round.Add(tc.aggregationDelay)
				if tc.aggregationDelay > 0 && (at.Equal(round) || at.Equal(ready)) {
					through := round
					if at.Before(ready) {
						through = round.Add(-time.Minute)
					}
					_, err := db.ExecContext(ctx, "UPDATE channel_monitor_v2_watermarks SET data_through=$1 WHERE id=1", through)
					require.NoError(t, err)
				}
				remaining := held[:0]
				for _, r := range held {
					if at.Before(r.finish) {
						remaining = append(remaining, r)
						continue
					}
					require.NoError(t, workers[0].finishProbe(ctx, r.job, monitorProbeOutcome{status: "success", dispatched: true}))
				}
				held = remaining
				type batch struct {
					jobs []monitorProbeJob
					err  error
				}
				results := make(chan batch, len(workers))
				for _, w := range workers {
					go func() {
						jobs, err := w.schedule(ctx, cfg, at)
						results <- batch{jobs, err}
					}()
				}
				for range workers {
					b := <-results
					require.NoError(t, b.err)
					for _, j := range b.jobs {
						require.False(t, j.manual)
						require.True(t, j.round.Equal(at.Truncate(period)))
						held = append(held, run{j, at.Add(18 * time.Second)})
						claims++
						require.False(t, at.Before(ready), "claims require coverage of the full previous round")
						step := (period - tc.aggregationDelay) / time.Duration(tc.probes)
						slot := ready.Add(at.Sub(ready).Truncate(step))
						if ticksPerSubwindow[slot] == nil {
							ticksPerSubwindow[slot] = map[time.Time]bool{}
						}
						ticksPerSubwindow[slot][at] = true
					}
				}
				peak = max(peak, len(held))
			}
			for _, r := range held {
				require.NoError(t, workers[0].finishProbe(ctx, r.job, monitorProbeOutcome{status: "success", dispatched: true}))
			}
			require.Equal(t, 2*tc.groups*tc.probes, claims, "dispatch all eligible groups across both rounds, even with a saturated historical daily budget")
			if period == time.Minute {
				require.Greater(t, peak, 4, "slow outstanding requests must not block unrelated groups")
			}
			for round := start; round.Before(end); round = round.Add(period) {
				ready := round.Add(tc.aggregationDelay)
				for slot := 0; slot < tc.probes; slot++ {
					at := ready.Add(time.Duration(slot) * (period - tc.aggregationDelay) / time.Duration(tc.probes))
					require.GreaterOrEqual(t, len(ticksPerSubwindow[at]), 3, "spread groups across each subwindow rather than launching a single burst")
				}
			}
			rows, err := db.QueryContext(ctx, `SELECT group_id,round_start,
				COUNT(*),COUNT(DISTINCT cadence_slot),
				COUNT(*) FILTER (WHERE status='success' AND started_at >= planned_at AND started_at < round_start + make_interval(secs=>$1))
				FROM channel_monitor_v2_probe_attempts GROUP BY group_id,round_start`, period.Seconds())
			require.NoError(t, err)
			defer func() { require.NoError(t, rows.Close()) }()
			var seen int
			for rows.Next() {
				var groupID int64
				var round time.Time
				var count, slots, onTime int
				require.NoError(t, rows.Scan(&groupID, &round, &count, &slots, &onTime))
				require.Equal(t, tc.probes, count, "group %d round %s", groupID, round)
				require.Equal(t, count, slots, "each group has one distinct planned slot per subwindow")
				require.Equal(t, count, onTime)
				seen++
			}
			require.NoError(t, rows.Err())
			require.Equal(t, 2*tc.groups, seen)
			var untouched int
			require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM channel_monitor_v2_probe_budget_days WHERE used_attempts=100 AND next_allowed_at=$1", end.Add(time.Hour)).Scan(&untouched))
			require.Equal(t, 2, untouched)
		})
	}
}

func cadenceTestConfig(t *testing.T, db *sql.DB, start, end time.Time, groups, probes int, period time.Duration) *ChannelMonitorV2Config {
	t.Helper()
	ctx := t.Context()
	_, err := db.ExecContext(ctx, "INSERT INTO groups(id,status) SELECT g,'active' FROM generate_series(1,$1::int) AS g", groups)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, "INSERT INTO channel_monitor_v2_config(id,version,refresh_interval_seconds) VALUES(1,1,$1)", int(period.Seconds()))
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, "INSERT INTO channel_monitor_v2_watermarks(id,usage_coverage_start,error_coverage_start,data_through) VALUES(1,$1,$1,$2)", start.Add(-period), end)
	require.NoError(t, err)
	cfg := &ChannelMonitorV2Config{Enabled: true, Version: 1, RefreshIntervalSeconds: int(period.Seconds()), Platforms: []ChannelMonitorV2PlatformConfig{{Platform: PlatformOpenAI, Enabled: true}}, LowTrafficDisplay: &ChannelMonitorV2LowTrafficConfig{Enabled: true, MinimumRealRequests: 20}}
	for id := int64(1); id <= int64(groups); id++ {
		cfg.GroupIDs = append(cfg.GroupIDs, id)
		cfg.LowTrafficDisplay.PublishedGroups = append(cfg.LowTrafficDisplay.PublishedGroups, ChannelMonitorV2PublishedGroup{GroupID: id, ProbesPerRound: probes, ProbeModel: "test"})
	}
	return cfg
}

func TestChannelMonitorV2ProbeCadencePauseAndLegacyWorkers(t *testing.T) {
	ctx, db := t.Context(), testChannelMonitorProbeDB(t)
	worker := &ChannelMonitorV2ProbeWorker{db: db}
	start := time.Date(2031, 1, 3, 0, 0, 0, 0, time.UTC)
	const period = time.Minute
	cfg := cadenceTestConfig(t, db, start, start.Add(5*period), 9, 5, period)
	tick := func(at time.Time) {
		t.Helper()
		jobs, err := worker.schedule(ctx, cfg, at)
		require.NoError(t, err)
		for _, job := range jobs {
			require.True(t, job.round.Equal(at.Truncate(period)), "late workers may only claim the current round")
			require.NoError(t, worker.finishProbe(ctx, job, monitorProbeOutcome{dispatched: true, status: "success"}))
		}
	}
	for i := 0; i < 10; i++ {
		tick(start.Add(time.Duration(i) * time.Second))
	}
	// r7/r8 sends no slot column and only sends upstream after inserting a row.
	legacyClaim := func(round time.Time) int64 {
		t.Helper()
		res, err := db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,planned_at,started_at,status)
VALUES(1,$1,1000,$1,$1,'running') ON CONFLICT DO NOTHING`, round)
		require.NoError(t, err)
		n, err := res.RowsAffected()
		require.NoError(t, err)
		return n
	}
	require.Zero(t, legacyClaim(start), "legacy workers defer to the activated cadence")
	tick(start.Add(51 * time.Second))
	var oldSlots, failed, live int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE started_at-planned_at>interval '3 seconds'), count(*) FILTER(WHERE status='failure'),count(*) FROM channel_monitor_v2_probe_attempts`).Scan(&oldSlots, &failed, &live))
	require.Zero(t, oldSlots, "a stalled worker may not burst through overdue slots")
	require.Zero(t, failed, "an unclaimed slot is not a failed probe")
	require.Positive(t, live)
	require.Less(t, live, 9*5, "the paused part of the round has no fabricated samples")
	// Only the old worker runs next round. Its original insert must still work.
	next := start.Add(period)
	_, err := db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_display_rounds(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
VALUES(1,$1,$2,1,20,5,0,0,'test')`, next, next.Add(period))
	require.NoError(t, err)
	require.EqualValues(t, 1, legacyClaim(next))
	tick(start.Add(4 * period))
	var closed int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM channel_monitor_v2_probe_attempts WHERE round_start >= $1 AND round_start < $2 AND cadence_slot IS NOT NULL`, next, start.Add(4*period)).Scan(&closed))
	require.Zero(t, closed, "when a replica returns it does not backfill expired rounds")
}

func TestChannelMonitorV2ProbeCadenceLegacyHandover(t *testing.T) {
	ctx, db := t.Context(), testChannelMonitorProbeDB(t)
	worker := &ChannelMonitorV2ProbeWorker{db: db}
	start := time.Date(2031, 1, 3, 0, 0, 0, 0, time.UTC)
	const period = time.Minute
	cfg := cadenceTestConfig(t, db, start, start.Add(2*period), 2, 2, period)
	_, err := db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_display_rounds(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
VALUES (1,$1,$2,1,20,2,0,0,'test')`, start, start.Add(period))
	require.NoError(t, err)
	legacyClaim := func(round time.Time, ordinal int) int64 {
		t.Helper()
		res, err := db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,planned_at,started_at,status)
VALUES(1,$1,$2,$1,$1,'running') ON CONFLICT DO NOTHING`, round, ordinal)
		require.NoError(t, err)
		n, err := res.RowsAffected()
		require.NoError(t, err)
		if n > 0 {
			_, err = db.ExecContext(ctx, `UPDATE channel_monitor_v2_probe_attempts SET status='success', finished_at=started_at WHERE group_id=1 AND round_start=$1 AND ordinal=$2`, round, ordinal)
			require.NoError(t, err)
		}
		return n
	}
	require.EqualValues(t, 1, legacyClaim(start, 1))
	counts := map[time.Time]map[int64]int{
		start: {}, start.Add(period): {},
	}
	for at := start; at.Before(start.Add(2 * period)); at = at.Add(time.Second) {
		jobs, err := worker.schedule(ctx, cfg, at)
		require.NoError(t, err)
		for _, j := range jobs {
			counts[j.round.UTC()][j.groupID]++
			require.NoError(t, worker.finishProbe(ctx, j, monitorProbeOutcome{status: "success", dispatched: true}))
		}
		if at.Equal(start.Add(30 * time.Second)) {
			require.EqualValues(t, 1, legacyClaim(start, 2), "the original binary finishes its own group round")
		}
		if at.Equal(start.Add(period + 30*time.Second)) {
			require.Zero(t, legacyClaim(start.Add(period), 1000), "no legacy insert in the new cadence")
		}
	}
	require.Equal(t, map[int64]int{2: 2}, counts[start], "the new worker never duplicates a legacy group round")
	require.Equal(t, map[int64]int{1: 2, 2: 2}, counts[start.Add(period)])
}

func TestChannelMonitorV2ProbeCadenceUndispatchedRetry(t *testing.T) {
	ctx, db := t.Context(), testChannelMonitorProbeDB(t)
	start := time.Date(2031, 1, 3, 0, 0, 0, 0, time.UTC)
	const period = time.Minute
	cfg := cadenceTestConfig(t, db, start, start.Add(period), 1, 1, period)
	worker := &ChannelMonitorV2ProbeWorker{db: db}
	tick := func(delta time.Duration) []monitorProbeJob {
		t.Helper()
		jobs, err := worker.schedule(ctx, cfg, start.Add(delta))
		require.NoError(t, err)
		return jobs
	}
	finishUnsent := func(job monitorProbeJob, delta time.Duration) {
		t.Helper()
		out := monitorProbeOutcome{status: "abandoned", reason: "not_dispatched"}
		require.NoError(t, worker.finishProbe(ctx, job, out))
		require.NoError(t, worker.finishProbe(ctx, job, out))
		// The DB's clock records completion. Align it to the simulated tick.
		_, err := db.ExecContext(ctx, `UPDATE channel_monitor_v2_probe_attempts SET finished_at=$1 WHERE group_id=$2 AND round_start=$3 AND ordinal=$4`, start.Add(delta), job.groupID, job.round, job.ordinal)
		require.NoError(t, err)
	}
	first := tick(0)
	require.Len(t, first, 1)
	finishUnsent(first[0], 0)
	require.Empty(t, tick(0), "an immediate replay cannot start a retry")
	second := tick(time.Second)
	require.Len(t, second, 1)
	require.NotEqual(t, first[0].ordinal, second[0].ordinal)
	finishUnsent(second[0], time.Second)
	require.Empty(t, tick(2*time.Second), "an unsent retry must not cause an unbounded loop")
	var attempts, slots, abandoned, budgetRows int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*),count(DISTINCT cadence_slot),count(*) FILTER(WHERE status='abandoned' AND reason='not_dispatched') FROM channel_monitor_v2_probe_attempts`).Scan(&attempts, &slots, &abandoned))
	require.Equal(t, 2, attempts)
	require.Equal(t, 1, slots)
	require.Equal(t, 2, abandoned)
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM channel_monitor_v2_probe_budget_days").Scan(&budgetRows))
	require.Zero(t, budgetRows)
}
