package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAnonymousWSBridgeTurnsHaveIndependentStableBills(t *testing.T) {
	ctx := context.WithValue(context.Background(), ctxkey.ClientRequestID, "connection-123")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/responses", nil)
	account := &Account{ID: 5881, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1}
	usage := &openAIRecordUsageLogRepoStub{}
	billing := &openAIRecordUsageBillingRepoStub{result: &UsageBillingApplyResult{Applied: true}}
	svc := newOpenAIRecordUsageServiceWithBillingRepoForTest(usage, billing, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	bridge := &OpenAIGatewayService{cfg: &config.Config{}}
	payload := []byte(`{"type":"response.create","model":"gpt-5.1","input":"hi"}`)
	sse := `data: {"type":"response.completed","response":{"model":"gpt-5.1","status":"completed","usage":{"input_tokens":120,"output_tokens":8}}}` + "\n\n"
	seen := map[string]bool{}
	for turn := 1; turn <= 2; turn++ {
		bridge.httpUpstream = &httpUpstreamRecorder{resp: &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}}
		result, err := bridge.proxyOpenAIWSHTTPBridgeTurn(ctx, c, account, "test-token", payload, len(payload), "gpt-5.1", "", "", "", "", turn, nil, func([]byte) error { return nil })
		require.NoError(t, err)
		require.NotNil(t, result)
		require.Equal(t, 120, result.Usage.InputTokens)
		input := &OpenAIRecordUsageInput{Result: result, APIKey: &APIKey{ID: 12}, User: &User{ID: 34}, Account: account}
		require.NoError(t, svc.RecordUsage(ctx, input))
		require.NotNil(t, billing.lastCmd)
		id := billing.lastCmd.RequestID
		require.NotEmpty(t, id)
		require.Positive(t, billing.lastCmd.BalanceCost)
		require.False(t, seen[id], "turn %d reused %q", turn, id)
		seen[id] = true
		require.Equal(t, id, usage.lastLog.RequestID)
		require.NoError(t, svc.RecordUsage(ctx, input))
		require.Equal(t, id, billing.lastCmd.RequestID, "replaying settlement must remain idempotent")
		require.Empty(t, result.RequestID, "no synthetic ID in response affinity")
	}
}
