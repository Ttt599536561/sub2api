package service

import (
	"context"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
)

// CaptureResponsesEffortUpdate preserves both interpretations of a client
// alias until the selected account resolves the wire model.
func (req *InflightEstimateRequest) CaptureResponsesEffortUpdate(body []byte) {
	_, effort := activeResponsesEffortUpdate(body, true)
	if effort == "" {
		return
	}
	req.PersistentReasoning = false
	if strings.EqualFold(effort, "disabled") {
		req.persistentUpdate = true
		_, effort = activeResponsesEffortUpdate(body, false)
	}
	if effort != "" {
		req.ReasoningEffort = strings.Clone(effort)
		req.NestedReasoning = true
	}
}

// A max request may be sent as xhigh on a legacy model. Only enumerate
// accounts for this case when the price actually depends on that difference.
func (d inflightEstimateDeps) needsEffortRoute(ctx context.Context, key *APIKey, req InflightEstimateRequest) bool {
	if d.openAI == nil || (d.snapshot == nil && d.openAI.accountRepo == nil) ||
		req.Kind != InflightEstimateToken || req.SkipForcedServiceTier {
		return false
	}
	if req.persistentUpdate || req.persistentCeiling(key.Group) != "" {
		return true
	}
	if d.resolver == nil || !strings.EqualFold(req.ReasoningEffort, "max") {
		return false
	}
	primary, fallbacks, _, _ := inflightBillingModelCandidates(ctx, d, key, req.Model)
	for _, model := range append(primary, fallbacks...) {
		price := d.resolver.Resolve(ctx, PricingInput{Model: model, GroupID: key.GroupID, Group: key.Group})
		if price != nil && price.channelPricing != nil {
			rates := price.channelPricing.ReasoningEffortMultipliers
			if reasoningEffortBillingMultiplier("max", rates) != reasoningEffortBillingMultiplier("xhigh", rates) {
				return true
			}
		}
	}
	return false
}

// Persistent becomes a fixed, billable effort only under a downgrade policy.
// The actual model is checked separately for each possible forwarding route.
func (req InflightEstimateRequest) persistentCeiling(group *Group) string {
	if req.Kind != InflightEstimateToken || req.SkipForcedServiceTier || group == nil ||
		(!req.persistentUpdate && !req.PersistentReasoning && !strings.EqualFold(strings.TrimSpace(req.ReasoningEffort), "disabled")) ||
		NormalizeMaxReasoningEffortOverLimit(group.MaxReasoningEffortOverLimit) == ReasoningEffortOverLimitDeny {
		return ""
	}
	return NormalizeMaxReasoningEffort(group.MaxReasoningEffort)
}

