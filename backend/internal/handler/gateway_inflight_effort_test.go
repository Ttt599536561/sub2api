package handler

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestInflightEffortWSKeepsConnectionPolicyWhileRefreshingRates(t *testing.T) {
	repo := newWSGroupPricingAPIKeyRepoStub(1)
	repo.group.MaxReasoningEffort = "high"
	repo.group.ReasoningEffortMappings = []service.ReasoningEffortMapping{{From: "low", To: "high"}}
	apiKeys := newWSGroupPricingAPIKeyService(repo)
	initial, err := apiKeys.GetByKeyForWSTurnBilling(t.Context(), wsGroupPricingKey)
	require.NoError(t, err)
	require.NoError(t, repo.adminUpdate(apiKeys, func(_ *service.APIKey, g *service.Group) {
		g.RateMultiplier = 2
		g.MaxReasoningEffort = "medium"
		g.ReasoningEffortMappings = nil
	}))
	turn := refreshOpenAIWSTurnBillingAPIKey(t.Context(), apiKeys, initial)
	require.Equal(t, 2., turn.Group.RateMultiplier)
	require.Equal(t, "high", turn.Group.MaxReasoningEffort)
	require.Equal(t, initial.Group.ReasoningEffortMappings, turn.Group.ReasoningEffortMappings)
}

func TestInflightEffortMatchesResponsesUsage(t *testing.T) {
	const model = "gpt-5.4"
	for _, tc := range []struct {
		name, body           string
		fast, filter, mapped bool
		want                 float64
	}{
		{name: "paid high", body: `{"model":"gpt-5.4","input":"hello","reasoning":{"effort":"high"}}`, fast: true, want: 6},
		{name: "filtered high", body: `{"model":"gpt-5.4","input":"hello","reasoning":{"effort":"high"}}`, fast: true, filter: true, want: 3},
		{name: "ordinary low", body: `{"model":"gpt-5.4","input":"hello","reasoning":{"effort":"low"}}`, want: 0.5},
		{name: "omitted", body: `{"model":"gpt-5.4","input":"hello"}`, fast: true, want: 2},
		{name: "mapped once", body: `{"model":"gpt-5.4","input":"hello","reasoning":{"effort":"low"}}`, fast: true, mapped: true, want: 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := &service.Group{ID: 42, Platform: service.PlatformOpenAI, Hydrated: true, Status: service.StatusActive, RateMultiplier: 1, AllowUserKeyFast: true,
				ModelPricing: []service.ChannelModelPricing{{Models: []string{model}, BillingMode: service.BillingModePerRequest, PerRequestPrice: new(1.), ReasoningEffortMultipliers: map[string]float64{"low": .5, "high": 3, "xhigh": 5}}}}
			if tc.mapped {
				group.ReasoningEffortMappings = []service.ReasoningEffortMapping{{From: "low", To: "high"}, {From: "high", To: "xhigh"}}
			}
			key := &service.APIKey{ID: 7, User: &service.User{ID: 51}, GroupID: &group.ID, Group: group, UserFastEnabled: tc.fast}
			cfg := &config.Config{RunMode: config.RunModeSimple}
			account := service.Account{ID: 17, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Credentials: map[string]any{"api_key": "test"}, Extra: map[string]any{"openai_responses_supported": true}}
			prices := service.NewBillingService(cfg, nil)
			upstream := &wsReplayFailoverUpstream{calls: map[int64]int{}, bodies: map[int64][][]byte{}}
			logs := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 1)}
			settings := service.NewSettingService(&contentModerationHandlerSettingRepo{}, cfg)
			ctx := service.ApplyAPIKeyFastModeToContext(context.WithValue(context.Background(), ctxkey.Group, group), key)
			if tc.filter {
				require.NoError(t, settings.SetOpenAIFastPolicySettings(ctx, &service.OpenAIFastPolicySettings{Rules: []service.OpenAIFastPolicyRule{{Scope: service.BetaPolicyScopeAll, Action: service.BetaPolicyActionFilter, ServiceTier: "priority"}}}))
			}
			gateway := service.NewOpenAIGatewayService(&openAIWSUsageHandlerAccountRepoStub{account: account}, logs, nil, nil, nil, nil, nil, cfg, nil, nil, prices, nil, nil, upstream, &service.DeferredService{}, nil, nil, service.NewModelPricingResolver(nil, prices), nil, nil, settings, nil)
			c := newInflightTestGinContext()
			c.Request = c.Request.WithContext(ctx)
			c.Request.URL.Path = "/v1/responses"
			c.Set("api_key", key)
			body, _, err := applyOpenAIReasoningEffortPolicyForRequest(c, key, []byte(tc.body))
			require.NoError(t, err)
			ctx = c.Request.Context()
			quoted, priced := gateway.EstimateInflightReservation(ctx, key, responsesInflightEstimate(model, body))
			require.True(t, priced)
			result, err := gateway.Forward(ctx, c, &account, body)
			require.NoError(t, err)
			require.Equal(t, tc.fast && !tc.filter, gjson.GetBytes(upstream.bodies[account.ID][0], "service_tier").String() == "priority")
			require.NoError(t, gateway.RecordUsage(ctx, &service.OpenAIRecordUsageInput{APIKey: key, User: key.User, Account: &account, Result: result}))
			select {
			case log := <-logs.created:
				require.Equal(t, tc.want, log.ActualCost)
				require.Equal(t, log.ActualCost, quoted, "reservation must match the final forwarded effort")
			case <-time.After(3 * time.Second):
				t.Fatal("missing usage log")
			}
		})
	}
}
