//go:build integration

package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Keep the selector's snapshot stale on purpose: only the transport's final
// database check can detect membership or configuration changes after A.
type failoverProbeDBGateway struct {
	accounts  []int64
	successID int64
	sent      []int64
	onSend    func(int64)
}

func (g *failoverProbeDBGateway) selectMonitorProbeAccount(_ context.Context, groupID *int64, platform, model string, excluded map[int64]struct{}) (*Account, error) {
	if groupID != nil && *groupID == 1 && platform == PlatformOpenAI && model == "test" {
		for _, id := range g.accounts {
			if _, tried := excluded[id]; !tried {
				return &Account{ID: id, GroupIDs: []int64{1}, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1, Status: StatusActive, Schedulable: true}, nil
			}
		}
	}
	return nil, ErrNoAvailableAccounts
}

func (g *failoverProbeDBGateway) ForwardAsChatCompletions(ctx context.Context, c *gin.Context, account *Account, _ []byte, _, _ string) (*OpenAIForwardResult, error) {
	if err := MarkMonitorProbeDispatched(ctx); err != nil {
		return nil, err
	}
	g.sent = append(g.sent, account.ID)
	if g.onSend != nil {
		g.onSend(account.ID)
	}
	if account.ID == g.successID {
		monitorProbeState(ctx).exchangeNanos.Store(int64(12 * time.Millisecond))
		c.JSON(http.StatusOK, gin.H{"choices": []gin.H{{"finish_reason": "stop", "message": gin.H{"content": "OK"}}}})
		return &OpenAIForwardResult{Usage: OpenAIUsage{OutputTokens: 1}}, nil
	}
	monitorProbeState(ctx).exchangeNanos.Store(int64(80 * time.Millisecond))
	c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"message": "unavailable"}})
	return &OpenAIForwardResult{Usage: OpenAIUsage{OutputTokens: 7}}, nil
}

