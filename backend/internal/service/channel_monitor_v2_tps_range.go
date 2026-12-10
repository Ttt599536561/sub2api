package service

import (
	"encoding/json"
	"fmt"
	"math"
)

// Min and Max are inclusive, in output tokens per second.
type ChannelMonitorV2TPSRange struct {
	Min float64 `json:"min"`
	Max float64 `json:"max"`
}

func (r *ChannelMonitorV2TPSRange) UnmarshalJSON(data []byte) error {
	// Zero is valid; a missing or null endpoint must not silently decode as zero.
	var bounds struct {
		Min *float64 `json:"min"`
		Max *float64 `json:"max"`
	}
	if err := json.Unmarshal(data, &bounds); err != nil {
		return err
	}
	if bounds.Min == nil || bounds.Max == nil {
		return fmt.Errorf("%w: TPS range needs both min and max", ErrChannelMonitorV2InvalidConfig)
	}
	*r = ChannelMonitorV2TPSRange{Min: *bounds.Min, Max: *bounds.Max}
	return nil
}

// A nil map is an omitted field on a legacy config update; an empty map clears the ranges.
type ChannelMonitorV2TPSReferenceRanges map[int64]ChannelMonitorV2TPSRange

func (ranges *ChannelMonitorV2TPSReferenceRanges) UnmarshalJSON(data []byte) error {
	var entries map[int64]ChannelMonitorV2TPSRange
	if err := json.Unmarshal(data, &entries); err != nil {
		return err
	}
	if entries == nil {
		return fmt.Errorf("%w: tps_reference_ranges must be an object", ErrChannelMonitorV2InvalidConfig)
	}
	*ranges = entries
	return nil
}

func validTPSEndpoint(v float64) bool {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return false
	}
	return math.Trunc(v) == v || math.Round(v*10)/10 == v
}

func (ranges ChannelMonitorV2TPSReferenceRanges) validate() error {
	for id, interval := range ranges {
		if id < 1 || !validTPSEndpoint(interval.Min) || !validTPSEndpoint(interval.Max) || interval.Min > interval.Max {
			return fmt.Errorf("%w: invalid TPS reference range for group %d", ErrChannelMonitorV2InvalidConfig, id)
		}
	}
	return nil
}
