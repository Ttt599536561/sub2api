package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lib/pq"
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
	cadenceRound     time.Time // key of the shared automatic pacing plan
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
	OutputTokens      *int64
	DurationMs        *float64
	startedAt         *time.Time // actual execution start for a preclaimed automatic slot
	status, reason    string
	accountID         int64
	dispatched        bool
	reservedAccountID int64 // set only by the winner of the durable transport reservation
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
			if err := w.dispatchClaimed(ctx, jobs, time.Now()); err != nil && ctx.Err() == nil {
				slog.Warn("monitor probe overdue claims could not be returned", "error", err)
			}
		}
		// Account for planning time so polling latency does not accumulate across a round.
		timer.Reset(interval - time.Since(tickStart))
	}
}

// schedule returns jobs in ascending start order. A slow transaction can
// commit after several of those times have passed. Starting every goroutine
// immediately would discard their separation even though the plan was sound.
func splitOverdueMonitorClaims(jobs []monitorProbeJob, now time.Time) (ready, overdue []monitorProbeJob) {
	future := sort.Search(len(jobs), func(i int) bool { return jobs[i].notBefore.After(now) })
	if future < 2 {
		return jobs, nil
	}
	keep := future - 1 // keep one launch if there is room before the next reserved slot
	if future < len(jobs) {
		gap := jobs[future].notBefore.Sub(jobs[keep].notBefore)
		if jobs[future].notBefore.Sub(now) < gap/2 {
			keep = future
		}
	}
	return jobs[keep:], jobs[:keep]
}

func (w *ChannelMonitorV2ProbeWorker) dispatchClaimed(ctx context.Context, jobs []monitorProbeJob, now time.Time) error {
	ready, overdue := splitOverdueMonitorClaims(jobs, now)
	for _, job := range ready {
		w.wg.Add(1)
		go w.execute(ctx, job)
	}
	if len(overdue) == 0 {
		return nil
	}
	ids := make([]int64, len(overdue))
	rounds := make([]time.Time, len(overdue))
	ordinals := make([]int, len(overdue))
	for i, j := range overdue {
		ids[i], rounds[i], ordinals[i] = j.groupID, j.round, j.ordinal
	}
	// None of these jobs was handed to an executor. The pending plan can now
	// redistribute them around claims already owned by all other replicas.
	_, err := w.db.ExecContext(ctx, `UPDATE channel_monitor_v2_probe_attempts a
SET status='pending',started_at=NULL FROM unnest($1::bigint[],$2::timestamptz[],$3::integer[]) j(gid,round_at,ordinal)
WHERE a.group_id=j.gid AND a.round_start=j.round_at AND a.ordinal=j.ordinal
  AND a.status='running' AND a.lease_fenced AND a.account_id IS NULL AND a.reason=''`, pq.Array(ids), pq.Array(rounds), pq.Array(ordinals))
	return err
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
		var platform string
		err := w.db.QueryRowContext(ctx, `SELECT g.platform FROM channel_monitor_v2_config cfg
JOIN groups g ON g.id=$2 AND g.status='active' AND g.deleted_at IS NULL
WHERE cfg.id=1 AND cfg.enabled AND cfg.probe_generation=$1`, job.configVersion, job.groupID).Scan(&platform)
		if err == nil {
			dispatchCtx := context.WithValue(ctx, monitorProbeDispatchDeadlineKey{}, job.roundEnd)
			var reserved atomic.Int64
			var released atomic.Bool
			authorize := monitorProbeDispatchAuthorization(func(ctx context.Context, groupPlatform string) error {
				accountID, _ := ctx.Value(monitorProbeDispatchAccountKey{}).(int64)
				if released.Load() {
					return errMonitorProbeReleased
				}
				var err error
				if previous := reserved.Load(); previous != 0 {
					err = w.replaceProbeAccount(ctx, job, groupPlatform, previous, accountID)
				} else {
					err = w.reserveProbeTransport(ctx, job, groupPlatform, accountID)
				}
				if err != nil {
					if errors.Is(err, errMonitorProbeReleased) {
						released.Store(true)
					}
					return err
				}
				reserved.Store(accountID)
				return nil
			})
			dispatchCtx = context.WithValue(dispatchCtx, monitorProbeDispatchAuthorizationKey{}, authorize)
			result = w.executor.run(dispatchCtx, job, job.enabledPlatforms)
			if released.Load() {
				// The durable scheduler or another owner now has this slot.
				return nil
			}
			result.reservedAccountID = reserved.Load()
			// If the selector ran out of candidates there was no subsequent
			// dispatch gate to catch a disabled group or a configuration change.
			if result.status == "failure" {
				finalCtx := context.WithValue(ctx, monitorProbeDispatchAccountKey{}, result.accountID)
				if w.authorizeDispatch(finalCtx, job, platform) != nil {
					result.status, result.reason = "abandoned", "failover_incomplete"
				}
			}
		}
	}
	result.startedAt = &startedAt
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
	return checkProbeAccount(ctx, w.db, job, groupPlatform, accountID)
}

type probeAuthQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

var errMonitorProbeAccountIneligible = errors.New("monitor probe account is no longer eligible")

func checkProbeAccount(ctx context.Context, db probeAuthQueryer, job monitorProbeJob, groupPlatform string, accountID int64) error {
	var authorized bool
	err := db.QueryRowContext(ctx, `
SELECT EXISTS(
 SELECT FROM account_groups ag
 JOIN accounts a ON a.id=ag.account_id AND a.status='active' AND a.schedulable AND a.deleted_at IS NULL
 WHERE ag.group_id=g.id AND ag.account_id=$4
   AND (NOT g.require_privacy_set OR CASE a.platform
        WHEN 'openai' THEN a.extra->>'privacy_mode'=$5
        WHEN 'antigravity' THEN a.extra->>'privacy_mode'=$6
        ELSE true END)
   AND (NOT a.auto_pause_on_expired OR a.expires_at IS NULL OR a.expires_at>statement_timestamp())
   AND (a.rate_limit_reset_at IS NULL OR a.rate_limit_reset_at<=statement_timestamp())
   AND (a.overload_until IS NULL OR a.overload_until<=statement_timestamp())
   AND (a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until<=statement_timestamp())
)
FROM channel_monitor_v2_config cfg
JOIN groups g ON g.id=$2 AND g.platform=$3 AND g.status='active' AND g.deleted_at IS NULL
WHERE cfg.id=1 AND cfg.enabled AND cfg.probe_generation=$1`,
		job.configVersion, job.groupID, groupPlatform, accountID, PrivacyModeTrainingOff, AntigravityPrivacySet).Scan(&authorized)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("monitor probe group or configuration is no longer eligible")
	}
	if err != nil {
		return err
	}
	if !authorized {
		return errMonitorProbeAccountIneligible
	}
	return nil
}

func (job monitorProbeJob) attemptTable() string {
	if job.manual {
		return "channel_monitor_v2_manual_probe_attempts"
	}
	return "channel_monitor_v2_probe_attempts"
}

// First dispatch only. A committed account_id distinguishes a possible send
// from an unclaimed transport. Renew started_at for legacy reapers.
func (w *ChannelMonitorV2ProbeWorker) reserveProbeTransport(ctx context.Context, job monitorProbeJob, groupPlatform string, accountID int64) error {
	if accountID <= 0 {
		return errors.New("monitor probe has no selected account")
	}
	if !job.manual && !job.cadenceRound.IsZero() {
		return w.reservePacedTransport(ctx, job, groupPlatform, accountID)
	}
	if err := w.authorizeDispatch(ctx, job, groupPlatform); err != nil {
		return err
	}
	res, err := w.db.ExecContext(ctx, `UPDATE `+job.attemptTable()+`
SET account_id=$4,reason='dispatching',started_at=clock_timestamp()
WHERE group_id=$1 AND round_start=$2 AND ordinal=$3 AND status='running' AND reason='' AND account_id IS NULL
  AND started_at >= clock_timestamp() - interval '45 seconds'`,
		job.groupID, job.round, job.ordinal, accountID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errMonitorProbeReleased
	}
	return nil
}

