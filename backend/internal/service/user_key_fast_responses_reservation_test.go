//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestUserKeyFastResponsesReservationMatchesFinalWireModel(t *testing.T) {
	const imageModel, original, compact = "gpt-image-2", "gpt-5.4", "gpt-5.5"
	t.Setenv("SUB2API_IMAGES_MAIN_MODEL", "gpt-5.6-luna")
	for _, tc := range []struct {
		name, model, path, body, scopedModel, action, response string
		firstModel, finalModel, finalTier                      string
		want                                                   float64
		retry, passthrough                                     bool
		imageHost                                              string
		imageRate                                              float64
	}{
		{name: "image tool runs on text model", model: imageModel, path: "/v1/responses",
			body: `{"model":"gpt-image-2","input":"draw"}`, scopedModel: imageModel, action: BetaPolicyActionBlock,
			response:   `{"id":"img","status":"completed","output":[{"id":"ig1","type":"image_generation_call","status":"completed","result":"one"}],"usage":{"input_tokens":1}}`,
			firstModel: "gpt-5.6-luna", finalModel: "gpt-5.6-luna", finalTier: "priority", want: 2},
		{name: "discounted image price on image-capable host", model: imageModel, path: "/v1/responses",
			body: `{"model":"gpt-image-2","input":"draw","tools":[{"type":"image_generation"}]}`, scopedModel: imageModel, action: BetaPolicyActionBlock,
			response:  `{"id":"img","status":"completed","output":[{"id":"ig1","type":"image_generation_call","status":"completed","result":"one"}],"usage":{"input_tokens":1}}`,
			imageHost: "gpt-5.6-luna", imageRate: 0.1, firstModel: "gpt-5.6-luna", finalModel: "gpt-5.6-luna", finalTier: "priority", want: 0.2},
		{name: "Spark strips image tool and settles as text", model: imageModel, path: "/v1/responses",
			body: `{"model":"gpt-image-2","input":"draw","tools":[{"type":"image_generation"}]}`, scopedModel: imageModel, action: BetaPolicyActionBlock,
			response:  `{"id":"text","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}],"usage":{"input_tokens":1,"output_tokens":1}}`,
			imageHost: "gpt-5.3-codex-spark", imageRate: 0.1, firstModel: "gpt-5.3-codex-spark", finalModel: "gpt-5.3-codex-spark", finalTier: "priority", want: 2},
		{name: "filtered host model", model: imageModel, path: "/v1/responses",
			body: `{"model":"gpt-image-2","input":"draw"}`, scopedModel: "gpt-5.6-luna", action: BetaPolicyActionFilter,
			response:   `{"id":"img","status":"completed","output":[{"id":"ig1","type":"image_generation_call","status":"completed","result":"one"}],"usage":{"input_tokens":1}}`,
			firstModel: "gpt-5.6-luna", finalModel: "gpt-5.6-luna", want: 1},
		{name: "native compact changes tier on retry", model: original, path: "/v1/responses",
			body: `{"model":"gpt-5.4","input":[{"type":"compaction_trigger"}]}`, scopedModel: original, action: BetaPolicyActionFilter,
			response:   `{"id":"compact","status":"completed","output":[],"usage":{"input_tokens":1}}`,
			firstModel: original, finalModel: compact, finalTier: "priority", want: 2, retry: true},
		{name: "passthrough compact changes tier on retry", model: original, path: "/v1/responses",
			body: `{"model":"gpt-5.4","input":[{"type":"compaction_trigger"}]}`, scopedModel: original, action: BetaPolicyActionFilter,
			response:   `{"id":"compact","status":"completed","output":[],"usage":{"input_tokens":1}}`,
			firstModel: original, finalModel: compact, finalTier: "priority", want: 2, retry: true, passthrough: true},
		{name: "legacy compact uses configured model on first attempt", model: original, path: "/v1/responses/compact",
			body: `{"model":"gpt-5.4","input":[]}`, scopedModel: compact, action: BetaPolicyActionFilter,
			response:   `{"id":"compact","status":"completed","output":[],"usage":{"input_tokens":1}}`,
			firstModel: compact, finalModel: compact, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			price := 1.0
			logs := &openAIRecordUsageLogRepoStub{inserted: true}
			users := &openAIRecordUsageUserRepoStub{}
			svc := newOpenAIRecordUsageServiceForTest(logs, users, &openAIRecordUsageSubRepoStub{}, nil)
			svc.resolver = NewModelPricingResolver(nil, svc.billingService)
			svc.settingService = NewSettingService(&openAIFastPolicyRepoStub{values: map[string]string{}}, svc.cfg)
			svc.cfg.Gateway.OpenAICompactModel = compact
			group := &Group{ID: 42, Platform: PlatformOpenAI, Hydrated: true, Status: StatusActive, RateMultiplier: 1, AllowUserKeyFast: true, AllowImageGeneration: true,
				ModelPricing: []ChannelModelPricing{{Models: []string{tc.model}, BillingMode: BillingModePerRequest, PerRequestPrice: &price}}}
			if tc.imageHost != "" {
				t.Setenv("SUB2API_IMAGES_MAIN_MODEL", tc.imageHost)
				group.ImageRateIndependent = true
				group.ImageRateMultiplier = tc.imageRate
			}
			user := &User{ID: 11}
			key := &APIKey{ID: 2, GroupID: &group.ID, Group: group, UserID: user.ID, User: user, UserFastEnabled: true}
			account := Account{ID: 5, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Credentials: map[string]any{"api_key": "test"},
				Extra: map[string]any{"openai_responses_supported": true, "openai_passthrough": tc.passthrough, "openai_compact_supported": true}}
			ctx := ApplyAPIKeyFastModeToContext(context.WithValue(context.Background(), ctxkey.Group, group), key)
			ctx = withOpenAIFastPolicyContext(ctx, &OpenAIFastPolicySettings{Rules: []OpenAIFastPolicyRule{{Action: tc.action, Scope: BetaPolicyScopeAll, ServiceTier: "priority", ModelWhitelist: []string{tc.scopedModel}, FallbackAction: BetaPolicyActionPass}}})
			body := []byte(tc.body)
			imageOnly, tool := OpenAIResponsesImageOnlyEstimate(tc.model, body)
			req := InflightEstimateRequest{Kind: InflightEstimateToken, Model: tc.model, OpenAIHTTPResponses: true, ImageOnlyRequest: imageOnly, ImageToolModel: tool,
				OpenAICompactPath: tc.path == "/v1/responses/compact", OpenAICompactionFallback: HasCompactionTriggerInInput(body), BodyBytes: len(body)}
			if !req.OpenAICompactPath {
				withoutSnapshot, priced := svc.EstimateInflightReservation(ctx, key, req)
				require.False(t, priced)
				require.GreaterOrEqual(t, withoutSnapshot, tc.want)
			}
			cache := &inflightSnapshotCacheStub{byBucket: map[string][]Account{inflightBucketKey(group.ID, PlatformOpenAI): {account}}}
			svc.schedulerSnapshot = NewSchedulerSnapshotService(cache, nil, &inflightCountingAccountRepo{}, nil, svc.cfg)
			quoted, priced := svc.EstimateInflightReservation(ctx, key, req)
			require.True(t, priced)
			require.Equal(t, tc.want, quoted)

			upstream := &httpUpstreamRecorder{}
			makeResponse := func(status int, payload string) *http.Response {
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(payload))}
			}
			if tc.retry {
				upstream.responses = append(upstream.responses, makeResponse(http.StatusBadRequest, `{"error":{"code":"context_length_exceeded","message":"context window exceeded"}}`))
			}
			upstream.responses = append(upstream.responses, makeResponse(http.StatusOK, tc.response))
			svc.httpUpstream = upstream
			c := newOpenAICompactFallbackTestContext(t, tc.path)
			c.Request = c.Request.WithContext(ctx)
			c.Set("api_key", key)
			result, err := svc.Forward(ctx, c, &account, body)
			require.NoError(t, err)
			require.Equal(t, tc.firstModel, gjson.GetBytes(upstream.bodies[0], "model").String())
			require.Equal(t, tc.finalModel, gjson.GetBytes(upstream.lastBody, "model").String())
			require.Equal(t, tc.finalTier, gjson.GetBytes(upstream.lastBody, "service_tier").String())
			if tc.imageHost != "" {
				sentImageTool := openAIRequestBodyHasImageGenerationDeclaration(upstream.lastBody)
				require.Equal(t, !isCodexSparkModel(tc.imageHost), sentImageTool)
			}
			require.NoError(t, svc.RecordUsage(ctx, &OpenAIRecordUsageInput{APIKey: key, User: user, Account: &account, Result: result}))
			require.Equal(t, tc.want, users.lastAmount)
			require.Equal(t, quoted, logs.lastLog.ActualCost)
		})
	}
}

