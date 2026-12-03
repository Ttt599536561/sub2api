package service

import (
	"context"
	"database/sql"
	"errors"
	"time"

	appErrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/lib/pq"
)

var (
	ErrChannelMonitorProbeIneligible      = appErrors.Conflict("CHANNEL_MONITOR_PROBE_INELIGIBLE", "group is not eligible for a manual probe")
	ErrChannelMonitorProbeBusy            = appErrors.Conflict("CHANNEL_MONITOR_PROBE_BUSY", "probe capacity is in use")
	ErrChannelMonitorProbeBudgetExhausted = appErrors.TooManyRequests("CHANNEL_MONITOR_PROBE_BUDGET_EXHAUSTED", "daily probe budget exhausted")
	ErrChannelMonitorProbeUnavailable     = appErrors.ServiceUnavailable("CHANNEL_MONITOR_PROBE_UNAVAILABLE", "probe worker is unavailable")
)

// RunManualProbe replays the original attempt on duplicate clicks, including while the
// first request is running. Once reserved, dispatch belongs to the worker's lifetime.
func (w *ChannelMonitorV2ProbeWorker) RunManualProbe(ctx context.Context, groupID int64, configVersion int, actor string, requestKey string) (string, error) {
	if groupID <= 0 || configVersion <= 0 || actor == "" {
		return "", ErrChannelMonitorV2InvalidConfig
	}
	key, err := NormalizeIdempotencyKey(requestKey)
	if err != nil {
		return "", err
	}
	if key == "" {
		return "", ErrIdempotencyKeyRequired
	}
	if w == nil {
		return "", ErrChannelMonitorProbeUnavailable
	}
	w.manualMu.Lock()
	if w.stopped || w.runCtx == nil {
		w.manualMu.Unlock()
		return "", ErrChannelMonitorProbeUnavailable
	}
	w.wg.Add(1)
	w.manualMu.Unlock()
	defer w.wg.Done()
	claimCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if !w.settings.GetChannelMonitorRuntime(claimCtx).PassiveAggregationAllowed() {
		return "", ErrChannelMonitorProbeIneligible
	}
	cfg, err := w.repo.GetConfig(claimCtx)
	if err != nil {
		return "", err
	}
	keyHash := HashIdempotencyKey(key)
	job, status, err := w.claimManualProbe(claimCtx, cfg, groupID, configVersion, actor, keyHash, time.Time{})
	if err != nil || status != "" {
		return status, err
	}
	if err = w.executeProbe(w.runCtx, job); err != nil {
		return "", err
	}

	// A different replica may already have recovered an expired running reservation.
	// Report the durable terminal state that a replay would observe.
	readCtx, done := context.WithTimeout(context.Background(), 3*time.Second)
	defer done()
	err = w.db.QueryRowContext(readCtx, `SELECT status FROM channel_monitor_v2_manual_probe_attempts
WHERE manual_actor=$1 AND manual_key_hash=$2`, actor, keyHash).Scan(&status)
	return status, err
}

func (w *ChannelMonitorV2ProbeWorker) claimManualProbe(ctx context.Context, cfg *ChannelMonitorV2Config, groupID int64, version int, actor, keyHash string, now time.Time) (monitorProbeJob, string, error) {
	var job monitorProbeJob
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return job, "", err
	}
	defer func() { _ = tx.Rollback() }()
	// Serialize against automatic claims as well as clicks from other app replicas.
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(194026701)`); err != nil {
		return job, "", err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if err = reapLostMonitorProbeAttempts(ctx, tx, now); err != nil {
		return job, "", err
	}
	var replayGroup int64
	var replayVersion int
	var status string
	err = tx.QueryRowContext(ctx, `SELECT group_id,manual_config_version,status FROM channel_monitor_v2_manual_probe_attempts
