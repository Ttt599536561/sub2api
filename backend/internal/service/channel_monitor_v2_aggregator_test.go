//go:build unit

package service

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestChannelMonitorV2MaxChunkForDepth(t *testing.T) {
	now := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)

	// Within last day → tightest ceiling (2h).
	require.Equal(t, channelMonitorV2MaxChunkNear1d, channelMonitorV2MaxChunkForDepth(now, now.Add(-2*time.Hour)))
	// Between 1d and 7d → 4h.
	require.Equal(t, channelMonitorV2MaxChunkNear7d, channelMonitorV2MaxChunkForDepth(now, now.Add(-2*24*time.Hour)))
	// Older than 7d → 6h (never 24h default).
	require.Equal(t, channelMonitorV2MaxChunkFar, channelMonitorV2MaxChunkForDepth(now, now.Add(-10*24*time.Hour)))
	require.Less(t, channelMonitorV2MaxChunkFar, 24*time.Hour)
	require.Equal(t, time.Hour, channelMonitorV2BackfillChunkInit)
	require.Equal(t, 15*time.Minute, channelMonitorV2MinBackfillChunk)
}

func TestChannelMonitorV2AggregatorAdaptiveChunk(t *testing.T) {
	s := NewChannelMonitorV2Aggregator(nil, nil, nil)
	now := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)
	cursor := now.Add(-3 * time.Hour)

	// Failure shrinks chunk and sets backoff floor.
	s.backfillChunk = 2 * time.Hour
	s.recordBackfillFailure(now, cursor)
	require.Equal(t, time.Hour, s.backfillChunk)
	require.Equal(t, time.Minute, s.nextWaitFloor)
	require.Equal(t, 1, s.backfillFailures)

	// Repeated failure halves again and raises floor.
	s.recordBackfillFailure(now, cursor)
	require.Equal(t, 30*time.Minute, s.backfillChunk)
	require.Equal(t, 2*time.Minute, s.nextWaitFloor)

	// Fast success grows within depth ceiling and clears backoff.
	s.recordBackfillSuccess(cursor.Add(-30*time.Minute), 5*time.Second, now)
	require.Equal(t, 0, s.backfillFailures)
	require.Equal(t, time.Duration(0), s.nextWaitFloor)
	require.Greater(t, s.backfillChunk, 30*time.Minute)
	require.LessOrEqual(t, s.backfillChunk, channelMonitorV2MaxChunkForDepth(now, cursor.Add(-30*time.Minute)))
}

func TestMonitorAggregationAlignsLowTrafficCadence(t *testing.T) {
	finished := time.Date(2026, 12, 4, 0, 55, 53, 0, time.UTC)
	require.Equal(t, 247*time.Second, monitorAggregationDelay(finished, finished, 5*time.Minute, 0, true))
	require.Equal(t, 7*time.Second, monitorAggregationDelay(finished, finished, time.Minute, 0, true))
	require.Equal(t, time.Minute, monitorAggregationDelay(finished.Truncate(time.Minute), finished.Truncate(time.Minute), time.Minute, 0, true))
	require.Equal(t, 5*time.Minute, monitorAggregationDelay(finished, finished, 5*time.Minute, 0, false))
	require.Equal(t, 10*time.Minute, monitorAggregationDelay(finished, finished, 5*time.Minute, 10*time.Minute, true))
	require.Equal(t, 247*time.Second, monitorAggregationDelay(finished, time.Time{}, 5*time.Minute, 0, true), "no busy loop on failed watermark or lost leader lock")
	require.Equal(t, 5*time.Minute, monitorAggregationDelay(finished, finished.Add(-5*time.Minute), 5*time.Minute, time.Minute, true), "failure backoff takes priority over catch-up")
}

type boundaryAggregationRepo struct {
	ChannelMonitorV2Repository
	cutoffs []time.Time
}

func (r *boundaryAggregationRepo) GetConfig(context.Context) (*ChannelMonitorV2Config, error) {
	return &ChannelMonitorV2Config{Enabled: true, RefreshIntervalSeconds: 300, LowTrafficDisplay: &ChannelMonitorV2LowTrafficConfig{Enabled: true, PublishedGroups: []ChannelMonitorV2PublishedGroup{{GroupID: 1}}}}, nil
}
func (r *boundaryAggregationRepo) GetChannelMonitorRuntime(context.Context) ChannelMonitorRuntime {
	return ChannelMonitorRuntime{Enabled: true, Mode: ChannelMonitorModeV2}
}
func (r *boundaryAggregationRepo) RecomputeRange(_ context.Context, _, through time.Time) error {
	r.cutoffs = append(r.cutoffs, through)
	time.Sleep(2 * time.Second)
	return nil
}
func TestChannelMonitorV2AggregatorPublishesCrossedBoundary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		base := time.Now()
		time.Sleep(5*time.Minute - time.Second)
		repo := &boundaryAggregationRepo{}
		a := NewChannelMonitorV2Aggregator(repo, nil, repo)
		a.cursorLoaded, a.hasAggregated = true, true
		a.backfillAt = base.Add(-channelMonitorV2RetentionMax - time.Hour)
		a.Start()
		defer a.Stop()
		time.Sleep(5 * time.Second)
		synctest.Wait()
		require.Equal(t, []time.Time{base.UTC().Add(4 * time.Minute), base.UTC().Add(5 * time.Minute)}, repo.cutoffs,
			"starting at 00:04:59 and finishing at 00:05:01 must publish the new watermark without waiting until 00:10")
	})
}