// Account mappings can select a different wire model even when the customer's
// per-request price is fixed. Missing route information cannot prove a block.
func TestUserKeyFastFixedPriceWithoutAccountRoute(t *testing.T) {
	const model = "gpt-image-2"
	const gid = int64(75)
	price := 1.0
	channel := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{gid}, BillingModelSource: BillingModelSourceRequested,
		ModelPricing: []ChannelModelPricing{{Platform: PlatformOpenAI, Models: []string{model}, BillingMode: BillingModePerRequest, PerRequestPrice: &price}}}
	channels := newTestChannelService(makeStandardRepo(channel, map[int64]string{gid: PlatformOpenAI}))
	svc := newOpenAIRecordUsageServiceForTest(&openAIRecordUsageLogRepoStub{}, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	svc.channelService = channels
	svc.resolver = NewModelPricingResolver(channels, svc.billingService)
	group := &Group{ID: gid, Platform: PlatformOpenAI, AllowUserKeyFast: true, RateMultiplier: 1}
	key := &APIKey{User: &User{ID: 1}, Group: group, GroupID: &group.ID, UserFastEnabled: true}
	ctx := withOpenAIFastPolicyContext(context.Background(), &OpenAIFastPolicySettings{Rules: []OpenAIFastPolicyRule{{Action: BetaPolicyActionBlock, Scope: BetaPolicyScopeAll, ServiceTier: "priority", ModelWhitelist: []string{model}, FallbackAction: BetaPolicyActionPass}}})
	req := InflightEstimateRequest{Model: model, OpenAIHTTPResponses: true, ImageOnlyRequest: true, Kind: InflightEstimateToken}
	for _, tc := range []struct {
		name string
		repo AccountRepository
	}{{"no snapshot or repository", nil}, {"unavailable repository", unavailableUserFastAccounts{}}} {
		t.Run(tc.name, func(t *testing.T) {
			svc.accountRepo = tc.repo
			cost, priced := svc.EstimateInflightReservation(ctx, key, req)
			require.True(t, priced, "the fixed channel price proves the maximum")
			require.Equal(t, 2., cost)
		})
	}
}

type unavailableUserFastAccounts struct{ AccountRepository }

func (unavailableUserFastAccounts) ListSchedulableByGroupIDAndPlatform(context.Context, int64, string) ([]Account, error) {
	return nil, context.DeadlineExceeded
}
