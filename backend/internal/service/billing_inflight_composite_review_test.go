//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestInflightCompositePoolRequiresPricingForEveryEligiblePlatform(t *testing.T) {
	const model = "shared-alias"
	groupID := int64(707)
	zero, paid := 0.0, 0.75
	channel := Channel{
		ID: 1, Status: StatusActive, GroupIDs: []int64{groupID}, BillingModelSource: BillingModelSourceRequested,
		ModelPricing: []ChannelModelPricing{
			{Platform: PlatformAnthropic, Models: []string{model}, BillingMode: BillingModePerRequest, PerRequestPrice: &zero},
			{Platform: PlatformOpenAI, Models: []string{model}, BillingMode: BillingModePerRequest, PerRequestPrice: &paid},
			{Platform: PlatformGemini, Models: []string{model}, BillingMode: BillingModePerRequest, PerRequestPrice: &zero},
		},
	}
	gateway := newInflightEstimateGateway(t, newTestChannelService(makeStandardRepo(channel, map[int64]string{groupID: PlatformComposite})))
	key := &APIKey{GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformComposite, RateMultiplier: 1}, User: &User{ID: 1}}
	req := InflightEstimateRequest{Model: model, MaxTokens: 100}
	for _, tc := range []struct {
		name               string
		candidates, denied []string
		wantCost           float64
		wantPriced         bool
	}{
		{"all free", []string{PlatformAnthropic, PlatformGemini}, nil, 0, true},
		{"free and paid", []string{PlatformAnthropic, PlatformOpenAI}, nil, paid, true},
		{"free and unknown", []string{PlatformAnthropic, PlatformDeepseek}, nil, 0, false},
		{"paid and unknown retains known estimate", []string{PlatformOpenAI, PlatformDeepseek}, nil, paid, false},
		{"denied unknown", []string{PlatformAnthropic, PlatformDeepseek}, []string{PlatformDeepseek}, 0, true},
		{"all denied", []string{PlatformAnthropic}, []string{PlatformAnthropic}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := WithCompositeCandidatePlatforms(context.Background(), tc.candidates)
			ctx = WithCompositePoolDeniedPlatforms(ctx, tc.denied)
			cost, priced := gateway.EstimateInflightReservation(ctx, key, req)
			require.Equal(t, tc.wantPriced, priced)
			require.InDelta(t, tc.wantCost, cost, 1e-12)
		})
	}
}

