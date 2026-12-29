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

// Leave time for another account within the worker's 25-second budget.
const monitorProbeAccountTimeout = 12 * time.Second

var errMonitorProbeIncompleteResponse = errors.New("monitor probe received an incomplete response")

type monitorProbeContextKey struct{}

type monitorProbeContextState struct {
	dispatched          atomic.Bool
	denied              atomic.Bool
	selectionIncomplete atomic.Bool
	exchangeNanos       atomic.Int64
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

// Shared selectors skip candidates on lookup errors. For a probe this means
// exhaustion cannot prove that every eligible account failed.
func markMonitorProbeSelectionIncomplete(ctx context.Context) {
	if state := monitorProbeState(ctx); state != nil {
		state.selectionIncomplete.Store(true)
	}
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
	if state.dispatched.Load() {
		return errors.New("monitor probe already dispatched")
	}
	if err := checkMonitorProbeDispatchTime(ctx); err != nil {
		return err
	}
	if authorize, ok := ctx.Value(monitorProbeDispatchAuthorizationKey{}).(monitorProbeDispatchAuthorization); ok {
		groupPlatform, _ := ctx.Value(monitorProbeDispatchGroupPlatformKey{}).(string)
		if err := authorize(ctx, groupPlatform); err != nil {
			// Losing an individual account still permits selecting another.
			// Losing the group, configuration or job stops the entire probe.
			if !errors.Is(err, errMonitorProbeAccountIneligible) {
				state.denied.Store(true)
			}
			return err
		}
		if err := checkMonitorProbeDispatchTime(ctx); err != nil {
			return err
		}
	}
	if !state.dispatched.CompareAndSwap(false, true) {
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
		state.dispatched.Store(false)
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
	return state != nil && state.dispatched.Load()
}

type monitorProbeGroupLookup interface {
	GetByID(context.Context, int64) (*Group, error)
}

type monitorProbeRouteLookup interface {
	Resolve(context.Context, int64, string, string) (CompositeRouteDecision, error)
}

type monitorProbeSender interface {
	Probe(context.Context, int64, string, string, *monitorProbeCandidates) (monitorProbeResponse, error)
}

// Track selections only for this logical probe. An account that was busy or
// failed preflight prevents a definitive group failure, but not a success.
type monitorProbeCandidates struct {
	excluded   map[int64]struct{}
	unverified bool
}

func newMonitorProbeCandidates() *monitorProbeCandidates {
	return &monitorProbeCandidates{excluded: make(map[int64]struct{})}
}

type monitorProbeOpenAIGateway interface {
	selectMonitorProbeAccount(context.Context, *int64, string, string, map[int64]struct{}) (*Account, error)
	ForwardAsChatCompletions(context.Context, *gin.Context, *Account, []byte, string, string) (*OpenAIForwardResult, error)
}

type monitorProbeAccountSlots interface {
	AcquireAccountSlot(context.Context, int64, int) (*AcquireResult, error)
}

type monitorProbeResponse struct {
	platform       string
	receivedInTime bool
	OutputTokens   int
	StatusCode     int
	Body           []byte
	AccountID      int64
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
	probeCtx = context.WithValue(probeCtx, ctxkey.Group, group)
	probeCtx = context.WithValue(probeCtx, monitorProbeDispatchGroupPlatformKey{}, group.Platform)
	platform, model := strings.ToLower(strings.TrimSpace(group.Platform)), strings.TrimSpace(job.model)
	if platform == PlatformComposite {
		if e.resolver == nil {
			return notDispatched()
		}
		decision, resolveErr := e.resolver.Resolve(probeCtx, group.ID, model, CompositeRouteEndpointChatCompletions)
		if resolveErr != nil || !decision.Matched {
			return notDispatched()
		}
		if isCompositePoolDecision(decision) {
			// Filter a copy: the resolver's original ownership decision may be cached.
			var enabled []string
			for _, candidate := range decision.CandidatePlatforms {
				if slices.Contains(enabledPlatforms, candidate) {
					enabled = append(enabled, candidate)
				}
			}
			if len(enabled) == 0 {
				return notDispatched()
			}
			decision.CandidatePlatforms = enabled
		} else {
			platform = strings.ToLower(strings.TrimSpace(decision.TargetPlatform))
		}
		probeCtx = WithCompositeRouteDecision(probeCtx, decision)
		if strings.TrimSpace(decision.UpstreamModel) != "" {
			model = strings.TrimSpace(decision.UpstreamModel)
		}
	}
	if probeCtx.Err() != nil || (!GenericCompositePoolActive(probeCtx) && !slices.Contains(enabledPlatforms, platform)) {
		return notDispatched()
	}
	// Native Gemini scheduling may also select a mixed-scheduling Antigravity
	// account in this group, provided monitoring has enabled both platforms.
	if platform != PlatformComposite && (platform != PlatformGemini || !slices.Contains(enabledPlatforms, PlatformAntigravity)) {
		probeCtx = context.WithValue(probeCtx, ctxkey.ForcePlatform, platform)
	}
	return e.probeAccounts(probeCtx, group.ID, platform, model)
}

func (e *monitorProbeExecutor) probeAccounts(ctx context.Context, groupID int64, platform, model string) monitorProbeOutcome {
	candidates := newMonitorProbeCandidates()
	var last monitorProbeOutcome
	for checkMonitorProbeDispatchTime(ctx) == nil {
		// Never carry a previous transport's admission or latency into the next
		// account. Keep the original route, round deadline and worker authority.
		state := &monitorProbeContextState{}
		attempt, cancel := context.WithTimeout(context.WithValue(ctx, monitorProbeContextKey{}, state), monitorProbeAccountTimeout)
		response, err := e.sender.Probe(attempt, groupID, platform, model, candidates)
		sent := state.dispatched.Load()
		if sent {
			last = monitorProbeResult(attempt, platform, response, err)
		}
		selectionComplete := attempt.Err() == nil && !state.selectionIncomplete.Load()
		cancel()

		if last.status == "success" {
			return last
		}
		if state.denied.Load() || checkMonitorProbeDispatchTime(ctx) != nil {
			break
		}
		if response.AccountID <= 0 {
			// Only a clean exhaustion of candidates confirms a group failure.
			if last.dispatched && !candidates.unverified && selectionComplete && errors.Is(err, ErrNoAvailableAccounts) {
				return last
			}
			break
		}
		if !sent {
			candidates.unverified = true
		}
		if _, seen := candidates.excluded[response.AccountID]; seen {
			break
		}
		candidates.excluded[response.AccountID] = struct{}{}
	}
	if !last.dispatched {
		return monitorProbeOutcome{status: "abandoned", reason: "not_dispatched"}
	}
	// Do not let the durable queue replay a partially executed probe.
	last.status, last.reason = "abandoned", "failover_incomplete"
	if errors.Is(ctx.Err(), context.Canceled) {
		last.reason = "shutdown"
	}
	return last
}

func monitorProbeResult(ctx context.Context, platform string, response monitorProbeResponse, err error) monitorProbeOutcome {
	if err != nil || (!response.receivedInTime && ctx.Err() != nil) {
		return monitorProbeOutcome{status: "failure", reason: monitorProbeSendFailure(ctx, err), accountID: response.AccountID, dispatched: true}
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return monitorProbeOutcome{status: "failure", reason: "upstream_http_error", accountID: response.AccountID, dispatched: true}
	}
	if platform == PlatformComposite {
		platform = response.platform
	}
	if !completedMonitorProbe(platform, response.Body) {
		return monitorProbeOutcome{status: "failure", reason: "incomplete_response", accountID: response.AccountID, dispatched: true}
	}
	result := monitorProbeOutcome{status: "success", accountID: response.AccountID, dispatched: true}
	if response.OutputTokens > 0 {
		tokens := int64(response.OutputTokens)
		result.OutputTokens = &tokens
	}
	if duration := MonitorProbeTransportDuration(ctx); duration > 0 {
		ms := float64(duration) / float64(time.Millisecond)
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

func (s *monitorProbeGatewaySender) Probe(ctx context.Context, groupID int64, platform, model string, candidates *monitorProbeCandidates) (monitorProbeResponse, error) {
	if s == nil || groupID <= 0 || strings.TrimSpace(platform) == "" || strings.TrimSpace(model) == "" {
		return monitorProbeResponse{}, errors.New("invalid probe target")
	}
	platform = strings.ToLower(strings.TrimSpace(platform))
	model = strings.TrimSpace(model)
	pool := platform == PlatformComposite && GenericCompositePoolActive(ctx)
	requestedModel := model
	// System One forwards its validated public body to the account mapper.
	if !pool && platform != PlatformTypeSafe {
		model = s.channelForwardModel(ctx, groupID, model)
	}
	thresholdModel := model
	if pool && slices.Contains(CompositeCandidatePlatformsFromContext(ctx), PlatformAnthropic) {
		// The Fable utilization window is specific to Anthropic accounts.
		// Resolve that platform's channel alias before the pool filters accounts.
		thresholdModel = s.channelForwardModel(WithResolvedTargetPlatform(ctx, PlatformAnthropic), groupID, model)
	}
	ctx = context.WithValue(ctx, monitorProbeRequestedModelKey{}, thresholdModel)
	account, release, err := s.selectAndAcquireAccount(ctx, groupID, candidates, func(excluded map[int64]struct{}) (*Account, error) {
		if pool {
			if s.gateway == nil {
				return nil, errors.New("composite probe gateway is unavailable")
			}
			// No sticky key or user session. The ordinary group selector applies
			// pool membership, model claims, pricing and account eligibility.
			return s.gateway.selectAccountForResolvedGroup(ctx, &groupID, "", model, excluded, platform, false)
		}
		spec, _ := domain.LookupPlatform(platform)
		switch spec.Gateway {
		case domain.PlatformGatewayOpenAI:
			if s.openai != nil {
				return s.openai.selectMonitorProbeAccount(ctx, &groupID, platform, model, excluded)
			}
		case domain.PlatformGatewayGemini, domain.PlatformGatewayAntigravity:
			if s.gateway != nil {
				forced, _ := ctx.Value(ctxkey.ForcePlatform).(string)
				return s.gateway.selectAccountForResolvedGroup(ctx, &groupID, "", model, excluded, platform, platform == PlatformGemini && forced == "")
			}
		case domain.PlatformGatewayAnthropic:
			if s.gateway != nil {
				return s.gateway.SelectAccountForModelWithExclusions(ctx, &groupID, "", requestedModel, excluded)
			}
		}
		return nil, fmt.Errorf("probe gateway is unavailable for %q", platform)
	})
	if err != nil {
		return monitorProbeResponse{}, err
	}
	defer release()
	if pool {
		platform = account.Platform
		ctx = WithResolvedTargetPlatform(ctx, platform)
		ctx = context.WithValue(ctx, ctxkey.ForcePlatform, platform)
		model = s.channelForwardModel(ctx, groupID, model)
	}
	ctx = context.WithValue(ctx, monitorProbeDispatchAccountKey{}, account.ID)
	spec, _ := domain.LookupPlatform(platform)
	var response monitorProbeResponse
	switch spec.Gateway {
	case domain.PlatformGatewayOpenAI:
		response, err = s.probeOpenAI(ctx, account, model)
	case domain.PlatformGatewayGemini, domain.PlatformGatewayAntigravity:
		response, err = s.probeGemini(ctx, account, model)
	case domain.PlatformGatewayAnthropic:
		response, err = s.probeAnthropicGateway(ctx, groupID, account, platform, model)
	default:
		return monitorProbeResponse{}, fmt.Errorf("unsupported probe platform %q", platform)
	}
	response.platform = platform
	response.AccountID = account.ID
	// The deferred Redis slot release can outlive the attempt deadline.
	// A reply already received in time must not cause a second paid call.
	response.receivedInTime = ctx.Err() == nil
	return response, err
}

func (s *monitorProbeGatewaySender) channelForwardModel(ctx context.Context, groupID int64, model string) string {
	if s.gateway != nil {
		mapping, _ := s.gateway.ResolveChannelMappingAndRestrict(ctx, &groupID, model)
		if mapping.Mapped && strings.TrimSpace(mapping.MappedModel) != "" {
			return strings.TrimSpace(mapping.MappedModel)
		}
	}
	return model
}

func (s *OpenAIGatewayService) selectMonitorProbeAccount(ctx context.Context, groupID *int64, platform, model string, excluded map[int64]struct{}) (*Account, error) {
	ctx = WithOpenAINativeModelMapping(ctx)
	ctx = s.withOpenAIGroupPrivacyRequirement(s.withOpenAIQuotaAutoPauseContext(ctx), groupID)
	ctx = s.withOpenAIProfitControlGate(ctx, groupID)
	return s.selectAccountForModelWithExclusions(ctx, groupID, platform, "", model, excluded, false, 0, OpenAIEndpointCapabilityChatCompletions, false)
}

var errMonitorProbeAccountBusy = errors.New("probe account is already at capacity")

func (s *monitorProbeGatewaySender) selectAndAcquireAccount(ctx context.Context, groupID int64, candidates *monitorProbeCandidates, selectAccount func(map[int64]struct{}) (*Account, error)) (*Account, func(), error) {
	excluded := candidates.excluded
	for {
		if err := checkMonitorProbeDispatchTime(ctx); err != nil {
			return nil, nil, err
		}
		account, err := selectAccount(excluded)
		if err != nil {
			return nil, nil, err
		}
		if account == nil {
			return nil, nil, ErrNoAvailableAccounts
		}
		if _, seen := excluded[account.ID]; seen {
			return nil, nil, errors.New("probe selector returned an excluded account")
		}
		// Shared scheduling buckets can include accounts bound to other groups.
		// Keep looking for an in-group candidate before taking a slot.
		if !account.matchesSchedulingGroup(&groupID) {
			excluded[account.ID] = struct{}{}
			continue
		}
		publicModel, _ := RequestedPublicModelFromContext(ctx)
		source, _ := CompositeRouteSourceFromContext(ctx)
		// Pool selection already applies the ordinary claim tier and its
		// unfiltered OpenAI passthrough exception.
		if source == CompositeRouteSourceAccount && !compositeMixedSchedulingExpandedAccount(ctx, account) && !CompositeAccountMeetsClaimTier(ctx, account, publicModel) {
			excluded[account.ID] = struct{}{}
			continue
		}
		if GenericCompositePoolActive(ctx) {
			scoped := WithResolvedTargetPlatform(ctx, account.Platform)
			if !slices.Contains(CompositeCandidatePlatformsFromContext(ctx), account.Platform) ||
				s.gateway.checkChannelPricingRestriction(scoped, &groupID, publicModel) ||
				s.gateway.isStickyAccountUpstreamRestricted(ctx, &groupID, account, publicModel) {
				excluded[account.ID] = struct{}{}
				continue
			}
		}

		release, err := s.acquireAccount(ctx, account)
		if !errors.Is(err, errMonitorProbeAccountBusy) {
			return account, release, err
		}
		candidates.unverified = true
		excluded[account.ID] = struct{}{}
	}
}

func (s *monitorProbeGatewaySender) acquireAccount(ctx context.Context, account *Account) (func(), error) {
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

func (s *monitorProbeGatewaySender) probeOpenAI(ctx context.Context, account *Account, model string) (monitorProbeResponse, error) {
	if s.openai == nil {
		return monitorProbeResponse{}, errors.New("OpenAI gateway is unavailable")
	}
	modelJSON, _ := json.Marshal(model)
	body := []byte(fmt.Sprintf(`{"model":%s,"messages":[{"role":"user","content":"Reply with OK."}],"max_tokens":1,"stream":false}`, modelJSON))
	c, recorder := newMonitorProbeContext(ctx, "/v1/chat/completions", body)
	forward, err := s.openai.ForwardAsChatCompletions(ctx, c, account, body, "", "")
	response := monitorProbeResponse{StatusCode: recorder.Code, Body: recorder.Body.Bytes(), AccountID: account.ID}
	if forward != nil {
		response.OutputTokens = forward.Usage.OutputTokens
	}
	return response, err
}

func (s *monitorProbeGatewaySender) probeAnthropicGateway(ctx context.Context, groupID int64, account *Account, platform, model string) (monitorProbeResponse, error) {
	if s.gateway == nil {
		return monitorProbeResponse{}, errors.New("gateway is unavailable")
	}
	if platform == PlatformTypeSafe && model != typesafe.JevLatestModel {
		return monitorProbeResponse{}, fmt.Errorf("unsupported System One probe model %q", model)
	}
	if platform == PlatformTypeSafe {
		body, err := json.Marshal(typesafe.Request{
			Model: model, State: "Connection test",
			Questions: map[string]typesafe.Question{
				monitorProbeSystemOneQuestion: {Type: "noul", Instructions: "Is this a connection test?"},
			},
		})
		if err != nil {
			return monitorProbeResponse{}, err
		}
		c, _ := newMonitorProbeContext(ctx, typesafe.SystemOnePath, body)
		result, err := s.gateway.ForwardSystemOne(ctx, c, account, body, model)
		if err != nil {
			return monitorProbeResponse{AccountID: account.ID}, err
		}
		return monitorProbeResponse{StatusCode: result.StatusCode, Body: result.Body, AccountID: account.ID, OutputTokens: result.Usage.OutputTokens}, nil
	}
	modelJSON, _ := json.Marshal(model)
	body := []byte(fmt.Sprintf(`{"model":%s,"max_tokens":1,"messages":[{"role":"user","content":"Reply with OK."}],"stream":false}`, modelJSON))
	parsed, err := ParseGatewayRequest(NewRequestBodyRef(body), PlatformAnthropic)
	if err != nil {
		return monitorProbeResponse{}, err
	}
	parsed.GroupID = &groupID
	c, recorder := newMonitorProbeContext(ctx, "/v1/messages", body)
	forward, err := s.gateway.Forward(ctx, c, account, parsed)
	response := monitorProbeResponse{StatusCode: recorder.Code, Body: recorder.Body.Bytes(), AccountID: account.ID}
	if forward != nil {
		response.OutputTokens = forward.Usage.OutputTokens
	}
	return response, err
}

func (s *monitorProbeGatewaySender) probeGemini(ctx context.Context, account *Account, model string) (monitorProbeResponse, error) {
	if s.gemini == nil {
		return monitorProbeResponse{}, errors.New("probe gateway is unavailable for Gemini")
	}
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"Reply with OK."}]}],"generationConfig":{"maxOutputTokens":1,"temperature":0}}`)
	c, recorder := newMonitorProbeContext(ctx, "/v1beta/models/"+url.PathEscape(model)+":generateContent", body)
	var forward *ForwardResult
	var err error
	// Match the native Gemini handler: Antigravity API keys use generateContent.
	if account.Platform == PlatformAntigravity && account.Type != AccountTypeAPIKey {
		if s.antigravity == nil {
			return monitorProbeResponse{}, errors.New("probe gateway is unavailable for Antigravity")
		}
		forward, err = s.antigravity.ForwardGemini(ctx, c, account, model, "generateContent", false, body, false)
	} else {
		forward, err = s.gemini.ForwardNative(ctx, c, account, model, "generateContent", false, body)
	}
	response := monitorProbeResponse{StatusCode: recorder.Code, Body: recorder.Body.Bytes(), AccountID: account.ID}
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
