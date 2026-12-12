//go:build integration

package service

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type probeFenceLoopback struct {
	url     string
	account int64
}

func (s probeFenceLoopback) Probe(ctx context.Context, group int64, platform, model string, candidates *monitorProbeCandidates) (monitorProbeResponse, error) {
	if _, tried := candidates.excluded[s.account]; tried {
		return monitorProbeResponse{}, ErrNoAvailableAccounts
	}
	ctx = context.WithValue(ctx, monitorProbeDispatchAccountKey{}, s.account)
	if err := MarkMonitorProbeDispatched(ctx); err != nil {
		return monitorProbeResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if err != nil {
		return monitorProbeResponse{}, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return monitorProbeResponse{AccountID: s.account}, err
	}
	defer func() { _ = resp.Body.Close() }()
	return monitorProbeResponse{StatusCode: resp.StatusCode, AccountID: s.account, Body: []byte(`{"choices":[{"message":{"content":"OK"},"finish_reason":"stop"}]}`)}, nil
}

func TestChannelMonitorV2ProbeFencesDispatchAndPublishesLateResult(t *testing.T) {
	db := testChannelMonitorProbeDB(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	job := monitorProbeJob{groupID: 1, ordinal: 1, configVersion: 1, round: now.Add(-time.Minute), roundEnd: now.Add(time.Minute), enabledPlatforms: []string{PlatformOpenAI}, model: "test", notBefore: now.Add(-time.Second)}
	_, err := db.ExecContext(ctx, `INSERT INTO groups(id,status) VALUES(1,'active'); INSERT INTO accounts(id) VALUES(1); INSERT INTO account_groups(account_id,group_id) VALUES(1,1); INSERT INTO channel_monitor_v2_config(id,version) VALUES(1,1)`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_display_rounds(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model) VALUES(1,$1,$2,1,5,1,0,0,'test')`, job.round, job.roundEnd)
	require.NoError(t, err)
	var hits atomic.Int32
	arrived, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			close(arrived)
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(503)
	}))
	defer server.Close()
	w := ChannelMonitorV2ProbeWorker{db: db, settings: &monitorProbeRuntimeStub{enabled: true}, executor: &monitorProbeExecutor{groups: monitorProbeGroupReaderStub{group: &Group{ID: 1, Platform: PlatformOpenAI, Status: "active"}}, sender: probeFenceLoopback{url: server.URL, account: 1}}}
	seed := func(ordinal int, at time.Time) {
		_, err := db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,cadence_slot,planned_at,started_at,status) VALUES(1,$1,$2,$2,$3,$3,'running')`, job.round, ordinal, at)
		require.NoError(t, err)
	}
	reap := func(at time.Time) {
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		require.NoError(t, reapLostMonitorProbeAttempts(ctx, tx, at))
		require.NoError(t, tx.Commit())
	}
	read := func(ordinal int) (string, string, sql.NullInt64) {
		var status, reason string
		var account sql.NullInt64
		require.NoError(t, db.QueryRowContext(ctx, "SELECT status,reason,account_id FROM channel_monitor_v2_probe_attempts WHERE ordinal=$1", ordinal).Scan(&status, &reason, &account))
		return status, reason, account
	}
	seed(1, now.Add(-time.Minute))
	reap(now)
	// Even if the old execution resumes, a reaped reservation must never reach transport.
	staleCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	require.NoError(t, w.executeProbe(staleCtx, job))
	require.Zero(t, hits.Load())
	status, reason, _ := read(1)
	require.Equal(t, "abandoned", status)
	require.Equal(t, "lost", reason)
	job.ordinal = 2
	seed(2, now)
	_, err = db.ExecContext(ctx, "UPDATE channel_monitor_v2_probe_attempts SET lease_fenced=TRUE WHERE ordinal=2")
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- w.executeProbe(ctx, job) }()
	select {
	case <-arrived:
	case <-time.After(2 * time.Second):
		t.Fatal("upstream did not receive the live attempt")
	}
	// A duplicate execution must not clear the first sender's dispatch reservation.
	duplicateCtx, stop := context.WithTimeout(ctx, time.Second)
	require.NoError(t, w.executeProbe(duplicateCtx, job))
	stop()
	status, _, account := read(2)
	require.Equal(t, "running", status)
	require.Equal(t, sql.NullInt64{Int64: 1, Valid: true}, account)
	// Simulate a long process pause after upstream accepted the request. No replay,
	// and the original sender can still replace the unknown outcome with the 503.
	reap(now.Add(2 * time.Minute))
	close(release)
	require.NoError(t, <-done)
	status, reason, _ = read(2)
	require.Equal(t, "failure", status)
	require.Equal(t, "upstream_http_error", reason)
	require.EqualValues(t, 1, hits.Load())

	// An account removed between selection and transport fails the final
	// authority check. The reservation winner can clear its own fence and
	// publish a confirmed unsent result, eligible for the scheduler's retry.
	job.ordinal = 3
	seed(3, now)
	_, err = db.ExecContext(ctx, "DELETE FROM account_groups WHERE account_id=1 AND group_id=1")
	require.NoError(t, err)
	require.NoError(t, w.executeProbe(ctx, job))
	status, reason, account = read(3)
	require.Equal(t, "abandoned", status)
	require.Equal(t, "not_dispatched", reason)
	require.False(t, account.Valid)
	require.EqualValues(t, 1, hits.Load())

	seed(4, now.Add(-time.Minute))
	_, err = db.ExecContext(ctx, "UPDATE channel_monitor_v2_probe_attempts SET lease_fenced=TRUE WHERE ordinal=4")
	require.NoError(t, err)
	reap(now)
	status, reason, account = read(4)
	require.Equal(t, "abandoned", status)
	require.Equal(t, "not_dispatched", reason)
	require.False(t, account.Valid)
	job.ordinal = 4
	require.NoError(t, w.executeProbe(ctx, job))
	require.EqualValues(t, 1, hits.Load())

	t.Run("slow claim commit returns overdue slots before sending", func(t *testing.T) {
		_, err = db.ExecContext(ctx, "INSERT INTO account_groups(account_id,group_id) VALUES(1,1)")
		require.NoError(t, err)
		at := time.Now().UTC()
		var jobs []monitorProbeJob
		for i, delta := range []time.Duration{-700 * time.Millisecond, -200 * time.Millisecond, 200 * time.Millisecond} {
			j := job
			j.ordinal = 5 + i
			j.notBefore = at.Add(delta)
			seed(j.ordinal, j.notBefore)
			jobs = append(jobs, j)
		}
		_, err = db.ExecContext(ctx, "UPDATE channel_monitor_v2_probe_attempts SET lease_fenced=TRUE WHERE ordinal BETWEEN 5 AND 7")
		require.NoError(t, err)
		require.NoError(t, w.dispatchClaimed(ctx, jobs, at))
		w.wg.Wait()
		pending, _, _ := read(5)
		require.Equal(t, "pending", pending)
		for _, ordinal := range []int{6, 7} {
			done, _, _ := read(ordinal)
			require.Equal(t, "failure", done)
		}
		require.EqualValues(t, 3, hits.Load())
	})

}