func TestInflightCompositePoolQuotesOnlyReachableAccountRoutes(t *testing.T) {
	const public = "shared-alias"
	const gid = int64(707)
	paid, free := 0.75, 0.0
	price := func(platform, model string, amount *float64) ChannelModelPricing {
		return ChannelModelPricing{Platform: platform, Models: []string{model}, BillingMode: BillingModePerRequest, PerRequestPrice: amount}
	}
	for _, tc := range []struct {
		name       string
		source     string
		restricted bool
		cards      []ChannelModelPricing
		want       float64
		complete   bool
	}{
		{"account target before alias fallback", BillingModelSourceUpstream, false, []ChannelModelPricing{price(PlatformOpenAI, "private-model-a", &free), price(PlatformOpenAI, "private-model-b", &free), price(PlatformOpenAI, public, &paid), price(PlatformDeepseek, "private-model-c", &free)}, 0, true},
		{"unpriced sibling", BillingModelSourceUpstream, false, []ChannelModelPricing{price(PlatformOpenAI, "private-model-a", &paid), price(PlatformDeepseek, "private-model-c", &free)}, paid, false},
		{"forbidden provider", BillingModelSourceRequested, true, []ChannelModelPricing{price(PlatformOpenAI, public, &paid)}, paid, true},
		{"forbidden account target", BillingModelSourceUpstream, true, []ChannelModelPricing{price(PlatformOpenAI, "private-model-a", &paid), price(PlatformDeepseek, "private-model-c", &free)}, paid, true},
		{"shared explicit free alias", BillingModelSourceRequested, false, []ChannelModelPricing{price(PlatformOpenAI, public, &free), price(PlatformDeepseek, public, &free), price(PlatformOpenAI, "private-model-a", &paid)}, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			channel := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{gid}, RestrictModels: tc.restricted, BillingModelSource: tc.source, ModelPricing: tc.cards}
			svc := newInflightEstimateGateway(t, newTestChannelService(makeStandardRepo(channel, map[int64]string{gid: PlatformComposite})))
			a := compositePoolTestAccount(1, PlatformOpenAI, gid, 0, map[string]any{public: "private-model-a"})
			b := compositePoolTestAccount(2, PlatformOpenAI, gid, 1, map[string]any{public: "private-model-b"})
			c := compositePoolTestAccount(3, PlatformDeepseek, gid, 2, map[string]any{public: "private-model-c"})
			attachInflightSnapshot(svc, &inflightSnapshotCacheStub{byBucket: map[string][]Account{
				inflightBucketKey(gid, a.Platform): {a, b}, inflightBucketKey(gid, c.Platform): {c},
			}})
			ownership := GatewayService{accountRepo: &compositeOwnershipAccountRepo{accounts: []Account{a, b, c}}}
			r := NewCompositeRouteResolver(nil)
			r.SetModelOwnershipResolver(ownership.resolveCompositeModelOwnership)
			decision, err := r.Resolve(t.Context(), gid, public, CompositeRouteEndpointResponses)
			require.NoError(t, err)
			require.ElementsMatch(t, []string{PlatformOpenAI, PlatformDeepseek}, decision.CandidatePlatforms)
			ctx := WithCompositeRouteDecision(t.Context(), decision)
			group := &Group{ID: gid, Platform: PlatformComposite, RateMultiplier: 1}
			key := &APIKey{GroupID: &group.ID, Group: group, User: &User{ID: 1}}
			openai := &OpenAIGatewayService{cfg: svc.cfg, billingService: svc.billingService, channelService: svc.channelService, resolver: svc.resolver, schedulerSnapshot: svc.schedulerSnapshot}
			for _, estimate := range []inflightEstimateDeps{svc.inflightEstimateDeps(), openai.inflightEstimateDeps()} {
				amount, complete := estimate.estimate(ctx, key, InflightEstimateRequest{Model: public, MaxTokens: 100})
				require.Equal(t, tc.complete, complete)
				require.InDelta(t, tc.want, amount, 1e-12)
			}
		})
	}
}

func TestInflightSingleOwnerChecksEachAccountPrice(t *testing.T) {
	const public = "shared-alias"
	const gid = int64(707)
	price := 0.75
	channel := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{gid}, BillingModelSource: BillingModelSourceUpstream, ModelPricing: []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{"target-a"}, BillingMode: BillingModePerRequest, PerRequestPrice: &price}}}
	svc := newInflightEstimateGateway(t, newTestChannelService(makeStandardRepo(channel, map[int64]string{gid: PlatformComposite})))
	a := compositePoolTestAccount(1, PlatformOpenAI, gid, 0, map[string]any{public: "target-a"})
	b := compositePoolTestAccount(2, PlatformOpenAI, gid, 1, map[string]any{public: "target-b"})
	ownership := GatewayService{accountRepo: &compositeOwnershipAccountRepo{accounts: []Account{a, b}}}
	r := NewCompositeRouteResolver(nil)
	r.SetModelOwnershipResolver(ownership.resolveCompositeModelOwnership)
	decision, err := r.Resolve(t.Context(), gid, public, CompositeRouteEndpointResponses)
	require.NoError(t, err)
	require.Equal(t, CompositeRouteSourceAccount, decision.Source)
	require.Empty(t, decision.CandidatePlatforms)
	ctx := WithCompositeRouteDecision(t.Context(), decision)
	group := &Group{ID: gid, Platform: PlatformComposite, RateMultiplier: 1}
	key := &APIKey{GroupID: &group.ID, Group: group, User: &User{ID: 1}}
	req := InflightEstimateRequest{Model: public, MaxTokens: 100}
	got, ok := svc.EstimateInflightReservation(ctx, key, req)
	require.False(t, ok, "without an account snapshot an account-specific price is unknown")
	require.Zero(t, got)
	attachInflightSnapshot(svc, &inflightSnapshotCacheStub{byBucket: map[string][]Account{inflightBucketKey(gid, a.Platform): {a, b}}})
	got, ok = svc.EstimateInflightReservation(ctx, key, req)
	require.False(t, ok)
	require.InDelta(t, price, got, 1e-12)
}

