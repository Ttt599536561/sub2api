//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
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
		name, model, response, want, custom string
		status                              int
		busy, veto, missingKey              bool
	}{
		{name: "completed", model: model, response: valid, status: 200, want: "success"},
		{name: "custom with real usage", model: model, response: `{"answers":{"probe":{"type":"noul","noul":0.75}},"usage":{"output_tokens":12}}`, status: 200, want: "success", custom: "probe A\nline 2"},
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
				instructions := "Is this a connection test?"
				if tc.custom != "" {
					instructions = tc.custom
				}
				require.Equal(t, instructions, gjson.GetBytes(body, "questions.probe.instructions").String())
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
			got := executor.run(ctx, monitorProbeJob{groupID: 42, model: tc.model, CustomPrompt: tc.custom}, []string{PlatformTypeSafe})
			require.Equal(t, tc.want, got.status)
			if tc.custom != "" {
				require.EqualValues(t, 12, *got.OutputTokens)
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
				require.Equal(t, "stop", gjson.GetBytes(rec.Body.Bytes(), "choices.0.finish_reason").String())
			}
		})
	}
}

func TestChannelMonitorV2ProbeNativeTextPrompts(t *testing.T) {
	const custom = "Write a longer reply.\nInclude a quote: \"yes\"."
	for _, tc := range []struct {
		platform, model, promptPath, limitPath, response string
	}{
		{PlatformAnthropic, "claude-haiku-4-5", "messages.0.content", "max_tokens", `{"type":"message","stop_reason":"end_turn","content":[{"type":"text","text":"a longer reply"}],"usage":{"input_tokens":10,"output_tokens":3}}`},
		{PlatformGemini, "gemini-2.5-flash", "contents.0.parts.0.text", "generationConfig.maxOutputTokens", `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"a longer reply"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":3}}`},
	} {
		for _, prompt := range []string{"", custom} {
			t.Run(tc.platform+prompt, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					account := &Account{
						ID: 101, Platform: tc.platform, Type: AccountTypeAPIKey, GroupIDs: []int64{42}, Concurrency: 1,
						Status: StatusActive, Schedulable: true, Credentials: map[string]any{"api_key": "mock"},
					}
					repo := &mockAccountRepoForPlatform{accounts: []Account{*account}}
					upstream := &systemOneHTTPUpstream{do: func(req *http.Request) (*http.Response, error) {
						time.Sleep(3 * time.Second) // pre-dispatch work must be excluded
						require.NoError(t, MarkMonitorProbeDispatched(req.Context()))
						body, err := io.ReadAll(req.Body)
						require.NoError(t, err)
						want := prompt
						if want == "" {
							want = "Reply with OK."
							require.EqualValues(t, 1, gjson.GetBytes(body, tc.limitPath).Int())
						} else {
							require.Greater(t, gjson.GetBytes(body, tc.limitPath).Int(), int64(1))
						}
						require.Equal(t, want, gjson.GetBytes(body, tc.promptPath).String())
						content := tc.response
						if prompt == "" {
							content = strings.Replace(content, `":3}`, `":1}`, 1)
						}
						r, w := io.Pipe()
						go func() {
							if prompt == "" {
								time.Sleep(time.Second / 2)
							} else {
								time.Sleep(250 * time.Microsecond)
							}
							_, _ = io.WriteString(w, content)
							_ = w.Close()
						}()
						return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: r}, nil
					}}
					gateway := newSystemOneTestService(upstream)
					gateway.accountRepo = repo
					gateway.groupRepo = &mockGroupRepoForGateway{groups: map[int64]*Group{42: {ID: 42, Platform: tc.platform, Status: StatusActive}}}
					sender := &monitorProbeGatewaySender{
						concurrency: &monitorProbeAccountSlotStub{allowed: true}, gateway: gateway,
						gemini: &GeminiMessagesCompatService{cfg: gateway.cfg, accountRepo: repo, httpUpstream: upstream},
					}
					executor := monitorProbeExecutor{groups: monitorProbeGroupReaderStub{group: &Group{ID: 42, Platform: tc.platform, Status: StatusActive}}, sender: sender}
					out := executor.run(t.Context(), monitorProbeJob{groupID: 42, model: tc.model, CustomPrompt: prompt}, []string{tc.platform})
					require.Equal(t, "success", out.status, out.reason)
					require.NotNil(t, out.OutputTokens)
					if prompt == "" {
						require.EqualValues(t, 1, *out.OutputTokens)
					} else {
						require.EqualValues(t, 3, *out.OutputTokens)
					}
					require.NotNil(t, out.DurationMs)
					if prompt == "" {
						require.Equal(t, 500.0, *out.DurationMs)
					} else {
						require.Equal(t, 0.25, *out.DurationMs)
					}
				})
			})
		}
	}
}

func TestChannelMonitorV2ProbeConvertedChatOutputLimit(t *testing.T) {
	for _, account := range []*Account{rawChatCompletionsTestAccount(), nativeAnthropicTestAccount()} {
		for _, prompt := range []string{"", "longer output"} {
			t.Run(account.Platform+prompt, func(t *testing.T) {
				body := monitorProbeMessagesBody("test", prompt)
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
					_, limit := monitorProbeText(prompt)
					require.EqualValues(t, limit, gjson.GetBytes(payload, field).Int())
					stream := `data: {"type":"response.completed","response":{"id":"resp_test","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"a longer test reply"}]}],"usage":{"output_tokens":1}}}` + "\n\n"
					if field == "max_tokens" {
						stream = strings.ReplaceAll(miniAnthropicSSEStream(), `"output_tokens":5`, `"output_tokens":1`)
					}
					if prompt != "" {
						// The provider returned text but no metered output.
						stream = strings.ReplaceAll(stream, `"output_tokens":1`, `"input_tokens":1`)
					}
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream))}, nil
				}}
				gateway := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
				result, err := gateway.ForwardAsChatCompletions(ctx, c, account, body, "", "")
				require.NoError(t, err)
				if prompt == "" {
					require.Equal(t, 1, result.Usage.OutputTokens)
				} else {
					require.Zero(t, result.Usage.OutputTokens)
				}
				require.Equal(t, 1, calls)
			})
		}
	}
}
