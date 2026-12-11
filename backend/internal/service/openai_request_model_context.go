package service

import (
	"context"
	"strconv"
	"strings"
)

type openAIWSPoolChannelModelsKey struct{}

type openAIWSPoolModels struct {
	publicModel string
	byPlatform  map[string]string
}

// A WS pool is selected by public model, but each provider can map it to a
// different model before account mapping. Freeze those inputs for this selection.
func (s *OpenAIGatewayService) withOpenAIWSPoolChannelModels(ctx context.Context, groupID *int64, requestedModel string) context.Context {
	transport, _ := ctx.Value(openAIRequestTransportKey{}).(OpenAIUpstreamTransport)
	if transport != OpenAIUpstreamTransportResponsesWebsocketV2Ingress || !openAICompositePoolActive(ctx) || groupID == nil {
		return ctx
	}
	models := make(map[string]string)
	if s.channelService != nil {
		for _, platform := range CompositeCandidatePlatformsFromContext(ctx) {
			scoped := WithResolvedTargetPlatform(ctx, platform)
			if mapping := s.channelService.ResolveChannelMapping(scoped, *groupID, requestedModel); mapping.Mapped {
				models[platform] = mapping.MappedModel
			}
		}
	}
	return context.WithValue(ctx, openAIWSPoolChannelModelsKey{}, openAIWSPoolModels{publicModel: requestedModel, byPlatform: models})
}

// Return the frozen provider-specific input only for the public model it belongs to.
func openAIWSPoolChannelInput(ctx context.Context, account *Account, requestedModel string) (string, bool) {
	if ctx != nil && account != nil {
		models, ok := ctx.Value(openAIWSPoolChannelModelsKey{}).(openAIWSPoolModels)
		if ok && models.publicModel == requestedModel {
			if mapped := models.byPlatform[account.Platform]; mapped != "" {
				return mapped, true
			}
			return requestedModel, true
		}
	}
	return requestedModel, false
}

func openAIWSPoolModelForAccount(ctx context.Context, account *Account, requestedModel string) string {
	model, _ := openAIWSPoolChannelInput(ctx, account, requestedModel)
	return model
}

// A WS pool checks the same wire-model cooldown for sticky and ordinary selections.
func shouldClearOpenAIStickySession(ctx context.Context, account *Account, requestedModel string) bool {
	if _, pool := openAIWSPoolChannelInput(ctx, account, requestedModel); pool {
		return !account.IsSchedulableForModelWithContext(ctx, requestedModel)
	}
	return shouldClearStickySession(account, requestedModel)
}

type openAIRequestModelResolverKey struct{}
type openAIRequestTransportKey struct{}
type openAIMessagesModelRoutingKey struct{}
type openAIMessagesModelRouting struct {
	channelInput  string // before channel mapping or group dispatch fallback
	forwardInput  string // before protocol conversion and account mapping
	model         string
	dispatchModel string
}
type openAIRequestModelResolver struct {
	mode    string
	resolve func(*Account, string, bool) string
}

func openAIMessagesRoutingFromContext(ctx context.Context) (openAIMessagesModelRouting, bool) {
	if ctx == nil {
		return openAIMessagesModelRouting{}, false
	}
	routing, ok := ctx.Value(openAIMessagesModelRoutingKey{}).(openAIMessagesModelRouting)
	return routing, ok
}

func openAIRoutingDiagnosisContextKey(ctx context.Context) string {
	resolver, _ := ctx.Value(openAIRequestModelResolverKey{}).(openAIRequestModelResolver)
	transport, _ := ctx.Value(openAIRequestTransportKey{}).(OpenAIUpstreamTransport)
	key := ";transport=" + strconv.Quote(string(transport)) + ";resolver=" + resolver.mode
	if routing, ok := openAIMessagesRoutingFromContext(ctx); ok {
		key += ":" + strconv.Quote(routing.channelInput) + ":" + strconv.Quote(routing.forwardInput) + ":" + strconv.Quote(routing.dispatchModel)
	}
	return key
}

// WithOpenAINativeModelMapping selects the mapping used by Messages and Chat
// conversion. These paths apply account mappings even when Responses HTTP
// passthrough is enabled on the same account.
func WithOpenAINativeModelMapping(ctx context.Context) context.Context {
	return context.WithValue(ctx, openAIRequestModelResolverKey{}, openAIRequestModelResolver{
		mode:    "native",
		resolve: resolveOpenAINativeRequestModel,
	})
}