func TestInflightExplicitRouteChecksEveryAccountAfterChannelMapping(t *testing.T) {
	const gid = int64(708)
	paid := 0.75
	channel := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{gid}, BillingModelSource: BillingModelSourceUpstream, ModelMapping: map[string]map[string]string{PlatformOpenAI: {"route-input": "channel-target"}}, ModelPricing: []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{"account-a"}, BillingMode: BillingModePerRequest, PerRequestPrice: &paid}}}
	svc := newInflightEstimateGateway(t, newTestChannelService(makeStandardRepo(channel, map[int64]string{gid: PlatformComposite})))
	a := compositePoolTestAccount(1, PlatformOpenAI, gid, 0, map[string]any{"route-input": "account-a", "channel-target": "account-a"})
	b := compositePoolTestAccount(2, PlatformOpenAI, gid, 1, map[string]any{"route-input": "account-b", "channel-target": "account-b"})
	snap := &inflightSnapshotCacheStub{byBucket: map[string][]Account{inflightBucketKey(gid, PlatformOpenAI): {a, b}}}
	attachInflightSnapshot(svc, snap)
	ctx := WithCompositeRouteDecision(t.Context(), CompositeRouteDecision{Matched: true, GroupID: gid, Source: CompositeRouteSourceExplicit, TargetPlatform: PlatformOpenAI, PublicModel: "public-rule", UpstreamModel: "route-input"})
	group := &Group{ID: gid, Platform: PlatformComposite, RateMultiplier: 1}
	key := &APIKey{GroupID: &group.ID, Group: group, User: &User{ID: 1}}
	openai := &OpenAIGatewayService{cfg: svc.cfg, billingService: svc.billingService, channelService: svc.channelService, resolver: svc.resolver, schedulerSnapshot: svc.schedulerSnapshot}
	for _, unrelated := range []bool{false, true} {
		if unrelated {
			b.Credentials = map[string]any{"model_mapping": map[string]any{"unrelated": "account-b"}}
			snap.set(gid, PlatformOpenAI, []Account{a, b})
		}
		for _, estimate := range []inflightEstimateDeps{svc.inflightEstimateDeps(), openai.inflightEstimateDeps()} {
			for _, model := range []string{"public-rule", "route-input"} {
				got, ok := estimate.estimate(ctx, key, InflightEstimateRequest{Model: model, MaxTokens: 100})
				require.InDelta(t, paid, got, 1e-12)
				require.Equal(t, unrelated, ok, "only accounts selectable for this rule need quotes")
			}
		}
	}
}

func TestInflightExplicitNativeRouteKeepsConfiguredPublicPrice(t *testing.T) {
	const gid = int64(711)
	free, paid := 0.0, 0.75
	channel := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{gid}, BillingModelSource: BillingModelSourceChannelMapped, ModelPricing: []ChannelModelPricing{
		{Platform: PlatformAnthropic, Models: []string{"public-rule"}, BillingMode: BillingModePerRequest, PerRequestPrice: &free},
		{Platform: PlatformAnthropic, Models: []string{"native-target"}, BillingMode: BillingModePerRequest, PerRequestPrice: &paid},
	}}
	svc := newInflightEstimateGateway(t, newTestChannelService(makeStandardRepo(channel, map[int64]string{gid: PlatformComposite})))
	account := compositePoolTestAccount(4, PlatformAnthropic, gid, 0, map[string]any{"routed-input": "native-target"})
	attachInflightSnapshot(svc, &inflightSnapshotCacheStub{byBucket: map[string][]Account{inflightBucketKey(gid, PlatformAnthropic): {account}}})
	ctx := WithCompositeRouteDecision(t.Context(), CompositeRouteDecision{Matched: true, GroupID: gid, Source: CompositeRouteSourceExplicit, Endpoint: CompositeRouteEndpointMessages, TargetPlatform: PlatformAnthropic, PublicModel: "public-rule", UpstreamModel: "routed-input"})
	group := &Group{ID: gid, Platform: PlatformComposite, RateMultiplier: 1}
	key := &APIKey{GroupID: &group.ID, Group: group, User: &User{ID: 1}}
	mapping := svc.channelService.ResolveChannelMapping(ctx, gid, "routed-input")
	require.False(t, mapping.Mapped)
	require.Equal(t, "public-rule", svc.recordUsageBillingModel(ctx, key, &account, &ForwardResult{Model: "routed-input", UpstreamModel: "native-target"}, mapping.ToUsageFields("public-rule", "native-target")))
	got, ok := svc.EstimateInflightReservation(ctx, key, InflightEstimateRequest{Model: "routed-input", MaxTokens: 100})
	require.True(t, ok)
	require.Zero(t, got)
}

