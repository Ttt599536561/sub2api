package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/typesafe"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const monitorProbeSystemOneQuestion = "probe"

var errMonitorProbeIncompleteResponse = errors.New("monitor probe received an incomplete response")

type monitorProbeContextKey struct{}

type monitorProbeContextState struct {
	dispatchedAt atomic.Pointer[time.Time]
}

func withMonitorProbeContext(ctx context.Context) context.Context {
	if monitorProbeState(ctx) != nil {
		return ctx
	}
	return context.WithValue(WithHTTPUpstreamRedirectsDisabled(ctx), monitorProbeContextKey{}, &monitorProbeContextState{})
}

func monitorProbeState(ctx context.Context) *monitorProbeContextState {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(monitorProbeContextKey{}).(*monitorProbeContextState)
	return state
}

func isMonitorProbeContext(ctx context.Context) bool {
	return monitorProbeState(ctx) != nil
}

// Monitoring uses existing credentials. Refresh and credential repair can
// change shared account state and belong to the regular OAuth lifecycle.
func existingMonitorProbeOAuthToken(account *Account) (string, error) {
	if expiresAt := account.GetCredentialAsTime("expires_at"); expiresAt != nil && !time.Now().Before(*expiresAt) {
		return "", errors.New("monitor probe OAuth access token expired")
	}
	token := strings.TrimSpace(account.GetCredential("access_token"))
	if token == "" {
		return "", errors.New("monitor probe OAuth access token missing")
	}
	return token, nil
}

// MarkMonitorProbeDispatched admits one upstream transport attempt for an internal probe.
func MarkMonitorProbeDispatched(ctx context.Context) error {
	state := monitorProbeState(ctx)
	if state == nil {
		return nil
	}
	if state.dispatchedAt.Load() != nil {
		return errors.New("monitor probe already dispatched")
	}
	if err := checkMonitorProbeDispatchTime(ctx); err != nil {
		return err
	}
	if authorize, ok := ctx.Value(monitorProbeDispatchAuthorizationKey{}).(monitorProbeDispatchAuthorization); ok {
		groupPlatform, _ := ctx.Value(monitorProbeDispatchGroupPlatformKey{}).(string)
		if err := authorize(ctx, groupPlatform); err != nil {
			return err
		}
		if err := checkMonitorProbeDispatchTime(ctx); err != nil {
			return err
		}
	}
	now := time.Now()
	if !state.dispatchedAt.CompareAndSwap(nil, &now) {
		return errors.New("monitor probe already dispatched")
	}
	return nil
}