// forwardedEffort mirrors the transformations that occur after admission.
// A normal Responses/Chat HTTP body has already passed its group policy.
// Messages converts first, and unpinned pools and WS apply policy later.
func (req InflightEstimateRequest) forwardedEffort(ctx context.Context, key *APIKey, account *Account, endpoint, platform, inputModel, wireModel string) string {
	if req.Kind != InflightEstimateToken || req.SkipForcedServiceTier {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if wireModel == "" {
		wireModel = inputModel
	}
	effort := req.ReasoningEffort
	transport, _ := ctx.Value(openAIRequestTransportKey{}).(OpenAIUpstreamTransport)
	ws := transport == OpenAIUpstreamTransportResponsesWebsocketV2Ingress
	_, pinned := ResolvedTargetPlatformFromContext(ctx)
	pool := !pinned && len(CompositeCandidatePlatformsFromContext(ctx)) > 0
	messages := endpoint == CompositeRouteEndpointMessages
	if messages || (platform == PlatformAnthropic && !req.OpenAIHTTPResponses && effort == "") {
		effort = req.OutputEffort
	}
	if messages && platform == PlatformOpenAI && (account == nil || resolveUpstreamProtocol(account, APIProtocolAnthropic, wireModel, nil) != APIProtocolAnthropic) {
		// Model suffixes and explicit thinking controls are interpreted before
		// group mappings on the converted Messages request.
		msg := apicompat.AnthropicRequest{Model: inputModel}
		if effort != "" {
			msg.OutputConfig = &apicompat.AnthropicOutputConfig{Effort: effort}
		}
		applyOpenAICompatModelNormalization(&msg)
		converted := "medium"
		if msg.OutputConfig != nil && msg.OutputConfig.Effort != "" {
			converted = msg.OutputConfig.Effort
		}
		if req.ThinkingType == "disabled" {
			converted = "none"
		}
		effort = openAICompatAnthropicReasoningEffort(&msg, wireModel, converted)
		if policy, ok := ctx.Value(openAIReasoningEffortPolicyContextKey{}).(openAIReasoningEffortPolicy); ok {
			effort = inflightMappedEffort(effort, wireModel, policy.maxEffort, policy.mappings)
		}
		return effort
	}
	if (ws || pool) && key.Group != nil && (platform == PlatformOpenAI || platform == PlatformAnthropic) {
		effort = inflightMappedEffort(effort, req.Model, key.Group.MaxReasoningEffort, key.Group.ReasoningEffortMappings)
		if platform == PlatformAnthropic && effort == "minimal" {
			effort = "low"
		}
	}
	if platform == PlatformOpenAI && !messages && (account == nil || account.IsOpenAI()) {
		// WS and unpinned pools still have an ingress policy pass before
		// account mapping. A post-mapping cap must not reapply effort mappings.
		if req.persistentUpdate && openai.GPT63ModelID(wireModel) != "" {
			effort = "disabled"
		}
		if ceiling := req.persistentCeiling(key.Group); ceiling != "" &&
			(openai.GPT63ModelID(wireModel) != "" || ((ws || pool) && openai.GPT63ModelID(req.Model) != "")) {
			effort = ceiling
		}
	}
	if req.OpenAIHTTPResponses && account != nil {
		if effort == "none" && !shouldPreserveOpenAIResponsesNoneReasoningEffort(account) {
			effort = ""
		}
		if account.IsOpenAIOAuthLike() {
			mapped := account.GetMappedModel(inputModel)
			if req.OpenAICompactPath && req.NestedReasoning && isOpenAIGPT56Model(mapped) && effort == "max" {
				effort = "xhigh"
			}
			if effort == "" && strings.EqualFold(req.ReasoningMode, "pro") && !isOpenAIGPT6Model(mapped) {
				effort = "max"
			}
		}
		if req.NestedReasoning && effort == "minimal" && !account.IsOpenAIPassthroughEnabled() && !shouldForwardOpenAIResponsesViaRawChatCompletions(account) {
			effort = "none"
		}
	}
	if platform == PlatformOpenAI {
		if effort == "" && (ws || req.OpenAIHTTPResponses) {
			effort = deriveOpenAIReasoningEffortFromModelCandidates([]string{wireModel, inputModel, req.Model})
		}
		if effort != "" {
			return normalizeOpenAIReasoningEffortForModel(effort, wireModel)
		}
	}
	if effort == "" && (req.ThinkingType == "enabled" || req.ThinkingType == "adaptive") {
		return optionalStringValue(DefaultEffortForThinkingEnabled(wireModel))
	}
	return effort
}

// A denied request is never settled. For admitted requests apply the same
// single mapping and ceiling as ApplyReasoningEffortPolicy.
func inflightMappedEffort(effort, model, ceiling string, mappings []ReasoningEffortMapping) string {
	if effort == "" {
		return ""
	}
	if len(mappings) > 0 {
		effort, _ = mapReasoningEffort(effort, mappings, model)
	}
	if maxRank, ok := reasoningEffortRank(ceiling); ok {
		if rank, known := reasoningEffortRank(effort); known && rank > maxRank {
			return NormalizeMaxReasoningEffort(ceiling)
		}
	}
	return effort
}