func TestReviewInflightCompositeRouteUsesConcreteModel(t *testing.T) {
	groupID := int64(703)
	apiKey := &APIKey{User: &User{ID: 7}, GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformComposite, RateMultiplier: 1}}
	gateway := newInflightEstimateGateway(t, nil)
	account := compositePoolTestAccount(6, PlatformOpenAI, groupID, 0, nil)
	attachInflightSnapshot(gateway, &inflightSnapshotCacheStub{byBucket: map[string][]Account{inflightBucketKey(groupID, PlatformOpenAI): {account}}})
	openai := &OpenAIGatewayService{cfg: gateway.cfg, billingService: gateway.billingService, resolver: gateway.resolver, schedulerSnapshot: gateway.schedulerSnapshot}
	ctx := WithCompositeRouteDecision(context.Background(), CompositeRouteDecision{
		Matched: true, GroupID: groupID, PublicModel: "public-alias", TargetPlatform: PlatformOpenAI, UpstreamModel: "gpt-5.4", Source: CompositeRouteSourceExplicit,
	})
	req := InflightEstimateRequest{Model: "public-alias", BodyBytes: 4000, MaxTokens: 1000}
	direct := req
	direct.Model = "gpt-5.4"
	expected, priced := gateway.EstimateInflightReservation(ctx, apiKey, direct)
	require.True(t, priced)
	require.Positive(t, expected)
	for name, estimate := range map[string]func(context.Context, *APIKey, InflightEstimateRequest) (float64, bool){
		"gateway": gateway.EstimateInflightReservation,
		"openai":  openai.EstimateInflightReservation,
	} {
		t.Run(name, func(t *testing.T) {
			got, ok := estimate(ctx, apiKey, req)
			require.True(t, ok, "a resolved, billable composite alias must not bypass reservations or fail closed as unpriced")
			require.InDelta(t, expected, got, 1e-12)
		})
	}
}

func TestReviewInflightCompositeRouteUsesChannelMapping(t *testing.T) {
	groupID := int64(704)
	cs := newTestChannelService(makeStandardRepo(Channel{
		ID: 1, Status: StatusActive, GroupIDs: []int64{groupID},
		ModelMapping: map[string]map[string]string{"openai": {"route-target": "gpt-5.4"}},
	}, map[int64]string{groupID: PlatformComposite}))
	gateway := newInflightEstimateGateway(t, cs)
	apiKey := &APIKey{User: &User{ID: 7}, GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformComposite, RateMultiplier: 1}}
	ctx := WithCompositeRouteDecision(context.Background(), CompositeRouteDecision{
		Matched: true, GroupID: groupID, PublicModel: "public-alias", TargetPlatform: PlatformOpenAI, UpstreamModel: "route-target", Source: CompositeRouteSourceExplicit,
	})
	req := InflightEstimateRequest{Model: "public-alias", BodyBytes: 4000, MaxTokens: 1000}
	known, complete := gateway.EstimateInflightReservation(ctx, apiKey, req)
	require.Positive(t, known)
	require.False(t, complete, "a known catalog model cannot determine the price of an unenumerated account mapping")
	account := compositePoolTestAccount(6, PlatformOpenAI, groupID, 0, nil)
	attachInflightSnapshot(gateway, &inflightSnapshotCacheStub{byBucket: map[string][]Account{inflightBucketKey(groupID, PlatformOpenAI): {account}}})
	got, ok := gateway.EstimateInflightReservation(ctx, apiKey, req)
	require.True(t, ok)
	req.Model = "gpt-5.4"
	expected, priced := gateway.EstimateInflightReservation(context.Background(), apiKey, req)
	require.True(t, priced)
	require.InDelta(t, expected, got, 1e-12)
}

