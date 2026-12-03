package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestMonitorCadenceSpreadsSlotsAfterCoverage(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		groups, totalPerGroup int
		period, delay         time.Duration
	}{
		{"five minute late watermark", 9, 5, 5 * time.Minute, 40 * time.Second},
		{"more than one dispatch per tick", 4, 30, time.Minute, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &ChannelMonitorV2Config{Enabled: true, RefreshIntervalSeconds: int(tc.period.Seconds()), LowTrafficDisplay: &ChannelMonitorV2LowTrafficConfig{Enabled: true}}
			for i := 1; i <= tc.groups; i++ {
				cfg.LowTrafficDisplay.PublishedGroups = append(cfg.LowTrafficDisplay.PublishedGroups, ChannelMonitorV2PublishedGroup{GroupID: int64(i), ProbesPerRound: tc.totalPerGroup})
			}
			start := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
			ready := start.Add(tc.delay)
			groups, ids := effectiveMonitorProbeGroups(cfg)
			type identity struct {
				group int64
				slot  int
			}
			seen := map[identity]time.Time{}
			times := map[time.Time]bool{}
			progress := monitorCadenceProgress{anchorAt: ready}
			for tick := ready; tick.Before(start.Add(tc.period)); tick = tick.Add(1100 * time.Millisecond) {
				for _, row := range monitorCadenceDue(groups, ids, start, tc.period, &progress, tick) {
					key := identity{row.groupID, row.slot}
					require.False(t, row.plannedAt.After(tick.Add(monitorProbeTick)))
					require.GreaterOrEqual(t, row.slot, 1)
					require.LessOrEqual(t, row.slot, tc.totalPerGroup)
					if at, found := seen[key]; found {
						require.Equal(t, at, row.plannedAt)
						continue
					}
					require.False(t, times[row.plannedAt])
					times[row.plannedAt] = true
					seen[key] = row.plannedAt
				}
			}
			require.Len(t, seen, tc.groups*tc.totalPerGroup)
			for i := 1; i <= tc.groups; i++ {
				first := seen[identity{int64(i), 1}]
				last := seen[identity{int64(i), tc.totalPerGroup}]
				require.Greater(t, last.Sub(first), (tc.period-tc.delay)/2)
			}
			resumed := start.Add(tc.period - 8*time.Second)
			due := monitorCadenceDue(groups, ids, start, tc.period, &progress, resumed)
			for _, row := range due {
				require.LessOrEqual(t, resumed.Sub(row.plannedAt), 3*time.Second)
			}
			require.Empty(t, monitorCadenceDue(groups, ids, start, tc.period, &progress, start.Add(tc.period)))
		})
	}
}

// A pause spans the only slot of one low-frequency group. Recovery must
// preserve the order and leave the other outstanding slot later in the round.
func TestMonitorCadenceRecoversShortPause(t *testing.T) {
	for _, tc := range []struct {
		name          string
		period        time.Duration
		pause, resume int
	}{
		{"one minute, ten second pause", time.Minute, 17, 27},
		{"five minutes, five second pause", 5 * time.Minute, 99, 104},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
			ids := []int64{1, 2, 3}
			groups := map[int64]ChannelMonitorV2PublishedGroup{}
			for _, id := range ids {
				groups[id] = ChannelMonitorV2PublishedGroup{GroupID: id, ProbesPerRound: 1}
			}
			seen := map[int64]bool{}
			progress := monitorCadenceProgress{anchorAt: start}
			for sec := 0; sec < int(tc.period.Seconds()); sec++ {
				if sec >= tc.pause && sec < tc.resume {
					continue
				}
				tick := start.Add(time.Duration(sec) * time.Second)
				due := monitorCadenceDue(groups, ids, start, tc.period, &progress, tick)
				if sec == tc.resume {
					require.Len(t, due, 1)
					require.True(t, due[0].plannedAt.Equal(tick))
				}
				for _, s := range due {
					require.False(t, seen[s.groupID])
					seen[s.groupID] = true
				}
			}
			require.Len(t, seen, 3)
			require.Equal(t, 3, progress.nextRank)
		})
	}
}

func TestMonitorCadencePreclaimsDistinctDispatchTimes(t *testing.T) {
	start := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	ids := []int64{1, 2, 3, 4}
	groups := map[int64]ChannelMonitorV2PublishedGroup{}
	for _, id := range ids {
		groups[id] = ChannelMonitorV2PublishedGroup{GroupID: id, ProbesPerRound: 30}
	}
	state := monitorCadenceProgress{anchorAt: start}
	firstTick := monitorCadenceDue(groups, ids, start, time.Minute, &state, start)
	require.Len(t, firstTick, 3, "preclaim sub-second slots while retaining their separate start times")
	require.True(t, firstTick[0].plannedAt.Equal(start))
	require.True(t, firstTick[1].plannedAt.After(firstTick[0].plannedAt))
	require.True(t, firstTick[2].plannedAt.After(firstTick[1].plannedAt))
	require.False(t, firstTick[2].plannedAt.After(start.Add(time.Second)))
}
