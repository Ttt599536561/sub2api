package service

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"
)

const (
	monitorProbeConcurrency    = 4
	monitorProbeTimeout        = 25 * time.Second
	monitorProbeTick           = time.Second
	monitorProbeDailyLimit     = 100
	monitorProbeBudgetInterval = 24 * time.Hour / monitorProbeDailyLimit
)

type monitorProbeDispatchDeadlineKey struct{}
type monitorProbeDispatchAuthorizationKey struct{}
type monitorProbeDispatchGroupPlatformKey struct{}
type monitorProbeDispatchAccountKey struct{}
type monitorProbeDispatchAuthorization func(context.Context, string) error

// The deadline applies to dispatch only; an upstream reply may finish after its round ends.
func monitorProbeDispatchDeadline(ctx context.Context) time.Time {
	deadline, _ := ctx.Value(monitorProbeDispatchDeadlineKey{}).(time.Time)
	return deadline
}

type monitorProbeJob struct {
	manual        bool
	groupID       int64
	round         time.Time
	roundEnd      time.Time
	ordinal       int
	model         string
	configVersion int
}

type monitorProbeOutcome struct {
	status, reason string
	accountID      int64
	dispatched     bool
}

type ChannelMonitorV2ProbeWorker struct {
	db       *sql.DB
	repo     ChannelMonitorV2Repository
	settings channelMonitorRuntimeReader
	executor *monitorProbeExecutor
	wg       sync.WaitGroup
	cancel   context.CancelFunc
	runCtx   context.Context
	manualMu sync.Mutex
	stopped  bool
}

func ProvideChannelMonitorV2ProbeWorker(db *sql.DB, repo ChannelMonitorV2Repository, settings *SettingService, groups GroupRepository, gateway *GatewayService, openai *OpenAIGatewayService, gemini *GeminiMessagesCompatService, antigravity *AntigravityGatewayService, resolver *CompositeRouteResolver, concurrency *ConcurrencyService) *ChannelMonitorV2ProbeWorker {
	ctx, cancel := context.WithCancel(context.Background())
	w := &ChannelMonitorV2ProbeWorker{
		db: db, repo: repo, settings: settings, cancel: cancel, runCtx: ctx,
		executor: &monitorProbeExecutor{
			groups: groups, resolver: resolver,
			sender: &monitorProbeGatewaySender{gateway: gateway, openai: openai, gemini: gemini, antigravity: antigravity, concurrency: concurrency},
		},
	}
	w.wg.Add(1)
	go w.loop(ctx)
	return w
}

func (w *ChannelMonitorV2ProbeWorker) Stop() {
	w.manualMu.Lock()
	w.stopped = true
	w.cancel()
	w.manualMu.Unlock()
	w.wg.Wait()
}

func (w *ChannelMonitorV2ProbeWorker) loop(ctx context.Context) {
	defer w.wg.Done()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		interval := monitorProbeTick
		if !w.settings.GetChannelMonitorRuntime(ctx).PassiveAggregationAllowed() {
			interval = 10 * time.Second
		} else if cfg, err := w.repo.GetConfig(ctx); err != nil {
			if ctx.Err() == nil {
				slog.Warn("monitor probe settings unavailable", "error", err)
			}
			interval = 10 * time.Second
		} else if !cfg.Enabled || cfg.LowTrafficDisplay == nil || !cfg.LowTrafficDisplay.Enabled || len(cfg.LowTrafficDisplay.PublishedGroups) == 0 {
			interval = 10 * time.Second
		} else if jobs, err := w.schedule(ctx, cfg, time.Now().UTC()); err != nil {
			if ctx.Err() == nil && !errors.Is(err, sql.ErrNoRows) {
				slog.Warn("monitor probe scheduling failed", "error", err)
			}
			interval = 5 * time.Second
		} else {
			for _, job := range jobs {
				w.wg.Add(1)
				go w.execute(ctx, job)
			}
		}
		timer.Reset(interval)
	}
}

func (w *ChannelMonitorV2ProbeWorker) execute(parent context.Context, job monitorProbeJob) {
	defer w.wg.Done()
	if err := w.executeProbe(parent, job); err != nil {
		slog.Warn("monitor probe result unavailable", "group_id", job.groupID, "error", err)
	}
}

