//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// The same reported token breakdown must yield the same cost on every image route.
func TestOpenAIImageTokenSplitByRoute(t *testing.T) {
	const raw = `{"input_tokens":100,"input_tokens_details":{"text_tokens":35,"image_tokens":65,"cached_tokens":50,"cached_tokens_details":{"text_tokens":10,"image_tokens":40}},"output_tokens":200,"output_tokens_details":{"image_tokens":200}}`
	body := []byte(`{"usage":` + raw + `}`)
	direct, ok := codexDirectImagesUsage(body)
	require.True(t, ok)
	api, ok := extractOpenAIUsageFromJSONBytes(body)
	require.True(t, ok)
	var stream OpenAIUsage
	mergeOpenAIUsage(&stream, body)
	tool, ok := openAIImagesToolUsageFromGJSON(gjson.Parse(raw))
	require.True(t, ok)
	pricing := &ModelPricing{InputPricePerToken: 5e-6, ImageInputPricePerToken: 8e-6, CacheReadPricePerToken: 1.25e-6, ImageCacheReadPricePerToken: 2e-6, ImageOutputPricePerToken: 30e-6}
	for name, usage := range map[string]OpenAIUsage{"codex": direct, "api_key": api, "api_key_stream": stream, "responses_tool": tool} {
		t.Run(name, func(t *testing.T) {
			tokens := usage.billingUsageTokens()
			cost := (&BillingService{}).computeTokenBreakdown(pricing, tokens, 1, "", false)
			require.InDelta(t, 25*5e-6+25*8e-6+10*1.25e-6+40*2e-6+200*30e-6, cost.ActualCost, 1e-12)
			require.Equal(t, 40, tokens.ImageCacheReadTokens)
			require.Equal(t, 25, tokens.ImageInputTokens)
			require.Equal(t, 50, tokens.CacheReadTokens)
			require.Equal(t, 50, tokens.InputTokens)
		})
	}
}

func TestInflightOpenAIClientAndForcedTier(t *testing.T) {
	const model = "gpt-5.4"
	svc := newInflightEstimateGateway(t, nil)
	for _, tc := range []struct {
		name, tier  string
		force, free bool
		want        float64
	}{
		{"standard", "", false, false, 3},
		{"forced", "", true, false, 9},
		{"forced_over_client_flex", "flex", true, false, 9},
		{"paid_priority", "priority", false, false, 9},
		{"free_priority", "priority", false, true, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &Group{ID: 24, Platform: PlatformOpenAI, RateMultiplier: 1, ForceOpenAIFast: tc.force, FreeOpenAIFast: tc.free, ModelPricing: []ChannelModelPricing{{Models: []string{model}, BillingMode: BillingModeToken, InputPrice: new(.01), OutputPrice: new(.02), FastMultiplier: new(3.)}}}
			key := &APIKey{GroupID: &g.ID, Group: g, User: &User{ID: 12}}
			req := InflightEstimateRequest{Model: model, Kind: InflightEstimateToken, BodyBytes: 400, MaxTokens: 100, OpenAIHTTPResponses: true, ServiceTier: tc.tier}
			amount, priced := svc.EstimateInflightReservation(t.Context(), key, req)
			require.True(t, priced)
			require.InDelta(t, tc.want, amount, 1e-10)
		})
	}
}

func TestOpenAIImageCachedTokensFallbackAndBounds(t *testing.T) {
	for _, tc := range []struct {
		name, details string
		cache, image  int
	}{
		{"no detail", `"cached_tokens":20`, 20, 0},
		{"detail only", `"cached_tokens_details":{"image_tokens":3,"text_tokens":4}`, 7, 3},
		{"aggregate zero", `"cached_tokens":0,"cached_tokens_details":{"image_tokens":9}`, 0, 0},
		{"aggregate limits image", `"cached_tokens":2,"cached_tokens_details":{"image_tokens":9}`, 2, 2},
		{"image input limits image", `"cached_tokens":60,"cached_tokens_details":{"image_tokens":55}`, 60, 40},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, ok := extractOpenAIUsageFromJSONBytes([]byte(`{"usage":{"input_tokens":100,"input_tokens_details":{"image_tokens":40,` + tc.details + `}}}`))
			require.True(t, ok)
			require.Equal(t, tc.cache, u.CacheReadInputTokens)
			require.Equal(t, tc.image, u.ImageCacheReadTokens)
		})
	}
}

func TestInflightTierPolicyMatchesForward(t *testing.T) {
	const model = "gpt-5.4"
	s := newInflightEstimateGateway(t, nil)
	group := &Group{ID: 44, Platform: PlatformOpenAI, RateMultiplier: 1, ModelPricing: []ChannelModelPricing{{Models: []string{model}, BillingMode: BillingModeToken, InputPrice: new(.01), OutputPrice: new(.02), FastMultiplier: new(3.)}}}
	key := &APIKey{Group: group, GroupID: &group.ID, UserID: 12, User: &User{ID: 12}}
	a := compositePoolTestAccount(1, PlatformOpenAI, group.ID, 0, nil)
	a.Type = AccountTypeAPIKey
	attachInflightSnapshot(s, &inflightSnapshotCacheStub{byBucket: map[string][]Account{inflightBucketKey(group.ID, PlatformOpenAI): {a}}})
	svc := &OpenAIGatewayService{cfg: s.cfg, billingService: s.billingService, resolver: s.resolver, schedulerSnapshot: s.schedulerSnapshot}
	for _, tc := range []struct {
		name, requested, match, action, scope string
		want                                  float64
	}{
		{"missing upgraded", "", OpenAIFastTierMissing, OpenAIFastPolicyActionForcePriority, BetaPolicyScopeAPIKey, 9},
		{"different account scope", "", OpenAIFastTierMissing, OpenAIFastPolicyActionForcePriority, BetaPolicyScopeOAuth, 3},
		{"filtered", "priority", OpenAIFastTierPriority, BetaPolicyActionFilter, BetaPolicyScopeAPIKey, 3},
		{"default upgraded", "default", OpenAIFastTierAny, OpenAIFastPolicyActionForcePriority, BetaPolicyScopeAll, 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := withOpenAIFastPolicyContext(t.Context(), &OpenAIFastPolicySettings{Rules: []OpenAIFastPolicyRule{{ServiceTier: tc.match, Action: tc.action, Scope: tc.scope, UserIDs: []int64{12}}}})
			req := InflightEstimateRequest{Model: model, Kind: InflightEstimateToken, BodyBytes: 400, MaxTokens: 100, OpenAIHTTPResponses: true, ServiceTier: tc.requested}
			amount, priced := svc.EstimateInflightReservation(ctx, key, req)
			require.True(t, priced)
			require.InDelta(t, tc.want, amount, 1e-10)
		})
	}
}
