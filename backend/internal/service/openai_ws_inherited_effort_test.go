//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIWSInheritedModelDeniesConfigurationUpdate(t *testing.T) {
	for _, mode := range []string{"native", "http_bridge"} {
		t.Run(mode, func(t *testing.T) {
			cfg := newWSFailLoudTestConfig()
			cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = mode == "http_bridge"
			cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes = 1
			ws := &openAIWSCaptureConn{events: [][]byte{
				[]byte(`{"type":"response.completed","response":{"id":"resp_first","model":"gpt-6.3-astra","usage":{"input_tokens":1,"output_tokens":1}}}`),
			}}
			pool := newOpenAIWSConnPool(cfg)
			defer pool.Close()
			pool.setClientDialerForTest(&openAIWSCaptureDialer{conn: ws})
			httpRecorder := &httpUpstreamRecorder{responses: []*http.Response{openAICompatSSECompletedResponse("resp_first", "gpt-6.3-astra")}}
			svc := &OpenAIGatewayService{
				cfg: cfg, openaiWSPool: pool, httpUpstream: httpRecorder, cache: &stubGatewayCache{},
				openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector(),
			}
			account := passthroughLifecycleAccount()
			account.Extra = map[string]any{"responses_websockets_v2_enabled": true}
			account.Credentials["model_mapping"] = map[string]any{"public": "gpt-6.3-astra"}
			hooks := &OpenAIWSIngressHooks{
				ReasoningEffortMappings: []ReasoningEffortMapping{{Model: "public", From: "max", To: ReasoningEffortMappingDeny}},
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			server, serverErr := startPassthroughHookRecordingServer(t, ctx, svc, account, hooks)
			defer server.Close()
			client := dialPassthroughLifecycleClientWithPayload(t, server, `{"type":"response.create","model":"public","input":"first"}`)
			defer func() { _ = client.CloseNow() }()
			event, err := readPassthroughLifecycleFrame(t, client, 3*time.Second)
			require.NoError(t, err)
			require.Equal(t, "resp_first", gjson.GetBytes(event, "response.id").String())
			require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","input":[{"type":"configuration_update","reasoning":{"effort":"max"}}]}`)))
			select {
			case err := <-serverErr:
				var denied *ReasoningEffortMappingDeniedError
				require.ErrorAs(t, err, &denied)
				require.Equal(t, "max", denied.Requested)
			case <-ctx.Done():
				t.Fatal("expected rejection on the second turn")
			}
			if mode == "http_bridge" {
				require.Len(t, httpRecorder.bodies, 1)
				require.Empty(t, ws.writes)
			} else {
				require.Len(t, ws.writes, 1)
				require.Empty(t, httpRecorder.bodies)
			}
		})
	}
}

func TestOpenAIWSPassthroughInheritedModelMapsConfigurationUpdateOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	upstream := newStagedPassthroughConn()
	upstream.Send(`{"type":"response.completed","response":{"id":"resp_first","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`)
	admitted := make(chan string, 1)
	hooks := &OpenAIWSIngressHooks{
		ReasoningEffortMappings: []ReasoningEffortMapping{
			{Model: "public", From: "max", To: "low"},
			{Model: "public", From: "low", To: ReasoningEffortMappingDeny},
		},
		BeforeRequest: func(_ int, frame []byte, model string) error {
			admitted <- model + "/" + gjson.GetBytes(frame, "input.0.reasoning.effort").String()
			return nil
		},
		MapRequestModel: func(_ int, model string) (string, error) {
			if model == "public" {
				return "gpt-6.3-astra", nil
			}
			return model, nil
		},
	}
	server, _ := startPassthroughHookRecordingServer(t, ctx, newPassthroughLifecycleService(passthroughLifecycleConfig(), upstream), passthroughLifecycleAccount(), hooks)
	defer server.Close()
	client := dialPassthroughLifecycleClient(t, server)
	defer func() { _ = client.CloseNow() }()
	requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
	_, err := readPassthroughLifecycleFrame(t, client, 3*time.Second)
	require.NoError(t, err)

	require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(`{"type":"session.update","session":{"model":"public"}}`)))
	require.Equal(t, "session.update", gjson.GetBytes(requirePassthroughUpstreamWrite(t, upstream, 3*time.Second), "type").String())
	require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","input":[{"type":"configuration_update","reasoning":{"effort":"max"}}]}`)))
	frame := requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
	require.Equal(t, "gpt-6.3-astra", gjson.GetBytes(frame, "model").String())
	require.Equal(t, "low", gjson.GetBytes(frame, "input.0.reasoning.effort").String())
	require.Len(t, admitted, 1)
	require.Equal(t, "public/max", <-admitted)
	upstream.Send(`{"type":"response.completed","response":{"id":"resp_second","model":"gpt-6.3-astra","usage":{"input_tokens":1,"output_tokens":1}}}`)
	_, err = readPassthroughLifecycleFrame(t, client, 3*time.Second)
	require.NoError(t, err)
}