func TestReviewInflightOpenAICompositeMappingUsesTargetPlatform(t *testing.T) {
	groupID := int64(705)
	gateway := newInflightEstimateGateway(t, nil)
	snap := &inflightSnapshotCacheStub{byBucket: map[string][]Account{
		inflightBucketKey(groupID, PlatformGrok):   {{ID: 7, Platform: PlatformGrok, Status: StatusActive, Schedulable: true, Credentials: map[string]any{"model_mapping": map[string]any{"route-target": "grok-4.3"}}}},
		inflightBucketKey(groupID, PlatformOpenAI): {{ID: 8, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true, Credentials: map[string]any{"model_mapping": map[string]any{"route-target": "gpt-5.4-pro"}}}},
	}}
	attachInflightSnapshot(gateway, snap)
	openai := &OpenAIGatewayService{cfg: gateway.cfg, billingService: gateway.billingService, resolver: gateway.resolver, schedulerSnapshot: gateway.schedulerSnapshot}
	apiKey := &APIKey{User: &User{ID: 7}, GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformComposite, RateMultiplier: 1}}
	ctx := WithCompositeRouteDecision(context.Background(), CompositeRouteDecision{
		Matched: true, GroupID: groupID, PublicModel: "public-alias", TargetPlatform: PlatformGrok, UpstreamModel: "route-target", Source: CompositeRouteSourceExplicit,
	})
	req := InflightEstimateRequest{Model: "public-alias", BodyBytes: 4000, MaxTokens: 1000}
	got, ok := openai.EstimateInflightReservation(ctx, apiKey, req)
	require.True(t, ok)
	req.Model = "grok-4.3"
	expected, priced := openai.EstimateInflightReservation(context.Background(), apiKey, req)
	require.True(t, priced)
	require.InDelta(t, expected, got, 1e-12, "the unrelated OpenAI pool must not price a Grok route")
}

func TestReviewInflightCompositeRouteDoesNotReuseUnrelatedDecision(t *testing.T) {
	groupID := int64(706)
	gateway := newInflightEstimateGateway(t, nil)
	apiKey := &APIKey{User: &User{ID: 7}, GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformComposite, RateMultiplier: 1}}
	req := InflightEstimateRequest{Model: "public-alias", BodyBytes: 4000, MaxTokens: 1000}
	_, priced := gateway.EstimateInflightReservation(context.Background(), apiKey, req)
	require.False(t, priced, "estimation must not invent a route for an unresolved alias")
	ctx := WithCompositeRouteDecision(context.Background(), CompositeRouteDecision{
		Matched: true, PublicModel: "another-alias", TargetPlatform: PlatformOpenAI, UpstreamModel: "gpt-5.4",
	})
	_, priced = gateway.EstimateInflightReservation(ctx, apiKey, req)
	require.False(t, priced, "a different model must not inherit an earlier route")
	ctx = WithCompositeRouteDecision(context.Background(), CompositeRouteDecision{
		Matched: true, PublicModel: req.Model, TargetPlatform: PlatformOpenAI, UpstreamModel: "gpt-5.4",
	})
	apiKey.Group.Platform = PlatformAnthropic
	_, priced = gateway.EstimateInflightReservation(ctx, apiKey, req)
	require.False(t, priced, "a non-composite fallback group must not inherit the original route")
}