WHERE manual_actor=$1 AND manual_key_hash=$2`, actor, keyHash).Scan(&replayGroup, &replayVersion, &status)
	if err == nil {
		if replayGroup != groupID || replayVersion != version {
			return job, "", ErrIdempotencyKeyConflict
		}
		return job, status, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return job, "", err
	}
	var currentVersion int
	if err = tx.QueryRowContext(ctx, `SELECT version FROM channel_monitor_v2_config WHERE id=1 FOR SHARE`).Scan(&currentVersion); err != nil {
		return job, "", err
	}
	if cfg == nil || currentVersion != version || cfg.Version != version {
		return job, "", ErrChannelMonitorV2ConfigConflict
	}
	groups, _ := effectiveMonitorProbeGroups(cfg)
	group, ok := groups[groupID]
	if !ok {
		return job, "", ErrChannelMonitorProbeIneligible
	}
	platforms := enabledMonitorProbePlatforms(cfg)
	if len(platforms) == 0 {
		return job, "", ErrChannelMonitorProbeIneligible
	}
	var platform string
	err = tx.QueryRowContext(ctx, `SELECT platform FROM groups WHERE id=$1 AND status='active' AND deleted_at IS NULL
AND (platform=ANY($2) OR platform=$3) FOR SHARE`, groupID, pq.Array(platforms), PlatformComposite).Scan(&platform)
	if errors.Is(err, sql.ErrNoRows) {
		return job, "", ErrChannelMonitorProbeIneligible
	}
	if err != nil {
		return job, "", err
	}
	var running, groupRunning int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*),COUNT(*) FILTER(WHERE group_id=$1)
FROM channel_monitor_v2_all_probe_attempts WHERE status='running'`, groupID).Scan(&running, &groupRunning); err != nil {
		return job, "", err
	}
	if running >= monitorProbeConcurrency || groupRunning > 0 {
		return job, "", ErrChannelMonitorProbeBusy
	}

	day, _ := monitorProbeBudgetDay(now)
	if _, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_probe_budget_days(budget_date)
VALUES($1::date) ON CONFLICT DO NOTHING`, day); err != nil {
		return job, "", err
	}
	var used int
	err = tx.QueryRowContext(ctx, `UPDATE channel_monitor_v2_probe_budget_days
SET used_attempts=used_attempts+1,updated_at=NOW() WHERE budget_date=$1::date AND used_attempts<$2
RETURNING used_attempts`, day, monitorProbeDailyLimit).Scan(&used)
	if errors.Is(err, sql.ErrNoRows) {
		return job, "", ErrChannelMonitorProbeBudgetExhausted
	}
	if err != nil {
		return job, "", err
	}

	// Preserve any already published display snapshot, including snapshots from
	// earlier configuration versions. Dispatch always uses the current saved model.
	target := *cfg
	target.GroupIDs = []int64{groupID}
	period := time.Duration(cfg.RefreshIntervalSeconds) * time.Second
	if period != time.Minute && period != 5*time.Minute {
		return job, "", ErrChannelMonitorV2InvalidConfig
	}
	if err = w.plan(ctx, tx, &target, now, period); err != nil {
		return job, "", err
	}
	job = monitorProbeJob{manual: true, groupID: groupID, model: group.ProbeModel, configVersion: version}
	err = tx.QueryRowContext(ctx, `SELECT round_start,round_end FROM channel_monitor_v2_display_rounds
WHERE group_id=$1 AND round_start<=$2 AND round_end>$2 ORDER BY round_start DESC LIMIT 1`, groupID, now).Scan(&job.round, &job.roundEnd)
	if errors.Is(err, sql.ErrNoRows) {
		return job, "", ErrChannelMonitorProbeIneligible
	}
	if err != nil {
		return job, "", err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO channel_monitor_v2_manual_probe_attempts(group_id,round_start,ordinal,
planned_at,started_at,status,manual_actor,manual_key_hash,manual_config_version)
SELECT $1,$2,COALESCE(MAX(ordinal),0)+1,$3,$3,'running',$4,$5,$6
FROM channel_monitor_v2_manual_probe_attempts WHERE group_id=$1 AND round_start=$2
RETURNING ordinal`, groupID, job.round, now, actor, keyHash, version).Scan(&job.ordinal)
	if err != nil {
		return job, "", err
	}
	return job, "", tx.Commit()
}