func TestChannelMonitorV2ProbeCrashBeforeTransportResumesOnce(t *testing.T) {
	ctx, db := t.Context(), testChannelMonitorProbeDB(t)
	const period = 5 * time.Minute
	now := time.Now().UTC().Truncate(time.Microsecond)
	start := now.Truncate(period)
	// Allow the retry to pass the planner's dispatch margin when this test
	// happens to run in the final seconds of a wall-clock round.
	if start.Add(period).Sub(now) < 5*time.Second {
		start = start.Add(period)
		now = start
	}
	cfg := cadenceTestConfig(t, db, start, start.Add(period), 1, 1, period)
	_, err := db.ExecContext(ctx, "INSERT INTO accounts(id) VALUES(1); INSERT INTO account_groups(account_id,group_id) VALUES(1,1)")
	require.NoError(t, err)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); w.WriteHeader(http.StatusOK) }))
	defer server.Close()
	worker := &ChannelMonitorV2ProbeWorker{db: db, settings: &monitorProbeRuntimeStub{enabled: true}, executor: &monitorProbeExecutor{
		groups: monitorProbeGroupReaderStub{group: &Group{ID: 1, Platform: PlatformOpenAI, Status: "active"}}, sender: probeFenceLoopback{url: server.URL, account: 1}}}
	tick := func(at time.Time) []monitorProbeJob {
		jobs, err := worker.schedule(ctx, cfg, at)
		require.NoError(t, err)
		return jobs
	}
	original := tick(start)
	require.Len(t, original, 1)
	// The claiming process disappears before transport. Age the persisted
	// lease instead of making every integration run sleep for 45 seconds.
	_, err = db.ExecContext(ctx, "UPDATE channel_monitor_v2_probe_attempts SET started_at=$1 WHERE ordinal=1", now.Add(-46*time.Second))
	require.NoError(t, err)
	// During a rolling update, an r8/r9 worker can reap this fenced claim
	// first. Its old SQL only records lost. Recovery must still recognize
	// proof of no transport reservation in the active round.
	_, err = db.ExecContext(ctx, "UPDATE channel_monitor_v2_probe_attempts SET status='abandoned',reason='lost' WHERE ordinal=1")
	require.NoError(t, err)
	require.Empty(t, tick(now))
	retries := tick(now.Add(time.Second))
	require.Len(t, retries, 1)
	require.Equal(t, 61, retries[0].ordinal)
	require.NoError(t, worker.executeProbe(ctx, original[0]))
	require.NoError(t, worker.executeProbe(ctx, retries[0]))
	require.Empty(t, tick(now.Add(3*time.Second)))
	var samples, abandoned, distinctSlots int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FILTER(WHERE status='success'),count(*) FILTER(WHERE status='abandoned' AND reason='not_dispatched'),count(DISTINCT cadence_slot) FROM channel_monitor_v2_probe_attempts").Scan(&samples, &abandoned, &distinctSlots))
	require.Equal(t, 1, samples)
	require.Equal(t, 1, abandoned)
	require.Equal(t, 1, distinctSlots)
	require.EqualValues(t, 1, hits.Load())
}

