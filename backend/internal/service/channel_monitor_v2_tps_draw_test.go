package service

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestChannelMonitorV2TPSDrawPerGroupAndRound(t *testing.T) {
	start := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	bounds := ChannelMonitorV2TPSRange{Min: 20.1, Max: 30.5}
	for _, seconds := range []int{60, 300} {
		period := time.Duration(seconds) * time.Second
		rounds := make(map[float64]bool)
		groups := make(map[float64]bool)
		for i := range 32 {
			tick := start.Add(time.Duration(i) * period)
			v := bounds.Draw(42, tick, seconds)
			require.Equal(t, v, bounds.Draw(42, tick.Add(period-time.Nanosecond).In(time.FixedZone("UTC+8", 8*3600)), seconds))
			require.GreaterOrEqual(t, v, bounds.Min)
			require.LessOrEqual(t, v, bounds.Max)
			require.Equal(t, math.Round(v*10)/10, v)
			rounds[v] = true
			groups[bounds.Draw(int64(i+1), start, seconds)] = true
		}
		require.Greater(t, len(rounds), 1)
		require.Greater(t, len(groups), 1)
	}
	require.Equal(t, bounds.Draw(42, start, 300), bounds.Draw(42, start.Add(4*time.Minute), 0))
}

func TestChannelMonitorV2TPSDrawBounds(t *testing.T) {
	start := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	for _, fixed := range []float64{0, 0.1, 22.5, math.MaxFloat64} {
		require.Equal(t, fixed, (ChannelMonitorV2TPSRange{Min: fixed, Max: fixed}).Draw(1, start, 60))
	}
	// Both endpoints must be possible, even one tenth apart.
	adjacent := ChannelMonitorV2TPSRange{Min: 0.2, Max: 0.3}
	seen := map[float64]bool{}
	for i := range 64 {
		seen[adjacent.Draw(1, start.Add(time.Duration(i)*time.Minute), 60)] = true
	}
	require.Equal(t, map[float64]bool{0.2: true, 0.3: true}, seen)
	huge := ChannelMonitorV2TPSRange{Min: 9e307, Max: math.MaxFloat64}
	v := huge.Draw(1, start, 60)
	require.GreaterOrEqual(t, v, huge.Min)
	require.LessOrEqual(t, v, huge.Max)
}

func TestChannelMonitorV2TPSResponsesDoNotExposeBounds(t *testing.T) {
	for _, metric := range []any{
		ChannelMonitorV2Metric{ReferenceTPS: new(0.0)},
		ChannelMonitorV2SummaryMetrics{ReferenceTPS: new(0.0)},
	} {
		raw, err := json.Marshal(metric)
		require.NoError(t, err)
		require.Contains(t, string(raw), `"reference_tps":0`)
		require.Contains(t, string(raw), `"average_tps":null`)
		require.NotContains(t, string(raw), "tps_reference_range")
	}
	for _, metric := range []any{
		ChannelMonitorV2Metric{AverageTPS: new(40.0)},
		ChannelMonitorV2SummaryMetrics{AverageTPS: new(40.0)},
	} {
		raw, err := json.Marshal(metric)
		require.NoError(t, err)
		require.Contains(t, string(raw), `"average_tps":40`)
		require.NotContains(t, string(raw), "reference_tps")
	}
}
