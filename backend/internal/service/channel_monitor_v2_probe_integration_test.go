//go:build integration

package service

import (
	"context"
	"database/sql"
	"os"
	"sync"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

type monitorProbeRuntimeStub struct{ enabled bool }

func (s *monitorProbeRuntimeStub) GetChannelMonitorRuntime(context.Context) ChannelMonitorRuntime {
	return ChannelMonitorRuntime{Enabled: s.enabled, Mode: ChannelMonitorModeV2}
}

func TestChannelMonitorV2ProbeBudgetIsAtomicAcrossConcurrentClaims(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	container, err := tcpostgres.Run(ctx, "postgres:18.1-alpine3.23",
		tcpostgres.WithDatabase("monitor_probe_budget_test"),
		tcpostgres.WithUsername("postgres"), tcpostgres.WithPassword("postgres"),
		tcpostgres.BasicWaitStrategies())
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		require.NoError(t, container.Terminate(cleanupCtx))
	})
	dsn, err := container.ConnectionString(ctx, "sslmode=disable", "TimeZone=UTC")
	require.NoError(t, err)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.PingContext(ctx))

	migration, err := os.ReadFile("../../migrations/267_channel_monitor_v2_display_rounds.sql")
	require.NoError(t, err)
	for _, statement := range []string{
		`CREATE TABLE groups (id BIGINT PRIMARY KEY, status TEXT NOT NULL, platform TEXT NOT NULL DEFAULT 'openai', deleted_at TIMESTAMPTZ)`,
		`CREATE TABLE accounts (id BIGINT PRIMARY KEY, status TEXT NOT NULL DEFAULT 'active', schedulable BOOLEAN NOT NULL DEFAULT TRUE, deleted_at TIMESTAMPTZ, auto_pause_on_expired BOOLEAN NOT NULL DEFAULT TRUE, expires_at TIMESTAMPTZ, rate_limit_reset_at TIMESTAMPTZ, overload_until TIMESTAMPTZ, temp_unschedulable_until TIMESTAMPTZ)`,
		`CREATE TABLE account_groups (account_id BIGINT NOT NULL REFERENCES accounts(id), group_id BIGINT NOT NULL REFERENCES groups(id), PRIMARY KEY (account_id,group_id))`,
		`CREATE TABLE channel_monitor_v2_config (id INTEGER PRIMARY KEY, version INTEGER NOT NULL)`,
		`CREATE TABLE channel_monitor_v2_watermarks (id INTEGER PRIMARY KEY, data_through TIMESTAMPTZ NOT NULL, usage_coverage_start TIMESTAMPTZ NOT NULL, error_coverage_start TIMESTAMPTZ NOT NULL)`,
		`CREATE TABLE channel_monitor_v2_metrics_1m (group_id BIGINT NOT NULL, bucket_start TIMESTAMPTZ NOT NULL, platform TEXT NOT NULL DEFAULT 'openai', success_requests BIGINT NOT NULL DEFAULT 0, error_requests BIGINT NOT NULL DEFAULT 0)`,
	} {
		_, err := db.ExecContext(ctx, statement)
		require.NoError(t, err)
	}

	_, err = db.ExecContext(ctx, string(migration))
	require.NoError(t, err)
	manualMigration, err := os.ReadFile("../../migrations/268_channel_monitor_v2_manual_probes.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, string(manualMigration))
	require.NoError(t, err)

	now := time.Date(2026, 12, 2, 10, 2, 0, 0, time.UTC)
	period := 5 * time.Minute
	roundStart := now.Truncate(period)
	_, err = db.ExecContext(ctx, `INSERT INTO groups(id,status) VALUES (42,'active')`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_display_rounds(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model) VALUES (42,$1,$2,1,20,4,800,500,'probe-model')`, roundStart, roundStart.Add(period))
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_watermarks(id,data_through,usage_coverage_start,error_coverage_start) VALUES (1,$1,$2,$2)`, roundStart.Add(period), roundStart.Add(-24*time.Hour))
	require.NoError(t, err)

	cfg := &ChannelMonitorV2Config{
		Enabled:                true,
		Version:                1,
		RefreshIntervalSeconds: 300,
		Platforms:              []ChannelMonitorV2PlatformConfig{{Platform: PlatformOpenAI, Enabled: true}},
		GroupIDs:               []int64{42},
		LowTrafficDisplay:      &ChannelMonitorV2LowTrafficConfig{Enabled: true, MinimumRealRequests: 20, PublishedGroups: []ChannelMonitorV2PublishedGroup{{GroupID: 42, ProbesPerRound: 4, ProbeModel: "probe-model"}}},
	}
	claimAt := func(t *testing.T, cfg *ChannelMonitorV2Config, at time.Time) []monitorProbeJob {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer tx.Rollback()
		jobs, err := claimMonitorProbes(ctx, tx, cfg, at)
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
		return jobs
	}
	t.Run("disabled concrete group platform does not consume budget", func(t *testing.T) {
		disabledCfg := *cfg
		disabledCfg.Platforms = []ChannelMonitorV2PlatformConfig{{Platform: PlatformAnthropic, Enabled: true}}
		require.Empty(t, claimAt(t, &disabledCfg, now))
	})
	t.Run("threshold uses only enabled platforms in a completed period", func(t *testing.T) {
		_, err := db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_metrics_1m(group_id,bucket_start,platform,success_requests) VALUES (42,$1,'openai',20)`, roundStart.Add(-time.Minute))
		require.NoError(t, err)
		require.Empty(t, claimAt(t, cfg, now))
		_, err = db.ExecContext(ctx, `UPDATE channel_monitor_v2_metrics_1m SET platform='anthropic'`)
		require.NoError(t, err)
	})
	t.Run("claim respects the active config version", func(t *testing.T) {
		stale := *cfg
		stale.Version = 2
		require.Empty(t, claimAt(t, &stale, now))
	})
	type claimResult struct {
		jobs []monitorProbeJob
		err  error
	}
	start := make(chan struct{})
	results := make(chan claimResult, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			tx, beginErr := db.BeginTx(ctx, nil)
			if beginErr != nil {
				results <- claimResult{err: beginErr}
				return
			}
			jobs, claimErr := claimMonitorProbes(ctx, tx, cfg, now)
			if claimErr != nil {
				_ = tx.Rollback()
				results <- claimResult{err: claimErr}
				return
			}
			if commitErr := tx.Commit(); commitErr != nil {
				results <- claimResult{err: commitErr}
				return
			}
			results <- claimResult{jobs: jobs}
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	totalJobs := 0
	for result := range results {
		require.NoError(t, result.err)
		totalJobs += len(result.jobs)
	}
	require.Equal(t, 1, totalJobs, "concurrent instances must reserve only one daily slot")
	var used, attempts int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT used_attempts FROM channel_monitor_v2_probe_budget_days`).Scan(&used))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_monitor_v2_probe_attempts WHERE status='running'`).Scan(&attempts))
	require.Equal(t, 1, used)
	require.Equal(t, 1, attempts)
	var claimedGroup int64
	var claimedRound, plannedAt time.Time
	var claimedOrdinal int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT group_id,round_start,ordinal,planned_at FROM channel_monitor_v2_probe_attempts WHERE status='running'`).Scan(&claimedGroup, &claimedRound, &claimedOrdinal, &plannedAt))
	require.False(t, plannedAt.Before(roundStart))
	require.True(t, plannedAt.Before(roundStart.Add(period/4)), "the first dispatch is due within its configured subwindow")
	require.True(t, plannedAt.Before(now), "the stored plan is not just the claim timestamp")
	worker := &ChannelMonitorV2ProbeWorker{db: db}
	require.NoError(t, worker.finishProbe(ctx, monitorProbeJob{groupID: claimedGroup, round: claimedRound, ordinal: claimedOrdinal}, monitorProbeOutcome{status: "abandoned", reason: "not_dispatched"}))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT used_attempts FROM channel_monitor_v2_probe_budget_days`).Scan(&used))
	require.Zero(t, used, "a known pre-dispatch failure returns its unused daily budget slot")
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_monitor_v2_probe_attempts WHERE status='abandoned' AND reason='not_dispatched'`).Scan(&attempts))
	require.Equal(t, 1, attempts, "pre-dispatch outcome is retained for audit")
	cooldownTx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	cooldownJobs, err := claimMonitorProbes(ctx, cooldownTx, cfg, now)
	require.NoError(t, err)
	require.Empty(t, cooldownJobs, "a local preflight failure is throttled instead of retried on every scheduler tick")
	require.NoError(t, cooldownTx.Commit())

	reclaimAt := now.Add(31 * time.Second)
	reclaimTx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	reclaimedJobs, err := claimMonitorProbes(ctx, reclaimTx, cfg, reclaimAt)
	require.NoError(t, err)
	require.Len(t, reclaimedJobs, 1, "the known unsent request does not consume the round's target")
	require.Equal(t, 2, reclaimedJobs[0].ordinal, "attempt audit ordinals remain unique after a budget refund")
	require.NoError(t, reclaimTx.Commit())

	_, err = db.ExecContext(ctx, `UPDATE channel_monitor_v2_probe_attempts SET status='failure',finished_at=$1 WHERE status='running'`, now)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE channel_monitor_v2_probe_budget_days SET used_attempts=99,next_allowed_at=NULL`)
	require.NoError(t, err)

	capAt := roundStart.Add(4 * time.Minute)
	require.Len(t, claimAt(t, cfg, capAt), 1, "the 100th reservation is allowed")
	require.Empty(t, claimAt(t, cfg, capAt), "the daily hard cap blocks the 101st reservation")
	require.NoError(t, db.QueryRowContext(ctx, `SELECT used_attempts FROM channel_monitor_v2_probe_budget_days`).Scan(&used))
	require.Equal(t, monitorProbeDailyLimit, used) // Concurrent workers persist one stable display snapshot. The global daily
	// budget is exhausted above, so this planning check cannot send upstream traffic.
	_, err = db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_config(id,version) VALUES (1,1)`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO groups(id,status) VALUES (43,'active'),(44,'active')`)
	require.NoError(t, err)
	planCfg := &ChannelMonitorV2Config{
		Version: 1, Enabled: true, RefreshIntervalSeconds: 60, Platforms: cfg.Platforms, GroupIDs: []int64{43},
		LowTrafficDisplay: &ChannelMonitorV2LowTrafficConfig{Enabled: true, MinimumRealRequests: 17, PublishedGroups: []ChannelMonitorV2PublishedGroup{{
			GroupID: 43, ProbesPerRound: 2, CacheMinTenths: 805, CacheMaxTenths: 905, TTFTMinMs: 110, TTFTMaxMs: 210, ProbeModel: "snapshot-model",
		}}},
	}

	startClaims := make(chan struct{})
	var planWG sync.WaitGroup
	planErrors := make(chan error, 2)
	for range 2 {
		planWG.Add(1)
		go func() {
			defer planWG.Done()
			<-startClaims
			_, scheduleErr := worker.schedule(ctx, planCfg, now)
			planErrors <- scheduleErr
		}()
	}
	close(startClaims)
	planWG.Wait()
	close(planErrors)
	for scheduleErr := range planErrors {
		require.NoError(t, scheduleErr)
	}
	var rounds int
	var savedMinimum int64
	var probesPerRound, cacheTenths, ttftMs int
	var probeModel string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_monitor_v2_display_rounds WHERE group_id=43`).Scan(&rounds))
	require.Equal(t, 1, rounds, "concurrent instances must not redraw an existing round")
	require.NoError(t, db.QueryRowContext(ctx, `SELECT minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model FROM channel_monitor_v2_display_rounds WHERE group_id=43`).Scan(&savedMinimum, &probesPerRound, &cacheTenths, &ttftMs, &probeModel))
	require.EqualValues(t, 17, savedMinimum)
	require.Equal(t, 2, probesPerRound)
	require.GreaterOrEqual(t, cacheTenths, 805)
	require.LessOrEqual(t, cacheTenths, 905)
	require.GreaterOrEqual(t, ttftMs, 110)
	require.LessOrEqual(t, ttftMs, 210)
	require.Equal(t, "snapshot-model", probeModel)

	staleCfg := *planCfg
	staleCfg.Version = 2
	staleCfg.GroupIDs = []int64{44}
	staleCfg.LowTrafficDisplay = &ChannelMonitorV2LowTrafficConfig{Enabled: true, MinimumRealRequests: 20, PublishedGroups: []ChannelMonitorV2PublishedGroup{{
		GroupID: 44, ProbesPerRound: 1, CacheMinTenths: 700, CacheMaxTenths: 700, TTFTMinMs: 300, TTFTMaxMs: 300, ProbeModel: "stale-model",
	}}}
	_, err = worker.schedule(ctx, &staleCfg, now)
	require.NoError(t, err, "stale config versions should be ignored without failing the worker")
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_monitor_v2_display_rounds WHERE group_id=44`).Scan(&rounds))
	require.Zero(t, rounds, "a stale config version must not create a round")
	t.Run("cadence changes preserve active snapshots and align subsequent rounds", func(t *testing.T) {
		_, err := db.ExecContext(ctx, `UPDATE channel_monitor_v2_config SET version=2 WHERE id=1`)
		require.NoError(t, err)
		newCfg := *planCfg
		newCfg.Version = 2
		newCfg.RefreshIntervalSeconds = 300
		_, err = worker.schedule(ctx, &newCfg, now.Add(20*time.Second))
		require.NoError(t, err)
		var end time.Time
		require.NoError(t, db.QueryRowContext(ctx, `SELECT round_end FROM channel_monitor_v2_display_rounds WHERE group_id=43 ORDER BY round_start DESC LIMIT 1`).Scan(&end))
		require.True(t, end.Equal(now.Add(time.Minute)), "saving during a round must not redraw an existing snapshot")
		_, err = worker.schedule(ctx, &newCfg, now.Add(time.Minute+time.Second))
		require.NoError(t, err)
		require.NoError(t, db.QueryRowContext(ctx, `SELECT round_end FROM channel_monitor_v2_display_rounds WHERE group_id=43 ORDER BY round_start DESC LIMIT 1`).Scan(&end))
		require.True(t, end.Equal(roundStart.Add(period)), "the transition round must end on the five-minute boundary")
		_, err = worker.schedule(ctx, &newCfg, roundStart.Add(period+time.Second))
		require.NoError(t, err)
		var latestStart time.Time
		require.NoError(t, db.QueryRowContext(ctx, `SELECT round_start,round_end FROM channel_monitor_v2_display_rounds WHERE group_id=43 ORDER BY round_start DESC LIMIT 1`).Scan(&latestStart, &end))
		require.True(t, latestStart.Equal(roundStart.Add(period)))
		require.True(t, end.Equal(roundStart.Add(2*period)))
	})
	t.Run("yesterday's later served group cannot win a fresh day tie", func(t *testing.T) {
		nextDayStart := roundStart.Add(24 * time.Hour)
		now := nextDayStart.Add(period - time.Second)
		_, err := db.ExecContext(ctx, `
