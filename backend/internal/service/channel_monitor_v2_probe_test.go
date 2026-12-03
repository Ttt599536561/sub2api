package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestChannelMonitorV2ProbeProtocolCompletion(t *testing.T) {
	for _, tc := range []struct {
		platform, data string
		ok             bool
	}{
		{"openai", `{"object":"response","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"OK"}]}]}`, true},
		{"openai", `{"object":"response","status":"failed","output":[]}`, false},
		{"openai", `{"object":"response","status":"in_progress"}`, false},
		{"openai", `{"choices":[{"finish_reason":"stop","message":{"content":"OK"}}]}`, true},
		{"openai", `{"choices":[{"finish_reason":null,"message":{"content":""}}]}`, false},
		{"anthropic", `{"type":"message","stop_reason":"end_turn","content":[{"type":"text","text":"OK"}]}`, true},
		{"anthropic", `{"type":"message","content":[{"text":"OK"}]}`, false},
		{"gemini", `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"OK"}]}}]}`, true},
		{"gemini", `{"candidates":[{"finishReason":"SAFETY"}]}`, false},
		{"openai", `{"object":"response"`, false},
	} {
		require.Equal(t, tc.ok, completedMonitorProbe(tc.platform, []byte(tc.data)), tc.data)
	}
}

type monitorProbeGroupReaderStub struct {
	group *Group
	err   error
}

func (s monitorProbeGroupReaderStub) GetByID(context.Context, int64) (*Group, error) {
	return s.group, s.err
}

type monitorProbeRouteResolverStub struct {
	decision CompositeRouteDecision
	err      error
}

func (s monitorProbeRouteResolverStub) Resolve(context.Context, int64, string, string) (CompositeRouteDecision, error) {
	return s.decision, s.err
}

type monitorProbeSenderStub struct {
	beforeReply func(context.Context)
	response    monitorProbeResponse
	err         error
	dispatched  bool
	groupID     int64
	platform    string
	model       string
	isProbe     bool
}

func (s *monitorProbeSenderStub) Probe(ctx context.Context, groupID int64, platform, model string) (monitorProbeResponse, error) {
	s.groupID, s.platform, s.model = groupID, platform, model
	s.isProbe = isMonitorProbeContext(ctx)
	if s.dispatched {
		if err := MarkMonitorProbeDispatched(ctx); err != nil {
			return monitorProbeResponse{}, err
		}
	}
	if s.beforeReply != nil {
		s.beforeReply(ctx)
	}
	return s.response, s.err
}

func TestChannelMonitorV2ProbeExecutorRejectsCompletedReplyAfterTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), monitorProbeTimeout)
		defer cancel()
		sender := &monitorProbeSenderStub{
			dispatched:  true,
			beforeReply: func(ctx context.Context) { <-ctx.Done() },
			response: monitorProbeResponse{
				StatusCode: http.StatusOK, AccountID: 812,
				Body: []byte(`{"choices":[{"finish_reason":"stop","message":{"content":"OK"}}]}`),
			},
		}
		executor := &monitorProbeExecutor{
			groups: monitorProbeGroupReaderStub{group: &Group{ID: 42, Platform: PlatformOpenAI, Status: "active"}},
			sender: sender,
		}
		job := monitorProbeJob{groupID: 42, model: "probe-model"}
		got := executor.run(ctx, job, []string{PlatformOpenAI})
		require.Equal(t, monitorProbeOutcome{status: "failure", reason: "timeout", accountID: 812, dispatched: true}, got)
	})
}

func TestChannelMonitorV2ProbeExecutorResolvesCompositeRouteAndChecksTerminalResponse(t *testing.T) {
	sender := &monitorProbeSenderStub{dispatched: true, response: monitorProbeResponse{
		StatusCode: 200,
		Body:       []byte(`{"choices":[{"finish_reason":"stop","message":{"content":"OK"}}]}`),
		AccountID:  812,
	}}
	executor := &monitorProbeExecutor{
		groups: monitorProbeGroupReaderStub{group: &Group{ID: 42, Platform: PlatformComposite, Status: "active"}},
		resolver: monitorProbeRouteResolverStub{decision: CompositeRouteDecision{
			Matched: true, GroupID: 42, TargetPlatform: PlatformOpenAI, UpstreamModel: "gpt-4.1-mini",
		}},
		sender: sender,
	}
	got := executor.run(context.Background(), monitorProbeJob{groupID: 42, model: "public-probe-model"}, []string{PlatformOpenAI})
	require.Equal(t, "success", got.status)
	require.Equal(t, int64(812), got.accountID)
	require.Equal(t, int64(42), sender.groupID)
	require.Equal(t, PlatformOpenAI, sender.platform)
	require.Equal(t, "gpt-4.1-mini", sender.model)
	require.True(t, sender.isProbe)
}

