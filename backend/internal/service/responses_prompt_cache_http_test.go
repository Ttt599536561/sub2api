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

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type cachePolicyTestHTTPClient struct {
	HTTPUpstream
	client *http.Client
}

func (u cachePolicyTestHTTPClient) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.client.Do(req)
}

type cachePolicyWireRequest struct {
	path string
	body []byte
}

func newCachePolicyHTTPTest(t *testing.T, respond func(http.ResponseWriter, cachePolicyWireRequest)) (*OpenAIGatewayService, *Account, <-chan cachePolicyWireRequest) {
	t.Helper()
	requests := make(chan cachePolicyWireRequest, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read upstream request: %v", err)
			return
		}
		received := cachePolicyWireRequest{r.URL.Path, body}
		requests <- received
		if respond != nil {
			respond(w, received)
			return
		}
		const response = `{"id":"resp_policy","object":"response","model":"gpt-5.4","status":"completed","output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1}}`
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			fmt.Fprint(w, `{"id":"chatcmpl_1","object":"chat.completion","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
		case gjson.GetBytes(body, "stream").Bool():
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":%s}\n\n", response)
		default:
			fmt.Fprint(w, response)
		}
	}))
	t.Cleanup(server.Close)
	account := rawChatCompletionsTestAccount()
	account.Credentials["base_url"] = server.URL
	account.Extra = map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)}
	return &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: cachePolicyTestHTTPClient{client: server.Client()}}, account, requests
}

func forwardCachePolicyRequest(s *OpenAIGatewayService, ctx context.Context, c *gin.Context, account *Account, body []byte) error {
	switch c.Request.URL.Path {
	case "/v1/messages":
		_, err := s.ForwardAsAnthropic(ctx, c, account, body, "", "")
		return err
	case "/v1/chat/completions":
		_, err := s.ForwardAsChatCompletions(ctx, c, account, body, "", "")
		return err
	default:
		_, err := s.Forward(ctx, c, account, body)
		return err
	}
}

func cachePolicyHTTPContext(s *OpenAIGatewayService, path string, body []byte, group *Group) (*gin.Context, context.Context) {
	c := openAIChatSessionTestContext(path, 17, openAIChatSessionClientHeader("session_id", "wire-session", "Content-Type", "application/json"), body)
	if group != nil {
		c.Set("api_key", &APIKey{ID: 17, GroupID: &group.ID, Group: group})
	}
	return c, s.CaptureResponsesPromptCachePolicy(c.Request.Context(), c, body)
}

func TestResponsesPromptCacheHTTPWire(t *testing.T) {
	svc, account, requests := newCachePolicyHTTPTest(t, nil)
	groupA := &Group{ID: 7, ResponsesPromptCacheKeyEnabled: true}
	groupB := &Group{ID: 8}
	const supplied = "  client value  "
	for _, tc := range []struct {
		name, path, model                      string
		group                                  *Group
		stream, passthrough, enabled, explicit bool
	}{
		{"A enabled", "/v1/responses", "deepseek-v4.1-flash", groupA, false, false, true, false},
		{"A disabled next stream", "/v1/responses", "gpt-5.4", groupA, true, false, false, true},
		{"A reenabled passthrough", "/v1/responses", "gpt-5.4", groupA, true, true, true, true},
		{"B disabled passthrough", "/v1/responses", "gpt-5.4", groupB, false, true, false, true},
		{"A chat conversion", "/v1/chat/completions", "gpt-5.4", groupA, false, false, true, true},
		{"A messages conversion", "/v1/messages", "gpt-5.4", groupA, true, false, true, true},
		{"B suppress compatibility key", "/v1/messages", "gpt-5.4", groupB, false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.group.ResponsesPromptCacheKeyEnabled = tc.enabled
			account.Extra["openai_passthrough"] = tc.passthrough
			payload := map[string]any{"model": tc.model, "stream": tc.stream}
			if tc.path == "/v1/responses" {
				payload["input"] = "hello"
			} else {
				payload["messages"] = []any{map[string]string{"role": "user", "content": "hello"}}
				payload["max_tokens"] = 16
			}
			if tc.explicit {
				payload["prompt_cache_key"] = supplied
			}
			body, err := json.Marshal(payload)
			require.NoError(t, err)
			c, ctx := cachePolicyHTTPContext(svc, tc.path, body, tc.group)
			require.NoError(t, forwardCachePolicyRequest(svc, ctx, c, account, body))
			require.Len(t, requests, 1, "one successful generation")
			received := <-requests
			require.Equal(t, "/v1/responses", received.path)
			if tc.passthrough {
				require.True(t, c.GetBool("openai_passthrough"), "exercise passthrough forwarding")
			}
			key := gjson.GetBytes(received.body, "prompt_cache_key")
			if !tc.enabled {
				require.False(t, key.Exists())
				return
			}
			require.Equal(t, gjson.String, key.Type)
			require.NotEmpty(t, strings.TrimSpace(key.Str))
			if tc.explicit {
				require.Equal(t, supplied, key.Str)
			}
		})
	}
}

func TestResponsesPromptCacheHTTPChatWireUnchanged(t *testing.T) {
	svc, account, requests := newCachePolicyHTTPTest(t, nil)
	account.Extra = forceChatResponsesFallbackAccount().Extra
	for _, path := range []string{"/v1/responses", "/v1/chat/completions"} {
		payload := `{"model":"gpt-5.4","input":"hello","prompt_cache_key":"client"}`
		if path == "/v1/chat/completions" {
			payload = `{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}],"prompt_cache_key":"client"}`
		}
		var baseline []byte
		for _, g := range []*Group{nil, {ID: 12}, {ID: 12, ResponsesPromptCacheKeyEnabled: true}} {
			c, ctx := cachePolicyHTTPContext(svc, path, []byte(payload), g)
			require.NoError(t, forwardCachePolicyRequest(svc, ctx, c, account, []byte(payload)))
			require.Len(t, requests, 1)
			received := <-requests
			require.Equal(t, "/v1/chat/completions", received.path)
			if g == nil {
				baseline = received.body
			} else {
				require.JSONEq(t, string(baseline), string(received.body))
			}
		}
	}
}

func TestResponsesPromptCacheHTTPRefusalDoesNotReplay(t *testing.T) {
	svc, account, requests := newCachePolicyHTTPTest(t, func(w http.ResponseWriter, _ cachePolicyWireRequest) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"code":"unknown_parameter","param":"prompt_cache_key","message":"Unknown parameter: 'prompt_cache_key'."}}`)
	})
	group := &Group{ID: 5, ResponsesPromptCacheKeyEnabled: true}
	body := []byte(`{"model":"gpt-5.4","input":"hello"}`)
	c, ctx := cachePolicyHTTPContext(svc, "/v1/responses", body, group)
	require.Error(t, forwardCachePolicyRequest(svc, ctx, c, account, body))
	require.Len(t, requests, 1)
	require.NotEmpty(t, gjson.GetBytes((<-requests).body, "prompt_cache_key").Str)
}

