package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type wsPromptCachePolicyStore struct {
	enabled atomic.Bool
	reads   atomic.Int32
}

func (s *wsPromptCachePolicyStore) GetResponsesPromptCacheKeyEnabled(ctx context.Context, groupID int64) (bool, error) {
	if groupID != 42 {
		return false, fmt.Errorf("unexpected group %d", groupID)
	}
	s.reads.Add(1)
	return s.enabled.Load(), nil
}

func TestResponsesPromptCachePolicyWebSocketTurns(t *testing.T) {
	for _, mode := range []string{OpenAIWSIngressModeCtxPool, OpenAIWSIngressModePassthrough} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			received := make(chan []byte, 8)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := coderws.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer func() { _ = ws.CloseNow() }()
				for turn := 1; ; turn++ {
					_, body, err := ws.Read(ctx)
					if err != nil {
						return
					}
					received <- body
					if gjson.GetBytes(body, "type").Str != "response.create" {
						continue
					}
					event := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_%d","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`, turn)
					if err = ws.Write(ctx, coderws.MessageText, []byte(event)); err != nil {
						return
					}
				}
			}))
			defer upstream.Close()
			cfg := passthroughLifecycleConfig()
			cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 10
			store := &wsPromptCachePolicyStore{}
			store.enabled.Store(true)
			svc := &OpenAIGatewayService{cfg: cfg, cache: &stubGatewayCache{}, responsesPromptCacheReader: store, toolCorrector: NewCodexToolCorrector(), openaiWSResolver: NewOpenAIWSProtocolResolver(cfg)}
			defer svc.getOpenAIWSConnPool().Close()
			account := passthroughLifecycleAccount()
			account.Extra["openai_apikey_responses_websockets_v2_mode"] = mode
			account.Credentials["base_url"] = upstream.URL
			server, serverErr := startPassthroughLifecycleServerWithHooks(t, ctx, svc, account, func(c *gin.Context) *OpenAIWSIngressHooks {
				groupID := int64(42)
				c.Set("api_key", &APIKey{ID: 9, GroupID: &groupID, Group: &Group{ID: groupID}})
				c.Request.Header.Set("session_id", "client-session")
				return nil
			})
			defer server.Close()
			keyed := `{"type":"response.create","model":"gpt-5.1","input":"hello","prompt_cache_key":"client-key"}`
			derived := `{"type":"response.create","input":"continue"}`
			client := dialPassthroughLifecycleClientWithPayload(t, server, keyed)
			defer func() { _ = client.CloseNow() }()
			receive := func() gjson.Result {
				t.Helper()
				var body []byte
				select {
				case body = <-received:
				case err := <-serverErr:
					t.Fatalf("proxy stopped: %v", err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				frame, err := readPassthroughLifecycleFrame(t, client, 3*time.Second)
				require.NoError(t, err)
				require.Equal(t, "response.completed", gjson.GetBytes(frame, "type").Str)
				require.Equal(t, "gpt-5.1", gjson.GetBytes(body, "model").Str)
				return gjson.GetBytes(body, "prompt_cache_key")
			}
			require.Equal(t, "client-key", receive().Str)
			store.enabled.Store(false)
			require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(keyed)))
			require.False(t, receive().Exists())
			store.enabled.Store(true)
			require.NoError(t, client.Write(ctx, coderws.MessageBinary, []byte(derived)))
			stable := receive().Str
			require.NotEmpty(t, stable)
			require.NotEqual(t, "client-session", stable)
			require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","input":"another question"}`)))
			require.Equal(t, stable, receive().Str)
			require.EqualValues(t, 4, store.reads.Load())
		})
	}
}
