//go:build integration

package service

import (
	"context"
	"database/sql"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func testManualProbeClaim(t *testing.T, db *sql.DB, cfg ChannelMonitorV2Config) {
	ctx := context.Background()
	w := &ChannelMonitorV2ProbeWorker{db: db}
	cfg.Version = 2
	cfg.GroupIDs = []int64{43, 44}
	cfg.LowTrafficDisplay = &ChannelMonitorV2LowTrafficConfig{Enabled: true, MinimumRealRequests: 20, PublishedGroups: []ChannelMonitorV2PublishedGroup{
		{GroupID: 43, ProbesPerRound: 1, ProbeModel: "A"}, {GroupID: 44, ProbesPerRound: 1, ProbeModel: "B"},
	}}
	now := time.Date(2031, 1, 3, 12, 1, 0, 0, time.UTC)
	day := "2031-01-03"
	next := now.Add(14 * time.Minute)
	_, err := db.ExecContext(ctx, "UPDATE channel_monitor_v2_config SET version=2; DELETE FROM channel_monitor_v2_probe_attempts")
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, "INSERT INTO channel_monitor_v2_probe_budget_days(budget_date,used_attempts,next_allowed_at) VALUES($1,100,$2) ON CONFLICT(budget_date) DO UPDATE SET used_attempts=100,next_allowed_at=excluded.next_allowed_at", day, next)
	require.NoError(t, err)

	var wg sync.WaitGroup
	type claim struct {
		job    monitorProbeJob
		status string
		err    error
	}
	results := make(chan claim, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			j, s, e := w.claimManualProbe(ctx, &cfg, 44, 2, "admin:1", "first", now)
			results <- claim{j, s, e}
		}()
	}
	wg.Wait()
	close(results)
	var job monitorProbeJob
	var replays int
	for result := range results {
		require.NoError(t, result.err)
		if result.status == "running" {
			replays++
			continue
		}
		require.Equal(t, int64(44), result.job.groupID)
		require.Equal(t, "B", result.job.model)
		job = result.job
	}
	require.Equal(t, 1, replays)
	require.Positive(t, job.ordinal)
	// r7 uses no source filter for round quotas, fairness and refund pacing.
	var oldCount int
	var oldLatest sql.NullTime
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*),MAX(started_at) FROM channel_monitor_v2_probe_attempts
WHERE group_id=$1 AND round_start=$2 AND NOT(status='abandoned' AND reason='not_dispatched')`, job.groupID, job.round).Scan(&oldCount, &oldLatest))
	require.Zero(t, oldCount, "r7 must not count a manual attempt")
	require.False(t, oldLatest.Valid)
	testLegacyInsertDuringManual(t, db, job, now)
	_, _, err = w.claimManualProbe(ctx, &cfg, 43, 2, "admin:1", "first", now)
	require.ErrorIs(t, err, ErrIdempotencyKeyConflict)
	second, _, err := w.claimManualProbe(ctx, &cfg, 44, 2, "admin:2", "second", now)
	require.NoError(t, err)
	require.NotEqual(t, job.ordinal, second.ordinal, "independent clicks use distinct attempts")
	require.NoError(t, w.finishProbe(ctx, second, monitorProbeOutcome{status: "success", dispatched: true}))
	require.NoError(t, w.finishProbe(ctx, job, monitorProbeOutcome{status: "abandoned", reason: "not_dispatched"}))
	require.NoError(t, w.finishProbe(ctx, job, monitorProbeOutcome{status: "abandoned", reason: "not_dispatched"}))
	var used int
	var actualNext time.Time
	require.NoError(t, db.QueryRowContext(ctx, "SELECT used_attempts,next_allowed_at FROM channel_monitor_v2_probe_budget_days WHERE budget_date=$1", day).Scan(&used, &actualNext))
	require.Equal(t, 100, used)
	require.True(t, next.Equal(actualNext))
	_, status, err := w.claimManualProbe(ctx, &cfg, 44, 2, "admin:1", "first", now)
	require.NoError(t, err)
	require.Equal(t, "abandoned", status)
	t.Run("manual terminal leaves the automatic slot eligible", func(t *testing.T) {
		j, _, err := w.claimManualProbe(ctx, &cfg, 44, 2, "admin:1", "complete", now)
		require.NoError(t, err)
		require.NoError(t, w.finishProbe(ctx, j, monitorProbeOutcome{status: "success", dispatched: true}))
		_, err = db.ExecContext(ctx, "UPDATE channel_monitor_v2_watermarks SET data_through=$1 WHERE id=1", now)
		require.NoError(t, err)
		target := cfg
		target.GroupIDs = []int64{44}
		var jobs []monitorProbeJob
		for at := now; at.Before(j.roundEnd); at = at.Add(time.Second) {
			batch, err := w.schedule(ctx, &target, at)
			require.NoError(t, err)
			jobs = append(jobs, batch...)
			if len(jobs) > 0 {
				break
			}
		}
		require.Len(t, jobs, 1)
		require.Equal(t, 1, jobs[0].ordinal, "r7 automatic ordinals begin at one independently of manual history")
		require.NoError(t, w.finishProbe(ctx, jobs[0], monitorProbeOutcome{status: "abandoned", reason: "not_dispatched"}))
		var paced sql.NullTime
		require.NoError(t, db.QueryRowContext(ctx, "SELECT used_attempts,next_allowed_at FROM channel_monitor_v2_probe_budget_days WHERE budget_date=$1", day).Scan(&used, &paced))
		require.Equal(t, 100, used, "neither manual terminal nor unsent auto attempt affects legacy reservations")
		require.True(t, paced.Valid && paced.Time.Equal(next))
	})

	_, _, err = w.claimManualProbe(ctx, &cfg, 41, 2, "admin:2", "third", now)
	require.ErrorIs(t, err, ErrChannelMonitorProbeIneligible)
}

type manualProbeConfigStub struct {
	ChannelMonitorV2Repository
	cfg *ChannelMonitorV2Config
}

func (r *manualProbeConfigStub) GetConfig(context.Context) (*ChannelMonitorV2Config, error) {
	return r.cfg, nil
}

type manualProbeTestSender struct {
	sentAt    time.Time
	calls     int
	groupID   int64
	model     string
	prompt    string
	accountID int64
}

func (s *manualProbeTestSender) Probe(ctx context.Context, groupID int64, platform, model, prompt string) (monitorProbeResponse, error) {
	ctx = context.WithValue(ctx, monitorProbeDispatchAccountKey{}, s.accountID)
	if err := MarkMonitorProbeDispatched(ctx); err != nil {
		return monitorProbeResponse{}, err
	}
	s.sentAt = time.Now()
	s.calls++
	s.groupID, s.model, s.prompt = groupID, model, prompt
	return monitorProbeResponse{StatusCode: 200, AccountID: s.accountID, Body: []byte(`{"choices":[{"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}]}`)}, nil
}

func testManualProbeExecution(t *testing.T, db *sql.DB, cfg ChannelMonitorV2Config) {
	ctx := context.Background()
	_, err := db.ExecContext(ctx, `UPDATE channel_monitor_v2_config SET version=2;
INSERT INTO groups(id,status) VALUES(144,'active'),(145,'active');
INSERT INTO accounts(id) VALUES (701);
INSERT INTO account_groups(account_id,group_id) VALUES (701,144),(701,145);
INSERT INTO channel_monitor_v2_display_rounds(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
VALUES(145,NOW()-interval '1 minute',NOW()+interval '5 minutes',2,5,1,200,100,'saved-model')`)
	require.NoError(t, err)
	cfg.Version = 2
	cfg.GroupIDs = []int64{144, 145}
	cfg.LowTrafficDisplay = &ChannelMonitorV2LowTrafficConfig{Enabled: true, MinimumRealRequests: 5, PublishedGroups: []ChannelMonitorV2PublishedGroup{{GroupID: 144, ProbesPerRound: 1, ProbeModel: "other"}, {GroupID: 145, ProbesPerRound: 1, ProbeModel: "saved-model", CustomPromptEnabled: true, CustomPrompt: "automatic only"}}}
	runCtx, cancel := context.WithCancel(ctx)
	sender := &manualProbeTestSender{accountID: 701}
	w := &ChannelMonitorV2ProbeWorker{db: db, repo: &manualProbeConfigStub{cfg: &cfg}, settings: &monitorProbeRuntimeStub{enabled: true}, runCtx: runCtx, cancel: cancel,
		executor: &monitorProbeExecutor{groups: monitorProbeGroupReaderStub{group: &Group{ID: 145, Platform: PlatformOpenAI, Status: StatusActive}}, sender: sender}}
	defer w.Stop()
	for range 2 {
		status, err := w.RunManualProbe(ctx, 145, 2, "admin:1", "test-key")
		require.NoError(t, err)
		require.Equal(t, "success", status)
	}
	require.Equal(t, 1, sender.calls)
	require.EqualValues(t, 145, sender.groupID)
	require.Equal(t, "saved-model", sender.model)
	require.Empty(t, sender.prompt, "manual clicks retain the protocol default prompt")
	var own, other int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FILTER(WHERE group_id=145),COUNT(*) FILTER(WHERE group_id=144) FROM channel_monitor_v2_manual_probe_attempts WHERE manual_key_hash=$1", HashIdempotencyKey("test-key")).Scan(&own, &other))
	require.Equal(t, 1, own)
	require.Zero(t, other)

	t.Run("preclaimed automatic slot waits to send and publishes actual start", func(t *testing.T) {
		job := monitorProbeJob{groupID: 145, configVersion: 2, model: "saved-model", ordinal: 1, enabledPlatforms: []string{PlatformOpenAI}}
		require.NoError(t, db.QueryRowContext(ctx, `SELECT round_start,round_end FROM channel_monitor_v2_display_rounds WHERE group_id=145 ORDER BY round_start DESC LIMIT 1`).Scan(&job.round, &job.roundEnd))
		job.notBefore = time.Now().UTC().Add(350 * time.Millisecond).Truncate(time.Microsecond)
		_, err := db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,cadence_slot,planned_at,started_at,status) VALUES($1,$2,$3,1,$4,$4,'running')`, job.groupID, job.round, job.ordinal, job.notBefore)
		require.NoError(t, err)
		require.NoError(t, w.executeProbe(ctx, job))
		require.Equal(t, 2, sender.calls)
		require.False(t, sender.sentAt.Before(job.notBefore))
		var began time.Time
		var status string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT status,started_at FROM channel_monitor_v2_probe_attempts WHERE group_id=$1 AND round_start=$2 AND ordinal=$3`, job.groupID, job.round, job.ordinal).Scan(&status, &began))
		require.Equal(t, "success", status)
		require.False(t, began.Before(job.notBefore))
	})
}