// Only the worker holding the previous reservation can switch accounts. The
// logical probe already consumed its scheduled start; a switch must neither
// claim a new slot nor return an already-sent probe to the pending queue.
func (w *ChannelMonitorV2ProbeWorker) replaceProbeAccount(ctx context.Context, job monitorProbeJob, groupPlatform string, previous, next int64) error {
	if previous <= 0 || next <= 0 || previous == next {
		return errMonitorProbeReleased
	}
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// Lock the attempt first. If another worker or the reaper won, its result
	// is authoritative. Revalidate runtime and membership after any lock wait.
	res, err := tx.ExecContext(ctx, `UPDATE `+job.attemptTable()+`
SET account_id=$5
WHERE group_id=$1 AND round_start=$2 AND ordinal=$3
  AND account_id=$4 AND status='running' AND reason='dispatching'
  AND started_at >= clock_timestamp() - interval '45 seconds'`,
		job.groupID, job.round, job.ordinal, previous, next)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return errMonitorProbeReleased
	}
	if err = w.checkProbeRuntimeInTx(ctx, tx); err != nil {
		return err
	}
	if err = checkProbeAccount(ctx, tx, job, groupPlatform, next); err != nil {
		return err
	}
	if err = checkMonitorProbeDispatchTime(ctx); err != nil {
		return err
	}
	return tx.Commit()
}

// Monitoring's two runtime switches live in the same database as the pacing
// row. Read them on the same connection after any lock wait, including when
// the application's database pool has only one available connection.
func (*SettingService) probeRuntimeInTx(ctx context.Context, tx *sql.Tx) (bool, error) {
	var enabled, mode string
	err := tx.QueryRowContext(ctx, `SELECT
 COALESCE((SELECT value FROM settings WHERE key=$1),''),
 COALESCE((SELECT value FROM settings WHERE key=$2),'')`,
		SettingKeyChannelMonitorEnabled, SettingKeyChannelMonitorMode).Scan(&enabled, &mode)
	return !isFalseSettingValue(enabled) && normalizeChannelMonitorMode(mode) == ChannelMonitorModeV2, err
}

func (w *ChannelMonitorV2ProbeWorker) checkProbeRuntimeInTx(ctx context.Context, tx *sql.Tx) error {
	var allowed bool
	if reader, ok := w.settings.(interface {
		probeRuntimeInTx(context.Context, *sql.Tx) (bool, error)
	}); ok {
		var err error
		allowed, err = reader.probeRuntimeInTx(ctx, tx)
		if err != nil {
			return err
		}
	} else {
		allowed = w.settings.GetChannelMonitorRuntime(ctx).PassiveAggregationAllowed()
	}
	if !allowed {
		return errors.New("monitor v2 is disabled")
	}
	return nil
}

var errMonitorProbeReleased = errors.New("monitor probe no longer owns this transport slot")