// WithOpenAIMessagesModelRouting preserves the channel input separately from
// the group dispatch fallback. Account mappings have first refusal on that
// input; a selected fallback is already a wire model and is not mapped again.
func WithOpenAIMessagesModelRouting(ctx context.Context, channelInput, forwardInput, dispatchModel string) context.Context {
	dispatchModel = strings.TrimSpace(dispatchModel)
	routing := openAIMessagesModelRouting{channelInput: channelInput, forwardInput: forwardInput, model: NormalizeOpenAICompatRequestedModel(forwardInput), dispatchModel: dispatchModel}
	ctx = context.WithValue(ctx, openAIMessagesModelRoutingKey{}, routing)
	if dispatchModel == "" {
		return WithOpenAINativeModelMapping(ctx)
	}
	resolver := openAIRequestModelResolver{
		mode: "messages",
		resolve: func(account *Account, _ string, _ bool) string {
			return normalizeOpenAIModelForUpstream(account, resolveOpenAIForwardModel(account, routing.model, routing.dispatchModel))
		},
	}
	return context.WithValue(ctx, openAIRequestModelResolverKey{}, resolver)
}

func resolveOpenAINativeRequestModel(account *Account, model string, _ bool) string {
	return normalizeOpenAIModelForUpstream(account, resolveOpenAIForwardModel(account, model, ""))
}

// WithOpenAIWSModelRouting mirrors ProxyResponsesWebSocket's mode choice.
// Native WS and the HTTP bridge share account mapping; passthrough frames do
// not. The independent Responses HTTP passthrough switch has no effect here.
func (s *OpenAIGatewayService) WithOpenAIWSModelRouting(ctx context.Context, firstMessage []byte) context.Context {
	bridgeFirstMessage := s.shouldBridgeOpenAIWSPassthroughFirstMessage(nil, firstMessage)
	mode := "ws"
	if bridgeFirstMessage {
		mode = "ws_bridge"
	}
	resolver := openAIRequestModelResolver{
		mode: mode,
		resolve: func(account *Account, model string, compact bool) string {
			forceBridge := account != nil && (account.IsGrok() ||
				(s.pluginManager != nil && s.pluginManager.ShouldRouteOpenAIOAuth(account)))
			if !forceBridge && s.cfg != nil && s.cfg.Gateway.OpenAIWS.ModeRouterV2Enabled && account != nil &&
				account.ResolveOpenAIResponsesWebSocketV2Mode(s.cfg.Gateway.OpenAIWS.IngressModeDefault) == OpenAIWSIngressModePassthrough && !bridgeFirstMessage {
				return strings.TrimSpace(model)
			}
			return resolveOpenAINativeRequestModel(account, model, compact)
		},
	}
	ctx = context.WithValue(ctx, openAIRequestTransportKey{}, OpenAIUpstreamTransportResponsesWebsocketV2Ingress)
	return context.WithValue(ctx, openAIRequestModelResolverKey{}, resolver)
}

func (s *OpenAIGatewayService) withOpenAISelectionModelRouting(ctx context.Context, transport OpenAIUpstreamTransport) context.Context {
	if s == nil || (transport != OpenAIUpstreamTransportResponsesWebsocketV2Ingress && transport != OpenAIUpstreamTransportResponsesWebsocketV2) {
		return ctx
	}
	if _, ok := ctx.Value(openAIRequestModelResolverKey{}).(openAIRequestModelResolver); !ok {
		ctx = s.WithOpenAIWSModelRouting(ctx, nil)
	}
	if current, _ := ctx.Value(openAIRequestTransportKey{}).(OpenAIUpstreamTransport); current == transport {
		return ctx
	}
	return context.WithValue(ctx, openAIRequestTransportKey{}, transport)
}

func resolveOpenAIRequestModelWithContext(ctx context.Context, account *Account, model string, compact bool) string {
	if ctx != nil {
		if resolver, ok := ctx.Value(openAIRequestModelResolverKey{}).(openAIRequestModelResolver); ok {
			return resolver.resolve(account, model, compact)
		}
	}
	return resolveOpenAIAccountUpstreamModelForRequest(account, model, compact)
}