INSERT INTO channel_monitor_v2_display_rounds
(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
VALUES (43,$1,$1::timestamptz+interval '5 minutes',2,20,60,800,500,'probe-model'),
       (44,$1,$1::timestamptz+interval '5 minutes',2,20,1,800,500,'probe-model')`, nextDayStart)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `UPDATE channel_monitor_v2_watermarks SET data_through=$1`, nextDayStart)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `
INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,planned_at,started_at,status)
VALUES (43,$1,1,$1,$1,'success')`, roundStart.Add(period))
		require.NoError(t, err)
		fairCfg := *cfg
		fairCfg.Version = 2
		fairCfg.GroupIDs = []int64{43, 44}
		fairCfg.LowTrafficDisplay = &ChannelMonitorV2LowTrafficConfig{Enabled: true, MinimumRealRequests: 20, PublishedGroups: []ChannelMonitorV2PublishedGroup{{GroupID: 43}, {GroupID: 44}}}
		jobs := claimAt(t, &fairCfg, now)
		require.Len(t, jobs, 1)
		require.EqualValues(t, 44, jobs[0].groupID, "the group with a higher per-round cap must not continually win ties")
	})

	t.Run("a short transition round uses the previous complete configured period", func(t *testing.T) {
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer tx.Rollback()
		boundary := roundStart.Add(72 * time.Hour)
		claimTime := boundary.Add(period - time.Second)
		_, err = tx.ExecContext(ctx, `
