//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestInflightEffortTokenAndSearch(t *testing.T) {
	const model = "gpt-5.4"
	svc := newInflightEstimateGateway(t, nil)
	g := &Group{ID: 10, Platform: PlatformOpenAI, RateMultiplier: 1, SearchPricePer1k: new(1000.), AllowUserKeyFast: true,
		ModelPricing: []ChannelModelPricing{{Models: []string{model}, BillingMode: BillingModeToken, InputPrice: new(.01), OutputPrice: new(.02),
			ReasoningEffortMultipliers: map[string]float64{"high": 3, "low": .5}}}}
	key := &APIKey{GroupID: &g.ID, Group: g, User: &User{ID: 1}}
	req := InflightEstimateRequest{Model: model, Kind: InflightEstimateToken, BodyBytes: 400, MaxTokens: 100, SearchCalls: 1, ReasoningEffort: "high"}
	// 100 * .01 + 100 * .02 = 3. Apply effort to text only. Search costs 1.
	amount, priced := svc.EstimateInflightReservation(t.Context(), key, req)
	require.True(t, priced)
	require.InDelta(t, 10, amount, 1e-10)
	key.UserFastEnabled = true
	account := Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}
	attachInflightSnapshot(svc, &inflightSnapshotCacheStub{byBucket: map[string][]Account{inflightBucketKey(g.ID, PlatformOpenAI): {account}}})
	oa := &OpenAIGatewayService{cfg: svc.cfg, billingService: svc.billingService, resolver: svc.resolver, schedulerSnapshot: svc.schedulerSnapshot}
	amount, priced = oa.EstimateInflightReservation(t.Context(), key, req)
	require.True(t, priced)
	require.InDelta(t, 20, amount, 1e-10)
	req.ReasoningEffort = "low"
	amount, priced = oa.EstimateInflightReservation(t.Context(), key, req)
	require.True(t, priced)
	require.InDelta(t, 5, amount, 1e-10)
}

func TestInflightEffortFinalRoute(t *testing.T) {
	ctx := t.Context()
	key := &APIKey{Group: &Group{Platform: PlatformComposite, MaxReasoningEffort: "high", ReasoningEffortMappings: []ReasoningEffortMapping{{From: "low", To: "xhigh"}}}}
	req := InflightEstimateRequest{Model: "gpt-5.4", ReasoningEffort: "low", Kind: InflightEstimateToken, OpenAIHTTPResponses: true}
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	pool := WithCompositeCandidatePlatforms(ctx, []string{PlatformOpenAI, PlatformAnthropic})
	require.Equal(t, "high", req.forwardedEffort(pool, key, account, CompositeRouteEndpointResponses, PlatformOpenAI, req.Model, req.Model))
	require.Equal(t, "low", req.forwardedEffort(WithResolvedTargetPlatform(pool, PlatformOpenAI), key, account, CompositeRouteEndpointResponses, PlatformOpenAI, req.Model, req.Model))
	req.ReasoningEffort = "max"
	require.Equal(t, "xhigh", req.forwardedEffort(ctx, key, account, CompositeRouteEndpointResponses, PlatformOpenAI, req.Model, "gpt-5.4"))
	require.Equal(t, "max", req.forwardedEffort(ctx, key, account, CompositeRouteEndpointResponses, PlatformOpenAI, req.Model, "gpt-5.6"))
	req.OpenAIHTTPResponses = false
	req.OutputEffort = "low"
	bound := WithOpenAIReasoningEffortPolicyForMessages(ctx, []byte(`{"output_config":{"effort":"low"}}`), "high", key.Group.ReasoningEffortMappings, "")
	require.Equal(t, "high", req.forwardedEffort(bound, key, account, CompositeRouteEndpointMessages, PlatformOpenAI, req.Model, req.Model))
	req.ThinkingType = "disabled"
	require.Equal(t, "none", req.forwardedEffort(bound, key, account, CompositeRouteEndpointMessages, PlatformOpenAI, req.Model, req.Model))
}

