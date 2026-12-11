//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCompositeMessagesAdmissionMatchesForwarder(t *testing.T) {
	const raw, base = "gpt-5.4-xhigh", "gpt-5.4"
	const rawTarget, convertedTarget = "vendor-raw", "vendor-normalized"
	const gid = int64(730)
	account := compositePoolTestAccount(1, PlatformOpenAI, gid, 0, map[string]any{raw: rawTarget, base: convertedTarget})
	account.Credentials["api_key"] = "unit"
	account.Extra = map[string]any{"openai_passthrough": true, "openai_passthrough_model_filter": true, "openai_responses_supported": true}
	group := &Group{ID: gid, Platform: PlatformComposite, RateMultiplier: 1, AllowMessagesDispatch: true}
	key := &APIKey{GroupID: &group.ID, Group: group, User: &User{ID: 1}}
	for _, tc := range []struct {
		name                     string
		rawPrice, convertedPrice float64
	}{
		{"conversion_costs_more", .25, 2},
		{"conversion_costs_less", 2, .25},
	} {
		t.Run(tc.name, func(t *testing.T) {
			passthroughPrice := 3.0
			ch := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{gid}, BillingModelSource: BillingModelSourceUpstream,
				ModelPricing: []ChannelModelPricing{
					{Platform: PlatformOpenAI, Models: []string{rawTarget}, BillingMode: BillingModePerRequest, PerRequestPrice: &tc.rawPrice},
					{Platform: PlatformOpenAI, Models: []string{convertedTarget}, BillingMode: BillingModePerRequest, PerRequestPrice: &tc.convertedPrice},
					{Platform: PlatformOpenAI, Models: []string{raw}, BillingMode: BillingModePerRequest, PerRequestPrice: &passthroughPrice},
				}}
			gateway := newInflightEstimateGateway(t, newTestChannelService(makeStandardRepo(ch, map[int64]string{gid: PlatformComposite})))
			attachInflightSnapshot(gateway, &inflightSnapshotCacheStub{byBucket: map[string][]Account{inflightBucketKey(gid, PlatformOpenAI): {account}}})
			openai := &OpenAIGatewayService{cfg: gateway.cfg, billingService: gateway.billingService, channelService: gateway.channelService, resolver: gateway.resolver, schedulerSnapshot: gateway.schedulerSnapshot}
			decision := CompositeRouteDecision{Matched: true, GroupID: gid, PublicModel: raw, UpstreamModel: raw, TargetPlatform: PlatformOpenAI, Endpoint: CompositeRouteEndpointResponses, Source: CompositeRouteSourceAccount, RequiredClaimStrength: CompositeClaimExplicit}
			req := InflightEstimateRequest{Model: raw, MaxTokens: 16}
			amount, ok := openai.EstimateInflightReservation(WithCompositeRouteDecision(t.Context(), decision), key, req)
			require.True(t, ok)
			require.Equal(t, passthroughPrice, amount, "Responses HTTP passthrough preserves the public model")
			decision.Endpoint = CompositeRouteEndpointMessages
			for _, route := range []string{"dedicated", "delegated"} {
				t.Run(route, func(t *testing.T) {
					d := decision
					if route == "delegated" {
						d.Source, d.TargetPlatform = CompositeRouteSourceAccountPool, ""
						d.CandidatePlatforms = []string{PlatformOpenAI, PlatformAnthropic}
					}
					ctx := WithCompositeRouteDecision(t.Context(), d)
					fallback := group.MessagesDispatchModelForRoute(ctx, raw)
					estimate := gateway.EstimateInflightReservation
					if route == "dedicated" {
						ctx = WithOpenAIMessagesModelRouting(ctx, raw, fallback)
						estimate = openai.EstimateInflightReservation
					}
					upstream := &httpUpstreamRecorder{resp: openAICompatSSECompletedResponse("resp_messages", convertedTarget)}
					fwd := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
					body := []byte(`{"model":"gpt-5.4-xhigh","messages":[{"role":"user","content":"hi"}],"max_tokens":16}`)
					result, err := fwd.ForwardAsAnthropic(ctx, adaptiveProtocolTestContext("/v1/messages", body), &account, body, "", fallback)
					require.NoError(t, err)
					require.Equal(t, convertedTarget, result.BillingModel)
					require.Equal(t, convertedTarget, gjson.GetBytes(upstream.lastBody, "model").String())
					quote, complete := estimate(ctx, key, req)
					require.True(t, complete)
					require.Equal(t, tc.convertedPrice, quote)

					balance := newInflightSvc(t, newMemInflightCache(1.5), 60)
					existing, err := balance.ReserveInflight(ctx, key.User, group, nil, .5)
					require.NoError(t, err)
					defer existing.HandlerDone()
					hold, balanceErr := balance.ReserveInflight(ctx, key.User, group, nil, quote)
					defer hold.HandlerDone()

					supplement, _, sub := supplementInflightFixture()
					sub.SupplementGrantedUSD = 1
					hold, supplementErr := supplement.ReserveInflight(ctx, key.User, sub.Group, sub, quote)
					defer hold.HandlerDone()
					if tc.convertedPrice > 1 {
						require.ErrorIs(t, balanceErr, ErrInsufficientBalance)
						require.ErrorIs(t, supplementErr, ErrMonthlyLimitExceeded)
					} else {
						require.NoError(t, balanceErr)
						require.NoError(t, supplementErr)
						require.NotEmpty(t, hold.SupplementHoldID())
					}
				})
			}
		})
	}
}