func TestChannelMonitorV2FinalPaceGateReturnsBunchedAttempt(t *testing.T) {
	db := testChannelMonitorProbeDB(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	start := now.Truncate(time.Minute)
	end := start.Add(time.Minute)
	_, err := db.ExecContext(ctx, `INSERT INTO groups(id,status) VALUES(1,'active'),(2,'active');
INSERT INTO channel_monitor_v2_config(id,version,refresh_interval_seconds) VALUES(1,1,60);
INSERT INTO accounts(id) VALUES(11),(22); INSERT INTO account_groups(account_id,group_id) VALUES(11,1),(22,2)`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_probe_cadences(config_version,round_start,ready_at,min_gap_us) VALUES(1,$1,$1,2000000)`, start)
	require.NoError(t, err)
	for _, g := range []int{1, 2} {
		_, err = db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_display_rounds(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
VALUES($1,$2,$3,1,20,1,850,200,'test')`, g, start, end)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,cadence_slot,planned_at,started_at,status,lease_fenced)
VALUES($1,$2,1,1,$3,$3,'running',true)`, g, start, now)
		require.NoError(t, err)
	}
	w := &ChannelMonitorV2ProbeWorker{db: db, settings: &monitorProbeRuntimeStub{enabled: true}}
	first := monitorProbeJob{groupID: 1, round: start, cadenceRound: start, configVersion: 1, ordinal: 1}
	second := first
	second.groupID = 2
	require.NoError(t, w.reserveProbeTransport(ctx, first, PlatformOpenAI, 11))
	require.ErrorIs(t, w.reserveProbeTransport(ctx, second, PlatformOpenAI, 22), errMonitorProbeReleased)
	var status, reason string
	var chosen sql.NullInt64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT status,reason,account_id FROM channel_monitor_v2_probe_attempts WHERE group_id=2 AND round_start=$1 AND ordinal=1`, start).Scan(&status, &reason, &chosen))
	require.Equal(t, "pending", status)
	require.Empty(t, reason)
	require.False(t, chosen.Valid)
	_, err = db.ExecContext(ctx, `UPDATE channel_monitor_v2_probe_cadences SET last_transport_at=clock_timestamp()-interval '3 seconds' WHERE config_version=1 AND round_start=$1`, start)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE channel_monitor_v2_probe_attempts SET status='running',started_at=clock_timestamp() WHERE group_id=2 AND round_start=$1 AND ordinal=1`, start)
	require.NoError(t, err)
	require.NoError(t, w.reserveProbeTransport(ctx, second, PlatformOpenAI, 22))
	require.ErrorIs(t, w.reserveProbeTransport(ctx, second, PlatformOpenAI, 22), errMonitorProbeReleased)
}

func TestChannelMonitorV2ProbeRechecksChangesCommittedDuringPacingLock(t *testing.T) {
	ctx, db := t.Context(), testChannelMonitorProbeDB(t)
	start := time.Now().UTC().Truncate(time.Minute)
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, q, args...)
		require.NoError(t, err)
	}
	exec(`CREATE TABLE IF NOT EXISTS settings(key TEXT PRIMARY KEY,value TEXT NOT NULL);
