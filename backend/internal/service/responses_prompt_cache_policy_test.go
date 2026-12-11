//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type responsesPolicyTestStore struct {
	reads   int
	enabled map[int64]bool
	err     error
}

func (r *responsesPolicyTestStore) GetResponsesPromptCacheKeyEnabled(_ context.Context, id int64) (bool, error) {
	r.reads++
	return r.enabled[id], r.err
}

func TestResponsesPromptCachePolicyRequestSnapshot(t *testing.T) {
	store := &responsesPolicyTestStore{enabled: map[int64]bool{2: true}}
	replica1 := &OpenAIGatewayService{responsesPromptCacheReader: store}
	replica2 := &OpenAIGatewayService{responsesPromptCacheReader: store}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	group := int64(2)
	apiKey := &APIKey{GroupID: &group, ID: 7, Group: &Group{ID: 2}} // stale auth projection
	c.Set("api_key", apiKey)
	capture := func(s *OpenAIGatewayService, in string) context.Context {
		return s.CaptureResponsesPromptCachePolicy(context.Background(), c, []byte(in))
	}
	out := func(ctx context.Context, body string) gjson.Result {
		t.Helper()
		final, err := applyResponsesPromptCachePolicy(ctx, []byte(body))
		require.NoError(t, err)
		return gjson.GetBytes(final, "prompt_cache_key")
	}
	const finalBody = `{"model":"model-upstream","prompt_cache_key":"compat-injected"}`
	c.Request.Header.Set("Session-Id", "session-1")
	incoming := `{"model":"alias","input":"hello"}`
	ctx := capture(replica1, incoming)
	derived := out(ctx, finalBody).Str
	require.Len(t, derived, 64)
	require.NotContains(t, derived, "session")
	c.Request.Header.Set("X-Request-Id", "unrelated")
	require.Equal(t, derived, out(capture(replica2, `{"input":["hello","next turn"]}`), finalBody).Str)
	store.enabled[group] = false
	require.False(t, out(capture(replica2, `{"prompt_cache_key":"client"}`), finalBody).Exists())
	require.Equal(t, derived, out(ctx, finalBody).Str, "ongoing attempt retains its received policy")
	store.enabled[group] = true
	require.Equal(t, " client key ", out(capture(replica1, `{"prompt_cache_key":" client key "}`), finalBody).Str)
	for _, in := range []string{`{}`, `{"prompt_cache_key":null}`, `{"prompt_cache_key":"  "}`} {
		require.Equal(t, derived, out(capture(replica2, in), finalBody).Str)
	}
	require.NotEqual(t, derived, out(ctx, `{"model":"second-model"}`).Str)
	c.Request.Header.Del("Session-Id")
	fallback := out(capture(replica2, incoming), finalBody).Str
	require.Len(t, fallback, 64)
	require.NotEqual(t, derived, fallback)
	require.Equal(t, fallback, out(capture(replica1, `{"tools":[{}]}`), finalBody).Str)
	apiKey.ID++
	require.NotEqual(t, fallback, out(capture(replica2, incoming), finalBody).Str)
	apiKey.ID--
	group++
	store.enabled[group] = true
	require.NotEqual(t, fallback, out(capture(replica1, incoming), finalBody).Str)

	c.Request.Header.Set("session-id", strings.Repeat("x", 256)+"A")
	longA := out(capture(replica1, incoming), finalBody).Str
	c.Request.Header.Set("session-id", strings.Repeat("x", 256)+"B")
	require.NotEqual(t, longA, out(capture(replica2, incoming), finalBody).Str)

	store.err = errors.New("primary unavailable")
	body, err := applyResponsesPromptCachePolicy(capture(replica2, incoming), []byte(finalBody))
	require.ErrorIs(t, err, store.err)
	require.Nil(t, body)
}

func TestResponsesPromptCachePolicyDistinguishesHTTPFromWS(t *testing.T) {
	group := int64(4)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	c.Set("api_key", &APIKey{ID: 5, GroupID: &group, Group: &Group{ID: group, ResponsesPromptCacheKeyEnabled: true}})
	svc := &OpenAIGatewayService{}
	payload := []byte(`{"type":"response.create","model":"outer","prompt_cache_key":"outer-key","response":{"model":"inner","prompt_cache_key":"inner-key"}}`)
	httpCtx := svc.CaptureResponsesPromptCachePolicy(c.Request.Context(), c, payload)
	wsCtx := svc.CaptureResponsesPromptCacheFramePolicy(c.Request.Context(), c, payload)
	wire := []byte(`{"type":"response.create","model":"outer","response":{"model":"inner"}}`)
	result, err := applyResponsesPromptCachePolicy(httpCtx, wire)
	require.NoError(t, err)
	require.Equal(t, "outer-key", gjson.GetBytes(result, "prompt_cache_key").Str)
	require.False(t, gjson.GetBytes(result, "response.prompt_cache_key").Exists())
	result, err = applyResponsesPromptCachePolicyToFrame(wsCtx, wire)
	require.NoError(t, err)
	require.Equal(t, "inner-key", gjson.GetBytes(result, "response.prompt_cache_key").Str)
	require.False(t, gjson.GetBytes(result, "prompt_cache_key").Exists())
	decoded := map[string]any{"type": "response.create", "model": "outer", "response": map[string]any{"model": "inner"}}
	require.NoError(t, applyResponsesPromptCachePolicyToMap(wsCtx, decoded))
	require.Equal(t, "inner-key", decoded["response"].(map[string]any)["prompt_cache_key"])
	require.NotContains(t, decoded, "prompt_cache_key")
}

