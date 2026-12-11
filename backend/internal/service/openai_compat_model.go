package service

import (
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
)

func NormalizeOpenAICompatRequestedModel(model string) string {
	if base := openai.GPT62ModelID(model); base != "" {
		return base
	}
	if openai.IsGPT61TerraModelSpelling(model) {
		return "gpt-6.1-terra"
	}
	if openai.IsGPT61SolModelSpelling(model) {
		return "gpt-6.1-sol"
	}
	trimmed := strings.TrimSpace(model)
	if trimmed == "" {
		return ""
	}

	normalized, _, ok := splitOpenAICompatReasoningModel(trimmed)
	if !ok || normalized == "" {
		return trimmed
	}
	return normalized
}

type compositeTextForwardModel struct {
	billing string
	wire    string
}

// delegatedCompositeTextModels projects only the generic gateway's delegated
// Messages/Chat paths. Responses and native-protocol accounts use their own mapping.
func delegatedCompositeTextModels(account *Account, endpoint, input, fallback string) []compositeTextForwardModel {
	if !account.IsOpenAICompatible() || !account.CompositePoolDelegatesToOpenAI(endpoint) {
		return nil
	}
	return openAITextForwardModels(account, endpoint, input, fallback)
}

// Both OpenAI text handlers use the same converters whether dispatched directly
// or by the generic gateway. Responses retains its transport-specific mapping.
func openAITextForwardModels(account *Account, endpoint, input, fallback string) []compositeTextForwardModel {
	if endpoint != CompositeRouteEndpointMessages && endpoint != CompositeRouteEndpointChatCompletions {
		return nil
	}
	inputs := []string{input}
	if endpoint == CompositeRouteEndpointMessages {
		inputs = openAIForwardMessagesBillingInputs(account, input, fallback)
	}
	routes := make([]compositeTextForwardModel, 0, len(inputs))
	for _, model := range inputs {
		billing := resolveOpenAIForwardModel(account, model, fallback)
		routes = append(routes, compositeTextForwardModel{billing: billing, wire: normalizeOpenAIModelForUpstream(account, billing)})
	}
	return routes
}

// Native Anthropic passthrough maps the raw input. The converters first split
// the model and effort. An adaptive model catalog may enable either path
// after admission; quote both only if that could change the billing input.
func openAIForwardMessagesBillingInputs(account *Account, model, fallback string) []string {
	req := apicompat.AnthropicRequest{Model: model}
	applyOpenAICompatModelNormalization(&req)
	if req.Model == model {
		return []string{model}
	}
	routingModel := normalizeOpenAIModelForUpstream(account, resolveOpenAIForwardModel(account, model, fallback))
	if account.routesByModel() && account.GetAPIProtocol() == APIProtocolAdaptive && account.providerProfile().ModelCatalog {
		native := resolveUpstreamProtocol(account, APIProtocolAnthropic, routingModel, []string{APIProtocolAnthropic})
		converted := resolveUpstreamProtocol(account, APIProtocolAnthropic, routingModel, []string{APIProtocolResponses, APIProtocolChatCompletions})
		if native == APIProtocolAnthropic && converted != APIProtocolAnthropic {
			return []string{model, req.Model}
		}
	}
	if resolveUpstreamProtocol(account, APIProtocolAnthropic, routingModel, nil) == APIProtocolAnthropic {
		return []string{model}
	}
	return []string{req.Model}
}

func applyOpenAICompatModelNormalization(req *apicompat.AnthropicRequest) {
	if req != nil && (openai.GPT62ModelID(req.Model) != "" || openai.IsGPT61SolModelSpelling(req.Model) || openai.IsGPT61TerraModelSpelling(req.Model)) {
		canonical := openai.CanonicalizeOpenAIModelAliasSpelling(req.Model)
		baseModel := NormalizeOpenAICompatRequestedModel(req.Model)
		if effort, ok := strings.CutPrefix(canonical, baseModel+"-"); ok && effort != "openai-compact" {
			req.Model = baseModel
			if req.OutputConfig == nil {
				req.OutputConfig = &apicompat.AnthropicOutputConfig{}
			}
			if req.OutputConfig.Effort == "" {
				req.OutputConfig.Effort = effort
			}
			return
		}
	}

	if req == nil {
		return
	}

	originalModel := strings.TrimSpace(req.Model)
	if originalModel == "" {
		return
	}

	normalizedModel, derivedEffort, hasReasoningSuffix := splitOpenAICompatReasoningModel(originalModel)
	if hasReasoningSuffix && normalizedModel != "" {
		req.Model = normalizedModel
	}

	if req.OutputConfig != nil && strings.TrimSpace(req.OutputConfig.Effort) != "" {
		return
	}

	claudeEffort := openAIReasoningEffortToClaudeOutputEffort(derivedEffort)
	if claudeEffort == "" {
		return
	}

	if req.OutputConfig == nil {
		req.OutputConfig = &apicompat.AnthropicOutputConfig{}
	}
	req.OutputConfig.Effort = claudeEffort
}

func splitOpenAICompatReasoningModel(model string) (normalizedModel string, reasoningEffort string, ok bool) {
	trimmed := strings.TrimSpace(model)
	if trimmed == "" {
		return "", "", false
	}

	modelID := trimmed
	if strings.Contains(modelID, "/") {
		parts := strings.Split(modelID, "/")
		modelID = parts[len(parts)-1]
	}
	modelID = strings.TrimSpace(modelID)
	if !strings.HasPrefix(strings.ToLower(modelID), "gpt-") {
		return trimmed, "", false
	}

	parts := strings.FieldsFunc(strings.ToLower(modelID), func(r rune) bool {
		switch r {
		case '-', '_', ' ':
			return true
		default:
			return false
		}
	})
	if len(parts) == 0 {
		return trimmed, "", false
	}

	last := strings.NewReplacer("-", "", "_", "", " ", "").Replace(parts[len(parts)-1])
	switch last {
	case "none", "minimal":
	case "low", "medium", "high":
		reasoningEffort = last
	case "xhigh", "extrahigh":
		reasoningEffort = "xhigh"
	default:
		return trimmed, "", false
	}

	return normalizeCodexModel(modelID), reasoningEffort, true
}

func openAIReasoningEffortToClaudeOutputEffort(effort string) string {
	switch strings.TrimSpace(effort) {
	case "low", "medium", "high":
		return effort
	case "xhigh":
		return "max"
	default:
		return ""
	}
}

// openAICompatAnthropicReasoningEffort resolves the effort emitted by the
// Anthropic bridge after the final upstream model is known. Anthropic's max is
// normally translated to OpenAI xhigh, but GPT-5.6 accepts the original max
// value on Responses and Chat Completions.
func openAICompatAnthropicReasoningEffort(req *apicompat.AnthropicRequest, upstreamModel, convertedEffort string) string {
	if convertedEffort == "none" {
		return convertedEffort
	}
	if req == nil || req.OutputConfig == nil || strings.TrimSpace(req.OutputConfig.Effort) == "" {
		// Without a client preference the bridge sends medium. DeepSeek's scale
		// is low/high/max and has no medium, so send DeepSeek's default instead.
		if convertedEffort == "medium" && isDeepSeekCodexModel(upstreamModel) {
			return deepSeekDefaultReasoningEffort
		}
		return convertedEffort
	}
	if !strings.EqualFold(strings.TrimSpace(req.OutputConfig.Effort), "max") {
		return convertedEffort
	}
	if normalized := normalizeOpenAIReasoningEffortForModel(req.OutputConfig.Effort, upstreamModel); normalized != "" {
		return normalized
	}
	return convertedEffort
}