func TestInflightCompositeDelegatedTextUsesAccountBillingModel(t *testing.T) {
	const gid = int64(715)
	const public = "shared-text"
	openai := compositePoolTestAccount(1, PlatformOpenAI, gid, 0, map[string]any{public: "account-text"})
	openai.Extra = map[string]any{"openai_passthrough": true, "openai_passthrough_model_filter": true, "openai_responses_supported": true}
	native := compositePoolTestAccount(2, PlatformAnthropic, gid, 0, map[string]any{public: "native-text"})
	for _, prices := range []struct{ alias, account float64 }{{2, .25}, {.25, 2}} {
		free := 0.0
		channel := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{gid}, BillingModelSource: BillingModelSourceUpstream, ModelPricing: []ChannelModelPricing{
			{Platform: PlatformOpenAI, Models: []string{public}, BillingMode: BillingModePerRequest, PerRequestPrice: &prices.alias},
			{Platform: PlatformOpenAI, Models: []string{"account-text"}, BillingMode: BillingModePerRequest, PerRequestPrice: &prices.account},
			{Platform: PlatformAnthropic, Models: []string{"native-text"}, BillingMode: BillingModePerRequest, PerRequestPrice: &free},
		}}
		svc := newInflightEstimateGateway(t, newTestChannelService(makeStandardRepo(channel, map[int64]string{gid: PlatformComposite})))
		attachInflightSnapshot(svc, &inflightSnapshotCacheStub{byBucket: map[string][]Account{inflightBucketKey(gid, openai.Platform): {openai}, inflightBucketKey(gid, native.Platform): {native}}})
		group := &Group{ID: gid, Platform: PlatformComposite, RateMultiplier: 1, AllowMessagesDispatch: true}
		key := &APIKey{GroupID: &group.ID, Group: group, User: &User{ID: 1}}
		for _, ep := range []string{CompositeRouteEndpointChatCompletions, CompositeRouteEndpointMessages, CompositeRouteEndpointResponses} {
			ctx := WithCompositeRouteDecision(t.Context(), CompositeRouteDecision{Matched: true, GroupID: gid, PublicModel: public, Endpoint: ep, Source: CompositeRouteSourceAccountPool, RequiredClaimStrength: CompositeClaimExplicit, CandidatePlatforms: []string{PlatformOpenAI, PlatformAnthropic}})
			cost, ok := svc.EstimateInflightReservation(ctx, key, InflightEstimateRequest{Model: public, MaxTokens: 100})
			require.True(t, ok)
			want := prices.account
			if ep == CompositeRouteEndpointResponses {
				want = prices.alias
			}
			require.InDelta(t, want, cost, 1e-12, ep)
		}
	}
}

func TestInflightCompositeOmitsUnavailableAccount(t *testing.T) {
	const gid = int64(716)
	const public = "shared-text"
	paid := .25
	channel := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{gid}, BillingModelSource: BillingModelSourceUpstream, ModelPricing: []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{"priced-text"}, BillingMode: BillingModePerRequest, PerRequestPrice: &paid}}}
	gateway := newInflightEstimateGateway(t, newTestChannelService(makeStandardRepo(channel, map[int64]string{gid: PlatformComposite})))
	a := compositePoolTestAccount(1, PlatformOpenAI, gid, 0, map[string]any{public: "priced-text"})
	b := compositePoolTestAccount(2, PlatformOpenAI, gid, 1, map[string]any{public: "unpriced-text"})
	snapshot := &inflightSnapshotCacheStub{byBucket: map[string][]Account{}}
	attachInflightSnapshot(gateway, snapshot)
	openai := &OpenAIGatewayService{cfg: gateway.cfg, billingService: gateway.billingService, channelService: gateway.channelService, resolver: gateway.resolver, schedulerSnapshot: gateway.schedulerSnapshot}
	group := &Group{ID: gid, Platform: PlatformComposite, RateMultiplier: 1}
	key := &APIKey{GroupID: &group.ID, Group: group, User: &User{ID: 1}}
	ctx := WithCompositeRouteDecision(t.Context(), CompositeRouteDecision{Matched: true, GroupID: gid, PublicModel: public, UpstreamModel: public, Endpoint: CompositeRouteEndpointResponses, Source: CompositeRouteSourceAccount, TargetPlatform: PlatformOpenAI, RequiredClaimStrength: CompositeClaimExplicit})
	for _, tc := range []struct {
		name              string
		extra             map[string]any
		compact, complete bool
	}{
		{"cooled", map[string]any{modelRateLimitsKey: map[string]any{"unpriced-text": map[string]any{"rate_limit_reset_at": time.Now().Add(time.Hour).Format(time.RFC3339)}}}, false, true},
		{"compact disabled", map[string]any{"openai_compact_supported": false}, true, true},
		{"compact with Responses disabled", map[string]any{"openai_responses_supported": false}, true, true},
		{"compact unknown", nil, true, false},
		{"ordinary request allows compact disabled", map[string]any{"openai_compact_supported": false}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b.Extra = tc.extra
			snapshot.set(gid, PlatformOpenAI, []Account{a, b})
			req := InflightEstimateRequest{Model: public, MaxTokens: 100, OpenAICompactPath: tc.compact}
			if tc.compact {
				req.OpenAIRequiredCapability = OpenAIEndpointCapabilityResponses
			}
			cost, ok := openai.EstimateInflightReservation(ctx, key, req)
			require.Equal(t, tc.complete, ok)
			require.InDelta(t, paid, cost, 1e-12)
		})
	}
}

