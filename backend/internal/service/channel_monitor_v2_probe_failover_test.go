package service

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type unitFailoverGateway struct {
	t              *testing.T
	steps          []string // account IDs start at 1, in selector priority order
	selected, sent []int64
	held           int64
}

func (g *unitFailoverGateway) selectMonitorProbeAccount(ctx context.Context, groupID *int64, platform, model string, excluded map[int64]struct{}) (*Account, error) {
	require.Zero(g.t, g.held, "release before reselecting")
	require.EqualValues(g.t, 42, *groupID)
	require.Equal(g.t, PlatformOpenAI, platform)
	require.Equal(g.t, "probe-model", model)
	for _, id := range g.selected {
		require.Contains(g.t, excluded, id)
	}
	for i, step := range g.steps {
		id := int64(i + 1)
		if _, skip := excluded[id]; skip {
			continue
		}
		if step == "selection timeout" {
			<-ctx.Done()
			return nil, ErrNoAvailableAccounts
		}
		g.selected = append(g.selected, id)
		group := *groupID
		if step == "outside" {
			group = 17
		}
		account := genericPoolTestAccount(id, platform, group, i, map[string]any{"api_key": "mock"}, nil)
		return &account, nil
	}
	return nil, ErrNoAvailableAccounts
}

func (g *unitFailoverGateway) AcquireAccountSlot(_ context.Context, id int64, _ int) (*AcquireResult, error) {
	require.Zero(g.t, g.held)
	if g.steps[id-1] == "busy" {
		return &AcquireResult{}, nil
	}
	g.held = id
	return &AcquireResult{Acquired: true, ReleaseFunc: func() {
		require.Equal(g.t, id, g.held)
		if g.steps[id-1] == "slow release" {
			time.Sleep(200 * time.Millisecond)
		}
		g.held = 0
	}}, nil
}

func (g *unitFailoverGateway) ForwardAsChatCompletions(ctx context.Context, c *gin.Context, a *Account, _ []byte, _, _ string) (*OpenAIForwardResult, error) {
	require.Equal(g.t, a.ID, g.held)
	require.Zero(g.t, MonitorProbeTransportDuration(ctx))
	step := g.steps[a.ID-1]
	if step == "credentials" {
		return nil, errors.New("missing credentials")
	}
	if err := MarkMonitorProbeDispatched(ctx); err != nil {
		return nil, err
	}
	g.sent = append(g.sent, a.ID)
	monitorProbeState(ctx).exchangeNanos.Store(int64(900 * time.Millisecond))
	switch step {
	case "timeout":
		<-ctx.Done()
		return nil, ctx.Err()
	case "connection":
		return nil, errors.New("connection reset")
	case "503":
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "unavailable"})
	case "incomplete":
		c.JSON(http.StatusOK, gin.H{"choices": []gin.H{{"message": gin.H{}, "finish_reason": nil}}})
	case "slow release":
		time.Sleep(monitorProbeAccountTimeout - 100*time.Millisecond)
		fallthrough
	case "ok":
		monitorProbeState(ctx).exchangeNanos.Store(int64(12 * time.Millisecond))
		c.JSON(http.StatusOK, gin.H{"choices": []gin.H{{"message": gin.H{"content": "OK"}, "finish_reason": "stop"}}})
		return &OpenAIForwardResult{Usage: OpenAIUsage{OutputTokens: 1}}, nil
	default:
		g.t.Fatalf("unexpected dispatch to %d (%s)", a.ID, step)
	}
	return &OpenAIForwardResult{Usage: OpenAIUsage{OutputTokens: 9}}, nil
}

