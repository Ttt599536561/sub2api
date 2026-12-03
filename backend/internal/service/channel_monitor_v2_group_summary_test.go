package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestChannelMonitorV2GroupSummaryUsesRealThresholdAndIgnoresProbeValues(t *testing.T) {
	th := DefaultChannelMonitorV2HealthThresholds()
	th.MinimumSample = 1
	read := int64(150)
	draw, latency := 853, int64(45)
	input := ChannelMonitorV2SummaryInput{
		Real:         ChannelMonitorV2Metric{RequestCount: 20, ErrorRate: .15, CacheRate: .74, CacheRateDenominator: 300, TTFT: ChannelMonitorV2Latency{P50Ms: &read}},
		ProbeSuccess: 1, ProbeFailure: 4, CacheTenths: &draw, DisplayTTFTMs: &latency,
	}
	got, _, _ := ChannelMonitorV2SummaryValues(input, th)
	require.InDelta(t, .85, *got.Availability, 1e-10)
	require.Equal(t, .74, *got.CacheRate)
	require.Equal(t, read, *got.TTFTP50Ms)
	input.Real.CacheRateDenominator = 0
	got, _, _ = ChannelMonitorV2SummaryValues(input, th)
	require.Nil(t, got.CacheRate)
}

func TestChannelMonitorV2GroupSummaryLowTrafficStates(t *testing.T) {
	th := DefaultChannelMonitorV2HealthThresholds()
	draw, ms := 853, int64(45)
	input := ChannelMonitorV2SummaryInput{MinimumRealRequests: 20, CacheTenths: &draw, DisplayTTFTMs: &ms}
	m, health, signals := ChannelMonitorV2SummaryValues(input, th)
	require.Nil(t, m.Availability)
	require.Equal(t, .853, *m.CacheRate)
	require.Equal(t, ms, *m.TTFTP50Ms)
	require.Equal(t, "no-data", health)
	input.Real = ChannelMonitorV2Metric{SuccessRequests: 1, ErrorRequests: 1, RequestCount: 2, ErrorRate: .5}
	m, health, signals = ChannelMonitorV2SummaryValues(input, th)
	require.Equal(t, .5, *m.Availability)
	require.Equal(t, "critical", health)
	require.Equal(t, "critical", signals.Availability)
	input.ProbeFailure = 5
	m, health, _ = ChannelMonitorV2SummaryValues(input, th)
	require.InDelta(t, 1.0/7.0, *m.Availability, 1e-10)
	require.Equal(t, "critical", health)
	require.Equal(t, ms, *m.TTFTP50Ms)
	input.ProbeSuccess, input.ProbeFailure = 4, 1
	m, _, _ = ChannelMonitorV2SummaryValues(input, th)
	require.InDelta(t, 5.0/7.0, *m.Availability, 1e-10)
	input = ChannelMonitorV2SummaryInput{}
	m, _, _ = ChannelMonitorV2SummaryValues(input, th)
	body, err := json.Marshal(m)
	require.NoError(t, err)
	require.JSONEq(t, `{"availability":null,"cache_rate":null,"ttft_p50_ms":null}`, string(body))
}

func (s *channelMonitorV2RepoStub) GetGroupSummaries(context.Context, ChannelMonitorV2Filter, time.Time) (*ChannelMonitorV2GroupSummaries, error) {
	return nil, nil
}

func TestChannelMonitorV2GroupSummaryFlagsAnEntirelyFailedProbeSet(t *testing.T) {
	th := DefaultChannelMonitorV2HealthThresholds()
	draw, latency := 980, int64(40)
	in := ChannelMonitorV2SummaryInput{
		Real:                ChannelMonitorV2Metric{SuccessRequests: 199, RequestCount: 199},
		MinimumRealRequests: 200, ProbeFailure: 1, CacheTenths: &draw, DisplayTTFTMs: &latency,
	}

	metrics, health, _ := ChannelMonitorV2SummaryValues(in, th)
	require.InDelta(t, 199.0/200.0, *metrics.Availability, 1e-10)
	require.Equal(t, "critical", health)

	in.Real.SuccessRequests++
	in.Real.RequestCount++
	metrics, health, _ = ChannelMonitorV2SummaryValues(in, th)
	require.Equal(t, 1.0, *metrics.Availability)
	require.Equal(t, "healthy", health)
}