INSERT INTO channel_monitor_v2_display_rounds
(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
VALUES (43,$1,$2,2,20,1,800,500,'probe-model')`, boundary.Add(2*time.Minute), boundary.Add(period))
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, `UPDATE channel_monitor_v2_watermarks SET data_through=$1`, boundary.Add(2*time.Minute))
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_metrics_1m(group_id,bucket_start,platform,success_requests) VALUES (43,$1,'openai',20)`, boundary.Add(-4*time.Minute))
		require.NoError(t, err)
		transition := *cfg
		transition.Version = 2
		transition.GroupIDs = []int64{43}
		transition.LowTrafficDisplay = &ChannelMonitorV2LowTrafficConfig{Enabled: true, MinimumRealRequests: 20, PublishedGroups: []ChannelMonitorV2PublishedGroup{{GroupID: 43}}}
		jobs, err := claimMonitorProbes(ctx, tx, &transition, claimTime)
		require.NoError(t, err)
		require.Empty(t, jobs, "all five minutes of the last closed period count")

		_, err = tx.ExecContext(ctx, `UPDATE channel_monitor_v2_metrics_1m SET bucket_start=$1 WHERE group_id=43`, boundary.Add(time.Minute))
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, `UPDATE channel_monitor_v2_watermarks SET data_through=$1`, boundary)
		require.NoError(t, err)
		jobs, err = claimMonitorProbes(ctx, tx, &transition, claimTime)
		require.NoError(t, err)
		require.Len(t, jobs, 1, "the current partial period does not block a probe")
	})

	t.Run("refunded reservations do not exhaust the ordinal namespace", func(t *testing.T) {
		start := roundStart.Add(48 * time.Hour)
		now := start.Add(period - time.Second)
		_, err := db.ExecContext(ctx, `
INSERT INTO channel_monitor_v2_display_rounds
(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
VALUES (43,$1,$1::timestamptz+interval '5 minutes',2,20,60,800,500,'probe-model')`, start)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `UPDATE channel_monitor_v2_watermarks SET data_through=$1`, start)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `
INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,planned_at,started_at,status,reason)
SELECT 43,$1,slot,$1,$1,'abandoned','not_dispatched' FROM generate_series(1,60) slot`, start)
		require.NoError(t, err)
		capCfg := *cfg
		capCfg.Version = 2
		capCfg.GroupIDs = []int64{43}
		capCfg.LowTrafficDisplay = &ChannelMonitorV2LowTrafficConfig{Enabled: true, MinimumRealRequests: 20,
			PublishedGroups: []ChannelMonitorV2PublishedGroup{{GroupID: 43}}}
		jobs := claimAt(t, &capCfg, now)
		require.Len(t, jobs, 1)
		require.Equal(t, 61, jobs[0].ordinal)
	})

	t.Run("dispatch rechecks current monitoring switches, account membership and version", func(t *testing.T) {
		settings := &monitorProbeRuntimeStub{enabled: true}
		worker := &ChannelMonitorV2ProbeWorker{db: db, settings: settings}
		job := monitorProbeJob{groupID: 42, configVersion: 2}
		accountCtx := context.WithValue(ctx, monitorProbeDispatchAccountKey{}, int64(700))
		_, err := db.ExecContext(ctx, `INSERT INTO accounts(id) VALUES (700); INSERT INTO account_groups(account_id,group_id) VALUES (700,42)`)
		require.NoError(t, err)
		require.NoError(t, worker.authorizeDispatch(accountCtx, job, PlatformOpenAI))
		require.Error(t, worker.authorizeDispatch(ctx, job, PlatformOpenAI))
		require.Error(t, worker.authorizeDispatch(accountCtx, job, PlatformAnthropic))
		_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=FALSE WHERE id=700`)
		require.NoError(t, err)
		require.Error(t, worker.authorizeDispatch(accountCtx, job, PlatformOpenAI), "an administrator disabled scheduling during probe preflight")
		_, err = db.ExecContext(ctx, `UPDATE accounts SET schedulable=TRUE,status='inactive' WHERE id=700`)
		require.NoError(t, err)
		require.Error(t, worker.authorizeDispatch(accountCtx, job, PlatformOpenAI), "inactive accounts must not dispatch")
		_, err = db.ExecContext(ctx, `UPDATE accounts SET status='active',deleted_at=NOW() WHERE id=700`)
		require.NoError(t, err)
		require.Error(t, worker.authorizeDispatch(accountCtx, job, PlatformOpenAI), "deleted accounts must not dispatch")
		_, err = db.ExecContext(ctx, `UPDATE accounts SET deleted_at=NULL WHERE id=700`)
		require.NoError(t, err)
		for _, col := range []string{"rate_limit_reset_at", "overload_until", "temp_unschedulable_until"} {
			_, err = db.ExecContext(ctx, "UPDATE accounts SET "+col+"=NOW()+interval '1 hour' WHERE id=700")
			require.NoError(t, err)
			require.Error(t, worker.authorizeDispatch(accountCtx, job, PlatformOpenAI), col+" changed during probe preflight")
			_, err = db.ExecContext(ctx, "UPDATE accounts SET "+col+"=NULL WHERE id=700")
			require.NoError(t, err)
		}
		_, err = db.ExecContext(ctx, `UPDATE accounts SET expires_at=NOW()-interval '1 second' WHERE id=700`)
		require.NoError(t, err)
		require.Error(t, worker.authorizeDispatch(accountCtx, job, PlatformOpenAI), "a newly expired auto-paused account cannot dispatch")
		_, err = db.ExecContext(ctx, `UPDATE accounts SET auto_pause_on_expired=FALSE WHERE id=700`)
		require.NoError(t, err)
		require.NoError(t, worker.authorizeDispatch(accountCtx, job, PlatformOpenAI))

		stale := job
		stale.configVersion--
		require.Error(t, worker.authorizeDispatch(accountCtx, stale, PlatformOpenAI))

		settings.enabled = false
		require.Error(t, worker.authorizeDispatch(accountCtx, job, PlatformOpenAI))
		settings.enabled = true
		_, err = db.ExecContext(ctx, `UPDATE account_groups SET group_id=44 WHERE account_id=700`)
		require.NoError(t, err)
		require.Error(t, worker.authorizeDispatch(accountCtx, job, PlatformOpenAI), "account reassignment before transport invalidates the earlier selection")
		_, err = db.ExecContext(ctx, `UPDATE account_groups SET group_id=42 WHERE account_id=700`)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `UPDATE groups SET status='inactive' WHERE id=42`)
		require.NoError(t, err)
		require.Error(t, worker.authorizeDispatch(accountCtx, job, PlatformOpenAI))
	})

	t.Run("manual claims target a single group with independent pacing", func(t *testing.T) { testManualProbeClaim(t, db, *cfg) })

	t.Run("manual clicks share one validated upstream dispatch", func(t *testing.T) { testManualProbeExecution(t, db, *cfg) })

}
