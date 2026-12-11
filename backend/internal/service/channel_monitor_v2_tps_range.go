package service

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

// Min and Max are inclusive, in output tokens per second.
type ChannelMonitorV2TPSRange struct {
	Min float64 `json:"min"`
	Max float64 `json:"max"`
}

// Draw returns one reproducible sample for this group and monitoring round.
// Ordinary groups need not have a probe round stored in the database. Both
// read paths use the same clock bucket, independent of viewer and chart range.
func (r ChannelMonitorV2TPSRange) Draw(groupID int64, asOf time.Time, refreshSeconds int) float64 {
	if r.Min == r.Max {
		return r.Min
	}
	period := 5 * time.Minute
	if refreshSeconds == 60 {
		period = time.Minute
	}
	start := asOf.UTC().Truncate(period).Unix()
	seed := sha256.Sum256([]byte(fmt.Sprintf("monitor-tps:v1:%d:%d", groupID, start)))

	// Map the hash into the inclusive set of tenths. Validated bounds may
	// exceed int64, and even multiplying a large float by 10 can overflow.
	lo := decimal.NewFromFloat(r.Min).Shift(1).BigInt()
	hi := decimal.NewFromFloat(r.Max).Shift(1).BigInt()
	count := new(big.Int).Sub(hi, lo)
	count.Add(count, big.NewInt(1))
	offset := new(big.Int).SetBytes(seed[:])
	offset.Mul(offset, count).Rsh(offset, sha256.Size*8)
	return decimal.NewFromBigInt(offset.Add(offset, lo), -1).InexactFloat64()
}

func (r *ChannelMonitorV2TPSRange) UnmarshalJSON(data []byte) error {
	var bounds struct {
		Min json.RawMessage `json:"min"`
		Max json.RawMessage `json:"max"`
	}
	if err := json.Unmarshal(data, &bounds); err != nil {
		return err
	}
	min, err := parseTPSEndpoint(bounds.Min)
	if err != nil {
		return err
	}
	max, err := parseTPSEndpoint(bounds.Max)
	if err != nil {
		return err
	}
	*r = ChannelMonitorV2TPSRange{Min: min, Max: max}
	return nil
}

func parseTPSEndpoint(raw json.RawMessage) (float64, error) {
	// Zero is allowed, but missing, null, quoted and negative endpoints aren't.
	if len(raw) == 0 || raw[0] < '0' || raw[0] > '9' {
		return 0, fmt.Errorf("%w: both TPS endpoints must be nonnegative numbers", ErrChannelMonitorV2InvalidConfig)
	}
	text := string(raw)
	v, err := strconv.ParseFloat(text, 64)
	if err != nil || !validTPSEndpoint(v) {
		return 0, fmt.Errorf("%w: TPS endpoints must be finite with at most one decimal place", ErrChannelMonitorV2InvalidConfig)
	}
	if v == 0 {
		// ParseFloat also returns zero on underflow. Inspect the significand
		// without expanding an exponent supplied by the caller.
		mantissa := text
		if i := strings.IndexAny(text, "eE"); i >= 0 {
			mantissa = text[:i]
		}
		if strings.ContainsAny(mantissa, "123456789") {
			return 0, fmt.Errorf("%w: TPS endpoint underflows", ErrChannelMonitorV2InvalidConfig)
		}
		return 0, nil
	}

	// Compare the exact input with the shortest round-trip decimal of the
	// stored number. 20.0000000000000001 must never silently become 20.
	exact, err := decimal.NewFromString(text)
	if err != nil || !decimal.NewFromFloat(v).Equal(exact) {
		return 0, fmt.Errorf("%w: TPS endpoint loses precision", ErrChannelMonitorV2InvalidConfig)
	}
	return v, nil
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
	if math.IsNaN(v) || math.IsInf(v, 0) || math.Signbit(v) {
		return false
	}
	return math.Trunc(v) == v || decimal.NewFromFloat(v).Exponent() >= -1
}

func (ranges ChannelMonitorV2TPSReferenceRanges) validate() error {
	for id, interval := range ranges {
		if id < 1 || !validTPSEndpoint(interval.Min) || !validTPSEndpoint(interval.Max) || interval.Min > interval.Max {
			return fmt.Errorf("%w: invalid TPS reference range for group %d", ErrChannelMonitorV2InvalidConfig, id)
		}
	}
	return nil
}
