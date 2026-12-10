package service

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChannelMonitorV2TPSReferenceRanges(t *testing.T) {
	var cfg ChannelMonitorV2Config
	require.NoError(t, json.Unmarshal([]byte(`{"tps_reference_ranges":{"42":{"min":0,"max":20.5}}}`), &cfg))
	require.NoError(t, normalizeChannelMonitorV2Config(&cfg))
	require.Equal(t, ChannelMonitorV2TPSRange{Min: 0, Max: 20.5}, cfg.TPSReferenceRanges[42])

	for _, ranges := range []string{
		`null`, `[]`, `{"42":null}`, `{"42":{}}`, `{"42":{"min":0}}`,
		`{"42":{"max":5}}`, `{"42":{"min":null,"max":5}}`, `{"42":{"min":0,"max":"5"}}`,
		`{"42":{"min":0,"max":-1}}`, `{"42":{"min":3,"max":2}}`, `{"42":{"min":1.23,"max":2}}`,
		`{"0":{"min":0,"max":1}}`, `{"bogus":{"min":0,"max":2}}`,
	} {
		t.Run(ranges, func(t *testing.T) {
			var input ChannelMonitorV2Config
			err := json.Unmarshal([]byte(`{"tps_reference_ranges":`+ranges+`}`), &input)
			if err == nil {
				err = normalizeChannelMonitorV2Config(&input)
			}
			require.Error(t, err)
		})
	}

	for _, value := range []float64{math.Inf(1), math.NaN()} {
		cfg.TPSReferenceRanges[42] = ChannelMonitorV2TPSRange{Min: 0, Max: value}
		require.ErrorIs(t, normalizeChannelMonitorV2Config(&cfg), ErrChannelMonitorV2InvalidConfig)
	}
	cfg.TPSReferenceRanges[42] = ChannelMonitorV2TPSRange{Min: 0, Max: 0}
	require.NoError(t, normalizeChannelMonitorV2Config(&cfg))

	cfg.TPSReferenceRanges = ChannelMonitorV2TPSReferenceRanges{}
	payload, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.Contains(t, string(payload), `"tps_reference_ranges":{}`)
	cfg.TPSReferenceRanges = nil
	payload, err = json.Marshal(cfg)
	require.NoError(t, err)
	require.NotContains(t, string(payload), "tps_reference_ranges")
}