func TestChannelMonitorV2ProbeFailover(t *testing.T) {
	for _, tc := range []struct {
		name   string
		steps  []string
		sent   []int64
		status string
	}{
		{"first success stops", []string{"ok", "ok"}, []int64{1}, "success"},
		{"successful reply before slow release", []string{"slow release", "ok"}, []int64{1}, "success"},
		{"selector timed out", []string{"503", "selection timeout"}, []int64{1}, "abandoned"},
		{"HTTP failure", []string{"503", "ok", "ok"}, []int64{1, 2}, "success"},
		{"connection failure", []string{"connection", "outside", "ok"}, []int64{1, 3}, "success"},
		{"timeout then incomplete", []string{"timeout", "incomplete", "ok"}, []int64{1, 2, 3}, "success"},
		{"missing credentials", []string{"credentials", "ok"}, []int64{2}, "success"},
		{"skip busy", []string{"busy", "ok"}, []int64{2}, "success"},
		{"all failed", []string{"503", "incomplete"}, []int64{1, 2}, "failure"},
		{"all busy", []string{"busy", "busy"}, nil, "abandoned"},
		{"unverified backup", []string{"503", "busy"}, []int64{1}, "abandoned"},
		{"backup failed preflight", []string{"503", "credentials"}, []int64{1}, "abandoned"},
		{"authorization lost", []string{"503", "revoked", "ok"}, []int64{1}, "abandoned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := &unitFailoverGateway{t: t, steps: tc.steps}
				e := monitorProbeExecutor{
					groups: monitorProbeGroupReaderStub{group: &Group{ID: 42, Platform: PlatformOpenAI, Status: StatusActive}},
					sender: &monitorProbeGatewaySender{openai: g, concurrency: g},
				}
				ctx, cancel := context.WithTimeout(t.Context(), monitorProbeTimeout)
				defer cancel()
				authorize := monitorProbeDispatchAuthorization(func(ctx context.Context, platform string) error {
					require.Equal(t, PlatformOpenAI, platform)
					require.Equal(t, g.held, ctx.Value(monitorProbeDispatchAccountKey{}))
					if g.steps[g.held-1] == "revoked" {
						return errMonitorProbeReleased
					}
					return nil
				})
				ctx = context.WithValue(ctx, monitorProbeDispatchAuthorizationKey{}, authorize)
				got := e.run(ctx, monitorProbeJob{groupID: 42, model: "probe-model"}, []string{PlatformOpenAI})
				require.NoError(t, ctx.Err(), "reserve time for the next account")
				require.Zero(t, g.held)
				require.Equal(t, tc.sent, g.sent)
				require.Equal(t, len(tc.sent) > 0, got.dispatched)
				require.Equal(t, tc.status, got.status, got.reason)
				if tc.status == "success" {
					require.Equal(t, tc.sent[len(tc.sent)-1], got.accountID)
					require.EqualValues(t, 1, *got.OutputTokens)
					require.EqualValues(t, 12, *got.DurationMs)
				} else {
					require.Nil(t, got.OutputTokens)
					require.Nil(t, got.DurationMs)
				}
			})
		})
	}
}

func TestChannelMonitorV2ProbeFailoverDeadline(t *testing.T) {
	for _, tc := range []struct {
		name  string
		round time.Duration
		want  []int64
	}{
		{"round closes during first call", time.Second, []int64{1}},
		{"total deadline during third call", time.Minute, []int64{1, 2, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := &unitFailoverGateway{t: t, steps: []string{"timeout", "timeout", "timeout", "ok"}}
				e := monitorProbeExecutor{
					groups: monitorProbeGroupReaderStub{group: &Group{ID: 42, Platform: PlatformOpenAI, Status: StatusActive}},
					sender: &monitorProbeGatewaySender{openai: g, concurrency: g},
				}
				start := time.Now()
				ctx, cancel := context.WithTimeout(t.Context(), monitorProbeTimeout)
				defer cancel()
				ctx = context.WithValue(ctx, monitorProbeDispatchDeadlineKey{}, start.Add(tc.round))
				got := e.run(ctx, monitorProbeJob{groupID: 42, model: "probe-model"}, []string{PlatformOpenAI})
				require.Equal(t, "abandoned", got.status)
				require.NotEqual(t, "not_dispatched", got.reason)
				require.True(t, got.dispatched)
				require.Equal(t, tc.want, g.sent)
				require.Zero(t, g.held)
				require.LessOrEqual(t, time.Since(start), monitorProbeTimeout)
			})
		})
	}
}

type unitFailoverRepo struct{ stubOpenAIAccountRepo }

func (r unitFailoverRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	if id == 2 {
		return nil, errors.New("backup lookup unavailable")
	}
	return r.stubOpenAIAccountRepo.GetByID(ctx, id)
}

type unitFailoverSelection struct {
	*unitFailoverGateway
	selector *OpenAIGatewayService
}

func (s *unitFailoverSelection) selectMonitorProbeAccount(ctx context.Context, groupID *int64, platform, model string, excluded map[int64]struct{}) (*Account, error) {
	return s.selector.selectMonitorProbeAccount(ctx, groupID, platform, model, excluded)
}

func TestChannelMonitorV2ProbeFailoverIncompleteLookup(t *testing.T) {
	a := genericPoolTestAccount(1, PlatformOpenAI, 42, 1, nil, nil)
	b := genericPoolTestAccount(2, PlatformOpenAI, 42, 2, nil, nil)
	cache := &openAISnapshotCacheStub{snapshotAccounts: []*Account{&a, &b}, accountsByID: map[int64]*Account{1: &a, 2: &b}}
	repo := unitFailoverRepo{stubOpenAIAccountRepo{accounts: []Account{a, b}}}
	g := &unitFailoverSelection{
		unitFailoverGateway: &unitFailoverGateway{t: t, steps: []string{"503", "ok"}},
		selector:            &OpenAIGatewayService{accountRepo: repo, schedulerSnapshot: &SchedulerSnapshotService{cache: cache, accountRepo: repo}},
	}
	e := monitorProbeExecutor{
		groups: monitorProbeGroupReaderStub{group: &Group{ID: 42, Platform: PlatformOpenAI, Status: StatusActive}},
		sender: &monitorProbeGatewaySender{openai: g, concurrency: g},
	}
	got := e.run(t.Context(), monitorProbeJob{groupID: 42, model: "gpt-4"}, []string{PlatformOpenAI})
	require.Equal(t, []int64{1}, g.sent)
	require.Equal(t, "abandoned", got.status)
	require.Equal(t, "failover_incomplete", got.reason)
}
