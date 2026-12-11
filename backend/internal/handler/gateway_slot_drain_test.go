//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestOpenAIForwardSlotsRemainHeldThroughUsageDrain(t *testing.T) {
	for _, eager := range []bool{true, false} {
		t.Run(map[bool]string{true: "scheduler", false: "wait plan"}[eager], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", nil)
				c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 99})
				cache := &helperConcurrencyCacheStub{userSeq: []bool{true}, accountSeq: []bool{true}}
				h := &OpenAIGatewayHandler{gatewayService: &service.OpenAIGatewayService{}, concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatClaude, 0)}
				started := false
				userDone, ok := h.acquireResponsesUserSlot(c, 1, 1, true, &started, zap.NewNop())
				require.True(t, ok)
				defer userDone()
				require.Equal(t, 1, cache.apiKeyTrackCalls)
				sel := &service.AccountSelectionResult{Account: profitSlotTestAccount(1, 0.3), Acquired: eager, WaitPlan: &service.AccountWaitPlan{AccountID: 1, MaxConcurrency: 1, MaxWaiting: 2, Timeout: time.Second}}
				if eager {
					sel.ReleaseFunc = func() { _ = cache.ReleaseAccountSlot(context.Background(), 1, "held") }
				}
				accountDone, status := h.acquireResponsesAccountSlot(c, nil, "", sel, true, &started, zap.NewNop())
				require.Equal(t, openAISlotAcquireOK, status)
				defer accountDone()
				upstream, closeBody := httputil.NewUpstreamAttemptContext(httputil.DetachUpstreamContext(ctx), time.Minute)
				defer closeBody()
				cancel()
				synctest.Wait()
				require.NoError(t, upstream.Err())
				require.Zero(t, cache.accountReleaseCalls, "upstream is still generating")
				require.Zero(t, cache.userReleaseCalls)
				require.Zero(t, cache.apiKeyReleaseCalls)
				closeBody()
				for range 2 {
					accountDone()
					userDone()
				}
				require.Equal(t, 1, cache.accountReleaseCalls)
				require.Equal(t, 1, cache.userReleaseCalls)
				require.Equal(t, 1, cache.apiKeyReleaseCalls)
			})
		})
	}
}