func (w *ChannelMonitorV2ProbeWorker) executeProbe(parent context.Context, job monitorProbeJob) error {
	ctx, cancel := context.WithTimeout(parent, monitorProbeTimeout)
	defer cancel()
	result := monitorProbeOutcome{status: "abandoned", reason: "not_dispatched"}
	if w.settings.GetChannelMonitorRuntime(ctx).PassiveAggregationAllowed() {
		cfg, err := w.repo.GetConfig(ctx)
		if err == nil && cfg.Version == job.configVersion && time.Now().Before(job.roundEnd) {
			groups, _ := effectiveMonitorProbeGroups(cfg)
			if _, ok := groups[job.groupID]; ok {
				dispatchCtx := context.WithValue(ctx, monitorProbeDispatchDeadlineKey{}, job.roundEnd)
				authorize := monitorProbeDispatchAuthorization(func(ctx context.Context, groupPlatform string) error {
					return w.authorizeDispatch(ctx, job, groupPlatform)
				})
				dispatchCtx = context.WithValue(dispatchCtx, monitorProbeDispatchAuthorizationKey{}, authorize)
				result = w.executor.run(dispatchCtx, job, enabledMonitorProbePlatforms(cfg))
			}
		}
	}
	if parent.Err() != nil && result.dispatched && result.reason == "cancelled" {
		result.status, result.reason = "abandoned", "shutdown"
	}
	saveCtx, done := context.WithTimeout(context.Background(), 3*time.Second)
	defer done()
	return w.finishProbe(saveCtx, job, result)
}

// A configuration save or group change may occur while account selection and
// local authentication are in flight. Recheck immediately before sending.
func (w *ChannelMonitorV2ProbeWorker) authorizeDispatch(ctx context.Context, job monitorProbeJob, groupPlatform string) error {
	if !w.settings.GetChannelMonitorRuntime(ctx).PassiveAggregationAllowed() {
		return errors.New("monitor v2 is disabled")
	}
	accountID, _ := ctx.Value(monitorProbeDispatchAccountKey{}).(int64)
	if accountID <= 0 {
		return errors.New("monitor probe has no selected account")
	}
	var authorized bool
	err := w.db.QueryRowContext(ctx, `
SELECT EXISTS(
 SELECT FROM channel_monitor_v2_config cfg
 JOIN groups g ON g.id=$2 AND g.platform=$3 AND g.status='active' AND g.deleted_at IS NULL
 JOIN account_groups ag ON ag.group_id=g.id AND ag.account_id=$4
 JOIN accounts a ON a.id=ag.account_id AND a.status='active' AND a.schedulable AND a.deleted_at IS NULL
 WHERE cfg.id=1 AND cfg.version=$1
   AND (NOT a.auto_pause_on_expired OR a.expires_at IS NULL OR a.expires_at>NOW())
   AND (a.rate_limit_reset_at IS NULL OR a.rate_limit_reset_at<=NOW())
   AND (a.overload_until IS NULL OR a.overload_until<=NOW())
   AND (a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until<=NOW())
)`, job.configVersion, job.groupID, groupPlatform, accountID).Scan(&authorized)
	if err != nil {
		return err
	}
	if !authorized {
		return errors.New("monitor probe account, group or configuration is no longer eligible")
	}
	return nil
}

