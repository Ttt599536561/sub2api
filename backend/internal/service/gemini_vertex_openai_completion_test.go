//go:build unit

package service

import (
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func forwardVertexOpenAITest(t *testing.T, svc *GeminiMessagesCompatService, c *gin.Context, protocol string, stream bool) (*ForwardResult, error) {
	t.Helper()
	account := geminiVertexAPIKeyTestAccount("")
	if protocol == "chat" {
		body := fmt.Sprintf(`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"lookup"}],"stream":%t}`, stream)
		return svc.ForwardAsChatCompletions(t.Context(), c, account, []byte(body))
	}
	body := fmt.Sprintf(`{"model":"gemini-2.5-flash","input":"lookup","store":false,"stream":%t}`, stream)
	return svc.ForwardAsResponses(t.Context(), c, account, []byte(body))
}

func TestVertexToolArgumentsAcrossClients(t *testing.T) {
	const frame = `{"candidates":[{"content":{"parts":[{"functionCall":{"id":"call1","name":"lookup","args":{"keys":[9007199254740993]}}}]},"finishReason":"STOP"}]}`
	for _, protocol := range []string{"chat", "responses"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", protocol, stream), func(t *testing.T) {
				upstream := frame
				if stream {
					upstream = geminiTestSSE(frame, "[DONE]")
				}
				svc, _, c, rec := newGeminiVertexMessagesTestForward(t, upstream)
				_, err := forwardVertexOpenAITest(t, svc, c, protocol, stream)
				require.NoError(t, err)
				require.Contains(t, rec.Body.String(), "9007199254740993")
				require.NotContains(t, rec.Body.String(), "9007199254740992")
			})
		}
	}
	t.Run("messages_history", func(t *testing.T) {
		svc, _, c, rec := newGeminiVertexMessagesTestForward(t, frame)
		account := geminiVertexAPIKeyTestAccount("")
		_, err := svc.Forward(t.Context(), c, account, []byte(`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"lookup"}],"max_tokens":256}`))
		require.NoError(t, err)
		history := gjson.Get(rec.Body.String(), "content").Raw
		require.Contains(t, history, "9007199254740993")
		svc, stub, c, _ := newGeminiVertexMessagesTestForward(t, `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)
		replay := fmt.Sprintf(`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"lookup"},{"role":"assistant","content":%s},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call1","content":"ok"}]}],"tools":[{"name":"lookup","input_schema":{"type":"object"}},{"type":"web_search_20250305","name":"web_search"}],"max_tokens":2.56e2,"temperature":0.25,"top_p":0.9}`, history)
		_, err = svc.Forward(t.Context(), c, account, []byte(replay))
		require.NoError(t, err)
		outbound, err := io.ReadAll(stub.lastReq.Body)
		require.NoError(t, err)
		require.Equal(t, "9007199254740993", gjson.GetBytes(outbound, "contents.1.parts.0.functionCall.args.keys.0").Raw)
		require.True(t, gjson.GetBytes(outbound, "tools.1.google_search").Exists())
		require.Equal(t, "0.25", gjson.GetBytes(outbound, "generationConfig.temperature").Raw)
		require.Equal(t, "0.9", gjson.GetBytes(outbound, "generationConfig.topP").Raw)
		require.Equal(t, "256", gjson.GetBytes(outbound, "generationConfig.maxOutputTokens").Raw)
	})
}

func TestVertexOpenAIFilteredStream(t *testing.T) {
	for _, protocol := range []string{"chat", "responses"} {
		for _, frame := range []string{`{"candidates":[{"finishReason":"RECITATION"}]}`, `{"promptFeedback":{"blockReason":"SAFETY"}}`} {
			t.Run(protocol+"/"+frame, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					svc, stub, c, rec := newGeminiVertexMessagesTestForward(t, "data: {}")
					svc.cfg.Gateway.StreamDataIntervalTimeout = 30
					reader, writer := io.Pipe()
					defer reader.Close()
					defer writer.Close()
					stub.response.Body = reader
					type result struct {
						r   *ForwardResult
						err error
					}
					done := make(chan result, 1)
					go func() {
						r, err := forwardVertexOpenAITest(t, svc, c, protocol, true)
						done <- result{r, err}
					}()
					_, err := io.WriteString(writer, geminiTestSSE(frame))
					require.NoError(t, err)
					synctest.Wait()
					terminal := `"finish_reason":"content_filter"`
					if protocol == "responses" {
						terminal = "event: response.incomplete"
					}
					require.Equal(t, 1, strings.Count(rec.Body.String(), terminal))
					require.Contains(t, rec.Body.String(), "content_filter")
					_, err = io.WriteString(writer, geminiTestSSE(`{"usageMetadata":{"promptTokenCount":40}}`, `{"usageMetadata":{"candidatesTokenCount":2}}`))
					require.NoError(t, err)
					for i := 0; i < 5; i++ {
						time.Sleep(5 * time.Second)
						_, err = io.WriteString(writer, ": heartbeat\n\n")
						require.NoError(t, err)
					}
					time.Sleep(6 * time.Second)
					synctest.Wait()
					select {
					case got := <-done:
						require.NoError(t, got.err)
						require.Equal(t, 40, got.r.Usage.InputTokens)
						require.Equal(t, 2, got.r.Usage.OutputTokens)
					default:
						t.Fatal("blocked stream held account after 30-second drain deadline")
					}
					require.Equal(t, 1, strings.Count(rec.Body.String(), terminal))
				})
			})
		}
	}
}

func TestVertexOpenAIFilteredNonStreaming(t *testing.T) {
	for _, protocol := range []string{"chat", "responses"} {
		for _, frame := range []string{`{"candidates":[{"finishReason":"SAFETY"}]}`, `{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"}}`} {
			t.Run(protocol+"/"+frame, func(t *testing.T) {
				svc, _, c, rec := newGeminiVertexMessagesTestForward(t, frame)
				_, err := forwardVertexOpenAITest(t, svc, c, protocol, false)
				require.NoError(t, err)
				path := "choices.0.finish_reason"
				if protocol == "responses" {
					path = "incomplete_details.reason"
					require.Equal(t, "incomplete", gjson.Get(rec.Body.String(), "status").String())
				}
				require.Equal(t, "content_filter", gjson.Get(rec.Body.String(), path).String())
			})
		}
	}
}
