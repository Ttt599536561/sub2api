//go:build unit

package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestChannelMonitorV2ProbeFailoverOpenAIHTTP(t *testing.T) {
	// Use the real priority selector and forwarder, not a selector that is
	// programmed to yield a backup on the second call.
	calls := make(chan string, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		select {
		case calls <- auth:
		default:
			t.Error("unexpected extra upstream request")
		}
		w.Header().Set("Content-Type", "application/json")
		if auth == "Bearer A" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"message":"unavailable"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"object":"chat.completion","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"OK"}}],"usage":{"completion_tokens":1}}`)
	}))
	defer server.Close()
	var accounts []Account
	for i, key := range []string{"A", "B", "C"} {
		accounts = append(accounts, genericPoolTestAccount(int64(i+1), PlatformOpenAI, 42, i+1, map[string]any{
			"api_key": key, "api_protocol": APIProtocolChatCompletions, "base_url": server.URL,
		}, map[string]any{"openai_responses_supported": false}))
	}
	gateway := &OpenAIGatewayService{
		cfg: rawChatCompletionsTestConfig(), accountRepo: stubOpenAIAccountRepo{accounts: accounts}, cache: &stubGatewayCache{},
		httpUpstream: &systemOneHTTPUpstream{do: func(req *http.Request) (*http.Response, error) {
			if err := MarkMonitorProbeDispatched(req.Context()); err != nil {
				return nil, err
			}
			return MeasureMonitorProbeHTTP(req, server.Client().Do)
		}},
	}
	executor := monitorProbeExecutor{
		groups: monitorProbeGroupReaderStub{group: &Group{ID: 42, Platform: PlatformOpenAI, Status: StatusActive}},
		sender: &monitorProbeGatewaySender{openai: gateway, concurrency: &monitorProbeAccountSlotStub{allowed: true}},
	}
	result := executor.run(t.Context(), monitorProbeJob{groupID: 42, model: "gpt-4"}, []string{PlatformOpenAI})
	require.Equal(t, "success", result.status, result.reason)
	require.EqualValues(t, 2, result.accountID)
	require.Len(t, calls, 2)
	require.Equal(t, "Bearer A", <-calls)
	require.Equal(t, "Bearer B", <-calls)
}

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

