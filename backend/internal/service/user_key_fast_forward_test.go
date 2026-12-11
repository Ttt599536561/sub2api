//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestUserKeyFastForwardAndSettle(t *testing.T) {
	const model = "gpt-5.4"
	price, free, fastRate, flexRate, accountRate := .01, 0., 5., .5, .4
	group := &Group{ID: 801, Platform: PlatformOpenAI, Hydrated: true, Status: StatusActive, RateMultiplier: 1, AllowUserKeyFast: true,
		ModelPricing: []ChannelModelPricing{{Models: []string{model}, BillingMode: BillingModeToken, InputPrice: &price, OutputPrice: &free, FastMultiplier: &fastRate, FlexMultiplier: &flexRate}}}
	user := &User{ID: 71}
	k1 := &APIKey{ID: 12, UserID: user.ID, User: user, Group: group, GroupID: &group.ID, UserFastEnabled: true}
	disabledK1 := *k1
	disabledK1.UserFastEnabled = false
	k2 := &APIKey{ID: 13, UserID: user.ID, User: user, Group: group, GroupID: &group.ID}
	account := &Account{ID: 41, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
		Concurrency: 1, RateMultiplier: &accountRate, Credentials: map[string]any{"api_key": "sk-test"}, Extra: map[string]any{"openai_responses_supported": true}}

	for _, tc := range []struct {
		name, route, observed                       string
		key                                         *APIKey
		stream, passthrough, rejected, chatUpstream bool
		globalAction                                string
		userRate, userCharge, accountCharge         float64
	}{
		{name: "priority_echo", route: "responses", observed: "priority", key: k1, userRate: 1, userCharge: 2, accountCharge: 2},
		{name: "upstream_ignores", route: "responses", key: k1, userRate: 1, userCharge: 2, accountCharge: 2},
		{name: "default_echo", route: "responses", observed: "default", key: k1, userRate: .6, userCharge: 1.2, accountCharge: .4},
		{name: "other_key", route: "responses", observed: "default", key: k2, userRate: .6, userCharge: .6, accountCharge: .4},
		{name: "other_key_undiscounted", route: "responses", key: k2, userRate: 1, userCharge: 1, accountCharge: .4},
		{name: "streaming", route: "responses", observed: "default", stream: true, key: k1, userRate: .6, userCharge: 1.2, accountCharge: .4},
		{name: "passthrough", route: "responses", passthrough: true, observed: "default", key: k1, userRate: .6, userCharge: 1.2, accountCharge: .4},
		{name: "chat_via_responses", route: "chat/completions", observed: "default", key: k1, userRate: .6, userCharge: 1.2, accountCharge: .4},
		{name: "messages_via_responses", route: "messages", observed: "default", key: k1, userRate: .6, userCharge: 1.2, accountCharge: .4},
		{name: "responses_via_chat", route: "responses", chatUpstream: true, observed: "default", key: k1, userRate: .6, userCharge: 1.2, accountCharge: .4},
		{name: "messages_via_chat", route: "messages", chatUpstream: true, observed: "default", key: k1, userRate: .6, userCharge: 1.2, accountCharge: .4},
		{name: "native_chat", route: "chat/completions", chatUpstream: true, observed: "default", key: k1, userRate: .6, userCharge: 1.2, accountCharge: .4},
		{name: "filter", route: "responses", globalAction: BetaPolicyActionFilter, observed: "default", key: k1, userRate: .6, userCharge: .6, accountCharge: .4},
		{name: "filter_and_lower_account_tier", route: "responses", globalAction: BetaPolicyActionFilter, observed: "flex", key: k1, userRate: .6, userCharge: .6, accountCharge: .2},
		{name: "global_block", route: "responses", globalAction: BetaPolicyActionBlock, key: k1},
		{name: "disabled_k1", route: "responses", key: &disabledK1, userRate: .6, userCharge: .6, accountCharge: .4},
		{name: "upstream_rejection", route: "responses", rejected: true, key: k1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := &openAIRecordUsageLogRepoStub{inserted: true}
			users := &openAIRecordUsageUserRepoStub{}
			svc := newOpenAIRecordUsageServiceForTest(logs, users, &openAIRecordUsageSubRepoStub{}, &openAIUserGroupRateRepoStub{rate: &tc.userRate})
			svc.resolver = NewModelPricingResolver(nil, svc.billingService)
			repo := &openAIFastPolicyRepoStub{values: map[string]string{}}
			svc.settingService = NewSettingService(repo, svc.cfg)
			if tc.globalAction != "" {
				policy := openAIFastFilterPriorityPolicy()
				policy.Rules[0].Action = tc.globalAction
				rules, err := json.Marshal(policy)
				require.NoError(t, err)
				repo.values[SettingKeyOpenAIFastPolicySettings] = string(rules)
			}
			accountCopy := *account
			account := &accountCopy
			account.Extra = map[string]any{"openai_responses_supported": true, "openai_passthrough": tc.passthrough}
			if tc.chatUpstream {
				account.Extra = forceChatResponsesFallbackAccount().Extra
			}
			payload := fmt.Sprintf(`{"id":"resp_fast","object":"response","model":"%s","status":"completed","service_tier":"%s","output":[],"usage":{"input_tokens":100,"output_tokens":0}}`, model, tc.observed)
			resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}}
			if tc.chatUpstream {
				payload = fmt.Sprintf(`{"id":"chat_fast","object":"chat.completion","model":"%s","service_tier":"%s","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":0,"total_tokens":100}}`, model, tc.observed)
			} else if tc.stream || tc.route != "responses" {
				resp.Header.Set("Content-Type", "text/event-stream")
				payload = "data: " + `{"type":"response.completed","response":` + payload + "}\n\ndata: [DONE]\n\n"
			}
			if tc.rejected {
				resp.StatusCode = 400
				payload = `{"error":{"message":"unsupported service tier","type":"invalid_request_error"}}`
			}
			resp.Body = io.NopCloser(strings.NewReader(payload))
			upstream := &httpUpstreamRecorder{resp: resp}
			svc.httpUpstream = upstream
			ctx := ApplyAPIKeyFastModeToContext(context.WithValue(context.Background(), ctxkey.Group, group), tc.key)
			bodyMap := map[string]any{"model": model, "stream": tc.stream}
			if tc.route == "responses" {
				bodyMap["input"] = "hello"
			} else {
				bodyMap["messages"] = []map[string]string{{"role": "user", "content": "hello"}}
			}
			if tc.name == "default_echo" {
				bodyMap["service_tier"] = "default"
			}
			body, err := json.Marshal(bodyMap)
			require.NoError(t, err)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/"+tc.route, nil).WithContext(ctx)
			var result *OpenAIForwardResult
			switch tc.route {
			case "chat/completions":
				result, err = svc.ForwardAsChatCompletions(ctx, c, account, body, "", "")
			case "messages":
				result, err = svc.ForwardAsAnthropic(ctx, c, account, body, "", "")
			default:
				result, err = svc.Forward(ctx, c, account, body)
			}
			wantTier := ""
			if tc.globalAction == BetaPolicyActionBlock {
				require.Error(t, err)
				require.Nil(t, upstream.lastReq)
				require.Nil(t, result)
				require.Zero(t, users.deductCalls)
				return
			}
			if tc.key.UserFastEnabled && tc.globalAction != BetaPolicyActionFilter {
				wantTier = "priority"
			}
			require.Equal(t, wantTier, gjson.GetBytes(upstream.lastBody, "service_tier").String())
			if tc.rejected {
				require.Error(t, err)
				require.Nil(t, result)
				require.Zero(t, users.deductCalls)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, tc.observed, result.UpstreamResponseServiceTier)
			require.Equal(t, tc.key.UserFastEnabled, result.userKeyFastPolicy)
			require.NoError(t, svc.RecordUsage(ctx, &OpenAIRecordUsageInput{Result: result, APIKey: tc.key, User: user, Account: account}))
			require.Equal(t, tc.key.ID, logs.lastLog.APIKeyID)
			require.Equal(t, wantTier, optionalStringValue(logs.lastLog.ServiceTier))
			require.InDelta(t, tc.userCharge, users.lastAmount, 1e-10)
			require.InDelta(t, tc.userCharge, logs.lastLog.ActualCost, 1e-10)
			require.InDelta(t, tc.accountCharge, logs.lastLog.TotalCost**logs.lastLog.AccountRateMultiplier, 1e-10)
		})
	}
}