func TestInflightDelegatedMessagesQuotesProtocolSpecificInput(t *testing.T) {
	const raw, normalized = "gpt-5.4-xhigh", "gpt-5.4"
	account := commandCodeTestAccount(3)
	for _, tc := range []struct {
		protocol string
		want     []string
	}{
		{APIProtocolAnthropic, []string{raw}},
		{APIProtocolChatCompletions, []string{normalized}},
		{APIProtocolResponses, []string{normalized}},
		{APIProtocolAdaptive, []string{raw, normalized}},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			account.Credentials["api_protocol"] = tc.protocol
			require.Equal(t, tc.want, openAIForwardMessagesBillingInputs(account, raw, ""))
		})
	}
}

func TestInflightDelegatedTextUpstreamRestrictionMatchesAttempt(t *testing.T) {
	const gid = int64(721)
	const public, channelInput, target = "shared-text", "vendor-input", "account-text"
	rate := 0.25
	for _, ep := range []string{CompositeRouteEndpointMessages, CompositeRouteEndpointChatCompletions} {
		for _, allowed := range []string{target, channelInput} {
			t.Run(ep+"/"+allowed, func(t *testing.T) {
				group := &Group{ID: gid, Platform: PlatformComposite, RateMultiplier: 1, AllowMessagesDispatch: true, Status: StatusActive, Hydrated: true}
				a := compositePoolTestAccount(1, PlatformOpenAI, gid, 0, map[string]any{public: target, channelInput: target})
				a.Extra = map[string]any{"openai_passthrough": true, "openai_passthrough_model_filter": true}
				if ep == CompositeRouteEndpointMessages {
					// The account claims the public name. The channel input has no
					// account mapping, so the Messages forwarder uses the group fallback.
					a.Credentials["model_mapping"] = map[string]any{public: target}
					group.MessagesDispatchModelConfig.ExactModelMappings = map[string]string{public: target}
				}
				ch := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{gid}, RestrictModels: true, BillingModelSource: BillingModelSourceUpstream,
					ModelMapping: map[string]map[string]string{PlatformOpenAI: {public: channelInput}},
					ModelPricing: []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{allowed}, BillingMode: BillingModePerRequest, PerRequestPrice: &rate}}}
				svc := newInflightEstimateGateway(t, newTestChannelService(makeStandardRepo(ch, map[int64]string{gid: PlatformComposite})))
				attachInflightSnapshot(svc, &inflightSnapshotCacheStub{byBucket: map[string][]Account{inflightBucketKey(gid, PlatformOpenAI): {a}}})
				ctx := WithCompositeRouteDecision(svc.withGroupContext(t.Context(), group), CompositeRouteDecision{Matched: true, GroupID: gid, PublicModel: public, Endpoint: ep, Source: CompositeRouteSourceAccountPool, RequiredClaimStrength: CompositeClaimExplicit, CandidatePlatforms: []string{PlatformOpenAI, PlatformAnthropic}})
				wantDenied := allowed != target
				check := newPoolAttemptOpenAIGateway(svc.channelService)
				require.Equal(t, wantDenied, svc.isUpstreamModelRestrictedByChannel(ctx, gid, &a, public), "selector")
				platformDenied, accountDenied := check.CompositePoolAttemptChannelRestrictionForEndpoint(WithResolvedTargetPlatform(ctx, a.Platform), &group.ID, &a, public, false, ep, group)
				require.False(t, platformDenied)
				require.Equal(t, wantDenied, accountDenied, "attempt")
				amount, ok := svc.EstimateInflightReservation(ctx, &APIKey{Group: group, GroupID: &group.ID, User: &User{ID: 1}}, InflightEstimateRequest{Model: public, MaxTokens: 10})
				require.Equal(t, !wantDenied, ok, "reservation")
				if wantDenied {
					require.Zero(t, amount)
				} else {
					require.InDelta(t, rate, amount, 1e-12)
				}
			})
		}
	}
}