func TestChannelMonitorV2ProbeFailoverPostgres(t *testing.T) {
	db := testChannelMonitorProbeDB(t)
	totals, err := migrations.FS.ReadFile("272_channel_monitor_v2_probe_totals.sql")
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), string(totals))
	require.NoError(t, err)
	const period = 5 * time.Minute
	for _, tc := range []struct {
		name, source, wantStatus, revoke string
		wantSent                         []int64
	}{
		{"manual success", "manual", "success", "", []int64{101, 102}},
		{"manual all failed", "manual", "failure", "", []int64{101, 102}},
		{"scheduled success", "auto", "success", "", []int64{101, 102}},
		{"scheduled all failed", "auto", "failure", "", []int64{101, 102}},
		{"scheduled membership revoked", "auto", "abandoned", "DELETE FROM account_groups WHERE account_id=102", []int64{101}},
		{"manual configuration changed", "manual", "abandoned", "UPDATE channel_monitor_v2_config SET version=2,enabled=false", []int64{101}},
		{"stale B skipped for C", "auto", "success", "UPDATE accounts SET schedulable=false WHERE id=102", []int64{101, 103}},
		{"privacy tightened after A", "manual", "success", "UPDATE groups SET require_privacy_set=true WHERE id=1", []int64{101, 103}},
		{"group disabled after last response", "auto", "abandoned", "UPDATE groups SET status='inactive' WHERE id=1", []int64{101, 102}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			_, err := db.ExecContext(ctx, `TRUNCATE groups,accounts,channel_monitor_v2_config,
                channel_monitor_v2_watermarks,channel_monitor_v2_probe_cadences,channel_monitor_v2_probe_totals_1h CASCADE`)
			require.NoError(t, err)
			at := time.Now().UTC().Truncate(time.Microsecond)
			// Leave room for the last scheduler tick even at a wall-clock boundary.
			if next := at.Truncate(period).Add(period); next.Sub(at) < 5*time.Second {
				at = next
			}
			cfg := cadenceTestConfig(t, db, at.Truncate(period), at.Add(period), 1, 1, period)
			_, err = db.ExecContext(ctx, `INSERT INTO accounts(id) VALUES(101),(102);
                INSERT INTO account_groups(account_id,group_id) VALUES(101,1),(102,1)`)
			require.NoError(t, err)
			newWorker := func(gateway *failoverProbeDBGateway) *ChannelMonitorV2ProbeWorker {
				runCtx, cancel := context.WithCancel(ctx)
				w := &ChannelMonitorV2ProbeWorker{
					db: db, repo: &manualProbeConfigStub{cfg: cfg}, settings: &monitorProbeRuntimeStub{enabled: true}, runCtx: runCtx, cancel: cancel,
					executor: &monitorProbeExecutor{
						groups: monitorProbeGroupReaderStub{group: &Group{ID: 1, Platform: PlatformOpenAI, Status: StatusActive}},
						sender: &monitorProbeGatewaySender{openai: gateway, concurrency: &monitorProbeAccountSlotStub{allowed: true}},
					},
				}
				t.Cleanup(w.Stop)
				return w
			}
			gateway := &failoverProbeDBGateway{accounts: []int64{101, 102}}
			lastID := tc.wantSent[len(tc.wantSent)-1]
			if lastID == 103 {
				_, err = db.ExecContext(ctx, `INSERT INTO accounts(id,extra) VALUES(103,'{"privacy_mode":"training_off"}');
					INSERT INTO account_groups(account_id,group_id) VALUES(103,1)`)
				require.NoError(t, err)
				gateway.accounts = append(gateway.accounts, 103)
			}
			if tc.wantStatus == "success" {
				gateway.successID = lastID
			}
			other := &failoverProbeDBGateway{accounts: gateway.accounts}
			worker, replica := newWorker(gateway), newWorker(other)
			manual := func(w *ChannelMonitorV2ProbeWorker, want string) {
				t.Helper()
				status, err := w.RunManualProbe(ctx, 1, 1, "admin:1", "same-click")
				require.NoError(t, err)
				require.Equal(t, want, status)
			}
			cadenceStamp := func() time.Time {
				t.Helper()
				var stamp time.Time
				require.NoError(t, db.QueryRowContext(ctx, "SELECT last_transport_at FROM channel_monitor_v2_probe_cadences").Scan(&stamp))
				return stamp
			}
			var job monitorProbeJob
			var firstSend time.Time
			gateway.onSend = func(id int64) {
				// On the wire, each account must own the same unfinished row.
				var owner int64
				require.NoError(t, db.QueryRowContext(ctx, `SELECT account_id FROM channel_monitor_v2_all_probe_attempts
                    WHERE status='running' AND reason='dispatching' AND finished_at IS NULL`).Scan(&owner))
				require.Equal(t, id, owner)
				if id == 101 && tc.source == "auto" {
					firstSend = cadenceStamp()
				}
				if tc.revoke != "" && (id == 101 && lastID != 102 || id == 102 && lastID == 102) {
					_, err := db.ExecContext(ctx, tc.revoke)
					require.NoError(t, err)
				}
				if id == 101 {
					return
				}
				// Interleave a second replica while B still owns the transport.
				if tc.source == "manual" {
					manual(replica, "running")
				} else {
					require.NoError(t, replica.executeProbe(ctx, job))
				}
				require.Empty(t, other.sent)
			}
			if tc.source == "manual" {
				// Keep a live round across UTC period boundaries.
				_, err = db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_display_rounds
                    (group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
                    VALUES (1,NOW()-interval '1 minute',NOW()+interval '4 minutes',1,20,1,0,0,'test')`)
				require.NoError(t, err)
				manual(worker, tc.wantStatus)
				manual(replica, tc.wantStatus)
			} else {
				jobs, err := worker.schedule(ctx, cfg, at)
				require.NoError(t, err)
				require.Len(t, jobs, 1)
				job = jobs[0]
				require.NoError(t, worker.executeProbe(ctx, job))
				require.Equal(t, firstSend, cadenceStamp(), "switching accounts must not consume another start")
				// Give a mistaken not_dispatched outcome enough time to enqueue ordinal 61.
				again, err := replica.schedule(ctx, cfg, job.roundEnd.Add(-time.Second))
				require.NoError(t, err)
				require.Empty(t, again)
			}
			require.Empty(t, other.sent)
			require.Equal(t, tc.wantSent, gateway.sent)
			var count int
			var source, status, reason string
			var accountID int64
			var finished bool
			require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) OVER (),source,status,reason,account_id,finished_at IS NOT NULL
                FROM channel_monitor_v2_all_probe_attempts`).Scan(&count, &source, &status, &reason, &accountID, &finished))
			require.Equal(t, 1, count)
			require.Equal(t, tc.source, source)
			require.Equal(t, tc.wantStatus, status, reason)
			require.NotEqual(t, "not_dispatched", reason)
			require.Equal(t, lastID, accountID)
			require.True(t, finished)
			// Public long windows use the hourly trigger, not the attempt list.
			var successes, failures int64
			require.NoError(t, db.QueryRowContext(ctx, `SELECT COALESCE(sum(successes),0),COALESCE(sum(failures),0)
				FROM channel_monitor_v2_probe_totals_1h WHERE group_id=1`).Scan(&successes, &failures))
			require.Equal(t, tc.wantStatus == "success", successes == 1)
			require.Equal(t, tc.wantStatus == "failure", failures == 1)
			require.LessOrEqual(t, successes+failures, int64(1))
			if tc.source == "auto" {
				var tokens int64
				var duration float64
				require.NoError(t, db.QueryRowContext(ctx, `SELECT COALESCE(output_tokens,0),COALESCE(duration_ms,0)
                    FROM channel_monitor_v2_probe_attempts`).Scan(&tokens, &duration))
				if tc.wantStatus == "success" {
					require.EqualValues(t, 1, tokens)
					require.EqualValues(t, 12, duration)
				} else {
					require.Zero(t, tokens)
					require.Zero(t, duration)
				}
			}
		})
	}
}
