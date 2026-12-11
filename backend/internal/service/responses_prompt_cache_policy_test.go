//go:build unit

package service

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type responsesPolicyTestStore struct {
	enabled map[int64]bool
	err     error
}

func (r *responsesPolicyTestStore) GetResponsesPromptCacheKeyEnabled(_ context.Context, id int64) (bool, error) {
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