// finishProbe commits the terminal state and refunds only reservations known not to have reached the upstream transport.
func (w *ChannelMonitorV2ProbeWorker) finishProbe(ctx context.Context, job monitorProbeJob, result monitorProbeOutcome) error {
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var startedAt time.Time
	table := "channel_monitor_v2_probe_attempts"
	if job.manual {
		table = "channel_monitor_v2_manual_probe_attempts"
	}
	err = tx.QueryRowContext(ctx, `
UPDATE `+table+`
SET status=$4,reason=$5,account_id=NULLIF($6,0),finished_at=NOW()
WHERE group_id=$1 AND round_start=$2 AND ordinal=$3 AND status='running'
RETURNING started_at`, job.groupID, job.round, job.ordinal, result.status, result.reason, result.accountID).Scan(&startedAt)
	if err == sql.ErrNoRows {
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	if !result.dispatched {
		day, dayStart := monitorProbeBudgetDay(startedAt)
		var locked bool
		if err := tx.QueryRowContext(ctx, `SELECT TRUE FROM channel_monitor_v2_probe_budget_days WHERE budget_date=$1::date FOR UPDATE`, day).Scan(&locked); err != nil {
			return err
		}
		if job.manual {
			if _, err := tx.ExecContext(ctx, `UPDATE channel_monitor_v2_probe_budget_days SET used_attempts=used_attempts-1,updated_at=NOW() WHERE budget_date=$1::date`, day); err != nil {
				return err
			}
			return tx.Commit()
		}
		var lastDispatched sql.NullTime
		if err := tx.QueryRowContext(ctx, `
SELECT MAX(started_at) FROM channel_monitor_v2_probe_attempts
WHERE started_at >= $1 AND started_at < $1::timestamptz + interval '24 hours'
  AND NOT (group_id=$2 AND round_start=$3 AND ordinal=$4)
  AND NOT (status='abandoned' AND reason='not_dispatched')`, dayStart, job.groupID, job.round, job.ordinal).Scan(&lastDispatched); err != nil {
			return err
		}
		var nextAllowed any
		if lastDispatched.Valid {
			nextAllowed = monitorProbeNextAllowedAt(lastDispatched.Time)
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE channel_monitor_v2_probe_budget_days
SET used_attempts=GREATEST(used_attempts-1,0),next_allowed_at=$2,updated_at=NOW()
WHERE budget_date=$1::date`, day, nextAllowed); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// The transaction serializes planning/claiming. Network I/O starts only after
// the global budget reservation and probe row are committed.
func (w *ChannelMonitorV2ProbeWorker) schedule(ctx context.Context, cfg *ChannelMonitorV2Config, now time.Time) ([]monitorProbeJob, error) {
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var locked bool
	if err = tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(194026701)`).Scan(&locked); err != nil || !locked {
		return nil, err
	}
	var version int
	if err = tx.QueryRowContext(ctx, `SELECT version FROM channel_monitor_v2_config WHERE id=1 FOR SHARE`).Scan(&version); err != nil || version != cfg.Version {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM channel_monitor_v2_display_rounds WHERE (group_id,round_start) IN (SELECT group_id,round_start FROM channel_monitor_v2_display_rounds WHERE round_end < $1::timestamptz - interval '32 days' ORDER BY round_end LIMIT 100)`, now); err != nil {
		return nil, err
	}
	day, _ := monitorProbeBudgetDay(now)
	if _, err = tx.ExecContext(ctx, `DELETE FROM channel_monitor_v2_probe_budget_days WHERE budget_date < $1::date - 90`, day); err != nil {
		return nil, err
	}
	if err = reapLostMonitorProbeAttempts(ctx, tx, now); err != nil {
		return nil, err
	}
	period := time.Duration(cfg.RefreshIntervalSeconds) * time.Second
	if period != time.Minute && period != 5*time.Minute {
		return nil, errors.New("invalid monitoring cadence")
	}
	if cfg.LowTrafficDisplay.MinimumRealRequests < 1 {
		return nil, errors.New("invalid real request sample threshold")
	}
	if err = w.plan(ctx, tx, cfg, now, period); err != nil {
		return nil, err
	}
	jobs, err := claimMonitorProbes(ctx, tx, cfg, now)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return jobs, nil
}

func monitorRangeDraw(low, high int) int { return low + rand.IntN(high-low+1) }

// Shared by automatic and manual claim transactions under the same scheduler lock.
func reapLostMonitorProbeAttempts(ctx context.Context, tx *sql.Tx, now time.Time) error {
	for _, table := range []string{"channel_monitor_v2_probe_attempts", "channel_monitor_v2_manual_probe_attempts"} {
		if _, err := tx.ExecContext(ctx, `UPDATE `+table+` SET status='abandoned',reason='lost'
WHERE status='running' AND started_at < $1::timestamptz - interval '45 seconds'`, now); err != nil {
			return err
		}
	}
	return nil
}
