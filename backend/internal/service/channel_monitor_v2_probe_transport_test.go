package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

func TestChannelMonitorV2ProbeRetainsUpstreamDeadline(t *testing.T) {
	deadline := time.Now().Add(time.Minute)
	ctx, cancel := context.WithDeadline(WithMonitorProbeContext(t.Context()), deadline)
	defer cancel()
	for _, detach := range []func(context.Context) (context.Context, context.CancelFunc){
		func(c context.Context) (context.Context, context.CancelFunc) {
			return detachStreamUpstreamContext(c, true)
		},
		func(c context.Context) (context.Context, context.CancelFunc) { return detachUpstreamContext(c) },
	} {
		upstream, release := detach(ctx)
		got, ok := upstream.Deadline()
		release()
		require.True(t, ok, "probe has no billing drain and must keep its deadline")
		require.Equal(t, deadline, got)
	}
}

func TestChannelMonitorV2ProbeDoesNotRetryUnsupportedResponsesEndpoint(t *testing.T) {
	body := []byte("{\"model\":\"glm-4.5-air\",\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}")
	ctx := WithMonitorProbeContext(t.Context())
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body)).WithContext(ctx)
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}"))},
		{StatusCode: http.StatusBadGateway, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}"))},
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{ID: 101, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"base_url": "https://upstream.example", "api_key": "mock"}}

	_, err := svc.ForwardAsChatCompletions(ctx, c, account, body, "", "")
	require.Error(t, err)
	require.Len(t, upstream.requests, 1)
}

func TestChannelMonitorV2ProbeDoesNotUpdateSessionWindow(t *testing.T) {
	repo := &sessionWindowMockRepo{}
	svc := &RateLimitService{accountRepo: repo}
	headers := make(http.Header)
	headers.Set("anthropic-ratelimit-unified-5h-status", "allowed")
	svc.UpdateSessionWindow(WithMonitorProbeContext(t.Context()), &Account{ID: 42, Platform: PlatformAnthropic}, headers)
	require.Empty(t, repo.sessionWindowCalls)
	require.Empty(t, repo.updateExtraCalls)
}

func TestChannelMonitorV2ProbeRejectsExpiredDispatchWindow(t *testing.T) {
	ctx := WithMonitorProbeContext(t.Context())
	ctx = context.WithValue(ctx, monitorProbeDispatchDeadlineKey{}, time.Now().Add(-time.Second))
	require.ErrorIs(t, MarkMonitorProbeDispatched(ctx), context.DeadlineExceeded)
	require.False(t, MonitorProbeWasDispatched(ctx))
}

type monitorProbePluginClient struct {
	pluginv1.TransportPluginClient
	stream *monitorProbePluginStream
}

func (c monitorProbePluginClient) Forward(context.Context, ...grpc.CallOption) (pluginv1.TransportPlugin_ForwardClient, error) {
	return c.stream, nil
}

type monitorProbePluginStream struct {
	pluginv1.TransportPlugin_ForwardClient
	requestSent    bool
	starts         int
	responseFrames []*pluginv1.ForwardResponse
}

func (s *monitorProbePluginStream) Send(request *pluginv1.ForwardRequest) error {
	if request.GetStart() != nil {
		s.starts++
	}
	return nil
}

func (s *monitorProbePluginStream) CloseSend() error { return nil }

func (s *monitorProbePluginStream) Recv() (*pluginv1.ForwardResponse, error) {
	if s.responseFrames != nil {
		if len(s.responseFrames) == 0 {
			return nil, io.EOF
		}
		frame := s.responseFrames[0]
		s.responseFrames = s.responseFrames[1:]
		return frame, nil
	}
	return &pluginv1.ForwardResponse{Frame: &pluginv1.ForwardResponse_Error{
		Error: &pluginv1.ForwardResponseError{Code: "TEST_FAILURE", RequestSent: s.requestSent},
	}}, nil
}

func TestChannelMonitorV2ProbePluginUsesDispatchEvidence(t *testing.T) {
	for _, sent := range []bool{false, true} {
		name := "preflight"
		if sent {
			name = "dispatched"
		}
		t.Run(name, func(t *testing.T) {
			ctx := WithMonitorProbeContext(t.Context())
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://upstream.example/v1/responses", nil)
			require.NoError(t, err)
			stream := &monitorProbePluginStream{requestSent: sent}
			runtime := &pluginRuntime{api: monitorProbePluginClient{stream: stream}}
			account := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
			_, err = runtime.roundTrip(ctx, req, "", account)
			require.Error(t, err)
			require.Equal(t, sent, MonitorProbeWasDispatched(ctx))
			require.Equal(t, 1, stream.starts)
			if sent {
				_, err = runtime.roundTrip(ctx, req, "", account)
				require.Error(t, err)
				require.Equal(t, 1, stream.starts, "a dispatched probe must not send another plugin request")
			}
		})
	}
}