func checkMonitorProbeDispatchTime(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline := monitorProbeDispatchDeadline(ctx); !deadline.IsZero() && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

// clearUndispatchedMonitorProbe is only for a transport that confirms it did not send.
func clearUndispatchedMonitorProbe(ctx context.Context) {
	if state := monitorProbeState(ctx); state != nil {
		state.dispatchedAt.Store(nil)
	}
}

// WithMonitorProbeContext marks an internal gateway call as a channel-monitor probe.
func WithMonitorProbeContext(ctx context.Context) context.Context {
	return withMonitorProbeContext(ctx)
}

// MonitorProbeWasDispatched reports whether this probe reached the upstream HTTP transport.
func MonitorProbeWasDispatched(ctx context.Context) bool {
	return monitorProbeWasDispatched(ctx)
}

func monitorProbeWasDispatched(ctx context.Context) bool {
	state := monitorProbeState(ctx)
	return state != nil && state.dispatchedAt.Load() != nil
}

type monitorProbeGroupLookup interface {
	GetByID(context.Context, int64) (*Group, error)
}

type monitorProbeRouteLookup interface {
	Resolve(context.Context, int64, string, string) (CompositeRouteDecision, error)
}

type monitorProbeSender interface {
	Probe(context.Context, int64, string, string, string) (monitorProbeResponse, error)
}

type monitorProbeOpenAIGateway interface {
	selectMonitorProbeAccount(context.Context, *int64, string, string, map[int64]struct{}) (*Account, error)
	ForwardAsChatCompletions(context.Context, *gin.Context, *Account, []byte, string, string) (*OpenAIForwardResult, error)
}

type monitorProbeAccountSlots interface {
	AcquireAccountSlot(context.Context, int64, int) (*AcquireResult, error)
}

type monitorProbeResponse struct {
	OutputTokens int
	CompletedAt  time.Time
	StatusCode   int
	Body         []byte
	AccountID    int64
}

type monitorProbeExecutor struct {
	groups   monitorProbeGroupLookup
	resolver monitorProbeRouteLookup
	sender   monitorProbeSender
}

func (e *monitorProbeExecutor) run(ctx context.Context, job monitorProbeJob, enabledPlatforms []string) monitorProbeOutcome {
	notDispatched := func() monitorProbeOutcome { return monitorProbeOutcome{status: "abandoned", reason: "not_dispatched"} }
	if e == nil || e.groups == nil || e.sender == nil || job.groupID <= 0 || strings.TrimSpace(job.model) == "" {
		return notDispatched()
	}
	probeCtx := withMonitorProbeContext(ctx)
	group, err := e.groups.GetByID(probeCtx, job.groupID)
	if err != nil || group == nil || group.Status != "active" {
		return notDispatched()
	}
	probeCtx = context.WithValue(probeCtx, monitorProbeDispatchGroupPlatformKey{}, group.Platform)
	platform, model := strings.ToLower(strings.TrimSpace(group.Platform)), strings.TrimSpace(job.model)
	if platform == PlatformComposite {
		if e.resolver == nil {
			return notDispatched()
		}
		decision, resolveErr := e.resolver.Resolve(probeCtx, group.ID, model, CompositeRouteEndpointChatCompletions)
		if resolveErr != nil || !decision.Matched || strings.TrimSpace(decision.TargetPlatform) == "" {
			return notDispatched()
		}
		platform = strings.ToLower(strings.TrimSpace(decision.TargetPlatform))
		if strings.TrimSpace(decision.UpstreamModel) != "" {
			model = strings.TrimSpace(decision.UpstreamModel)
		}
	}
	if probeCtx.Err() != nil || !slices.Contains(enabledPlatforms, platform) {
		return notDispatched()
	}
	probeCtx = context.WithValue(probeCtx, monitorProbeRequestedModelKey{}, model)
	customPrompt := job.CustomPrompt
	if job.manual {
		customPrompt = ""
	}
	response, err := e.sender.Probe(probeCtx, group.ID, platform, model, customPrompt)
	if !monitorProbeWasDispatched(probeCtx) {
		return notDispatched()
	}
	if err != nil || ctx.Err() != nil {
		return monitorProbeOutcome{status: "failure", reason: monitorProbeSendFailure(ctx, err), accountID: response.AccountID, dispatched: true}
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return monitorProbeOutcome{status: "failure", reason: "upstream_http_error", accountID: response.AccountID, dispatched: true}
	}
	if !completedMonitorProbe(platform, response.Body) {
		return monitorProbeOutcome{status: "failure", reason: "incomplete_response", accountID: response.AccountID, dispatched: true}
	}
	result := monitorProbeOutcome{status: "success", accountID: response.AccountID, dispatched: true}
	if response.OutputTokens > 0 {
		tokens := int64(response.OutputTokens)
		result.OutputTokens = &tokens
	}
	if start := monitorProbeState(probeCtx).dispatchedAt.Load(); start != nil && response.CompletedAt.After(*start) {
		ms := float64(response.CompletedAt.Sub(*start)) / float64(time.Millisecond)
		result.DurationMs = &ms
	}
	return result
}
func monitorProbeSendFailure(ctx context.Context, err error) string {
	if ctx.Err() == context.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if ctx.Err() == context.Canceled || errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	if errors.Is(err, errMonitorProbeIncompleteResponse) {
		return "incomplete_response"
	}
	return "upstream_error"
}

func completedMonitorProbe(platform string, body []byte) bool {
	if !gjson.ValidBytes(body) || gjson.GetBytes(body, "error").IsObject() {
		return false
	}
	platform = strings.ToLower(strings.TrimSpace(platform))
	if domain.UsesOpenAIGateway(platform) {
		status := gjson.GetBytes(body, "status").String()
		if status != "" {
			return status == "completed" && gjson.GetBytes(body, "output").IsArray()
		}
		choices := gjson.GetBytes(body, "choices").Array()
		if len(choices) == 0 || !choices[0].Get("message").IsObject() {
			return false
		}
		reason := choices[0].Get("finish_reason").String()
		return reason == "stop" || reason == "length" || reason == "tool_calls" || reason == "function_call"
	}
	switch platform {
	case PlatformTypeSafe:
		answer := gjson.GetBytes(body, "answers."+monitorProbeSystemOneQuestion)
		score := answer.Get("noul")
		return gjson.GetBytes(body, "error").Type == gjson.Null && answer.Get("type").String() == "noul" &&
			score.Type == gjson.Number && score.Num >= 0 && score.Num <= 1
	case PlatformAnthropic:
		return completedAnthropicMonitorProbe(gjson.GetBytes(body, "type").String(),
			gjson.GetBytes(body, "content").IsArray(), gjson.GetBytes(body, "stop_reason").String())
	case PlatformGemini, PlatformAntigravity:
		candidates := gjson.GetBytes(body, "candidates").Array()
		if len(candidates) == 0 {
			return false
		}
		reason := strings.ToUpper(candidates[0].Get("finishReason").String())
		return (reason == "STOP" || reason == "MAX_TOKENS") && candidates[0].Get("content.parts").IsArray()
	default:
		return false
	}
}

func completedAnthropicMonitorProbe(messageType string, hasContentArray bool, stopReason string) bool {
	if messageType != "message" || !hasContentArray {
		return false
	}
	switch stopReason {
	case "end_turn", "max_tokens", "stop_sequence", "tool_use":
		return true
	default:
		return false
	}
}

type monitorProbeGatewaySender struct {
	gateway     *GatewayService
	openai      monitorProbeOpenAIGateway
	gemini      *GeminiMessagesCompatService
	antigravity *AntigravityGatewayService
	concurrency monitorProbeAccountSlots
}

func (s *monitorProbeGatewaySender) Probe(ctx context.Context, groupID int64, platform, model, customPrompt string) (monitorProbeResponse, error) {
	if s == nil || groupID <= 0 || strings.TrimSpace(platform) == "" || strings.TrimSpace(model) == "" {
		return monitorProbeResponse{}, errors.New("invalid probe target")
	}
	platform = strings.ToLower(strings.TrimSpace(platform))
	model = strings.TrimSpace(model)
	spec, ok := domain.LookupPlatform(platform)
	if !ok {
		return monitorProbeResponse{}, fmt.Errorf("unsupported probe platform %q", platform)
	}
	forcedCtx := context.WithValue(ctx, ctxkey.ForcePlatform, platform)
	switch spec.Gateway {
	case domain.PlatformGatewayOpenAI:
		return s.probeOpenAI(forcedCtx, groupID, platform, model, customPrompt)
	case domain.PlatformGatewayGemini, domain.PlatformGatewayAntigravity:
		return s.probeGemini(forcedCtx, groupID, platform, model, customPrompt)
	case domain.PlatformGatewayAnthropic:
		return s.probeAnthropicGateway(forcedCtx, groupID, platform, model, customPrompt)
	default:
		return monitorProbeResponse{}, fmt.Errorf("unsupported probe gateway %q", spec.Gateway)
	}
}

func (s *OpenAIGatewayService) selectMonitorProbeAccount(ctx context.Context, groupID *int64, platform, model string, excluded map[int64]struct{}) (*Account, error) {
	ctx = s.withOpenAIGroupPrivacyRequirement(s.withOpenAIQuotaAutoPauseContext(ctx), groupID)
	ctx = s.withOpenAIProfitControlGate(ctx, groupID)
	return s.selectAccountForModelWithExclusions(ctx, groupID, platform, "", model, excluded, false, 0, OpenAIEndpointCapabilityChatCompletions, false)
}

var errMonitorProbeAccountBusy = errors.New("probe account is already at capacity")

// Only a known capacity rejection may try another eligible account. Each
// candidate goes through the same group, model, and gateway selection checks.
func (s *monitorProbeGatewaySender) selectAndAcquireAccount(ctx context.Context, groupID int64, selectAccount func(map[int64]struct{}) (*Account, error)) (*Account, func(), error) {
	excluded := map[int64]struct{}{}
	for {
		if err := checkMonitorProbeDispatchTime(ctx); err != nil {
			return nil, nil, err
		}
		account, err := selectAccount(excluded)
		if err != nil {
			return nil, nil, err
		}
		if account != nil {
			if _, seen := excluded[account.ID]; seen {
				return nil, nil, errMonitorProbeAccountBusy
			}
		}
		release, err := s.acquireAccount(ctx, groupID, account)
		if !errors.Is(err, errMonitorProbeAccountBusy) {
			return account, release, err
		}
		excluded[account.ID] = struct{}{}
	}
}

func (s *monitorProbeGatewaySender) acquireAccount(ctx context.Context, groupID int64, account *Account) (func(), error) {
	if account == nil {
		return nil, errors.New("no account selected")
	}
	if !slices.Contains(account.GroupIDs, groupID) && !slices.ContainsFunc(account.AccountGroups, func(membership AccountGroup) bool {
		return membership.GroupID == groupID
	}) {
		return nil, errors.New("selected account does not belong to the probe group")
	}
	if s.concurrency == nil {
		return nil, errors.New("account capacity service is unavailable")
	}
	slot, err := s.concurrency.AcquireAccountSlot(ctx, account.ID, account.Concurrency)
	if err != nil {
		return nil, err
	}
	if slot == nil {
		return nil, errors.New("account capacity service returned no decision")
	}
	if !slot.Acquired {
		return nil, errMonitorProbeAccountBusy
	}
	if slot.ReleaseFunc == nil {
		return nil, errors.New("capacity lease has no release function")
	}
	return slot.ReleaseFunc, nil
}

// Only automatic probes in an idle group carry a custom prompt.
func monitorProbeText(custom string) (string, int) {
	if custom != "" {
		return custom, 256
	}
	return "Reply with OK.", 1
}

func monitorProbeMessagesBody(model, custom string) []byte {
	prompt, limit := monitorProbeText(custom)
	body, _ := json.Marshal(gin.H{
		"model": model, "stream": false, "max_tokens": limit,
		"messages": []gin.H{{"role": "user", "content": prompt}},
	})
	return body
}

func (s *monitorProbeGatewaySender) probeOpenAI(ctx context.Context, groupID int64, platform, model, customPrompt string) (monitorProbeResponse, error) {
	if s.openai == nil {
		return monitorProbeResponse{}, errors.New("OpenAI gateway is unavailable")
	}
	id := groupID
	account, release, err := s.selectAndAcquireAccount(ctx, groupID, func(excluded map[int64]struct{}) (*Account, error) {
		return s.openai.selectMonitorProbeAccount(ctx, &id, platform, model, excluded)
	})
	if err != nil {
		return monitorProbeResponse{}, err
	}
	defer release()
	ctx = context.WithValue(ctx, monitorProbeDispatchAccountKey{}, account.ID)
	body := monitorProbeMessagesBody(model, customPrompt)
	c, recorder := newMonitorProbeContext(ctx, "/v1/chat/completions", body)
	forward, err := s.openai.ForwardAsChatCompletions(ctx, c, account, body, "", "")
	response := monitorProbeResponse{StatusCode: recorder.Code, Body: recorder.Body.Bytes(), AccountID: account.ID, CompletedAt: time.Now()}
	if forward != nil {
		response.OutputTokens = forward.Usage.OutputTokens
	}
	return response, err
}

func (s *monitorProbeGatewaySender) probeAnthropicGateway(ctx context.Context, groupID int64, platform, model, customPrompt string) (monitorProbeResponse, error) {
	if s.gateway == nil {
		return monitorProbeResponse{}, errors.New("gateway is unavailable")
	}
	if platform == PlatformTypeSafe && model != typesafe.JevLatestModel {
		return monitorProbeResponse{}, fmt.Errorf("unsupported System One probe model %q", model)
	}
	id := groupID
	account, release, err := s.selectAndAcquireAccount(ctx, groupID, func(excluded map[int64]struct{}) (*Account, error) {
		return s.gateway.SelectAccountForModelWithExclusions(ctx, &id, "", model, excluded)
	})
	if err != nil {
		return monitorProbeResponse{}, err
	}
	defer release()
	ctx = context.WithValue(ctx, monitorProbeDispatchAccountKey{}, account.ID)
	if platform == PlatformTypeSafe {
		instructions := customPrompt
		if instructions == "" {
			instructions = "Is this a connection test?"
		}
		body, err := json.Marshal(typesafe.Request{
			Model: model, State: "Connection test",
			Questions: map[string]typesafe.Question{
				monitorProbeSystemOneQuestion: {Type: "noul", Instructions: instructions},
			},
		})
		if err != nil {
			return monitorProbeResponse{}, err
		}
		c, _ := newMonitorProbeContext(ctx, typesafe.SystemOnePath, body)
		result, err := s.gateway.ForwardSystemOne(ctx, c, account, body)
		if err != nil {
			return monitorProbeResponse{AccountID: account.ID}, err
		}
		return monitorProbeResponse{StatusCode: result.StatusCode, Body: result.Body, AccountID: account.ID, CompletedAt: time.Now(), OutputTokens: result.Usage.OutputTokens}, nil
	}
	body := monitorProbeMessagesBody(model, customPrompt)
	parsed, err := ParseGatewayRequest(NewRequestBodyRef(body), PlatformAnthropic)
	if err != nil {
		return monitorProbeResponse{}, err
	}
	parsed.GroupID = &id
	c, recorder := newMonitorProbeContext(ctx, "/v1/messages", body)
	forward, err := s.gateway.Forward(ctx, c, account, parsed)
	response := monitorProbeResponse{StatusCode: recorder.Code, Body: recorder.Body.Bytes(), AccountID: account.ID, CompletedAt: time.Now()}
	if forward != nil {
		response.OutputTokens = forward.Usage.OutputTokens
	}
	return response, err
}

func (s *monitorProbeGatewaySender) probeGemini(ctx context.Context, groupID int64, platform, model, customPrompt string) (monitorProbeResponse, error) {
	if s.gemini == nil {
		return monitorProbeResponse{}, errors.New("probe gateway is unavailable for Gemini")
	}
	id := groupID
	account, release, err := s.selectAndAcquireAccount(ctx, groupID, func(excluded map[int64]struct{}) (*Account, error) {
		return s.gemini.SelectAccountForModelWithExclusions(ctx, &id, "", model, excluded)
	})
	if err != nil {
		return monitorProbeResponse{}, err
	}
	defer release()
	ctx = context.WithValue(ctx, monitorProbeDispatchAccountKey{}, account.ID)
	prompt, limit := monitorProbeText(customPrompt)
	body, _ := json.Marshal(gin.H{
		"contents":         []gin.H{{"role": "user", "parts": []gin.H{{"text": prompt}}}},
		"generationConfig": gin.H{"maxOutputTokens": limit, "temperature": 0},
	})
	c, recorder := newMonitorProbeContext(ctx, "/v1beta/models/"+url.PathEscape(model)+":generateContent", body)
	var forward *ForwardResult
	if account.Platform == PlatformAntigravity || platform == PlatformAntigravity {
		if s.antigravity == nil {
			return monitorProbeResponse{}, errors.New("probe gateway is unavailable for Antigravity")
		}
		forward, err = s.antigravity.ForwardGemini(ctx, c, account, model, "generateContent", false, body, false)
	} else {
		forward, err = s.gemini.ForwardNative(ctx, c, account, model, "generateContent", false, body)
	}
	response := monitorProbeResponse{StatusCode: recorder.Code, Body: recorder.Body.Bytes(), AccountID: account.ID, CompletedAt: time.Now()}
	if forward != nil {
		response.OutputTokens = forward.Usage.OutputTokens
	}
	return response, err
}

func newMonitorProbeContext(ctx context.Context, path string, body []byte) (*gin.Context, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body)).WithContext(ctx)
	c.Request.Header.Set("Content-Type", "application/json")
	c.Request.Header.Set("User-Agent", "Sub2API-ChannelMonitor/2")
	return c, recorder
}
