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

func testChannelMonitorProbeDB(t *testing.T) *sql.DB {
	t.Helper()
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

	for _, statement := range []string{
		`CREATE TABLE groups (id BIGINT PRIMARY KEY, status TEXT NOT NULL, platform TEXT NOT NULL DEFAULT 'openai', deleted_at TIMESTAMPTZ, require_privacy_set BOOLEAN NOT NULL DEFAULT false)`,
		`CREATE TABLE accounts (id BIGINT PRIMARY KEY, status TEXT NOT NULL DEFAULT 'active', schedulable BOOLEAN NOT NULL DEFAULT TRUE, deleted_at TIMESTAMPTZ, auto_pause_on_expired BOOLEAN NOT NULL DEFAULT TRUE, expires_at TIMESTAMPTZ, rate_limit_reset_at TIMESTAMPTZ, overload_until TIMESTAMPTZ, temp_unschedulable_until TIMESTAMPTZ, platform TEXT NOT NULL DEFAULT 'openai', extra JSONB)`,
		`CREATE TABLE account_groups (account_id BIGINT NOT NULL REFERENCES accounts(id), group_id BIGINT NOT NULL REFERENCES groups(id), PRIMARY KEY (account_id,group_id))`,
		`CREATE TABLE channel_monitor_v2_config (id INTEGER PRIMARY KEY, version INTEGER NOT NULL, refresh_interval_seconds INTEGER NOT NULL DEFAULT 300, enabled BOOLEAN NOT NULL DEFAULT TRUE, group_ids BIGINT[] NOT NULL DEFAULT '{}', platforms JSONB NOT NULL DEFAULT '[]', health_thresholds JSONB NOT NULL DEFAULT '{}', low_traffic_display JSONB)`,
		`CREATE TABLE channel_monitor_v2_watermarks (id INTEGER PRIMARY KEY, data_through TIMESTAMPTZ NOT NULL, usage_coverage_start TIMESTAMPTZ NOT NULL, error_coverage_start TIMESTAMPTZ NOT NULL)`,
		`CREATE TABLE channel_monitor_v2_metrics_1m (group_id BIGINT NOT NULL, bucket_start TIMESTAMPTZ NOT NULL, platform TEXT NOT NULL DEFAULT 'openai', success_requests BIGINT NOT NULL DEFAULT 0, error_requests BIGINT NOT NULL DEFAULT 0)`,
	} {
		_, err := db.ExecContext(ctx, statement)
		require.NoError(t, err)
	}

	for _, name := range []string{
		"267_channel_monitor_v2_display_rounds.sql",
		"268_channel_monitor_v2_manual_probes.sql",
		"269_channel_monitor_v2_probe_cadence.sql",
		"270_channel_monitor_v2_durable_probe_plan.sql",
		"273_channel_monitor_v2_average_tps.sql",
		"275_channel_monitor_v2_tps_reference_ranges.sql",
		"277_channel_monitor_v2_probe_generation.sql",
	} {
		migration, err := os.ReadFile("../../migrations/" + name)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, string(migration))
		require.NoError(t, err)
	}
	return db
}