func testLegacyInsertDuringManual(t *testing.T, db *sql.DB, job monitorProbeJob, now time.Time) {
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(194026701)`)
	require.NoError(t, err)
	const oldInsert = `INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,planned_at,started_at,status)
VALUES($1,$2,$3,$4,$5,'running') ON CONFLICT DO NOTHING`
	tryOld := func(group int64, at time.Time) int64 {
		res, err := tx.ExecContext(ctx, oldInsert, group, job.round, 1, at, at)
		require.NoError(t, err)
		inserted, err := res.RowsAffected()
		require.NoError(t, err)
		return inserted
	}
	require.Zero(t, tryOld(job.groupID, now), "r7 checks RowsAffected before reserving budget")
	for group := int64(881); group <= 884; group++ {
		_, err = tx.ExecContext(ctx, "INSERT INTO groups(id,status) VALUES($1,'active')", group)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_display_rounds(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model) VALUES($1,$2,$3,1,5,1,0,1,'test')`, group, job.round, job.roundEnd)
		require.NoError(t, err)
		if group <= 883 {
			require.EqualValues(t, 1, tryOld(group, now))
		} else {
			require.Zero(t, tryOld(group, now), "three automatic plus one manual occupy all slots")
		}
	}
	require.EqualValues(t, 1, tryOld(job.groupID, now.Add(time.Minute)), "rollback to r7 must recover an orphaned manual claim")
}
