//go:build unit

package service

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/typesafe"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestChannelMonitorV2ProbeTypeSafeSystemOne(t *testing.T) {
	const model = typesafe.JevLatestModel
	const valid = `{"answers":{"probe":{"type":"noul","noul":0}}}`
	for _, tc := range []struct {
		name, model, response, want string
		outputTokens                int
		status                      int
		busy, veto, missingKey      bool
	}{
		{name: "completed", model: model, response: valid, status: 200, want: "success"},
		{name: "reported output usage", model: model, response: `{"answers":{"probe":{"type":"noul","noul":0.75}},"usage":{"output_tokens":12}}`, status: 200, want: "success", outputTokens: 12},
		{name: "wrong answer", model: model, response: `{"answers":{"other":{"type":"noul","noul":1}}}`, status: 200, want: "failure"},
		{name: "no probability", model: model, response: `{"answers":{"probe":{"type":"noul"}}}`, status: 200, want: "failure"},
		{name: "invalid probability", model: model, response: `{"answers":{"probe":{"type":"noul","noul":1.1}}}`, status: 200, want: "failure"},
		{name: "error envelope", model: model, response: `{"error":"upstream rejected","answers":{"probe":{"type":"noul","noul":1}}}`, status: 200, want: "failure"},
		{name: "unauthorized", model: model, response: `{"error":"unauthorized"}`, status: 401, want: "failure"},
		{name: "busy", model: model, busy: true, want: "abandoned"},
		{name: "dispatch veto", model: model, veto: true, want: "abandoned"},
		{name: "missing api key", model: model, missingKey: true, want: "abandoned"},
		{name: "unsupported public model", model: "other", want: "abandoned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{
				ID: 31, Platform: PlatformTypeSafe, Type: AccountTypeAPIKey,
				GroupIDs: []int64{42}, Concurrency: 2, Status: StatusActive, Schedulable: true,
				Credentials: map[string]any{
					"api_key": "test-key", "base_url": "http://typesafe.example",
					"model_mapping": map[string]any{model: "mapped-jev", "other": "mapped-other"},
				},
			}
			if tc.missingKey {
				delete(account.Credentials, "api_key")
			}
			slots := &monitorProbeAccountSlotStub{allowed: !tc.busy}
			sent, checks := 0, 0
			gateway := newSystemOneTestService(&systemOneHTTPUpstream{do: func(req *http.Request) (*http.Response, error) {
				if err := MarkMonitorProbeDispatched(req.Context()); err != nil {
					return nil, err
				}
				sent++
				require.Equal(t, typesafe.SystemOnePath, req.URL.Path)
				require.Equal(t, "Bearer test-key", req.Header.Get("Authorization"))
				body, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				require.Equal(t, "mapped-jev", gjson.GetBytes(body, "model").String())
				require.Equal(t, "noul", gjson.GetBytes(body, "questions.probe.type").String())
				require.Equal(t, "Is this a connection test?", gjson.GetBytes(body, "questions.probe.instructions").String())
				require.True(t, gjson.GetBytes(body, "state").Exists())
				return &http.Response{StatusCode: tc.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.response))}, nil
			}})
			gateway.accountRepo = &mockAccountRepoForPlatform{accounts: []Account{*account}}
			policyRepo := &systemOnePolicyAccountRepo{account: account}
			gateway.rateLimitService = NewRateLimitService(policyRepo, nil, &config.Config{}, nil, nil)
			executor := &monitorProbeExecutor{
				groups: monitorProbeGroupReaderStub{group: &Group{ID: 42, Platform: PlatformTypeSafe, Status: StatusActive}},
				sender: &monitorProbeGatewaySender{gateway: gateway, concurrency: slots},
			}
			ctx := context.WithValue(context.Background(), monitorProbeDispatchAuthorizationKey{}, monitorProbeDispatchAuthorization(func(ctx context.Context, platform string) error {
				checks++
				require.Equal(t, PlatformTypeSafe, platform)
				require.Equal(t, account.ID, ctx.Value(monitorProbeDispatchAccountKey{}))
				require.Equal(t, model, ctx.Value(monitorProbeRequestedModelKey{}))
				if tc.veto {
					return errors.New("disabled")
				}
				return nil
			}))
			got := executor.run(ctx, monitorProbeJob{groupID: 42, model: tc.model}, []string{PlatformTypeSafe})
			require.Equal(t, tc.want, got.status)
			if tc.outputTokens > 0 {
				require.NotNil(t, got.OutputTokens)
				require.EqualValues(t, tc.outputTokens, *got.OutputTokens)
			} else {
				require.Nil(t, got.OutputTokens)
			}
			require.Equal(t, tc.want != "abandoned", got.dispatched)
			if tc.want != "abandoned" {
				require.Equal(t, 1, sent)
				require.Equal(t, account.ID, got.accountID)
				require.Equal(t, account.Concurrency, slots.limit)
				require.True(t, slots.released)
			} else {
				require.Zero(t, sent)
			}
			if tc.veto {
				require.Equal(t, 1, checks)
				require.True(t, slots.released)
			}
			require.Zero(t, policyRepo.errorCalls)
		})
	}
}