func TestChannelMonitorV2ProbeAntigravityRetryLoopSendsOnlyOneRequest(t *testing.T) {
	response := func(status int, body string) *http.Response {
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
	}
	upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{
		response(http.StatusInternalServerError, `{"error":{"message":"temporary"}}`),
		response(http.StatusOK, `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"OK"}]}}]}`),
	}}
	account := &Account{ID: 712, Name: "monitor-probe", Platform: PlatformAntigravity, Type: AccountTypeOAuth, Concurrency: 1}
	service := &AntigravityGatewayService{}
	result, err := service.antigravityRetryLoop(antigravityRetryLoopParams{
		ctx: withMonitorProbeContext(context.Background()), prefix: "monitor-probe", account: account,
		accessToken: "test-token", action: "generateContent", body: []byte(`{"contents":[]}`), httpUpstream: upstream,
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.resp)
	require.Equal(t, http.StatusInternalServerError, result.resp.StatusCode)
	require.Equal(t, 1, upstream.callCount, "one probe budget reservation must not hide Antigravity retries")
}

type monitorProbeSequenceUpstream struct {
	responses []*http.Response
	calls     int
}

func (u *monitorProbeSequenceUpstream) Do(*http.Request, string, int64, int) (*http.Response, error) {
	index := u.calls
	u.calls++
	if index >= len(u.responses) {
		return nil, errors.New("unexpected upstream request")
	}
	return u.responses[index], nil
}

func (u *monitorProbeSequenceUpstream) DoWithTLS(req *http.Request, proxy string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, accountID, concurrency)
}

type monitorProbeGeminiRepositoryStub struct {
	AccountRepository
	groupIDs      []int64
	widePoolCalls int
}

func (r *monitorProbeGeminiRepositoryStub) ListSchedulableByGroupIDAndPlatforms(_ context.Context, groupID int64, _ []string) ([]Account, error) {
	r.groupIDs = append(r.groupIDs, groupID)
	return nil, nil
}

func (r *monitorProbeGeminiRepositoryStub) ListSchedulableUngroupedByPlatforms(_ context.Context, _ []string) ([]Account, error) {
	r.widePoolCalls++
	return nil, nil
}

func TestChannelMonitorV2ProbeGeminiDoesNotLeaveGroupPool(t *testing.T) {
	repo := &monitorProbeGeminiRepositoryStub{}
	gateway := &GeminiMessagesCompatService{accountRepo: repo}
	groupID := int64(42)
	forced := context.WithValue(context.Background(), ctxkey.ForcePlatform, PlatformGemini)

	_, err := gateway.SelectAccountForModel(withMonitorProbeContext(forced), &groupID, "", "probe-model")
	require.Error(t, err)
	require.Equal(t, []int64{42}, repo.groupIDs)
	require.Zero(t, repo.widePoolCalls)
}

func TestChannelMonitorV2ProbeRejectsMisleadingProtocolCompletion(t *testing.T) {
	require.False(t, completedMonitorProbe(PlatformOpenAI, []byte(`{"status":"failed","choices":[{"finish_reason":"stop","message":{"content":"OK"}}]}`)))
	require.False(t, completedMonitorProbe(PlatformOpenAI, []byte(`{"choices":[{"finish_reason":"stop"}]}`)))
	require.False(t, completedMonitorProbe(PlatformAnthropic, []byte(`{"type":"message","stop_reason":"unknown","content":[]}`)))
}