func TestInflightEffortPassthroughSecondFrameMappedOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	upstream := newStagedPassthroughConn()
	upstream.Send(`{"type":"response.completed","response":{"id":"resp_effort1","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`)
	mappings := []ReasoningEffortMapping{{From: "low", To: "high"}, {From: "high", To: "xhigh"}}
	key := &APIKey{Group: &Group{Platform: PlatformOpenAI, ReasoningEffortMappings: mappings}}
	svc := newPassthroughLifecycleService(passthroughLifecycleConfig(), upstream)
	account := passthroughLifecycleAccount()
	admitted := make(chan string, 1)
	hooks := &OpenAIWSIngressHooks{ReasoningEffortMappings: mappings, BeforeRequest: func(turn int, raw []byte, model string) error {
		req := InflightEstimateRequest{Model: model, Kind: InflightEstimateToken, ReasoningEffort: gjson.GetBytes(raw, "reasoning.effort").String()}
		admitted <- req.forwardedEffort(svc.WithOpenAIWSModelRouting(ctx, raw), key, account, "", PlatformOpenAI, model, model)
		return nil
	}}
	srv, _ := startPassthroughHookRecordingServer(t, ctx, svc, account, hooks)
	defer srv.Close()
	client := dialPassthroughLifecycleClient(t, srv)
	defer func() { _ = client.CloseNow() }()
	requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
	_, err := readPassthroughLifecycleFrame(t, client, 3*time.Second)
	require.NoError(t, err)
	writeCtx, done := context.WithTimeout(ctx, 3*time.Second)
	defer done()
	require.NoError(t, client.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","reasoning":{"effort":"low"}}`)))
	forwarded := gjson.GetBytes(requirePassthroughUpstreamWrite(t, upstream, 3*time.Second), "reasoning.effort").String()
	require.Equal(t, "high", forwarded)
	select {
	case quote := <-admitted:
		require.Equal(t, forwarded, quote)
	case <-writeCtx.Done():
		t.Fatal("second frame was not admitted")
	}
}

func TestInflightEffortFixedPriceUsesHighestReachableRate(t *testing.T) {
	const model = "public"
	const gid = int64(341)
	card := ChannelModelPricing{Platform: PlatformOpenAI, Models: []string{model}, BillingMode: BillingModePerRequest, PerRequestPrice: new(1.), ReasoningEffortMultipliers: map[string]float64{"max": 4, "xhigh": 2, "medium": 10}}
	channel := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{gid}, BillingModelSource: BillingModelSourceRequested, ModelPricing: []ChannelModelPricing{card}}
	svc := newInflightEstimateGateway(t, newTestChannelService(makeStandardRepo(channel, map[int64]string{gid: PlatformComposite})))
	a := compositePoolTestAccount(1, PlatformOpenAI, gid, 0, map[string]any{model: "gpt-5.4"})
	b := compositePoolTestAccount(2, PlatformOpenAI, gid, 1, map[string]any{model: "gpt-5.6"})
	ctx := WithCompositeCandidatePlatforms(t.Context(), []string{PlatformOpenAI})
	group := &Group{ID: gid, Platform: PlatformComposite, RateMultiplier: 1, AllowUserKeyFast: true}
	key := &APIKey{GroupID: &group.ID, Group: group, User: &User{ID: 91}}
	req := InflightEstimateRequest{Model: model, Kind: InflightEstimateToken, OpenAIHTTPResponses: true, ReasoningEffort: "max"}
	for _, tc := range []struct {
		accounts []Account
		want     float64
	}{{[]Account{a}, 2}, {[]Account{a, b}, 4}, {[]Account{b, a}, 4}} {
		attachInflightSnapshot(svc, &inflightSnapshotCacheStub{byBucket: map[string][]Account{inflightBucketKey(gid, PlatformOpenAI): tc.accounts}})
		oa := &OpenAIGatewayService{cfg: svc.cfg, billingService: svc.billingService, resolver: svc.resolver, schedulerSnapshot: svc.schedulerSnapshot, channelService: svc.channelService}
		for _, fast := range []bool{false, true} {
			key.UserFastEnabled = fast
			amount, priced := oa.EstimateInflightReservation(ctx, key, req)
			require.True(t, priced)
			expected := tc.want
			if fast {
				expected *= 2
			}
			require.Equal(t, expected, amount)
		}
	}
}