func TestChannelMonitorV2ProbeChatViaNativeAnthropicTerminal(t *testing.T) {
	account := nativeAnthropicTestAccount()
	body := []byte(`{"model":"k3","messages":[{"role":"user","content":"OK"}],"max_tokens":1,"stream":false}`)
	for _, reason := range []string{"refusal", "pause_turn", "unknown", "", "end_turn", "max_tokens", "stop_sequence", "tool_use"} {
		t.Run(reason, func(t *testing.T) {
			ctx := withMonitorProbeContext(context.Background())
			c, rec := newMonitorProbeContext(ctx, "/v1/chat/completions", body)
			stream := strings.Replace(miniAnthropicSSEStream(), `"end_turn"`, `"`+reason+`"`, 1)
			upstream := &systemOneHTTPUpstream{do: func(req *http.Request) (*http.Response, error) {
				require.Equal(t, "/anthropic/v1/messages", req.URL.Path)
				require.NoError(t, MarkMonitorProbeDispatched(req.Context()))
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(stream))}, nil
			}}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			_, err := svc.ForwardAsChatCompletions(ctx, c, account, body, "", "")
			require.True(t, MonitorProbeWasDispatched(ctx))
			native := []byte(`{"type":"message","content":[],"stop_reason":"` + reason + `"}`)
			require.Equal(t, completedMonitorProbe(PlatformAnthropic, native), err == nil && completedMonitorProbe(account.Platform, rec.Body.Bytes()))
			if reason == "refusal" {
				ordinary := context.Background()
				c, rec = newMonitorProbeContext(ordinary, "/v1/chat/completions", body)
				_, err = svc.ForwardAsChatCompletions(ordinary, c, account, body, "", "")
				require.NoError(t, err)
				require.Equal(t, "content_filter", gjson.GetBytes(rec.Body.Bytes(), "choices.0.finish_reason").String())
			}
		})
	}
}

// The opening frame reports one provisional token. Only the provider's terminal
// cumulative count can be used to measure a completed probe.
func TestChannelMonitorV2ProbeAnthropicFinalOutputTokens(t *testing.T) {
	for _, tc := range []struct {
		name, finalUsage       string
		wantProbe, wantBilling int
	}{
		{"reported", `,"usage":{"output_tokens":5}`, 5, 5},
		{"one", `,"usage":{"output_tokens":1}`, 1, 1},
		{"zero", `,"usage":{"output_tokens":0}`, 0, 1},
		{"missing output", `,"usage":{"input_tokens":10}`, 0, 1},
		{"missing usage", "", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := nativeAnthropicTestAccount()
			account.GroupIDs = []int64{42}
			stream := strings.Replace(miniAnthropicSSEStream(), `,"usage":{"output_tokens":5}`, tc.finalUsage, 1)
			gateway := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: &systemOneHTTPUpstream{do: func(req *http.Request) (*http.Response, error) {
				require.Equal(t, "/anthropic/v1/messages", req.URL.Path)
				require.NoError(t, MarkMonitorProbeDispatched(req.Context()))
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(stream))}, nil
			}}}
			executor := monitorProbeExecutor{
				groups: monitorProbeGroupReaderStub{group: &Group{ID: 42, Platform: account.Platform, Status: StatusActive}},
				sender: &monitorProbeGatewaySender{
					openai:      measurementTestGateway{OpenAIGatewayService: gateway, account: account},
					concurrency: &monitorProbeAccountSlotStub{allowed: true},
				},
			}
			out := executor.run(t.Context(), monitorProbeJob{groupID: 42, model: "k3"}, []string{account.Platform})
			require.Equal(t, "success", out.status, out.reason)
			if tc.wantProbe == 0 {
				require.Nil(t, out.OutputTokens)
			} else {
				require.NotNil(t, out.OutputTokens)
				require.EqualValues(t, tc.wantProbe, *out.OutputTokens)
			}

			// Ordinary traffic keeps the gateway's existing partial-usage accounting.
			body := []byte(`{"model":"k3","messages":[{"role":"user","content":"hello"}],"stream":false}`)
			c, _ := newMonitorProbeContext(t.Context(), "/v1/chat/completions", body)
			result, err := gateway.ForwardAsChatCompletions(t.Context(), c, account, body, "", "")
			require.NoError(t, err)
			require.Equal(t, tc.wantBilling, result.Usage.OutputTokens)
		})
	}
}