func TestChannelMonitorV2ProbeGeminiNativeSendsOnlyOneRequest(t *testing.T) {
	sharedCapacity := `{"error":{"code":429,"message":"Resource exhausted. Please try again later.","status":"RESOURCE_EXHAUSTED"}}`
	upstream := &monitorProbeSequenceUpstream{responses: []*http.Response{
		{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(sharedCapacity))},
		{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"OK"}]}}]}`))},
	}}
	cfg := &config.Config{Gateway: config.GatewayConfig{MaxSameAccountRetriesGemini: 1}}
	svc := &GeminiMessagesCompatService{httpUpstream: upstream, cfg: cfg}
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	ctx := withMonitorProbeContext(context.Background())
	c, _ := newMonitorProbeContext(ctx, "/v1beta/models/gemini-2.5-flash:generateContent", body)
	account := &Account{
		ID: 713, Name: "monitor-probe", Platform: PlatformGemini, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "test-api-key", "base_url": "https://generativelanguage.googleapis.com"},
		Extra:       map[string]any{},
	}
	_, _ = svc.ForwardNative(ctx, c, account, "gemini-2.5-flash", "generateContent", false, body)
	require.Equal(t, 1, upstream.calls, "a monitor probe must not run the normal same-account retry budget")
}
func TestChannelMonitorV2ProbeDoesNotRetryOrMarkAntigravityCreditsExhausted(t *testing.T) {
	oldBaseURLs := append([]string(nil), antigravity.BaseURLs...)
	oldAvailability := antigravity.DefaultURLAvailability
	defer func() {
		antigravity.BaseURLs = oldBaseURLs
		antigravity.DefaultURLAvailability = oldAvailability
	}()
	antigravity.BaseURLs = []string{"https://ag-probe.test"}
	antigravity.DefaultURLAvailability = antigravity.NewURLAvailability(time.Minute)

	upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{
		{StatusCode: http.StatusTooManyRequests, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"status":"RESOURCE_EXHAUSTED","message":"QUOTA_EXHAUSTED"}}`))},
		{StatusCode: http.StatusForbidden, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"message":"Insufficient GOOGLE_ONE_AI credits"}}`))},
	}}
	account := &Account{
		ID: 714, Name: "monitor-probe-overages", Type: AccountTypeOAuth, Platform: PlatformAntigravity,
		Status: StatusActive, Schedulable: true, Concurrency: 1,
		Extra: map[string]any{
			"allow_overages": true,
		},
	}
	service := &AntigravityGatewayService{}
	result, err := service.antigravityRetryLoop(antigravityRetryLoopParams{
		ctx: withMonitorProbeContext(context.Background()), prefix: "monitor-probe", account: account,
		accessToken: "test-token", action: "generateContent", body: []byte(`{"model":"claude-sonnet-4-5","request":{}}`),
		httpUpstream: upstream, requestedModel: "claude-sonnet-4-5",
	})
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.resp)
	require.Equal(t, http.StatusTooManyRequests, result.resp.StatusCode)
	require.Equal(t, 1, upstream.callCount, "a probe must not send a credits-overages retry")
	require.False(t, account.isCreditsExhausted(), "a probe error must not write the normal five-hour credits block")
}
func TestChannelMonitorV2ProbeDoesNotDispatchToDisabledCompositeProvider(t *testing.T) {
	sender := &monitorProbeSenderStub{dispatched: true}
	executor := &monitorProbeExecutor{
		groups: monitorProbeGroupReaderStub{group: &Group{ID: 42, Platform: PlatformComposite, Status: "active"}},
		resolver: monitorProbeRouteResolverStub{decision: CompositeRouteDecision{
			Matched: true, GroupID: 42, TargetPlatform: PlatformOpenAI, UpstreamModel: "probe-model",
		}},
		sender: sender,
	}
	got := executor.run(context.Background(), monitorProbeJob{groupID: 42, model: "public-probe"}, []string{PlatformAnthropic})
	require.Equal(t, "abandoned", got.status)
	require.Zero(t, sender.groupID)
}

func TestChannelMonitorV2ProbeCompositeRouteFailureIsNotAvailabilityFailure(t *testing.T) {
	sender := &monitorProbeSenderStub{response: monitorProbeResponse{StatusCode: 503}}
	executor := &monitorProbeExecutor{
		groups:   monitorProbeGroupReaderStub{group: &Group{ID: 42, Platform: PlatformComposite, Status: "active"}},
		resolver: monitorProbeRouteResolverStub{decision: CompositeRouteDecision{Matched: false}},
		sender:   sender,
	}
	got := executor.run(context.Background(), monitorProbeJob{groupID: 42, model: "public-model"}, []string{PlatformOpenAI})
	require.Equal(t, "abandoned", got.status)
	require.Equal(t, "not_dispatched", got.reason)
	require.Zero(t, sender.groupID, "route resolution failed before any upstream request")
}
func TestChannelMonitorV2ProbeExecutorFailsClosed(t *testing.T) {
	validGroup := &Group{ID: 42, Platform: PlatformOpenAI, Status: "active"}
	validResponse := monitorProbeResponse{StatusCode: 200, Body: []byte(`{"choices":[{"finish_reason":"stop","message":{"content":"OK"}}]}`)}
	for _, tc := range []struct {
		name       string
		group      *Group
		resp       monitorProbeResponse
		err        error
		status     string
		reason     string
		dispatched bool
	}{
		{name: "inactive group", group: &Group{ID: 42, Platform: PlatformOpenAI, Status: "inactive"}, resp: validResponse, status: "abandoned", reason: "not_dispatched"},
		{name: "unfinished body", group: validGroup, resp: monitorProbeResponse{StatusCode: 200, Body: []byte(`{"choices":[{"finish_reason":null}]}`)}, dispatched: true, status: "failure", reason: "incomplete_response"},
		{name: "http failure", group: validGroup, resp: monitorProbeResponse{StatusCode: 503, Body: []byte(`{"error":"unavailable"}`)}, dispatched: true, status: "failure", reason: "upstream_http_error"},
		{name: "timeout", group: validGroup, err: context.DeadlineExceeded, dispatched: true, status: "failure", reason: "timeout"},
		{name: "sender preflight error", group: validGroup, err: errors.New("no account selected"), status: "abandoned", reason: "not_dispatched"},
		{name: "dispatched sender error", group: validGroup, err: errors.New("dial failed"), dispatched: true, status: "failure", reason: "upstream_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sender := &monitorProbeSenderStub{response: tc.resp, err: tc.err, dispatched: tc.dispatched}
			executor := &monitorProbeExecutor{groups: monitorProbeGroupReaderStub{group: tc.group}, sender: sender}
			got := executor.run(context.Background(), monitorProbeJob{groupID: 42, model: "gpt-4.1-mini"}, []string{PlatformOpenAI})
			require.Equal(t, tc.status, got.status)
			require.Equal(t, tc.reason, got.reason)
			if tc.group != nil && tc.group.Status == "inactive" {
				require.Zero(t, sender.groupID, "inactive groups must not send probes")
			}
		})
	}
}
func TestChannelMonitorV2ProbeRechecksAuthorizationAtTransport(t *testing.T) {
	revoked := errors.New("probe was disabled after selection")
	authorizations := 0
	enabled := false
	ctx := context.WithValue(context.Background(), monitorProbeDispatchAuthorizationKey{}, monitorProbeDispatchAuthorization(func(_ context.Context, platform string) error {
		require.Equal(t, PlatformOpenAI, platform)
		authorizations++
		if !enabled {
			return revoked
		}
		return nil
	}))
	ctx = context.WithValue(withMonitorProbeContext(ctx), monitorProbeDispatchGroupPlatformKey{}, PlatformOpenAI)
	require.ErrorIs(t, MarkMonitorProbeDispatched(ctx), revoked)
	require.False(t, MonitorProbeWasDispatched(ctx))
	require.Equal(t, 1, authorizations)

	enabled = true
	require.NoError(t, MarkMonitorProbeDispatched(ctx))
	require.True(t, MonitorProbeWasDispatched(ctx))
	require.Error(t, MarkMonitorProbeDispatched(ctx))
	require.Equal(t, 2, authorizations, "a duplicate must fail before another authorization query")
}

func TestChannelMonitorV2ProbeChecksCancellationAfterAuthorizing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = context.WithValue(ctx, monitorProbeDispatchAuthorizationKey{}, monitorProbeDispatchAuthorization(func(context.Context, string) error {
		cancel()
		return nil
	}))
	ctx = withMonitorProbeContext(ctx)
	require.ErrorIs(t, MarkMonitorProbeDispatched(ctx), context.Canceled)
	require.False(t, MonitorProbeWasDispatched(ctx))
}

func TestChannelMonitorV2ProbeDispatchCannotCrossRoundBoundary(t *testing.T) {
	now := time.Now()
	expired := withMonitorProbeContext(context.WithValue(context.Background(), monitorProbeDispatchDeadlineKey{}, now.Add(-time.Second)))
	require.ErrorIs(t, MarkMonitorProbeDispatched(expired), context.DeadlineExceeded)
	require.False(t, MonitorProbeWasDispatched(expired))
	active := withMonitorProbeContext(context.WithValue(context.Background(), monitorProbeDispatchDeadlineKey{}, now.Add(time.Minute)))
	require.NoError(t, MarkMonitorProbeDispatched(active))
	require.True(t, MonitorProbeWasDispatched(active))
}

func TestChannelMonitorV2ProbeBudgetUsesShanghaiCalendarDayAndHardLimit(t *testing.T) {
	beforeMidnightUTC := time.Date(2026, 12, 2, 15, 59, 0, 0, time.UTC)
	day, start := monitorProbeBudgetDay(beforeMidnightUTC)
	require.Equal(t, "2026-12-02", day)
	require.Equal(t, time.Date(2026, 12, 1, 16, 0, 0, 0, time.UTC), start)

	afterMidnightUTC := time.Date(2026, 12, 2, 16, 0, 0, 0, time.UTC)
	day, start = monitorProbeBudgetDay(afterMidnightUTC)
	require.Equal(t, "2026-12-03", day)
	require.Equal(t, time.Date(2026, 12, 2, 16, 0, 0, 0, time.UTC), start)

	require.False(t, monitorProbeBudgetAllowed(monitorProbeDailyLimit, time.Time{}, afterMidnightUTC))
	require.False(t, monitorProbeBudgetAllowed(99, afterMidnightUTC.Add(time.Minute), afterMidnightUTC))
	require.True(t, monitorProbeBudgetAllowed(99, afterMidnightUTC.Add(-time.Second), afterMidnightUTC))
}

func TestChannelMonitorV2ProbeSenderRejectsUnknownPlatform(t *testing.T) {
	sender := &monitorProbeGatewaySender{}
	_, err := sender.Probe(context.Background(), 42, "not-a-platform", "probe-model")
	require.Error(t, err)
}

type monitorProbeOpenAIGatewayStub struct {
	account   *Account
	accountID int64
	groupID   int64
	platform  string
	path      string
	body      []byte
	called    bool
}

func (s *monitorProbeOpenAIGatewayStub) selectMonitorProbeAccount(_ context.Context, groupID *int64, platform, _ string) (*Account, error) {
	if groupID != nil {
		s.groupID = *groupID
	}
	s.platform = platform
	return s.account, nil
}

func (s *monitorProbeOpenAIGatewayStub) ForwardAsChatCompletions(ctx context.Context, c *gin.Context, _ *Account, body []byte, _, _ string) (*OpenAIForwardResult, error) {
	s.called = true
	s.accountID, _ = ctx.Value(monitorProbeDispatchAccountKey{}).(int64)
	s.path = c.Request.URL.Path
	s.body = append([]byte(nil), body...)
	c.JSON(200, gin.H{"choices": []gin.H{{"finish_reason": "stop", "message": gin.H{"content": "OK"}}}})
	return &OpenAIForwardResult{}, nil
}

type monitorProbeAccountSlotStub struct {
	allowed   bool
	accountID int64
	limit     int
	released  bool
}

func (s *monitorProbeAccountSlotStub) AcquireAccountSlot(_ context.Context, accountID int64, limit int) (*AcquireResult, error) {
	s.accountID, s.limit = accountID, limit
	return &AcquireResult{Acquired: s.allowed, ReleaseFunc: func() { s.released = true }}, nil
}

func TestChannelMonitorV2ProbeSkipsBusyOrUnrelatedAccount(t *testing.T) {
	for _, scenario := range []struct {
		name    string
		groups  []int64
		allowed bool
	}{
		{name: "busy account", groups: []int64{42}},
		{name: "not in published group", groups: []int64{17}, allowed: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			gateway := &monitorProbeOpenAIGatewayStub{account: &Account{ID: 812, GroupIDs: scenario.groups, Concurrency: 1}}
			capacity := &monitorProbeAccountSlotStub{allowed: scenario.allowed}
			sender := &monitorProbeGatewaySender{openai: gateway, concurrency: capacity}
			_, err := sender.Probe(context.Background(), 42, PlatformGrok, "compatible-probe-model")
			require.Error(t, err)
			require.False(t, gateway.called)
			require.False(t, capacity.released)
		})
	}
}

func TestChannelMonitorV2ProbeOpenAIUsesChatCompletionsAdapter(t *testing.T) {
	gateway := &monitorProbeOpenAIGatewayStub{account: &Account{ID: 812, GroupIDs: []int64{42}, Concurrency: 5}}
	capacity := &monitorProbeAccountSlotStub{allowed: true}
	sender := &monitorProbeGatewaySender{openai: gateway, concurrency: capacity}
	got, err := sender.Probe(context.Background(), 42, PlatformGrok, "compatible-probe-model")
	require.NoError(t, err)
	require.True(t, gateway.called)
	require.Equal(t, int64(42), gateway.groupID)
	require.Equal(t, PlatformGrok, gateway.platform)
	require.Equal(t, int64(812), gateway.accountID)
	require.Equal(t, int64(812), capacity.accountID)
	require.Equal(t, 5, capacity.limit)
	require.True(t, capacity.released)
	require.Equal(t, "/v1/chat/completions", gateway.path)
	require.Contains(t, string(gateway.body), `"messages"`)
	require.Contains(t, string(gateway.body), `"max_tokens":1`)
	require.Equal(t, http.StatusOK, got.StatusCode)
	require.True(t, completedMonitorProbe(PlatformOpenAI, got.Body))
}

type monitorProbeRetryCountingUpstream struct {
	calls int
}

func (u *monitorProbeRetryCountingUpstream) response() (*http.Response, error) {
	u.calls++
	return &http.Response{
		StatusCode: http.StatusServiceUnavailable,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"overloaded_error","message":"temporary"}}`)),
	}, nil
}

