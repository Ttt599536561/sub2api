//go:build integration

package service

import (
	"context"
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
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE started_at-planned_at>interval '3 seconds'), count(*) FILTER(WHERE status='failure'),count(*) FILTER(WHERE started_at IS NOT NULL) FROM channel_monitor_v2_probe_attempts`).Scan(&oldSlots, &failed, &live))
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

func TestProbeDurablePlanRegressions(t *testing.T) {
	for _, tc := range []string{"transition", "retry", "short pause", "late watermark", "mixed traffic", "withdrawn", "joining", "unobserved"} {
		t.Run(tc, func(t *testing.T) {
			db := testChannelMonitorProbeDB(t)
			ctx := t.Context()
			start := time.Date(2031, 1, 1, 0, 0, 0, 0, time.UTC)
			period := time.Minute
			groups, per := 10, 60
			switch tc {
			case "transition", "retry":
				groups, per = 1, 1
			case "joining":
				period = 5 * time.Minute
				groups, per = 2, 4
			case "withdrawn", "unobserved":
				groups, per = 2, 2
			case "mixed traffic":
				period = 5 * time.Minute
				groups, per = 60, 1
			}
			cfg := cadenceTestConfig(t, db, start, start.Add(10*time.Minute), groups, per, period)
			worker := ChannelMonitorV2ProbeWorker{db: db}
			tick := func(delta time.Duration) []monitorProbeJob {
				jobs, err := worker.schedule(ctx, cfg, start.Add(delta))
				require.NoError(t, err)
				if tc != "retry" {
					for _, job := range jobs {
						require.NoError(t, worker.finishProbe(ctx, job, monitorProbeOutcome{status: "success", dispatched: true}))
					}
				}
				return jobs
			}
			switch tc {
			case "transition":
				_, err := db.ExecContext(ctx, "UPDATE channel_monitor_v2_watermarks SET usage_coverage_start=$1,error_coverage_start=$1", start.Add(-5*time.Minute))
				require.NoError(t, err)
				require.Len(t, tick(0), 1)
				cfg.Version++
				cfg.RefreshIntervalSeconds = 300
				_, err = db.ExecContext(ctx, "UPDATE channel_monitor_v2_config SET version=2, refresh_interval_seconds=300")
				require.NoError(t, err)
				require.Empty(t, tick(12*time.Second))
				require.Len(t, tick(time.Minute), 1, "the first slot belongs to the new transition round")
			case "retry":
				j := tick(0)
				require.Len(t, j, 1)
				require.NoError(t, worker.finishProbe(ctx, j[0], monitorProbeOutcome{status: "abandoned", reason: "not_dispatched"}))
				_, err := db.ExecContext(ctx, "UPDATE channel_monitor_v2_probe_attempts SET finished_at=$1", start)
				require.NoError(t, err)
				retry := tick(12 * time.Second)
				require.Len(t, retry, 1)
				require.Equal(t, 61, retry[0].ordinal)
				require.Empty(t, tick(13*time.Second))
			case "short pause":
				total := 0
				for i := 0; i <= 10; i++ {
					total += len(tick(time.Duration(i) * time.Second))
				}
				seen := map[time.Time]bool{}
				lastTransport := start.Add(13999 * time.Millisecond)
				_, err := db.ExecContext(ctx, "UPDATE channel_monitor_v2_probe_cadences SET last_transport_at=$1 WHERE config_version=1 AND round_start=$2", lastTransport, start)
				require.NoError(t, err)
				jobs := tick(14 * time.Second)
				require.NotEmpty(t, jobs)
				require.GreaterOrEqual(t, jobs[0].notBefore.Sub(lastTransport), 48*time.Millisecond, "leave room after an actually dispatched late transport")
				for _, j := range jobs {
					require.False(t, seen[j.notBefore], "simultaneous catchup at %s", j.notBefore)
					seen[j.notBefore] = true
				}
				total += len(jobs)
				for i := 15; i < 60; i++ {
					total += len(tick(time.Duration(i) * time.Second))
				}
				require.Equal(t, 600, total, "the remaining 46 seconds suffice for all distinct slots")
			case "late watermark":
				var times []time.Time
				covered := map[int64]bool{}
				for tickAt := 55900 * time.Millisecond; tickAt < time.Minute; tickAt += time.Second {
					for _, j := range tick(tickAt) {
						times = append(times, j.notBefore)
						covered[j.groupID] = true
					}
				}
				require.Len(t, covered, groups, "spread scarce observations across all groups")
				require.Less(t, len(times), 600)
				for i := 1; i < len(times); i++ {
					require.GreaterOrEqual(t, times[i].Sub(times[i-1]), 40*time.Millisecond, "avoid compressing 600/minute into 2 seconds")
				}
				tick(time.Minute)
				var stale, expired int
				require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE status='pending'),count(*) FILTER(WHERE status='abandoned' AND reason='round_expired' AND started_at IS NULL) FROM channel_monitor_v2_probe_attempts WHERE round_start=$1`, start).Scan(&stale, &expired))
				require.Zero(t, stale)
				require.Equal(t, 600-len(times), expired)
			case "joining":
				_, err := db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_display_rounds(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model) VALUES(2,$1,$2,0,20,4,0,0,'old')`, start, start.Add(time.Minute))
				require.NoError(t, err)
				var arrivals []int64
				for sec := 0; sec < 300; sec++ {
					for _, j := range tick(time.Duration(sec) * time.Second) {
						if sec >= 60 {
							arrivals = append(arrivals, j.groupID)
						}
					}
				}
				require.Len(t, arrivals, 7)
				require.Contains(t, arrivals[:3], int64(1), "joining group cannot take all early positions")
			case "unobserved":
				_, err := db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_display_rounds(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model) SELECT id,$1,$2,1,20,2,0,0,'test' FROM groups`, start, start.Add(time.Minute))
				require.NoError(t, err)
				_, err = db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,cadence_slot,planned_at,started_at,finished_at,status,reason) VALUES (1,$1,1,1,$1,$1,$1,'success',''),(2,$1,1,1,$1,$1,$1,'abandoned','not_dispatched'),(2,$1,61,1,$1,$1,$1,'abandoned','not_dispatched')`, start)
				require.NoError(t, err)
				jobs := tick(time.Minute - 500*time.Millisecond)
				require.Len(t, jobs, 1)
				require.EqualValues(t, 2, jobs[0].groupID, "the only remaining launch goes to the group still without an observation")
			case "withdrawn":
				first := tick(0)
				require.Len(t, first, 1)
				_, err := db.ExecContext(ctx, "UPDATE groups SET status='inactive' WHERE id<>$1", first[0].groupID)
				require.NoError(t, err)
				var next []time.Duration
				for i := 1; i < 60; i++ {
					for _, j := range tick(time.Duration(i) * time.Second) {
						require.Equal(t, first[0].groupID, j.groupID)
						next = append(next, j.notBefore.Sub(start))
					}
				}
				require.Len(t, next, 1)
				require.Less(t, next[0], 42*time.Second, "withdrawn group must not postpone a healthy group's due job")
			case "mixed traffic":
				_, err := db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_metrics_1m(group_id,bucket_start,success_requests) SELECT id,$1,20 FROM groups WHERE id>2`, start.Add(-time.Minute))
				require.NoError(t, err)
				var times []time.Duration
				for i := 0; i < 300; i++ {
					for _, j := range tick(time.Duration(i) * time.Second) {
						times = append(times, j.notBefore.Sub(start))
					}
				}
				require.Len(t, times, 2)
				require.InDelta(t, 150, times[1].Seconds()-times[0].Seconds(), 2)
				var gapUS int64
				require.NoError(t, db.QueryRowContext(ctx, "SELECT min_gap_us FROM channel_monitor_v2_probe_cadences WHERE config_version=1 AND round_start=$1", start).Scan(&gapUS))
				require.InDelta(t, 74_500_000, gapUS, 1, "transport spacing uses only the two eligible groups")
			}
		})
	}
}