func TestResponsesPromptCacheReadsOnlyForPossibleGeneration(t *testing.T) {
	ctx := context.Background()
	mixed := WithCompositeCandidatePlatforms(ctx, []string{PlatformAnthropic, PlatformGrok})
	native := WithCompositeCandidatePlatforms(ctx, []string{PlatformAnthropic, PlatformGemini})
	fallbackID := int64(9)
	for _, tc := range []struct {
		name, path string
		group      Group
		ctx        context.Context
		wantReads  int
	}{
		{"native Messages", "/v1/messages", Group{Platform: PlatformAnthropic}, ctx, 0},
		{"normal Responses", "/v1/responses", Group{Platform: PlatformOpenAI}, ctx, 1},
		{"native candidates", "/v1/messages", Group{Platform: PlatformComposite}, native, 0},
		{"mixed candidates", "/v1/messages", Group{Platform: PlatformComposite}, mixed, 1},
		{"native pin", "/v1/messages", Group{Platform: PlatformComposite}, WithResolvedTargetPlatform(mixed, PlatformGemini), 0},
		{"cross group fallback", "/v1/messages", Group{Platform: PlatformAnthropic, ClaudeCodeOnly: true, FallbackGroupID: &fallbackID}, ctx, 1},
		{"OpenAI compact", "/v1/responses/compact", Group{Platform: PlatformOpenAI}, ctx, 0},
		{"Grok compact conversion", "/v1/responses/compact", Group{Platform: PlatformGrok}, ctx, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &responsesPolicyTestStore{}
			svc := &OpenAIGatewayService{responsesPromptCacheReader: store}
			c := openAIChatSessionTestContext(tc.path, 17, nil, nil)
			tc.group.ID = 7
			c.Set("api_key", &APIKey{ID: 17, GroupID: &tc.group.ID, Group: &tc.group})
			next := svc.CaptureResponsesPromptCachePolicy(tc.ctx, c, []byte("{}"))
			require.Equal(t, tc.wantReads, store.reads)
			require.Equal(t, tc.wantReads > 0, next.Value(responsesPromptCachePolicyContextKey{}) != nil)
		})
	}
}

func TestResponsesPromptCacheLocalFailureSkipsAccountScoring(t *testing.T) {
	store := &responsesPolicyTestStore{err: errors.New("group database unavailable")}
	svc := &OpenAIGatewayService{responsesPromptCacheReader: store, rateLimitService: newOpenAIAdvancedSchedulerRateLimitService("true")}
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	account := &Account{ID: 101, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	group := &Group{ID: 7, Platform: PlatformOpenAI}
	c, ctx := cachePolicyHTTPContext(svc, "/v1/responses", nil, group)
	req, err := newResponsesHTTPPost(ctx, "https://example.org/v1/responses", []byte("{}"))
	require.NoError(t, err)
	_, httpErr := svc.doOpenAIUpstream(req, "", account)
	wsCtx := svc.CaptureResponsesPromptCacheFramePolicy(ctx, c, nil)
	_, wsErr := applyResponsesPromptCachePolicyToFrame(wsCtx, []byte("{}"))
	mapErr := applyResponsesPromptCachePolicyToMap(wsCtx, map[string]any{})

	imageBody := []byte(`{"model":"gpt-image-1","prompt":"draw"}`)
	images, imageCtx := cachePolicyHTTPContext(svc, "/v1/images/generations", imageBody, group)
	parsed, err := svc.ParseOpenAIImagesRequest(images, imageBody)
	require.NoError(t, err)
	imageAccount := &Account{ID: 102, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "test-token"}}
	_, imageErr := svc.ForwardImages(imageCtx, images, imageAccount, imageBody, parsed, "")
	for _, local := range []error{httpErr, wsErr, mapErr, imageErr} {
		require.ErrorIs(t, local, store.err)
		require.ErrorIs(t, local, errPrepareResponsesCachePolicy)
		svc.ReportOpenAIAccountScheduleResult(account, "model", false, nil, local)
	}
	svc.ReportOpenAIAccountScheduleResult(account, "model", false, nil, fmt.Errorf("blocked: %w", &OpenAIFastBlockedError{Message: "local policy unavailable"}))
	require.Zero(t, svc.SnapshotOpenAIAccountSchedulerMetrics().RuntimeStatsAccountCount)
	svc.ReportOpenAIAccountScheduleResult(account, "model", false, nil, errors.New("upstream unavailable"))
	score, _, _ := svc.openaiAccountStats.snapshot(account.ID)
	require.Positive(t, score)
}
