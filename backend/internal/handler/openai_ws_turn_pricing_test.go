package handler

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIWSTurnPricingReservationAndUsageShareSnapshot(t *testing.T) {
	billing, _, key, sub := wsTurnSupplementFixture(t)
	group := key.Group
	group.Hydrated, group.AllowUserKeyFast, key.UserFastEnabled = true, true, true
	group.Platform, group.RateMultiplier = service.PlatformOpenAI, 1
	group.PeakRateEnabled, group.PeakRateMultiplier = true, 3
	group.PeakStart, group.PeakEnd = "09:00", "21:00"
	const model = "gpt-5.4"
	price := 1.
	group.ModelPricing = []service.ChannelModelPricing{{Models: []string{model}, BillingMode: service.BillingModePerRequest, PerRequestPrice: &price}}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.IngressModeDefault = service.OpenAIWSIngressModeCtxPool
	account := service.Account{ID: 17, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Credentials: map[string]any{"api_key": "test"}, Extra: map[string]any{"openai_responses_supported": true}}
	accounts := &openAIWSUsageHandlerAccountRepoStub{account: account}
	prices := service.NewBillingService(cfg, nil)
	upstream := &wsReplayFailoverUpstream{calls: map[int64]int{}, bodies: map[int64][][]byte{}}
	logs := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 2)}
	settings := service.NewSettingService(&contentModerationHandlerSettingRepo{}, cfg)
	gateway := service.NewOpenAIGatewayService(accounts, logs, nil, nil, nil, nil, nil, cfg, nil, nil, prices, nil, billing, upstream, &service.DeferredService{}, nil, nil, service.NewModelPricingResolver(nil, prices), nil, nil, settings, nil)
	ctx := service.ApplyAPIKeyFastModeToContext(context.WithValue(context.Background(), ctxkey.Group, group), key)
	beforePeak := time.Date(2026, 12, 12, 8, 59, 0, 0, timezone.Location())
	afterPeak := beforePeak.Add(2 * time.Minute)
	session := gateway.WithOpenAITurnPricingContextAt(ctx, key.GroupID, beforePeak)

	var turns openAIWSTurnBillings
	var reservations openAIWSTurnReservations
	defer reservations.releaseAll()
	payload := []byte(`{"type":"response.create","model":"gpt-5.4","max_output_tokens":2}`)
	for i, at := range []time.Time{beforePeak, afterPeak} {
		turn := i + 1
		state, err := turns.begin(session, gateway, nil, turn, key, &account, at)
		require.NoError(t, err)
		require.NoError(t, reservations.reserve(state.ctx, turn, billing, gateway, state.key, sub, model, payload))
	}
	// Keep both holds pending to exercise the next turn arriving before the
	// previous turn's usage callback. Billing reads this same per-turn context.
	for i, want := range []float64{2, 6} {
		turn := i + 1
		reservationCtx, done := reservations.take(turn, context.Background())
		hold := service.InflightReservationFromContext(reservationCtx)
		require.NotNil(t, hold)
		require.Equal(t, want, hold.Amount())
		usageState := turns.get(turn)
		usageAt := service.RequestPricingAtFromContext(usageState.ctx)
		require.Equal(t, service.RequestPricingAtFromContext(reservationCtx), usageAt)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/v1/responses", nil).WithContext(usageState.ctx)
		c.Set("api_key", key)
		result, err := gateway.Forward(usageState.ctx, c, &account, []byte(`{"model":"gpt-5.4","input":"hello"}`))
		require.NoError(t, err)
		require.Equal(t, "priority", gjson.GetBytes(upstream.bodies[account.ID][i], "service_tier").String())
		require.NoError(t, gateway.RecordUsage(reservationCtx, &service.OpenAIRecordUsageInput{APIKey: usageState.key, User: key.User, Account: &account, Subscription: sub, Result: result, PricingAt: usageAt}))
		select {
		case log := <-logs.created:
			require.Equal(t, want, log.ActualCost)
		case <-time.After(3 * time.Second):
			t.Fatal("missing turn usage")
		}
		done()
	}
	_, err := turns.begin(session, gateway, nil, 3, key, &account, afterPeak)
	require.NoError(t, err)
	require.Nil(t, turns.get(1).key)
	require.Same(t, key, turns.get(2).key)
}

func TestOpenAIWSTurnFirstFrameRechecksProfitAfterPeak(t *testing.T) {
	gateway := &service.OpenAIGatewayService{}
	group := &service.Group{
		ID: 17, Platform: service.PlatformOpenAI, Status: service.StatusActive, Hydrated: true,
		SubscriptionType: service.SubscriptionTypeSubscription, RateMultiplier: 1, ProfitControlEnabled: true,
		PeakRateEnabled: true, PeakStart: "09:00", PeakEnd: "21:00", PeakRateMultiplier: 3,
	}
	key := &service.APIKey{GroupID: &group.ID, Group: group}
	account := &service.Account{ID: 18, Platform: service.PlatformOpenAI, RateMultiplier: new(2.0)}
	peak := time.Date(2026, 12, 12, 20, 59, 0, 0, timezone.Location())
	ctx := context.WithValue(context.Background(), ctxkey.Group, group)
	session := gateway.WithOpenAITurnPricingContextAt(ctx, key.GroupID, peak)
	_, vetoed, _ := gateway.ProfitControlVetoLatest(session, account)
	require.False(t, vetoed)
	var turns openAIWSTurnBillings
	_, err := turns.begin(session, gateway, nil, 1, key, account, peak.Add(2*time.Minute))
	var closeErr *service.OpenAIWSClientCloseError
	require.ErrorAs(t, err, &closeErr)
	require.Equal(t, coderws.StatusTryAgainLater, closeErr.StatusCode())
	require.Nil(t, turns.get(1).key)
}