func TestChannelMonitorV2RangeEditPreservesCurrentProbeCadence(t *testing.T) {
	ctx, db := t.Context(), testChannelMonitorProbeDB(t)
	start := time.Date(2031, 1, 3, 10, 0, 0, 0, time.UTC)
	const period = 5 * time.Minute
	cfg := cadenceTestConfig(t, db, start, start.Add(2*period), 1, 3, period)
	w := &ChannelMonitorV2ProbeWorker{db: db, settings: &monitorProbeRuntimeStub{enabled: true}}
	_, err := db.ExecContext(ctx, `INSERT INTO groups(id,status) VALUES(2,'active');
		INSERT INTO accounts(id) VALUES (99);
		INSERT INTO account_groups(account_id,group_id) VALUES (99,1)`)
	require.NoError(t, err)
	accountCtx := context.WithValue(ctx, monitorProbeDispatchAccountKey{}, int64(99))
	var before, after, cachedClaims int
	cachedBeforeSave := *cfg
	for sec := 0; sec < 300; sec++ {
		at := start.Add(time.Duration(sec) * time.Second)
		if sec == 60 {
			// An admin changes an unrelated, unpublished group's range.
			var gen int
			require.NoError(t, db.QueryRowContext(ctx, `UPDATE channel_monitor_v2_config
				SET version=version+1, tps_reference_ranges='{"2":{"min":20,"max":30}}'
				WHERE version=$1 RETURNING version,probe_generation`, cfg.Version).Scan(&cfg.Version, &gen))
			require.Equal(t, 2, cfg.Version)
			require.Equal(t, 1, gen)
			_, _, err := w.claimManualProbe(ctx, cfg, 1, 1, "test-admin", "stale", at)
			require.ErrorIs(t, err, ErrChannelMonitorV2ConfigConflict)
			manual, _, err := w.claimManualProbe(ctx, cfg, 1, cfg.Version, "test-admin", "current", at)
			require.NoError(t, err)
			require.Equal(t, gen, manual.configVersion)
			require.NoError(t, w.authorizeDispatch(accountCtx, manual, PlatformOpenAI))
			require.NoError(t, w.finishProbe(ctx, manual, monitorProbeOutcome{status: "abandoned", reason: "not_dispatched"}))
		}
		observed := cfg
		if sec >= 60 && sec < 180 {
			// This replica cached the old public revision. It may still claim
			// the next slot because its generation has not changed.
			observed = &cachedBeforeSave
		}
		jobs, err := w.schedule(ctx, observed, at)
		require.NoError(t, err)
		for _, job := range jobs {
			require.NoError(t, w.authorizeDispatch(accountCtx, job, PlatformOpenAI))
			require.NoError(t, w.finishProbe(ctx, job, monitorProbeOutcome{status: "success", dispatched: true}))
		}
		if observed == &cachedBeforeSave {
			cachedClaims += len(jobs)
		}
		if sec < 60 {
			before += len(jobs)
		} else {
			after += len(jobs)
		}
	}
	require.Equal(t, 1, before)
	require.Equal(t, 2, after)
	require.Equal(t, 1, cachedClaims)
	// A real probe setting edit still fences transport reservations, including
	// when an older app performs the update without naming probe_generation.
	var generation int
	require.NoError(t, db.QueryRowContext(ctx, `UPDATE channel_monitor_v2_config SET version=version+1,
		group_ids=ARRAY[2]::bigint[] RETURNING probe_generation`).Scan(&generation))
	require.Equal(t, 3, generation)
	require.Error(t, w.authorizeDispatch(accountCtx, monitorProbeJob{groupID: 1, configVersion: 1}, PlatformOpenAI))
}