func (u *monitorProbeRetryCountingUpstream) Do(*http.Request, string, int64, int) (*http.Response, error) {
	return u.response()
}

func (u *monitorProbeRetryCountingUpstream) DoWithTLS(*http.Request, string, int64, int, *tlsfingerprint.Profile) (*http.Response, error) {
	return u.response()
}

func TestChannelMonitorV2ProbeDoesNotRetryAnthropicUpstreamRequest(t *testing.T) {
	upstream := &monitorProbeRetryCountingUpstream{}
	gateway := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID:          512,
		Name:        "monitor-probe-test",
		Platform:    PlatformAnthropic,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "test-upstream-key", "base_url": "https://api.anthropic.com", "custom_error_codes_enabled": true, "custom_error_codes": []any{float64(400)}},
		Extra:       map[string]any{},
	}
	body := []byte(`{"model":"claude-haiku-4-5","max_tokens":1,"messages":[{"role":"user","content":"Reply with OK."}],"stream":false}`)
	parsed := &ParsedRequest{Body: NewRequestBodyRef(body), Model: "claude-haiku-4-5"}
	ctx := withMonitorProbeContext(context.Background())
	c, _ := newMonitorProbeContext(ctx, "/v1/messages", body)
	_, _ = gateway.Forward(ctx, c, account, parsed)
	require.Equal(t, 1, upstream.calls, "one budget reservation must never trigger hidden same-account retries")
}