func TestChannelMonitorV2ProbePluginRequiresACompleteSuccessfulResponse(t *testing.T) {
	const payload = `{"choices":[{"finish_reason":"stop","message":{"content":"OK"}}]}`
	for _, tc := range []struct {
		name     string
		status   int32
		sendEnd  bool
		exchange time.Duration
	}{
		{"redirect is not a model response", http.StatusTemporaryRedirect, true, 0},
		{"EOF without end is truncated", http.StatusOK, false, 0},
		{"end without a measured duration", http.StatusOK, true, 0},
		{"end supplies upstream duration", http.StatusOK, true, 250 * time.Microsecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := WithMonitorProbeContext(t.Context())
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://upstream.example/v1/chat/completions", nil)
			require.NoError(t, err)
			frames := []*pluginv1.ForwardResponse{
				{Frame: &pluginv1.ForwardResponse_Start{Start: &pluginv1.ForwardResponseStart{StatusCode: tc.status}}},
				{Frame: &pluginv1.ForwardResponse_BodyChunk{BodyChunk: []byte(payload)}},
			}
			if tc.sendEnd {
				frames = append(frames, &pluginv1.ForwardResponse{Frame: &pluginv1.ForwardResponse_End{End: &pluginv1.ForwardResponseEnd{DurationMs: 999, UpstreamExchangeNs: int64(tc.exchange)}}})
			}
			stream := &monitorProbePluginStream{responseFrames: frames}
			runtime := &pluginRuntime{api: monitorProbePluginClient{stream: stream}}
			account := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
			resp, err := runtime.roundTrip(ctx, req, "", account)
			require.True(t, MonitorProbeWasDispatched(ctx))
			if resp != nil {
				defer func() { require.NoError(t, resp.Body.Close()) }()
			}
			if tc.status != http.StatusOK {
				require.Error(t, err)
				require.Nil(t, resp)
				return
			}
			require.NoError(t, err)
			data, err := io.ReadAll(resp.Body)
			if tc.sendEnd {
				require.NoError(t, err)
				require.Equal(t, payload, string(data))
				require.Equal(t, tc.exchange, MonitorProbeTransportDuration(ctx))
			} else {
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			}
		})
	}
}

func TestChannelMonitorV2ProbeRespectsAutoResetWindowsWithoutTriggeringCredit(t *testing.T) {
	for _, window := range []string{"5h", "7d"} {
		t.Run(window, func(t *testing.T) {
			const accountID int64 = 990272
			t.Cleanup(func() { openAIAutoResetSchedulerNotifiedAt.Delete(accountID) })
			now := time.Now().UTC()
			account := &Account{ID: accountID, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{
				OpenAIAutoResetCreditEnabledExtraKey:    true,
				OpenAIAutoResetCredit5hDisabledExtraKey: window != "5h",
				OpenAIAutoResetCredit7dDisabledExtraKey: window != "7d",
				"codex_usage_updated_at":                now.Format(time.RFC3339),
				"codex_5h_used_percent":                 100.0,
				"codex_7d_used_percent":                 100.0,
				"codex_5h_reset_at":                     now.Add(time.Hour).Format(time.RFC3339),
				"codex_7d_reset_at":                     now.Add(24 * time.Hour).Format(time.RFC3339),
			}}

			paused, decision := shouldAutoPauseOpenAIAccountByQuota(WithMonitorProbeContext(t.Context()), account)
			require.True(t, paused)
			require.Equal(t, "quota_auto_reset_pending_"+window, decision.reason)
			_, scheduled := openAIAutoResetSchedulerNotifiedAt.Load(accountID)
			require.False(t, scheduled, "probe must not schedule a reset or consume the notification cooldown")

			paused, normal := shouldAutoPauseOpenAIAccountByQuota(t.Context(), account)
			require.True(t, paused)
			require.Equal(t, decision, normal)
			_, scheduled = openAIAutoResetSchedulerNotifiedAt.Load(accountID)
			require.True(t, scheduled, "ordinary scheduling still notifies the reset worker")
		})
	}
}

func TestChannelMonitorV2ProbeDoesNotRefreshCodexSnapshotOrScheduleReset(t *testing.T) {
	repo := &snapshotUpdateAccountRepo{updateExtraCalls: make(chan map[string]any, 1)}
	svc := &OpenAIGatewayService{accountRepo: repo, codexSnapshotThrottle: newAccountWriteThrottle(time.Minute)}
	const accountID int64 = 990271
	t.Cleanup(func() { openAIAutoResetSchedulerNotifiedAt.Delete(accountID) })
	probeCtx := WithMonitorProbeContext(t.Context())
	notifyOpenAIAutoResetFromScheduler(probeCtx, accountID)
	_, scheduled := openAIAutoResetSchedulerNotifiedAt.Load(accountID)
	require.False(t, scheduled)

	headers := make(http.Header)
	headers.Set("x-codex-primary-used-percent", "12")
	headers.Set("x-codex-primary-window-minutes", "300")
	svc.UpdateCodexUsageSnapshotFromHeaders(probeCtx, accountID, headers)
	headers.Set("x-codex-primary-used-percent", "33")
	svc.UpdateCodexUsageSnapshotFromHeaders(t.Context(), accountID, headers)
	select {
	case updates := <-repo.updateExtraCalls:
		require.Equal(t, 33.0, updates["codex_5h_used_percent"])
	case <-time.After(2 * time.Second):
		t.Fatal("ordinary request did not update the Codex snapshot")
	}
}