func TestChannelMonitorV2ProbeNativeTextMeasurements(t *testing.T) {
	for _, tc := range []struct {
		platform, model, promptPath, limitPath, response string
		duration                                         time.Duration
	}{
		{PlatformAnthropic, "claude-haiku-4-5", "messages.0.content", "max_tokens", `{"type":"message","stop_reason":"end_turn","content":[{"type":"text","text":"a longer reply"}],"usage":{"input_tokens":10,"output_tokens":1}}`, 500 * time.Millisecond},
		{PlatformGemini, "gemini-2.5-flash", "contents.0.parts.0.text", "generationConfig.maxOutputTokens", `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"a longer reply"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1}}`, 500 * time.Millisecond},
		{PlatformAntigravity, "gemini-3-flash-preview", "request.contents.0.parts.0.text", "request.generationConfig.maxOutputTokens", `data: {"response":{"candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"text":"OK"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":1,"totalTokenCount":11}}}` + "\n\n", 250 * time.Microsecond},
	} {
		t.Run(tc.platform, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				account := &Account{
					ID: 101, Platform: tc.platform, Type: AccountTypeAPIKey, GroupIDs: []int64{42}, Concurrency: 1,
					Status: StatusActive, Schedulable: true, Credentials: map[string]any{"api_key": "mock"},
				}
				if tc.platform == PlatformAntigravity {
					account.Type = AccountTypeOAuth
					account.Credentials = map[string]any{"access_token": "mock", "project_id": "test-project"}
				}
				repo := &mockAccountRepoForPlatform{accounts: []Account{*account}}
				upstream := &systemOneHTTPUpstream{do: func(req *http.Request) (*http.Response, error) {
					time.Sleep(3 * time.Second) // pre-dispatch work must be excluded
					require.NoError(t, MarkMonitorProbeDispatched(req.Context()))
					var payload io.Reader = req.Body
					if tc.platform == PlatformAntigravity {
						require.Equal(t, "gzip", req.Header.Get("Content-Encoding"))
						reader, err := gzip.NewReader(req.Body)
						require.NoError(t, err)
						defer reader.Close()
						payload = reader
					}
					body, err := io.ReadAll(payload)
					require.NoError(t, err)
					require.EqualValues(t, 1, gjson.GetBytes(body, tc.limitPath).Int())
					require.Equal(t, "Reply with OK.", gjson.GetBytes(body, tc.promptPath).String())
					r, w := io.Pipe()
					go func() {
						time.Sleep(tc.duration)
						_, _ = io.WriteString(w, tc.response)
						// The final payload is complete. A later empty EOF must not
						// extend that payload's exchange time.
						time.Sleep(2 * time.Second)
						_ = w.Close()
					}()
					contentType := "application/json"
					if tc.platform == PlatformAntigravity {
						contentType = "text/event-stream"
					}
					return MeasureMonitorProbeHTTP(req, func(outbound *http.Request) (*http.Response, error) {
						httptrace.ContextClientTrace(outbound.Context()).WroteHeaders()
						return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {contentType}}, Body: r}, nil
					})
				}}
				gateway := newSystemOneTestService(upstream)
				gateway.accountRepo = repo
				gateway.groupRepo = &mockGroupRepoForGateway{groups: map[int64]*Group{42: {ID: 42, Platform: tc.platform, Status: StatusActive}}}
				sender := &monitorProbeGatewaySender{
					concurrency: &monitorProbeAccountSlotStub{allowed: true}, gateway: gateway,
					gemini: &GeminiMessagesCompatService{cfg: gateway.cfg, accountRepo: repo, httpUpstream: upstream},
					antigravity: &AntigravityGatewayService{
						tokenProvider: &AntigravityTokenProvider{}, httpUpstream: upstream,
						settingService: NewSettingService(&antigravitySettingRepoStub{}, gateway.cfg),
					},
				}
				executor := monitorProbeExecutor{groups: monitorProbeGroupReaderStub{group: &Group{ID: 42, Platform: tc.platform, Status: StatusActive}}, sender: sender}
				out := executor.run(t.Context(), monitorProbeJob{groupID: 42, model: tc.model}, []string{tc.platform})
				require.Equal(t, "success", out.status, out.reason)
				require.NotNil(t, out.OutputTokens)
				require.EqualValues(t, 1, *out.OutputTokens)
				require.NotNil(t, out.DurationMs)
				require.Equal(t, float64(tc.duration)/float64(time.Millisecond), *out.DurationMs)
			})
		})
	}
}

