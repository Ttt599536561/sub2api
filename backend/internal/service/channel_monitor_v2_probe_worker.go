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
	monitorProbeTimeout = 25 * time.Second
	monitorProbeTick    = time.Second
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
	enabledPlatforms []string  // immutable platform snapshot for this configuration version
	notBefore        time.Time // automatic slots may be claimed up to the next scheduler tick
	manual           bool
	groupID          int64
	round            time.Time
	roundEnd         time.Time
	ordinal          int
	model            string
	configVersion    int
}

type monitorProbeOutcome struct {
	startedAt      *time.Time // actual execution start for a preclaimed automatic slot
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
		tickStart := time.Now()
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
		// Account for planning time so polling latency does not accumulate across a round.
		timer.Reset(interval - time.Since(tickStart))
	}
}

func (w *ChannelMonitorV2ProbeWorker) execute(parent context.Context, job monitorProbeJob) {
	defer w.wg.Done()
	if err := w.executeProbe(parent, job); err != nil {
		slog.Warn("monitor probe result unavailable", "group_id", job.groupID, "error", err)
	}
}

func (w *ChannelMonitorV2ProbeWorker) executeProbe(parent context.Context, job monitorProbeJob) error {
	if delay := time.Until(job.notBefore); delay > 0 {
		timer := time.NewTimer(delay)
		select {
		case <-parent.Done():
		case <-timer.C:
		}
		timer.Stop()
	}
	startedAt := time.Now().UTC()
	ctx, cancel := context.WithTimeout(parent, monitorProbeTimeout)
	defer cancel()
	result := monitorProbeOutcome{status: "abandoned", reason: "not_dispatched"}
	if ctx.Err() == nil && startedAt.Before(job.roundEnd) && w.settings.GetChannelMonitorRuntime(ctx).PassiveAggregationAllowed() {
		// The claim already validated the saved group and platforms. Checking its
		// version avoids decoding the entire published directory for each probe.
		var current bool
		err := w.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM channel_monitor_v2_config WHERE id=1 AND version=$1)", job.configVersion).Scan(&current)
		if err == nil && current {
			dispatchCtx := context.WithValue(ctx, monitorProbeDispatchDeadlineKey{}, job.roundEnd)
			authorize := monitorProbeDispatchAuthorization(func(ctx context.Context, groupPlatform string) error {
				return w.authorizeDispatch(ctx, job, groupPlatform)
			})
			dispatchCtx = context.WithValue(dispatchCtx, monitorProbeDispatchAuthorizationKey{}, authorize)
			result = w.executor.run(dispatchCtx, job, job.enabledPlatforms)
		}
	}
	if parent.Err() != nil && result.dispatched && result.reason == "cancelled" {
		result.status, result.reason = "abandoned", "shutdown"
	}
	if !job.notBefore.IsZero() {
		result.startedAt = &startedAt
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

// Only the owner of a running attempt can finalize it. No daily reservation is involved.
func (w *ChannelMonitorV2ProbeWorker) finishProbe(ctx context.Context, job monitorProbeJob, result monitorProbeOutcome) error {
	table := "channel_monitor_v2_probe_attempts"
	if job.manual {
		table = "channel_monitor_v2_manual_probe_attempts"
	}
	_, err := w.db.ExecContext(ctx, `
UPDATE `+table+`
SET status=$4,reason=$5,account_id=NULLIF($6,0),started_at=COALESCE($7,started_at),finished_at=NOW()
WHERE group_id=$1 AND round_start=$2 AND ordinal=$3 AND status='running'`, job.groupID, job.round, job.ordinal, result.status, result.reason, result.accountID, result.startedAt)
	return err
}

// Serialize planning and claiming across replicas. Network I/O starts after commit.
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
	if _, err = tx.ExecContext(ctx, `DELETE FROM channel_monitor_v2_probe_cadences
WHERE round_start < $1::timestamptz - interval '32 days'`, now); err != nil {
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
