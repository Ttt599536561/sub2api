//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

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
		status                      int
		busy, veto, missingKey      bool
	}{
		{name: "completed", model: model, response: valid, status: 200, want: "success"},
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