func TestChannelMonitorV2ProbeConvertedChatOutputLimit(t *testing.T) {
	for _, account := range []*Account{rawChatCompletionsTestAccount(), nativeAnthropicTestAccount()} {
		for _, metered := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/metered=%t", account.Platform, metered), func(t *testing.T) {
				body := []byte(`{"model":"test","messages":[{"role":"user","content":"Reply with OK."}],"max_tokens":1,"stream":false}`)
				ctx := WithMonitorProbeContext(t.Context())
				c, _ := newMonitorProbeContext(ctx, "/v1/chat/completions", body)
				calls := 0
				upstream := &systemOneHTTPUpstream{do: func(req *http.Request) (*http.Response, error) {
					calls++
					payload, err := io.ReadAll(req.Body)
					require.NoError(t, err)
					field := "max_output_tokens"
					if strings.HasSuffix(req.URL.Path, "/messages") {
						field = "max_tokens"
					}
					require.Contains(t, string(payload), "Reply with OK.")
					require.EqualValues(t, 32, gjson.GetBytes(payload, field).Int())
					stream := `data: {"type":"response.completed","response":{"id":"resp_test","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"a longer test reply"}]}],"usage":{"output_tokens":1}}}` + "\n\n"
					if field == "max_tokens" {
						stream = strings.ReplaceAll(miniAnthropicSSEStream(), `"output_tokens":5`, `"output_tokens":1`)
					}
					if !metered {
						// The provider returned text but no metered output.
						stream = strings.ReplaceAll(stream, `"output_tokens":1`, `"input_tokens":1`)
					}
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}, nil
				}}
				cfg := rawChatCompletionsTestConfig()
				cfg.Gateway.MinOutputTokens = 32
				gateway := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
				result, err := gateway.ForwardAsChatCompletions(ctx, c, account, body, "", "")
				require.NoError(t, err)
				if metered {
					require.Equal(t, 1, result.Usage.OutputTokens)
				} else {
					require.Zero(t, result.Usage.OutputTokens)
				}
				require.Equal(t, 1, calls)
			})
		}
	}
}

func TestChannelMonitorV2ProbeGrokUsesRawChat(t *testing.T) {
	ctx := WithMonitorProbeContext(t.Context())
	body := []byte(`{"model":"grok","messages":[{"role":"user","content":"Reply with OK."}],"max_tokens":1,"stream":false}`)
	c, _ := newMonitorProbeContext(ctx, grokChatRawEndpoint, body)
	upstream := &systemOneHTTPUpstream{do: func(req *http.Request) (*http.Response, error) {
		require.Equal(t, grokChatRawEndpoint, req.URL.Path)
		payload, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.Equal(t, "Reply with OK.", gjson.GetBytes(payload, "messages.0.content").String())
		require.EqualValues(t, 1, gjson.GetBytes(payload, "max_tokens").Int())
		return &http.Response{
			StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"object":"chat.completion","choices":[{"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`)),
		}, nil
	}}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream, grokTokenProvider: &GrokTokenProvider{}}
	result, err := svc.ForwardAsChatCompletions(ctx, c, grokChatBridgeTestAccount(71), body, "", "")
	require.NoError(t, err)
	require.Equal(t, 1, result.Usage.OutputTokens)
}

func TestChannelMonitorV2ProbeCompositePoolUsesSelectedNativeProtocol(t *testing.T) {
	const model = "probe-alias"
	group := newGenericPoolTestGroup(42)
	providers := []string{PlatformOpenAI, PlatformAnthropic}
	credentials := map[string]any{"api_key": "fixture-key", "model_mapping": map[string]any{model: "claude-haiku-4-5"}}
	gw, _ := newGenericPoolTestService([]Account{
		genericPoolTestAccount(201, PlatformOpenAI, group.ID, 5, credentials, nil),
		genericPoolTestAccount(202, PlatformAnthropic, group.ID, 1, credentials, nil),
	}, group, &compositePoolTestCache{}, nil)
	sends := 0
	gw.httpUpstream = &systemOneHTTPUpstream{do: func(req *http.Request) (*http.Response, error) {
		require.Equal(t, "/v1/messages", req.URL.Path)
		require.NoError(t, MarkMonitorProbeDispatched(req.Context()))
		sends++
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"type":"message","stop_reason":"end_turn","content":[{"type":"text","text":"OK"}],"usage":{"output_tokens":1}}`))}, nil
	}}
	slots := &monitorProbeAccountSlotStub{allowed: true}
	e := monitorProbeExecutor{
		groups: monitorProbeGroupReaderStub{group: group},
		resolver: monitorProbeRouteResolverStub{decision: CompositeRouteDecision{
			Matched: true, GroupID: group.ID, PublicModel: model, Source: CompositeRouteSourceAccountPool,
			CandidatePlatforms: providers, RequiredClaimStrength: CompositeClaimExplicit,
		}},
		sender: &monitorProbeGatewaySender{gateway: gw, concurrency: slots},
	}
	out := e.run(t.Context(), monitorProbeJob{groupID: group.ID, model: model}, providers)
	require.Equal(t, "success", out.status, out.reason)
	require.EqualValues(t, 202, out.accountID)
	require.Equal(t, 1, sends)
	require.True(t, slots.released)
}