func TestChannelMonitorV2ProbeScheduling(t *testing.T) {
	ctx := t.Context()
	db := testChannelMonitorProbeDB(t)
	now := time.Date(2026, 12, 2, 10, 2, 0, 0, time.UTC)
	period := 5 * time.Minute
	roundStart := now.Truncate(period)
	_, err := db.ExecContext(ctx, `INSERT INTO groups(id,status) VALUES (42,'active')`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_display_rounds(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model) VALUES (42,$1,$2,1,20,4,800,500,'probe-model')`, roundStart, roundStart.Add(period))
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_watermarks(id,data_through,usage_coverage_start,error_coverage_start) VALUES (1,$1,$2,$2)`, roundStart.Add(period), roundStart.Add(-24*time.Hour))
	require.NoError(t, err)

	_, err = db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_config(id,version) VALUES (1,1)`)
	require.NoError(t, err)
	cfg := &ChannelMonitorV2Config{
		Enabled:                true,
		Version:                1,
		RefreshIntervalSeconds: 300,
		Platforms:              []ChannelMonitorV2PlatformConfig{{Platform: PlatformOpenAI, Enabled: true}},
		GroupIDs:               []int64{42},
		LowTrafficDisplay:      &ChannelMonitorV2LowTrafficConfig{Enabled: true, MinimumRealRequests: 20, PublishedGroups: []ChannelMonitorV2PublishedGroup{{GroupID: 42, ProbesPerRound: 4, ProbeModel: "probe-model"}}},
	}
	requireNoClaims := func(t *testing.T, config *ChannelMonitorV2Config) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		for at := roundStart; at.Before(roundStart.Add(period)); at = at.Add(time.Second) {
			jobs, err := claimMonitorProbes(ctx, tx, config, at)
			require.NoError(t, err)
			require.Empty(t, jobs)
		}
	}
	t.Run("disabled concrete group platform cannot dispatch", func(t *testing.T) {
		disabledCfg := *cfg
		disabledCfg.Platforms = []ChannelMonitorV2PlatformConfig{{Platform: PlatformAnthropic, Enabled: true}}
		requireNoClaims(t, &disabledCfg)
	})
	t.Run("threshold uses only enabled platforms in a completed period", func(t *testing.T) {
		_, err := db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_metrics_1m(group_id,bucket_start,platform,success_requests) VALUES (42,$1,'openai',20)`, roundStart.Add(-time.Minute))
		require.NoError(t, err)
		requireNoClaims(t, cfg)
		_, err = db.ExecContext(ctx, `UPDATE channel_monitor_v2_metrics_1m SET platform='anthropic'`)
		require.NoError(t, err)
	})
	t.Run("claim respects the active config version", func(t *testing.T) {
		stale := *cfg
		stale.Version = 2
		requireNoClaims(t, &stale)
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		good, err := claimMonitorProbes(ctx, tx, cfg, roundStart)
		require.NoError(t, err)
		require.Len(t, good, 1, "same round dispatches with current version and low traffic on enabled platforms")
	})
	worker := &ChannelMonitorV2ProbeWorker{db: db}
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
		_, err := db.ExecContext(ctx, `UPDATE channel_monitor_v2_config SET version=2,refresh_interval_seconds=300,group_ids=ARRAY[43]::bigint[] WHERE id=1`)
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
	t.Run("a short transition round uses the previous complete configured period", func(t *testing.T) {
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		boundary := roundStart.Add(72 * time.Hour)
		claimTime := boundary.Add(2 * time.Minute)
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
		transition.LowTrafficDisplay = &ChannelMonitorV2LowTrafficConfig{Enabled: true, MinimumRealRequests: 20, PublishedGroups: []ChannelMonitorV2PublishedGroup{{GroupID: 43, ProbesPerRound: 1, ProbeModel: "probe-model"}}}
		// Compare both traffic windows from the same unconsumed scheduler cursor.
		_, err = tx.ExecContext(ctx, "SAVEPOINT before_window_check")
		require.NoError(t, err)
		jobs, err := claimMonitorProbes(ctx, tx, &transition, claimTime)
		require.NoError(t, err)
		require.Empty(t, jobs, "all five minutes of the last closed period count")
		_, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT before_window_check")
		require.NoError(t, err)

		_, err = tx.ExecContext(ctx, `UPDATE channel_monitor_v2_metrics_1m SET bucket_start=$1 WHERE group_id=43`, boundary.Add(time.Minute))
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, `UPDATE channel_monitor_v2_watermarks SET data_through=$1`, boundary)
		require.NoError(t, err)
		var count int
		for at := claimTime; at.Before(boundary.Add(period)); at = at.Add(time.Second) {
			jobs, err := claimMonitorProbes(ctx, tx, &transition, at)
			require.NoError(t, err)
			count += len(jobs)
		}
		require.Equal(t, 1, count, "the current partial period does not block a probe")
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
