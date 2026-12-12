//go:build unit

package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponsesChatFallbackActiveEffortMatchesSettlement(t *testing.T) {
	for _, tc := range []struct {
		initial, active string
		want            float64
	}{
		{"high", "low", 3}, {"low", "high", 9},
	} {
		t.Run(tc.initial+"_to_"+tc.active, func(t *testing.T) {
			const model = "gpt-5.4"
			g := &Group{ID: 92, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, RateMultiplier: 1,
				ModelPricing: []ChannelModelPricing{{Models: []string{model}, BillingMode: BillingModeToken, InputPrice: new(.01), OutputPrice: new(.02), ReasoningEffortMultipliers: map[string]float64{"high": 3, "low": 1}}}}
			key := &APIKey{ID: 1, GroupID: &g.ID, Group: g, User: &User{ID: 2}}
			ctx := context.WithValue(t.Context(), ctxkey.Group, g)
			body := []byte(fmt.Sprintf(`{"model":"gpt-5.4","reasoning":{"effort":%q},"input":[{"type":"configuration_update","reasoning":{"effort":%q}},{"role":"user","content":"hello"}],"stream":false}`, tc.initial, tc.active))
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body)).WithContext(ctx)
			c.Request.Header.Set("Content-Type", "application/json")
			upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"id":"chat_effort","object":"chat.completion","model":"gpt-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":100,"total_tokens":200}}`))}}
			account := forceChatResponsesFallbackAccount()
			gateway := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			result, err := gateway.Forward(ctx, c, account, body)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.NotNil(t, result.ReasoningEffort)
			usage := &openAIRecordUsageLogRepoStub{inserted: true}
			billing := newOpenAIRecordUsageServiceForTest(usage, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
			billing.resolver = NewModelPricingResolver(nil, billing.billingService)
			require.NoError(t, billing.RecordUsage(ctx, &OpenAIRecordUsageInput{APIKey: key, User: key.User, Account: account, Result: result}))
			require.NotNil(t, usage.lastLog)
			wire := gjson.GetBytes(upstream.lastBody, "reasoning_effort").String()
			t.Logf("active=%s wire=%s recorded=%s cost=%.2f", tc.active, wire, *result.ReasoningEffort, usage.lastLog.ActualCost)
			require.InDelta(t, tc.want, usage.lastLog.ActualCost, 1e-10)
			require.Equal(t, tc.active, *result.ReasoningEffort)
			require.Equal(t, tc.active, wire)
		})
	}
}

func TestMessagesGPT63SuffixEffortPolicy(t *testing.T) {
	for _, tc := range []struct {
		policy string
		deny   bool
	}{{ReasoningEffortOverLimitDeny, true}, {ReasoningEffortOverLimitDowngrade, false}} {
		t.Run(tc.policy, func(t *testing.T) {
			body := []byte(`{"model":"gpt-6.3-astra-max","max_tokens":1024,"messages":[{"role":"user","content":"Hello"}]}`)
			upstream := &httpUpstreamRecorder{resp: openAICompatSSECompletedResponse("resp_effort", "gpt-6.3-astra")}
			account := rawChatCompletionsTestAccount()
			account.Extra = map[string]any{"openai_responses_supported": true}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
			ctx := WithOpenAIReasoningEffortPolicyForMessages(c.Request.Context(), body, "high", nil, tc.policy)
			result, err := svc.ForwardAsAnthropic(ctx, c, account, body, "", "")
			t.Logf("policy=%s status=%d sent=%d model=%s effort=%s", tc.policy, rec.Code, len(upstream.requests), gjson.GetBytes(upstream.lastBody, "model").String(), gjson.GetBytes(upstream.lastBody, "reasoning.effort").String())
			if tc.deny {
				require.Error(t, err)
				require.Equal(t, http.StatusForbidden, rec.Code)
				require.Empty(t, upstream.requests)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Len(t, upstream.requests, 1)
			require.Equal(t, "high", gjson.GetBytes(upstream.lastBody, "reasoning.effort").String())
			require.NotNil(t, result.ReasoningEffort)
			require.Equal(t, "high", *result.ReasoningEffort)
		})
	}
}

func TestPassthroughUsesFinalWireModelForEffort(t *testing.T) {
	for _, tc := range []struct{ path, request, wire, mapped, want string }{
		{"/v1/responses", "gpt-6.3-astra", "gpt-6.3-astra", "gpt-5.4", "max"},
		{"/v1/responses/compact", "gpt-5.4", "gpt-6.3-astra", "gpt-5.4", "max"},
		{"/v1/responses/compact", "gpt-6.3-astra", "gpt-5.4", "gpt-6.3-astra", "xhigh"},
	} {
		t.Run(tc.path+"/"+tc.request, func(t *testing.T) {
			account := rawChatCompletionsTestAccount()
			account.Extra = map[string]any{"openai_passthrough": true, "openai_responses_supported": true}
			account.Credentials["model_mapping"] = map[string]any{tc.request: tc.mapped}
			account.Credentials["compact_model_mapping"] = map[string]any{tc.request: tc.wire}
			body := []byte(fmt.Sprintf(`{"model":%q,"stream":false,"reasoning":{"effort":"max"},"input":[{"role":"user","content":"hi"}]}`, tc.request))
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			reply := fmt.Sprintf(`{"id":"resp_effort","status":"completed","model":%q,"usage":{"input_tokens":2,"output_tokens":3}}`, tc.wire)
			upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(reply))}}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			result, err := svc.Forward(t.Context(), c, account, body)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, tc.wire, gjson.GetBytes(upstream.lastBody, "model").String())
			require.NotNil(t, result.ReasoningEffort)
			t.Logf("actual model=%s wire effort=%s recorded=%s", tc.wire, gjson.GetBytes(upstream.lastBody, "reasoning.effort").String(), *result.ReasoningEffort)
			require.Equal(t, tc.want, *result.ReasoningEffort)
		})
	}
}

func TestCompactCooldownFollowsPassthroughTarget(t *testing.T) {
	const requested, normal, compact = "gpt-6.2-astra", "gpt-6.2-sol", "gpt-6.1-sol"
	account := openAICapacityShedModelRuleAccount(AccountTypeAPIKey)
	account.Extra = map[string]any{"openai_passthrough": true, "openai_responses_supported": true, "openai_compact_mode": "force_on"}
	account.Credentials["model_mapping"] = map[string]any{requested: normal}
	account.Credentials["compact_model_mapping"] = map[string]any{requested: compact}
	ctx := WithOpenAIForwardModel(t.Context(), requested, true)
	check := func(ctx context.Context, isCompact bool) string {
		return openAICompatibleAccountEligibilityFailureReasonBeforeProfit(ctx, account, PlatformOpenAI, requested, isCompact, OpenAIEndpointCapabilityResponses)
	}
	require.Empty(t, check(ctx, true))
	require.Equal(t, compact, resolveOpenAICompactFallbackModelWithConfig(nil, account, requested))
	setAccountModelRateLimitSnapshot(account, requested, time.Now().Add(time.Hour), "test", time.Now())
	require.Equal(t, "model_rate_limited", check(t.Context(), false))
	require.Empty(t, check(ctx, true))
	setAccountModelRateLimitSnapshot(account, compact, time.Now().Add(time.Hour), "test", time.Now())
	require.Equal(t, "model_rate_limited", check(ctx, true))
}
