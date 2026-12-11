//go:build unit

package service

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestChannelMonitorV2ProbeGroupPricingAndMapping(t *testing.T) {
	const groupID = int64(777)
	for _, manual := range []bool{false, true} {
		for _, tc := range []struct {
			name, groupPlatform, provider, model, wantModel string
			priceSource                                     string
		}{
			{"channel price", PlatformOllamaCloud, PlatformOllamaCloud, "probe-only", "probe-only", "channel"},
			{"group price", PlatformOllamaCloud, PlatformOllamaCloud, "probe-only", "probe-only", "group"},
			{"unpriced", PlatformOllamaCloud, PlatformOllamaCloud, "probe-only", "", ""},
			{"ordinary alias", PlatformOpenAI, PlatformOpenAI, "gpt-public", "gpt-real", ""},
			{"single target alias", PlatformComposite, PlatformOpenAI, "gpt-public", "gpt-real", ""},
		} {
			t.Run(fmt.Sprintf("%s/manual=%t", tc.name, manual), func(t *testing.T) {
				group := &Group{ID: groupID, Status: StatusActive, Platform: tc.groupPlatform, Hydrated: true}
				ch := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{groupID},
					ModelMapping: map[string]map[string]string{PlatformOpenAI: {"gpt-public": "gpt-real"}}}
				price := tokenPricingForModels([]string{tc.model}, 2)
				price.Platform = tc.provider
				switch tc.priceSource {
				case "channel":
					ch.ModelPricing = []ChannelModelPricing{price}
				case "group":
					group.ModelPricing = []ChannelModelPricing{price}
				}
				cs := &ChannelService{}
				cs.cache.Store(populateChannelCache([]Channel{ch}, map[int64]string{groupID: tc.groupPlatform}))
				account := genericPoolTestAccount(1, tc.provider, groupID, 1, map[string]any{"api_key": "test", "api_protocol": APIProtocolChatCompletions}, map[string]any{"openai_responses_supported": false})
				if tc.provider == PlatformOllamaCloud {
					account.Credentials["model_mapping"] = map[string]any{tc.model: tc.model}
				}
				if tc.wantModel == "gpt-real" {
					account.Credentials["model_mapping"] = map[string]any{"gpt-real": "gpt-real"}
				}

				var sent []string
				svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), channelService: cs, resolver: NewModelPricingResolver(cs, NewBillingService(nil, nil)),
					accountRepo: stubOpenAIAccountRepo{accounts: []Account{account}}, cache: &stubGatewayCache{},
					httpUpstream: &systemOneHTTPUpstream{do: func(req *http.Request) (*http.Response, error) {
						require.True(t, isMonitorProbeContext(req.Context()))
						require.Equal(t, group, ollamaCloudBillingGroupFromContext(req.Context()))
						require.NoError(t, MarkMonitorProbeDispatched(req.Context()))
						body, err := io.ReadAll(req.Body)
						require.NoError(t, err)
						sent = append(sent, gjson.GetBytes(body, "model").String())
						return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"object":"chat.completion","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"OK"}}],"usage":{"completion_tokens":1}}`))}, nil
					}}}
				e := monitorProbeExecutor{groups: monitorProbeGroupReaderStub{group: group},
					resolver: monitorProbeRouteResolverStub{decision: CompositeRouteDecision{Matched: true, GroupID: groupID, TargetPlatform: tc.provider, PublicModel: tc.model, UpstreamModel: tc.model}},
					sender:   &monitorProbeGatewaySender{gateway: &GatewayService{channelService: cs}, openai: svc, concurrency: &monitorProbeAccountSlotStub{allowed: true}}}
				out := e.run(t.Context(), monitorProbeJob{groupID: groupID, model: tc.model, manual: manual}, []string{tc.provider})
				if tc.wantModel == "" {
					require.Equal(t, "not_dispatched", out.reason)
					require.Empty(t, sent)
				} else {
					require.Equal(t, "success", out.status, out.reason)
					require.Equal(t, []string{tc.wantModel}, sent)
					require.Equal(t, account.ID, out.accountID)
				}
			})
		}
	}
}

func TestChannelMonitorV2ProbePoolUnfilteredPassthrough(t *testing.T) {
	const model = "custom-probe-alias"
	group := newGenericPoolTestGroup(42)
	platforms := []string{PlatformOpenAI, PlatformKimi}
	openAI := genericPoolTestAccount(1, PlatformOpenAI, group.ID, 1, nil, map[string]any{"openai_passthrough": true})
	kimi := genericPoolTestAccount(2, PlatformKimi, group.ID, 2, map[string]any{"model_mapping": map[string]any{model: "kimi-k3"}}, nil)
	gw, _ := newGenericPoolTestService([]Account{openAI, kimi}, group, &compositePoolTestCache{}, nil)
	decision := CompositeRouteDecision{Matched: true, GroupID: group.ID, PublicModel: model, Source: CompositeRouteSourceAccountPool, CandidatePlatforms: platforms, RequiredClaimStrength: CompositeClaimExplicit}
	ctx := WithCompositeRouteDecision(t.Context(), decision)
	selected, err := gw.selectAccountForResolvedGroup(ctx, &group.ID, "", model, nil, PlatformComposite, false)
	require.NoError(t, err)
	require.Equal(t, openAI.ID, selected.ID)
	forward := &compositeProbeForwardFixture{}
	slots := NewConcurrencyService(stubConcurrencyCache{acquireResults: map[int64]bool{openAI.ID: true, kimi.ID: false}})
	executor := monitorProbeExecutor{groups: monitorProbeGroupReaderStub{group: group}, resolver: monitorProbeRouteResolverStub{decision: decision}, sender: &monitorProbeGatewaySender{gateway: gw, openai: forward, concurrency: slots}}
	got := executor.run(t.Context(), monitorProbeJob{groupID: group.ID, model: model}, platforms)
	require.Equal(t, "success", got.status, got.reason)
	require.Equal(t, []int64{selected.ID}, forward.selected)
}