func TestChannelMonitorV2ProbeFableThresholdUsesForwardedModel(t *testing.T) {
	const gid = int64(723)
	const fable, opus = "claude-fable-5", "claude-opus-4-8"
	for _, pool := range []bool{false, true} {
		for _, tc := range []struct {
			alias, target string
			blocked       bool
		}{
			{fable, opus, false}, {opus, fable, true},
		} {
			t.Run(fmt.Sprintf("%s_to_%s/pool=%t", tc.alias, tc.target, pool), func(t *testing.T) {
				group := &Group{ID: gid, Platform: PlatformAnthropic, Status: StatusActive, Hydrated: true}
				if pool {
					group.Platform = PlatformComposite
				}
				a := genericPoolTestAccount(711, PlatformAnthropic, gid, 1, map[string]any{
					"account_scheduling_threshold": 60,
					"model_mapping":                map[string]any{tc.alias: tc.alias, tc.target: tc.target},
					"api_key":                      "test",
				}, map[string]any{
					"passive_usage_7d_oi_utilization": 0.61,
					"passive_usage_7d_oi_reset":       float64(time.Now().Add(time.Hour).Unix()),
				})
				gw, _ := newGenericPoolTestService([]Account{a}, group, &compositePoolTestCache{}, nil)
				gw.rateLimitService = NewRateLimitService(&fableSchedulingThresholdRepoStub{}, nil, &config.Config{}, nil, nil)
				gw.rateLimitService.SetSettingService(NewSettingService(newMockSettingRepo(), &config.Config{}))
				ch := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{gid}, ModelMapping: map[string]map[string]string{PlatformAnthropic: {tc.alias: tc.target}}}
				gw.channelService = newTestChannelService(makeStandardRepo(ch, map[int64]string{gid: group.Platform}))
				var sent []string
				gw.httpUpstream = &systemOneHTTPUpstream{do: func(req *http.Request) (*http.Response, error) {
					require.NoError(t, MarkMonitorProbeDispatched(req.Context()))
					body, err := io.ReadAll(req.Body)
					require.NoError(t, err)
					sent = append(sent, gjson.GetBytes(body, "model").String())
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"type":"message","stop_reason":"end_turn","content":[{"type":"text","text":"OK"}],"usage":{"output_tokens":1}}`))}, nil
				}}
				platforms := []string{PlatformAnthropic, PlatformOpenAI}
				decision := CompositeRouteDecision{Matched: true, GroupID: gid, PublicModel: tc.alias, Source: CompositeRouteSourceAccountPool, CandidatePlatforms: platforms, RequiredClaimStrength: CompositeClaimExplicit}
				e := monitorProbeExecutor{
					groups:   monitorProbeGroupReaderStub{group: group},
					resolver: monitorProbeRouteResolverStub{decision: decision},
					sender:   &monitorProbeGatewaySender{gateway: gw, concurrency: &monitorProbeAccountSlotStub{allowed: true}},
				}
				got := e.run(t.Context(), monitorProbeJob{groupID: gid, model: tc.alias}, platforms)
				if tc.blocked {
					require.Empty(t, sent)
					require.Equal(t, "not_dispatched", got.reason)
				} else {
					require.Equal(t, []string{tc.target}, sent)
					require.Equal(t, "success", got.status)
				}
			})
		}
	}
}

type readOnlyMonitorAccountRepo struct {
	*mockAccountRepoForPlatform
	t *testing.T
}

func (r *readOnlyMonitorAccountRepo) SetError(context.Context, int64, string) error {
	r.t.Fatal("a monitor probe changed the shared account's error state")
	return nil
}

func TestChannelMonitorV2ProbeGeminiChannelAndMixedScheduling(t *testing.T) {
	const gid = int64(773)
	const model, alias = "gemini-2.5-flash", "group-alias"
	for _, manual := range []bool{false, true} {
		for _, tc := range []struct {
			name, provider                                                                        string
			restricted, mixed, enableAntigravity, oauth, requirePrivacy, foreignFirst, shouldSend bool
		}{
			{name: "native allowed", provider: PlatformGemini, shouldSend: true},
			{name: "channel restriction", provider: PlatformGemini, restricted: true},
			{name: "mixed OAuth", provider: PlatformAntigravity, mixed: true, enableAntigravity: true, oauth: true, shouldSend: true},
			{name: "mixed API key", provider: PlatformAntigravity, mixed: true, enableAntigravity: true, shouldSend: true},
			{name: "shared pool skips another group", provider: PlatformAntigravity, mixed: true, enableAntigravity: true, foreignFirst: true, shouldSend: true},
			{name: "mixed provider disabled", provider: PlatformAntigravity, mixed: true},
			{name: "mixed account disabled", provider: PlatformAntigravity, enableAntigravity: true},
			{name: "privacy unset", provider: PlatformAntigravity, mixed: true, enableAntigravity: true, oauth: true, requirePrivacy: true},
		} {
			t.Run(fmt.Sprintf("%s/manual=%t", tc.name, manual), func(t *testing.T) {
				group := &Group{ID: gid, Platform: PlatformGemini, Status: StatusActive, Hydrated: true, RequirePrivacySet: tc.requirePrivacy}
				a := genericPoolTestAccount(10, tc.provider, gid, 1, map[string]any{"api_key": "test", "model_mapping": map[string]any{model: model}}, map[string]any{"mixed_scheduling": tc.mixed})
				if tc.oauth {
					a.Type = AccountTypeOAuth
					a.Credentials["access_token"] = "test"
					a.Credentials["project_id"] = "test-project"
				}
				accounts := []Account{a}
				if tc.foreignFirst {
					other := genericPoolTestAccount(9, tc.provider, gid+1, 0, a.Credentials, a.Extra)
					accounts = append(accounts, other)
				}
				repo := &readOnlyMonitorAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{accounts: accounts}, t: t}
				sends := 0
				upstream := &systemOneHTTPUpstream{do: func(req *http.Request) (*http.Response, error) {
					require.NoError(t, MarkMonitorProbeDispatched(req.Context()))
					sends++
					response := `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"OK"}]}}],"usageMetadata":{"candidatesTokenCount":1}}`
					if tc.oauth {
						response = "data: " + `{"response":` + response + "}\n\n"
					}
					return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(response))}, nil
				}}
				gw := newSystemOneTestService(upstream)
				gw.accountRepo = repo
				gw.groupRepo = &genericPoolTestGroupRepo{group: group}
				ch := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{gid}, RestrictModels: tc.restricted, BillingModelSource: BillingModelSourceChannelMapped,
					ModelMapping: map[string]map[string]string{PlatformGemini: {alias: model}}, ModelPricing: []ChannelModelPricing{{Platform: PlatformGemini, Models: []string{"another-model"}}}}
				gw.channelService = newTestChannelService(makeStandardRepo(ch, map[int64]string{gid: PlatformGemini}))
				s := &monitorProbeGatewaySender{gateway: gw, concurrency: &monitorProbeAccountSlotStub{allowed: true},
					gemini:      &GeminiMessagesCompatService{cfg: gw.cfg, accountRepo: repo, httpUpstream: upstream},
					antigravity: &AntigravityGatewayService{tokenProvider: &AntigravityTokenProvider{}, httpUpstream: upstream, settingService: NewSettingService(&antigravitySettingRepoStub{}, gw.cfg)}}
				e := monitorProbeExecutor{groups: monitorProbeGroupReaderStub{group: group}, sender: s}
				enabled := []string{PlatformGemini}
				if tc.enableAntigravity {
					enabled = append(enabled, PlatformAntigravity)
				}
				got := e.run(t.Context(), monitorProbeJob{groupID: gid, manual: manual, model: alias}, enabled)
				if tc.shouldSend {
					require.Equal(t, "success", got.status, got.reason)
					require.Equal(t, 1, sends)
					require.Equal(t, a.ID, got.accountID)
				} else {
					require.Zero(t, sends)
					require.Equal(t, "not_dispatched", got.reason)
				}
			})
		}
	}
}
