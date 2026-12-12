package service

import (
	"context"
	"time"
)

type ChannelMonitorV2GroupSummaries struct {
	Mode                   string                         `json:"mode"`
	Range                  string                         `json:"range"`
	RequestedStart         time.Time                      `json:"requested_start"`
	RequestedEnd           time.Time                      `json:"requested_end"`
	ComputedAt             time.Time                      `json:"computed_at"`
	BucketSeconds          int                            `json:"bucket_seconds"`
	RefreshIntervalSeconds int                            `json:"refresh_interval_seconds"`
	Items                  []ChannelMonitorV2GroupSummary `json:"items"`
}

type ChannelMonitorV2GroupSummary struct {
	GroupID      int64                           `json:"group_id"`
	Name         string                          `json:"name"`
	Platform     string                          `json:"platform"`
	Metrics      ChannelMonitorV2SummaryMetrics  `json:"metrics"`
	Health       string                          `json:"health"`
	MetricHealth ChannelMonitorV2SummaryHealth   `json:"metric_health"`
	Buckets      []ChannelMonitorV2SummaryBucket `json:"buckets"`
}
type ChannelMonitorV2SummaryMetrics struct {
	ReferenceTPS *float64 `json:"reference_tps,omitempty"`
	AverageTPS   *float64 `json:"average_tps"`

	CacheRate    *float64 `json:"cache_rate"`
	Availability *float64 `json:"availability"`
	TTFTP50Ms    *int64   `json:"ttft_p50_ms"`
}
type ChannelMonitorV2SummaryHealth struct {
	Availability string `json:"availability"`
	Cache        string `json:"cache"`
	TTFT         string `json:"ttft"`
}
type ChannelMonitorV2SummaryBucket struct {
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	Health string    `json:"health"`
	ChannelMonitorV2SummaryMetrics
}

// ChannelMonitorV2SummaryInput is internal evidence for one group and time window.
// Raw counts and the operator-selected intervals must never enter the public DTO.
type ChannelMonitorV2SummaryInput struct {
	Real                       ChannelMonitorV2Metric
	MinimumRealRequests        int64
	CacheTenths                *int
	DisplayTTFTMs              *int64
	ProbeSuccess, ProbeFailure int64
}

// BucketHealth describes the mix of completed probes in a history bucket.
// A bucket with real requests keeps the health computed from its metrics.
func (in ChannelMonitorV2SummaryInput) BucketHealth(metricHealth string) string {
	if in.Real.RequestCount > 0 {
		return metricHealth
	}
	switch {
	case in.ProbeSuccess > 0 && in.ProbeFailure > 0:
		return "warning"
	case in.ProbeSuccess > 0:
		return "healthy"
	case in.ProbeFailure > 0:
		return "critical"
	default:
		return "no-data"
	}
}

func ChannelMonitorV2SummaryValues(in ChannelMonitorV2SummaryInput, th ChannelMonitorV2HealthThresholds) (ChannelMonitorV2SummaryMetrics, string, ChannelMonitorV2SummaryHealth) {
	th = NormalizeChannelMonitorV2HealthThresholds(th)
	minimumRealRequests := in.MinimumRealRequests
	if minimumRealRequests < 1 {
		minimumRealRequests = th.MinimumSample
	}
	m := ChannelMonitorV2SummaryMetrics{}
	h := ChannelMonitorV2SummaryHealth{Availability: "no-data", Cache: "no-data", TTFT: "no-data"}
	overall := "no-data"
	if in.Real.RequestCount >= minimumRealRequests {
		a := 1 - in.Real.ErrorRate
		m.Availability = &a
		health := ChannelMonitorV2HealthForWithThresholds(in.Real, th)
		h.Availability = health.ErrorRate
		if in.Real.CacheRateDenominator > 0 {
			m.CacheRate = &in.Real.CacheRate
			h.Cache = health.Cache
		}
		m.TTFTP50Ms = in.Real.TTFT.P50Ms
		if m.TTFTP50Ms != nil {
			h.TTFT = health.TTFT
		}
		return m, health.Overall, h
	}
	if in.CacheTenths != nil {
		rate := float64(*in.CacheTenths) / 1000
		m.CacheRate = &rate
		h.Cache = cacheRateBand(rate, th.WarningCacheRate, th.CriticalCacheRate)
	}
	if in.DisplayTTFTMs != nil {
		m.TTFTP50Ms = in.DisplayTTFTMs
		h.TTFT = healthBand(float64(*in.DisplayTTFTMs), float64(th.WarningTTFTMs), float64(th.CriticalTTFTMs))
	}
	probes := in.ProbeSuccess + in.ProbeFailure
	if total := in.Real.RequestCount + probes; total > 0 {
		realFailures := in.Real.ErrorRate * float64(in.Real.RequestCount)
		errorRate := (realFailures + float64(in.ProbeFailure)) / float64(total)
		a := 1 - errorRate
		m.Availability = &a
		overall = healthBand(errorRate, th.WarningErrorRate, th.CriticalErrorRate)
		// An entirely failed probe set still signals an outage when there
		// are enough real successes to dilute the displayed availability.
		if probes > 0 && in.ProbeSuccess == 0 {
			overall = "critical"
		}
		h.Availability = overall
	}
	return m, overall, h
}

func (s *ChannelMonitorV2Service) GroupSummaries(ctx context.Context, filter ChannelMonitorV2Filter) (*ChannelMonitorV2GroupSummaries, error) {
	asOf := filter.AsOf
	if asOf.IsZero() {
		asOf = s.now().UTC()
	}
	return s.repo.GetGroupSummaries(ctx, filter, asOf)
}