func TestUserKeyFastResponseModelPricingAtStandard(t *testing.T) {
	// At priority the reported model is cheaper, while at Standard the
	// requested model is cheaper. Apply each tier's existing adoption rule.
	const requested, reported = "gpt-5.4", "gpt-5.5"
	inA, inB, fastA, fastB := .01, .02, 9.0, 2.0
	group := &Group{ID: 42, Platform: PlatformOpenAI, RateMultiplier: 1, AllowUserKeyFast: true,
		ModelPricing: []ChannelModelPricing{
			{Models: []string{requested}, BillingMode: BillingModeToken, InputPrice: &inA, FastMultiplier: &fastA},
			{Models: []string{reported}, BillingMode: BillingModeToken, InputPrice: &inB, FastMultiplier: &fastB},
		}}
	key := &APIKey{ID: 21, GroupID: &group.ID, Group: group, UserFastEnabled: true}
	account := &Account{ID: 5, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	logs := &openAIRecordUsageLogRepoStub{inserted: true}
	users := &openAIRecordUsageUserRepoStub{}
	svc := newOpenAIRecordUsageServiceForTest(logs, users, &openAIRecordUsageSubRepoStub{}, nil)
	svc.resolver = NewModelPricingResolver(nil, svc.billingService)
	tier := OpenAIFastTierPriority
	err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		APIKey: key, User: &User{ID: 19}, Account: account,
		Result: &OpenAIForwardResult{RequestID: "response_tier_crossover", Model: requested, UpstreamModel: requested,
			userKeyFastPolicy: true, ServiceTier: &tier, UpstreamResponseServiceTier: tier,
			UpstreamResponseModel: reported, Usage: OpenAIUsage{InputTokens: 100}},
		ChannelUsageFields: ChannelUsageFields{BillingModelSource: BillingModelSourceResponse},
	})
	require.NoError(t, err)
	require.InDelta(t, 4, logs.lastLog.TotalCost, 1e-10)
	require.InDelta(t, 2, users.lastAmount, 1e-10)
}
