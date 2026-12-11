//go:build unit

package handler

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestDedicatedCompositeTextModelWhitelist(t *testing.T) {
	const gid = int64(41011)
	const public, target = "my-model", "vendor-text"
	for _, tc := range []struct {
		name, source, allowed string
		messages, wantAllowed bool
	}{
		{"chat_upstream_allowed", service.BillingModelSourceUpstream, target, false, true},
		{"chat_upstream_denied", service.BillingModelSourceUpstream, public, false, false},
		{"messages_requested_allowed", service.BillingModelSourceRequested, public, true, true},
		{"messages_requested_denied", service.BillingModelSourceRequested, "group-fallback", true, false},
		{"messages_channel_mapped_allowed", service.BillingModelSourceChannelMapped, "channel-input", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := service.Account{ID: 7701, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{gid},
				Credentials: map[string]any{"api_key": "unit", "model_mapping": map[string]any{public: target, "channel-input": target}},
				Extra:       map[string]any{"openai_responses_supported": true, "openai_passthrough": true, "openai_passthrough_model_filter": true},
			}
			rate := .25
			channel := service.Channel{ID: 7702, Status: service.StatusActive, GroupIDs: []int64{gid},
				RestrictModels: true, BillingModelSource: tc.source, ModelPricing: []service.ChannelModelPricing{
					{Platform: service.PlatformOpenAI, Models: []string{tc.allowed}, BillingMode: service.BillingModePerRequest, PerRequestPrice: &rate},
				}}
			if tc.messages {
				channel.ModelMapping = map[string]map[string]string{service.PlatformOpenAI: {public: "channel-input"}}
			}
			channels := service.NewChannelService(&openAIWSUsageHandlerChannelRepoStub{channels: []service.Channel{channel},
				groupPlatforms: map[int64]string{gid: service.PlatformComposite}}, nil, nil, nil, nil)
			up := &compositePoolFakeUpstream{respond: func(compositePoolUpstreamCall, int) *http.Response { return openAIResponsesSSEOKResponse(target) }}
			cfg := &config.Config{RunMode: config.RunModeSimple}
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			repo := &openAIWSUsageHandlerAccountRepoStub{account: account}
			pricing := service.NewBillingService(cfg, nil)
			gateway := service.NewOpenAIGatewayService(repo, &compositePoolUsageLogRepo{}, nil, nil, nil, nil, nil, cfg, nil, nil, pricing,
				nil, billing, up, service.NewDeferredService(nil, nil, 0), nil, nil, service.NewModelPricingResolver(channels, pricing), channels, nil, nil, nil)
			h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(&fakeConcurrencyCache{}), billing, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
			fixture := compositePoolMessagesHarness{group: &service.Group{ID: gid, Platform: service.PlatformComposite, Status: service.StatusActive, Hydrated: true, AllowMessagesDispatch: true,
				MessagesDispatchModelConfig: service.OpenAIMessagesDispatchModelConfig{ExactModelMappings: map[string]string{public: "group-fallback"}}}}
			path, body, handle := "/v1/chat/completions", poolChatCompletionsBody(), h.ChatCompletions
			platforms := []string{service.PlatformOpenAI, service.PlatformDeepseek}
			if tc.messages {
				path, body, handle = "/v1/messages", poolMessagesBody(), h.Messages
				platforms = nil
			}
			c, rec := fixture.newRequest(t, path, body, platforms...)
			if tc.messages {
				c.Request = c.Request.WithContext(service.WithCompositeRouteDecision(c.Request.Context(), service.CompositeRouteDecision{
					Matched: true, GroupID: gid, PublicModel: public, UpstreamModel: public, Endpoint: service.CompositeRouteEndpointMessages,
					Source: service.CompositeRouteSourceAccount, TargetPlatform: service.PlatformOpenAI, RequiredClaimStrength: service.CompositeClaimExplicit}))
			}
			handle(c)
			calls := up.snapshot()
			if !tc.wantAllowed {
				require.GreaterOrEqual(t, rec.Code, 400)
				require.Empty(t, calls)
				return
			}
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Len(t, calls, 1)
			require.Equal(t, target, gjson.GetBytes(calls[0].Body, "model").String())
		})
	}
}

func TestDedicatedCompositeMessagesStrictReservationUsesConvertedModel(t *testing.T) {
	const gid = int64(41011)
	const raw, base = "gpt-5.4-xhigh", "gpt-5.4"
	cfg := &config.Config{}
	cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, FailClosedOnUnpriced: true}
	cache := &ultrafastEndpointAdmissionCache{handlerInflightCache: newHandlerInflightCache(1)}
	billing := service.NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	account := &service.Account{ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		GroupIDs: []int64{gid}, Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"model_mapping": map[string]any{raw: "raw-target", base: "converted-target"}},
		Extra:       map[string]any{"openai_responses_supported": true, "openai_passthrough": true, "openai_passthrough_model_filter": true}}
	rawPrice, convertedPrice := .25, 2.0
	channel := service.Channel{ID: 1, Status: service.StatusActive, GroupIDs: []int64{gid}, BillingModelSource: service.BillingModelSourceUpstream,
		ModelPricing: []service.ChannelModelPricing{
			{Platform: service.PlatformOpenAI, Models: []string{"raw-target"}, BillingMode: service.BillingModePerRequest, PerRequestPrice: &rawPrice},
			{Platform: service.PlatformOpenAI, Models: []string{"converted-target"}, BillingMode: service.BillingModePerRequest, PerRequestPrice: &convertedPrice},
		}}
	channels := service.NewChannelService(&openAIWSUsageHandlerChannelRepoStub{channels: []service.Channel{channel}, groupPlatforms: map[int64]string{gid: service.PlatformComposite}}, nil, nil, nil, nil)
	pricing := service.NewBillingService(cfg, nil)
	snapshot := service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: []*service.Account{account}}, nil, nil, nil, cfg)
	gateway := service.NewOpenAIGatewayService(nil, nil, nil, nil, nil, nil, nil, cfg, snapshot, nil, pricing, nil, billing, nil, nil, nil, nil, service.NewModelPricingResolver(channels, pricing), channels, nil, nil, nil)
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(&fakeConcurrencyCache{}), billing, &service.APIKeyService{}, nil, nil, nil, nil, cfg)
	fixture := compositePoolMessagesHarness{group: &service.Group{ID: gid, Platform: service.PlatformComposite, RateMultiplier: 1, AllowMessagesDispatch: true, Status: service.StatusActive, Hydrated: true}}
	c, rec := fixture.newRequest(t, "/v1/messages", `{"model":"gpt-5.4-xhigh","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	c.Request = c.Request.WithContext(service.WithCompositeRouteDecision(c.Request.Context(), service.CompositeRouteDecision{
		Matched: true, GroupID: gid, PublicModel: raw, UpstreamModel: raw, TargetPlatform: service.PlatformOpenAI, Endpoint: service.CompositeRouteEndpointMessages, Source: service.CompositeRouteSourceAccount, RequiredClaimStrength: service.CompositeClaimExplicit}))
	h.Messages(c)
	require.Equal(t, convertedPrice, cache.estimated, rec.Body.String())
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
}