INSERT INTO settings VALUES('channel_monitor_mode','v2'),('channel_monitor_enabled','true');
INSERT INTO groups(id,status) VALUES(1,'active'); INSERT INTO accounts(id) VALUES(11);
INSERT INTO account_groups(account_id,group_id) VALUES(11,1);
INSERT INTO channel_monitor_v2_config(id,version,refresh_interval_seconds) VALUES(1,1,60)`)
	exec(`INSERT INTO channel_monitor_v2_display_rounds(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
VALUES(1,$1,$1::timestamptz + interval '1 minute',1,20,3,850,200,'test')`, start)
	exec(`INSERT INTO channel_monitor_v2_probe_cadences(config_version,round_start,ready_at,min_gap_us) VALUES(1,$1,$1,1000)`, start)
	w := &ChannelMonitorV2ProbeWorker{db: db, settings: &SettingService{}}
	for i, tc := range []struct{ name, change, restore string }{
		{"membership", "DELETE FROM account_groups WHERE group_id=1 AND account_id=11", "INSERT INTO account_groups(account_id,group_id) VALUES(11,1)"},
		{"mode", "UPDATE settings SET value='v1' WHERE key='channel_monitor_mode'", "UPDATE settings SET value='v2' WHERE key='channel_monitor_mode'"},
		{"account expiry", "UPDATE accounts SET auto_pause_on_expired=true,expires_at=clock_timestamp() WHERE id=11", "UPDATE accounts SET expires_at=NULL WHERE id=11"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guard, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			job := monitorProbeJob{groupID: 1, configVersion: 1, round: start, cadenceRound: start, ordinal: i + 1}
			exec(`INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,cadence_slot,planned_at,started_at,status,lease_fenced)
VALUES(1,$1,$2,$2,now(),now(),'running',true)`, start, job.ordinal)
			tx, err := db.BeginTx(guard, nil)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback() }()
			var blocker int
			require.NoError(t, tx.QueryRowContext(guard, "SELECT pg_backend_pid() FROM channel_monitor_v2_probe_cadences WHERE config_version=1 AND round_start=$1 FOR UPDATE", start).Scan(&blocker))
			done := make(chan error, 1)
			go func() { done <- w.reserveProbeTransport(guard, job, PlatformOpenAI, 11) }()
			require.Eventually(t, func() bool {
				var waiting bool
				e := db.QueryRowContext(guard, "SELECT EXISTS(SELECT FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))", blocker).Scan(&waiting)
				return e == nil && waiting
			}, 4*time.Second, 10*time.Millisecond)
			_, err = tx.ExecContext(guard, tc.change)
			require.NoError(t, err)
			require.NoError(t, tx.Commit())
			require.Error(t, <-done, "revoked eligibility must be observed after the lock wait")
			var claimed bool
			require.NoError(t, db.QueryRowContext(guard, "SELECT account_id IS NOT NULL FROM channel_monitor_v2_probe_attempts WHERE group_id=1 AND round_start=$1 AND ordinal=$2", start, job.ordinal).Scan(&claimed))
			require.False(t, claimed)
			exec(tc.restore)
		})
	}
}
