package service

import (
	"context"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
)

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