func TestCompositeMessagesAttemptWhitelistUsesConvertedModel(t *testing.T) {
	gid := int64(730)
	const raw, base = "gpt-5.4-xhigh", "gpt-5.4"
	a := compositePoolTestAccount(1, PlatformOpenAI, gid, 0, map[string]any{raw: "raw-target", base: "converted-target"})
	a.Extra = map[string]any{"openai_passthrough": true, "openai_responses_supported": true}
	ctx := WithCompositeRouteDecision(t.Context(), CompositeRouteDecision{Matched: true, GroupID: gid, PublicModel: raw, Endpoint: CompositeRouteEndpointMessages, Source: CompositeRouteSourceAccountPool, CandidatePlatforms: []string{PlatformOpenAI, PlatformDeepseek}})
	ctx = WithOpenAIMessagesModelRouting(ctx, raw, "")
	for _, allowed := range []string{"converted-target", "raw-target"} {
		ch := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{gid}, RestrictModels: true, BillingModelSource: BillingModelSourceUpstream,
			ModelPricing: []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{allowed}}}}
		svc := newPoolAttemptOpenAIGateway(newTestChannelService(makeStandardRepo(ch, map[int64]string{gid: PlatformComposite})))
		platformDenied, denied := svc.CompositePoolAttemptChannelRestriction(WithResolvedTargetPlatform(ctx, a.Platform), &gid, &a, raw, false)
		require.False(t, platformDenied)
		require.Equal(t, allowed != "converted-target", denied, allowed)
	}
}

func TestCompositeMessagesSelectorMapsChannelBeforeDispatchFallback(t *testing.T) {
	const public, fallback, target = "claude-opus", "group-fallback", "account-target"
	gid := int64(733)
	a := compositePoolTestAccount(1, PlatformOpenAI, gid, 0, map[string]any{public: "wrong-account-target", "gpt-5.4": target})
	a.Extra = map[string]any{"openai_passthrough": true, "openai_responses_supported": true}
	group := &Group{ID: gid, Platform: PlatformComposite, MessagesDispatchModelConfig: OpenAIMessagesDispatchModelConfig{ExactModelMappings: map[string]string{public: fallback}}}
	ctx := WithCompositeRouteDecision(t.Context(), CompositeRouteDecision{Matched: true, GroupID: gid, PublicModel: public, Endpoint: CompositeRouteEndpointMessages, Source: CompositeRouteSourceAccountPool, CandidatePlatforms: []string{PlatformOpenAI}})
	ctx = WithOpenAIMessagesModelRouting(ctx, public, fallback)
	for _, allowed := range []string{target, "wrong-account-target", fallback} {
		ch := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{gid}, RestrictModels: true, BillingModelSource: BillingModelSourceUpstream,
			ModelMapping: map[string]map[string]string{PlatformOpenAI: {public: "gpt-5.4-xhigh"}},
			ModelPricing: []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{allowed}}}}
		svc := newPoolAttemptOpenAIGateway(newTestChannelService(makeStandardRepo(ch, map[int64]string{gid: PlatformComposite})))
		// With a group fallback the handler passes it to the dedicated scheduler.
		wantDenied := allowed != target
		require.Equal(t, wantDenied, svc.isUpstreamModelRestrictedByChannel(ctx, gid, &a, fallback, false), "selector: %s", allowed)
		platformDenied, denied := svc.CompositePoolAttemptChannelRestrictionForEndpoint(WithResolvedTargetPlatform(ctx, a.Platform), &gid, &a, public, false, "", group)
		require.False(t, platformDenied)
		require.Equal(t, wantDenied, denied, "attempt: %s", allowed)
	}
}

