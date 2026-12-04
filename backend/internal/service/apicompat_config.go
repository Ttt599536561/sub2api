package service

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
)

func configuredMinOutputTokens(cfg *config.Config) int {
	if cfg != nil && cfg.Gateway.MinOutputTokens >= 16 {
		return cfg.Gateway.MinOutputTokens
	}
	return apicompat.DefaultMinMaxOutputTokens
}

func chatCompletionsToResponses(cfg *config.Config, req *apicompat.ChatCompletionsRequest) (*apicompat.ResponsesRequest, error) {
	return apicompat.ChatCompletionsToResponsesWithMinOutputTokens(req, configuredMinOutputTokens(cfg))
}

// Probe payloads carry an explicit output budget even on a protocol bridge.
func (s *OpenAIGatewayService) chatCompletionsToResponses(ctx context.Context, req *apicompat.ChatCompletionsRequest) (*apicompat.ResponsesRequest, error) {
	if isMonitorProbeContext(ctx) {
		return apicompat.ChatCompletionsToResponsesWithMinOutputTokens(req, 1)
	}
	return chatCompletionsToResponses(s.cfg, req)
}

func settingServiceConfig(settingService *SettingService) *config.Config {
	if settingService == nil {
		return nil
	}
	return settingService.cfg
}
