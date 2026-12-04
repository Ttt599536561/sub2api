package service

import (
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ChannelMonitorV2LowTrafficConfig is only exposed through the administrator config.
type ChannelMonitorV2LowTrafficConfig struct {
	Enabled bool `json:"enabled"`
	// ProbesPerRound is accepted only for drafts created by the previous WIP.
	// normalizeChannelMonitorV2Config copies it to missing per-group values and clears it.
	ProbesPerRound      int                              `json:"probes_per_round,omitempty"`
	MinimumRealRequests int64                            `json:"minimum_real_requests"`
	PublishedGroups     []ChannelMonitorV2PublishedGroup `json:"published_groups"`
}

type ChannelMonitorV2PublishedGroup struct {
	GroupID             int64  `json:"group_id"`
	ProbesPerRound      int    `json:"probes_per_round"`
	CacheMinTenths      int    `json:"cache_min_tenths"`
	CacheMaxTenths      int    `json:"cache_max_tenths"`
	TTFTMinMs           int    `json:"ttft_min_ms"`
	TTFTMaxMs           int    `json:"ttft_max_ms"`
	ProbeModel          string `json:"probe_model"`
	CustomPromptEnabled bool   `json:"custom_prompt_enabled"`
	CustomPrompt        string `json:"custom_prompt"`
}

func (p *ChannelMonitorV2LowTrafficConfig) validate(monitored []int64) error {
	if p == nil {
		return nil
	}
	if p.Enabled && p.MinimumRealRequests < 1 {
		return fmt.Errorf("%w: minimum_real_requests must be positive", ErrChannelMonitorV2InvalidConfig)
	}
	allowed := make(map[int64]bool, len(monitored))
	for _, id := range monitored {
		allowed[id] = true
	}
	seen := make(map[int64]bool, len(p.PublishedGroups))
	for i := range p.PublishedGroups {
		g := &p.PublishedGroups[i]
		if g.GroupID <= 0 || seen[g.GroupID] || (len(allowed) > 0 && !allowed[g.GroupID]) {
			return fmt.Errorf("%w: invalid, duplicate or unmonitored published group %d", ErrChannelMonitorV2InvalidConfig, g.GroupID)
		}
		seen[g.GroupID] = true
		if g.ProbesPerRound < 1 || g.ProbesPerRound > 60 {
			return fmt.Errorf("%w: probes_per_round must be between 1 and 60 for group %d", ErrChannelMonitorV2InvalidConfig, g.GroupID)
		}
		if g.CacheMinTenths < 0 || g.CacheMaxTenths > 1000 || g.CacheMinTenths > g.CacheMaxTenths {
			return fmt.Errorf("%w: invalid cache interval for group %d", ErrChannelMonitorV2InvalidConfig, g.GroupID)
		}
		if g.TTFTMinMs < 0 || g.TTFTMaxMs > math.MaxInt32 || g.TTFTMinMs > g.TTFTMaxMs {
			return fmt.Errorf("%w: invalid TTFT interval for group %d", ErrChannelMonitorV2InvalidConfig, g.GroupID)
		}
		if g.CustomPromptEnabled && strings.TrimSpace(g.CustomPrompt) == "" {
			return fmt.Errorf("%w: custom_prompt is required for group %d", ErrChannelMonitorV2InvalidConfig, g.GroupID)
		}
		g.ProbeModel = strings.TrimSpace(g.ProbeModel)
		if g.ProbeModel == "" || utf8.RuneCountInString(g.ProbeModel) > 256 || strings.IndexFunc(g.ProbeModel, unicode.IsControl) >= 0 {
			return fmt.Errorf("%w: invalid probe model for group %d", ErrChannelMonitorV2InvalidConfig, g.GroupID)
		}
	}
	return nil
}