func TestChannelMonitorV2ProbeSkipsNormalAccountErrorSideEffects(t *testing.T) {
	ctx := withMonitorProbeContext(context.Background())
	resp := &http.Response{StatusCode: http.StatusForbidden, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":"probe failure"}`))}
	account := &Account{ID: 31, Platform: PlatformAnthropic, Type: AccountTypeOAuth}
	gateway := &GatewayService{}
	require.NotPanics(t, func() { gateway.handleRetryExhaustedSideEffects(ctx, resp, account, "claude-haiku-4-5") })
	require.NotPanics(t, func() { gateway.handleFailoverSideEffects(ctx, resp, account, "claude-haiku-4-5") })

	antigravity := &AntigravityGatewayService{}
	antigravityAccount := &Account{ID: 32, Platform: PlatformAntigravity, Type: AccountTypeOAuth}
	require.NotPanics(t, func() {
		antigravity.handleUpstreamError(ctx, "monitor-probe", antigravityAccount, http.StatusTooManyRequests, make(http.Header), []byte(`{"error":"rate limited"}`), "gemini-2.5-flash", 0, "", false)
	})
	smart := antigravity.handleSmartRetry(antigravityRetryLoopParams{ctx: ctx}, &http.Response{StatusCode: http.StatusTooManyRequests, Header: make(http.Header)}, []byte(`{"error":"rate limited"}`), "https://upstream.invalid", 0, []string{"https://upstream.invalid"})
	require.Equal(t, smartRetryActionBreakWithResp, smart.action, "monitor probes must not run long account-level smart retries")
	openai := &OpenAIGatewayService{}
	openaiAccount := &Account{ID: 33, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	openaiBody := []byte(`{"error":{"code":"account_deactivated"}}`)
	openaiResp := &http.Response{StatusCode: http.StatusForbidden, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(openaiBody)))}
	require.Nil(t, openai.failoverOpenAIUpstreamHTTPError(ctx, nil, openaiAccount, openaiResp, openaiBody, "account_deactivated", "gpt-4.1-mini"))
}
