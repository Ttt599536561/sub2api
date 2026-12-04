package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChannelMonitorV2LowTrafficConfigUsesPerGroupProbeTargets(t *testing.T) {
	valid := ChannelMonitorV2PublishedGroup{GroupID: 3, ProbeModel: " small-model ", ProbesPerRound: 2, CacheMinTenths: 0, CacheMaxTenths: 1000, TTFTMinMs: 0, TTFTMaxMs: 1200}
	newConfig := func() ChannelMonitorV2Config {
		return ChannelMonitorV2Config{GroupIDs: []int64{3}, LowTrafficDisplay: &ChannelMonitorV2LowTrafficConfig{
			Enabled: true, MinimumRealRequests: 20, PublishedGroups: []ChannelMonitorV2PublishedGroup{valid},
		}}
	}
	cfg := newConfig()
	require.NoError(t, normalizeChannelMonitorV2Config(&cfg))
	require.Equal(t, int64(20), cfg.LowTrafficDisplay.MinimumRealRequests)
	require.Equal(t, 2, cfg.LowTrafficDisplay.PublishedGroups[0].ProbesPerRound)
	require.Equal(t, "small-model", cfg.LowTrafficDisplay.PublishedGroups[0].ProbeModel)
	redactChannelMonitorV2PublicConfig(&cfg)
	require.Nil(t, cfg.LowTrafficDisplay)

	for _, mutate := range []func(*ChannelMonitorV2Config){
		func(c *ChannelMonitorV2Config) { c.LowTrafficDisplay.MinimumRealRequests = 0 },
		func(c *ChannelMonitorV2Config) { c.LowTrafficDisplay.PublishedGroups[0].ProbesPerRound = 0 },
		func(c *ChannelMonitorV2Config) { c.LowTrafficDisplay.PublishedGroups[0].ProbesPerRound = 61 },
		func(c *ChannelMonitorV2Config) { c.LowTrafficDisplay.PublishedGroups[0].GroupID = 4 },
		func(c *ChannelMonitorV2Config) {
			c.LowTrafficDisplay.PublishedGroups = append(c.LowTrafficDisplay.PublishedGroups, valid)
		},
		func(c *ChannelMonitorV2Config) { c.LowTrafficDisplay.PublishedGroups[0].CacheMinTenths = 1001 },
		func(c *ChannelMonitorV2Config) { c.LowTrafficDisplay.PublishedGroups[0].TTFTMinMs = -1 },
		func(c *ChannelMonitorV2Config) { c.LowTrafficDisplay.PublishedGroups[0].TTFTMaxMs = -1 },
		func(c *ChannelMonitorV2Config) { c.LowTrafficDisplay.PublishedGroups[0].ProbeModel = " " },
	} {
		cfg = newConfig()
		mutate(&cfg)
		require.ErrorIs(t, normalizeChannelMonitorV2Config(&cfg), ErrChannelMonitorV2InvalidConfig)
	}

	cfg = newConfig()
	cfg.LowTrafficDisplay.PublishedGroups = nil
	require.NoError(t, normalizeChannelMonitorV2Config(&cfg))
}

func TestChannelMonitorV2LowTrafficConfigMigratesPriorGlobalProbeCount(t *testing.T) {
	cfg := ChannelMonitorV2Config{
		GroupIDs: []int64{3},
		LowTrafficDisplay: &ChannelMonitorV2LowTrafficConfig{
			Enabled: true, ProbesPerRound: 4,
			PublishedGroups: []ChannelMonitorV2PublishedGroup{{GroupID: 3, ProbeModel: "probe", CacheMaxTenths: 1000}},
		},
	}
	require.NoError(t, normalizeChannelMonitorV2Config(&cfg))
	require.Equal(t, int64(50), cfg.LowTrafficDisplay.MinimumRealRequests)
	require.Zero(t, cfg.LowTrafficDisplay.ProbesPerRound)
	require.Equal(t, 4, cfg.LowTrafficDisplay.PublishedGroups[0].ProbesPerRound)
}

func TestChannelMonitorV2SavedPolicySurvivesLegacyScopeChange(t *testing.T) {
	cfg := ChannelMonitorV2Config{
		GroupIDs: []int64{7},
		LowTrafficDisplay: &ChannelMonitorV2LowTrafficConfig{
			Enabled: true, MinimumRealRequests: 20,
			PublishedGroups: []ChannelMonitorV2PublishedGroup{{GroupID: 3, ProbesPerRound: 1, ProbeModel: "probe"}},
		},
	}

	// A stale client can change the monitored groups without knowing the
	// policy exists. The retained directory remains readable by all callers.
	require.NoError(t, NormalizeChannelMonitorV2Config(&cfg))
	require.Equal(t, int64(3), cfg.LowTrafficDisplay.PublishedGroups[0].GroupID)
	// A client supplying a new policy cannot explicitly publish that group.
	require.ErrorIs(t, normalizeChannelMonitorV2Config(&cfg), ErrChannelMonitorV2InvalidConfig)
}

func TestChannelMonitorV2CustomPromptValidation(t *testing.T) {
	for _, tc := range []struct {
		groupJSON string
		invalid   bool
	}{
		{`{}`, false},
		{`{"custom_prompt_enabled":true,"custom_prompt":" \n\t　"}`, true},
		{`{"custom_prompt_enabled":true,"custom_prompt":"第一段\n第二段"}`, false},
		{`{"custom_prompt_enabled":false,"custom_prompt":"曾保存的文本"}`, false},
	} {
		group := ChannelMonitorV2PublishedGroup{GroupID: 42, ProbeModel: "test", ProbesPerRound: 3}
		require.NoError(t, json.Unmarshal([]byte(tc.groupJSON), &group))
		cfg := ChannelMonitorV2LowTrafficConfig{PublishedGroups: []ChannelMonitorV2PublishedGroup{group}}
		err := cfg.validate(nil)
		if tc.invalid {
			require.ErrorIs(t, err, ErrChannelMonitorV2InvalidConfig)
		} else {
			require.NoError(t, err)
		}
	}
}