func TestCompositeOpenAIChatAdmissionRespectsForwardedModel(t *testing.T) {
	const gid = int64(729)
	const public, wire = "shared-model", "vendor-model"
	group := &Group{ID: gid, Platform: PlatformComposite, RateMultiplier: 1}
	account := compositePoolTestAccount(1, PlatformOpenAI, gid, 0, map[string]any{public: wire})
	account.Credentials["api_key"] = "unit"
	account.Extra = map[string]any{"openai_passthrough": true, "openai_passthrough_model_filter": true, "openai_responses_supported": true}
	for _, allowed := range []string{wire, public} {
		t.Run(allowed, func(t *testing.T) {
			rate := .25
			ch := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{gid}, RestrictModels: true, BillingModelSource: BillingModelSourceUpstream,
				ModelPricing: []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{allowed}, BillingMode: BillingModePerRequest, PerRequestPrice: &rate}}}
			gateway := newInflightEstimateGateway(t, newTestChannelService(makeStandardRepo(ch, map[int64]string{gid: PlatformComposite})))
			attachInflightSnapshot(gateway, &inflightSnapshotCacheStub{byBucket: map[string][]Account{inflightBucketKey(gid, PlatformOpenAI): {account}}})
			svc := &OpenAIGatewayService{cfg: gateway.cfg, billingService: gateway.billingService, channelService: gateway.channelService, resolver: gateway.resolver, schedulerSnapshot: gateway.schedulerSnapshot}
			ctx := WithCompositeRouteDecision(t.Context(), CompositeRouteDecision{Matched: true, GroupID: gid, PublicModel: public, Endpoint: CompositeRouteEndpointChatCompletions, Source: CompositeRouteSourceAccountPool, RequiredClaimStrength: CompositeClaimExplicit, CandidatePlatforms: []string{PlatformOpenAI, PlatformDeepseek}})
			ctx = WithOpenAINativeModelMapping(ctx)
			denied := allowed != wire
			require.Equal(t, denied, svc.isUpstreamModelRestrictedByChannel(ctx, gid, &account, public, false), "selector")
			quote, complete := svc.EstimateInflightReservation(ctx, &APIKey{GroupID: &group.ID, Group: group, User: &User{ID: 1}}, InflightEstimateRequest{Model: public, MaxTokens: 16})
			require.Equal(t, !denied, complete, "reservation")
			platformDenied, accountDenied := svc.CompositePoolAttemptChannelRestriction(WithResolvedTargetPlatform(ctx, account.Platform), &group.ID, &account, public, false)
			require.False(t, platformDenied)
			require.Equal(t, denied, accountDenied, "per-account check")
			if denied {
				require.Zero(t, quote)
				return
			}
			require.Equal(t, rate, quote)
			upstream := &httpUpstreamRecorder{resp: openAICompatSSECompletedResponse("resp_chat", wire)}
			fwd := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			body := []byte(`{"model":"shared-model","messages":[{"role":"user","content":"hi"}]}`)
			result, err := fwd.ForwardAsChatCompletions(ctx, adaptiveProtocolTestContext("/v1/chat/completions", body), &account, body, "", "")
			require.NoError(t, err)
			require.Equal(t, wire, result.BillingModel)
			require.Equal(t, wire, gjson.GetBytes(upstream.lastBody, "model").String())
		})
	}
}