// The planner spaces intended launches. A delayed preflight can still bring
// several executors to the transport at once. Serialize the final admission
// only (never network I/O), using the gap derived from this round's demand.
func (w *ChannelMonitorV2ProbeWorker) reservePacedTransport(ctx context.Context, job monitorProbeJob, groupPlatform string, accountID int64) error {
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var next sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT last_transport_at + min_gap_us * interval '1 microsecond'
FROM channel_monitor_v2_probe_cadences
WHERE config_version=$1 AND round_start=$2 FOR UPDATE`, job.configVersion, job.cadenceRound).Scan(&next)
	if errors.Is(err, sql.ErrNoRows) {
		return errMonitorProbeReleased
	}
	if err != nil {
		return err
	}
	// Waiting for the cadence lock can outlive the configuration and membership
	// used for account selection. Check them in a fresh statement after the lock.
	if err = w.checkProbeRuntimeInTx(ctx, tx); err != nil {
		return err
	}
	if err = checkProbeAccount(ctx, tx, job, groupPlatform, accountID); err != nil {
		return err
	}
	var status string
	err = tx.QueryRowContext(ctx, `WITH stamp AS MATERIALIZED (SELECT clock_timestamp() AS ts),
decision AS (SELECT ts, ($5::timestamptz IS NULL OR ts >= $5) AS ready FROM stamp)
UPDATE channel_monitor_v2_probe_attempts a
SET status=CASE WHEN d.ready THEN 'running' ELSE 'pending' END,
    reason=CASE WHEN d.ready THEN 'dispatching' ELSE '' END,
    account_id=CASE WHEN d.ready THEN $4::bigint END,
    started_at=CASE WHEN d.ready THEN d.ts END
FROM decision d
WHERE a.group_id=$1 AND a.round_start=$2 AND a.ordinal=$3 AND a.status='running'
  AND a.lease_fenced AND a.reason='' AND a.account_id IS NULL
  AND a.started_at >= d.ts - interval '45 seconds'
RETURNING a.status`, job.groupID, job.round, job.ordinal, accountID, next).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return errMonitorProbeReleased
	}
	if err != nil {
		return err
	}
	if status == "running" {
		if _, err = tx.ExecContext(ctx, `UPDATE channel_monitor_v2_probe_cadences
SET last_transport_at=clock_timestamp() WHERE config_version=$1 AND round_start=$2`, job.configVersion, job.cadenceRound); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if status == "pending" {
		return errMonitorProbeReleased
	}
	return nil
}

// A recovered transport may return after its lease was marked lost. Only the
// worker that reserved this exact account and attempt can publish that result.
// An unconfirmed send stays lost when its worker never returns.
func (w *ChannelMonitorV2ProbeWorker) finishProbe(ctx context.Context, job monitorProbeJob, result monitorProbeOutcome) error {
	table := job.attemptTable()
	args := []any{job.groupID, job.round, job.ordinal, result.status, result.reason, result.accountID, result.startedAt, result.reservedAccountID}
	measurements := ""
	if !job.manual {
		measurements = ",output_tokens=$9,duration_ms=$10"
		args = append(args, result.OutputTokens, result.DurationMs)
	}
	res, err := w.db.ExecContext(ctx, `
UPDATE `+table+`
SET status=$4,reason=$5,account_id=NULLIF($6,0),started_at=COALESCE($7,started_at),finished_at=clock_timestamp()`+measurements+`
WHERE group_id=$1 AND round_start=$2 AND ordinal=$3 AND (
   (status='running' AND account_id IS NULL AND $8::bigint=0)
   OR (account_id=$8 AND $8>0 AND ((status='running' AND reason='dispatching') OR (status='abandoned' AND reason='lost')))
)`, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 1 {
		return err
	}
	var status, reason string
	if err = w.db.QueryRowContext(ctx, "SELECT status, reason FROM "+table+" WHERE group_id=$1 AND round_start=$2 AND ordinal=$3", job.groupID, job.round, job.ordinal).Scan(&status, &reason); err != nil {
		return err
	}
	if status == result.status && reason == result.reason {
		return nil
	}
	// A stale, unsent coroutine cannot overwrite the winning sender or reaper.
	if !result.dispatched && result.reservedAccountID == 0 && (status == "running" && reason == "dispatching" || status == "abandoned" && reason == "lost") {
		return nil
	}
	return fmt.Errorf("monitor probe result not saved: attempt %d/%s/%d is %s (%s)", job.groupID, job.round, job.ordinal, status, reason)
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
	var version, generation int
	// A config fetched just before a reference-only save is still eligible.
	// A version older than the last probe change must not claim any work.
	if err = tx.QueryRowContext(ctx, `SELECT version,probe_generation FROM channel_monitor_v2_config WHERE id=1 FOR SHARE`).Scan(&version, &generation); err != nil || cfg.Version < generation || cfg.Version > version {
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
	// The snapshot matches the current probe settings. Stamp its durable plan and
	// subsequent transport reservations with the stable probe generation.
	probeConfig := *cfg
	probeConfig.Version = generation
	if err = w.plan(ctx, tx, &probeConfig, now, period); err != nil {
		return nil, err
	}
	jobs, err := claimMonitorProbes(ctx, tx, &probeConfig, now)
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
	// A fenced automatic claim without an account never acquired permission
	// to send. Reaping and transport authorization race on the same row. Older
	// claims and authorized sends have uncertain delivery after their owner dies.
	if _, err := tx.ExecContext(ctx, `UPDATE channel_monitor_v2_probe_attempts a
SET status='abandoned',reason=CASE WHEN lease_fenced AND account_id IS NULL THEN 'not_dispatched' ELSE 'lost' END,
    finished_at=$1
WHERE (status='running' AND started_at < $1::timestamptz - interval '45 seconds')
   OR (status='abandoned' AND reason='lost' AND lease_fenced AND account_id IS NULL
       AND a.round_start BETWEEN $1::timestamptz - interval '5 minutes' AND $1
       AND EXISTS (SELECT 1 FROM channel_monitor_v2_display_rounds r
                   WHERE r.group_id=a.group_id AND r.round_start=a.round_start AND r.round_end>$1))`, now); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE channel_monitor_v2_manual_probe_attempts SET status='abandoned',reason='lost'
WHERE status='running' AND started_at < $1::timestamptz - interval '45 seconds'`, now)
	return err
}