func TestResponsesPromptCacheHTTPFailoverKeepsPolicy(t *testing.T) {
	svc, first, requests := newCachePolicyHTTPTest(t, func(w http.ResponseWriter, _ cachePolicyWireRequest) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"error":{"message":"upstream unavailable"}}`)
	})
	_, second, secondRequests := newCachePolicyHTTPTest(t, nil)
	second.ID++
	group := &Group{ID: 5, ResponsesPromptCacheKeyEnabled: true}
	body := []byte(`{"model":"gpt-5.4","input":"hello"}`)
	c, ctx := cachePolicyHTTPContext(svc, "/v1/responses", body, group)
	var failover *UpstreamFailoverError
	require.ErrorAs(t, forwardCachePolicyRequest(svc, ctx, c, first, body), &failover)
	group.ResponsesPromptCacheKeyEnabled = false
	require.NoError(t, forwardCachePolicyRequest(svc, ctx, c, second, body))
	require.Len(t, requests, 1)
	require.Len(t, secondRequests, 1)
	key := gjson.GetBytes((<-requests).body, "prompt_cache_key")
	require.NotEmpty(t, key.Str)
	require.Equal(t, key, gjson.GetBytes((<-secondRequests).body, "prompt_cache_key"))
}

func TestResponsesPromptCacheHTTPCompatibilityRetry(t *testing.T) {
	svc, account, requests := newCachePolicyHTTPTest(t, func(w http.ResponseWriter, req cachePolicyWireRequest) {
		w.Header().Set("Content-Type", "application/json")
		if gjson.GetBytes(req.body, "truncation").Exists() {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"code":"unsupported_parameter","param":"truncation","message":"Unsupported parameter: 'truncation'."}}`)
			return
		}
		fmt.Fprint(w, `{"id":"resp_1","object":"response","model":"gpt-5.4","status":"completed","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)
	})
	group := &Group{ID: 5, ResponsesPromptCacheKeyEnabled: true}
	body := []byte(`{"model":"gpt-5.4","input":"hello","truncation":"auto"}`)
	c, ctx := cachePolicyHTTPContext(svc, "/v1/responses", body, group)
	require.NoError(t, forwardCachePolicyRequest(svc, ctx, c, account, body))
	require.Len(t, requests, 2)
	first, second := <-requests, <-requests
	require.True(t, gjson.GetBytes(first.body, "truncation").Exists())
	require.False(t, gjson.GetBytes(second.body, "truncation").Exists())
	key := gjson.GetBytes(first.body, "prompt_cache_key").Str
	require.NotEmpty(t, key)
	require.Equal(t, key, gjson.GetBytes(second.body, "prompt_cache_key").Str)
}

func TestResponsesPromptCacheHTTPCompatibilityKeyRemoved(t *testing.T) {
	svc, account, requests := newCachePolicyHTTPTest(t, nil)
	body := []byte(`{"model":"gpt-5.4","messages":[{"role":"system","content":"system"},{"role":"user","content":"hello"}]}`)
	for _, g := range []*Group{nil, {ID: 5}} {
		c, ctx := cachePolicyHTTPContext(svc, "/v1/chat/completions", body, g)
		require.NoError(t, forwardCachePolicyRequest(svc, ctx, c, account, body))
		require.Len(t, requests, 1)
		key := gjson.GetBytes((<-requests).body, "prompt_cache_key")
		if g == nil {
			require.NotEmpty(t, key.Str, "compatibility layer injects a key without group policy")
		} else {
			require.False(t, key.Exists())
		}
	}
}

func TestResponsesPromptCacheHTTPRespectsFinalURLAndBody(t *testing.T) {
	svc, account, requests := newCachePolicyHTTPTest(t, nil)
	const lite = "ws_request_header_x_openai_internal_codex_responses_lite"
	body := []byte(`{"model":"gpt-5.5","prompt_cache_key":"client","client_metadata":{"` + lite + `":"true"}}`)
	_, ctx := cachePolicyHTTPContext(svc, "/v1/responses", body, &Group{ID: 6})
	for _, path := range []string{"/custom/v4/responses", "/custom/v4/responses/compact", "/v1/images/generations"} {
		req, err := newResponsesHTTPPost(ctx, account.Credentials["base_url"].(string)+"/custom/v4/responses?version=1", body)
		require.NoError(t, err)
		req.URL.Path = path
		oauth := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}
		require.NoError(t, applyMappedGPT55LiteCompatibility(req, oauth, body))
		res, err := svc.doOpenAIUpstream(req, "", account)
		require.NoError(t, err)
		require.NoError(t, res.Body.Close())
		require.Len(t, requests, 1)
		received := <-requests
		require.Equal(t, path, received.path)
		require.False(t, gjson.GetBytes(received.body, "client_metadata."+lite).Exists())
		require.Equal(t, path != "/custom/v4/responses", gjson.GetBytes(received.body, "prompt_cache_key").Exists())
	}
}

func TestResponsesPromptCacheHTTPGrokMetadataSessions(t *testing.T) {
	svc, account, requests := newCachePolicyHTTPTest(t, nil)
	account.Platform = PlatformGrok
	group := &Group{ID: 7, Platform: PlatformGrok, ResponsesPromptCacheKeyEnabled: true}
	send := func(sessionID, input string) string {
		t.Helper()
		metadata, err := json.Marshal(map[string]string{"session_id": sessionID})
		require.NoError(t, err)
		body, err := json.Marshal(map[string]any{
			"model": "grok-4.5", "input": input, "metadata": map[string]string{"user_id": string(metadata)},
		})
		require.NoError(t, err)
		c := openAIChatSessionTestContext("/v1/responses", 17, nil, body)
		c.Set("api_key", &APIKey{ID: 17, GroupID: &group.ID, Group: group})
		ctx := svc.CaptureResponsesPromptCachePolicy(c.Request.Context(), c, body)
		require.NoError(t, forwardCachePolicyRequest(svc, ctx, c, account, body))
		require.Len(t, requests, 1)
		key := gjson.GetBytes((<-requests).body, "prompt_cache_key").Str
		require.Len(t, key, 64)
		return key
	}
	first := send("session-A", "hello")
	require.Equal(t, first, send("session-A", "next turn"))
	require.NotEqual(t, first, send("session-B", "hello"))
}

func TestResponsesPromptCacheHTTPPreservesUpstreamTypeValidation(t *testing.T) {
	svc, account, requests := newCachePolicyHTTPTest(t, func(w http.ResponseWriter, req cachePolicyWireRequest) {
		w.Header().Set("Content-Type", "application/json")
		if key := gjson.GetBytes(req.body, "prompt_cache_key"); key.Type != gjson.String {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"prompt_cache_key must be a string","type":"invalid_request_error"}}`)
			return
		}
		fmt.Fprint(w, `{"id":"resp_1","status":"completed","output":[]}`)
	})
	group := &Group{ID: 7, Platform: PlatformOpenAI, ResponsesPromptCacheKeyEnabled: true}
	account.Extra["openai_passthrough"] = true
	for _, raw := range []string{"17", "false", "[]", "{}"} {
		t.Run(raw, func(t *testing.T) {
			body := []byte(`{"model":"gpt-5.4","input":"hello","prompt_cache_key":` + raw + "}")
			c, ctx := cachePolicyHTTPContext(svc, "/v1/responses", body, group)
			require.Error(t, forwardCachePolicyRequest(svc, ctx, c, account, body))
			require.Len(t, requests, 1)
			require.Equal(t, raw, gjson.GetBytes((<-requests).body, "prompt_cache_key").Raw)
		})
	}
}
