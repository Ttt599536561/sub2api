package service

import (
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestMonitorCadenceSpreadsSlotsAfterCoverage(t *testing.T) {
	for _, tc := range []struct {
		name          string
		groups, n     int
		period, delay time.Duration
	}{
		{"five minute late watermark", 9, 5, 5 * time.Minute, 40 * time.Second}, {"more than one dispatch per tick", 4, 30, time.Minute, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
			ready, end := start.Add(tc.delay), start.Add(tc.period)
			var ids []int64
			targets := map[int64]int{}
			for i := 1; i <= tc.groups; i++ {
				id := int64(i)
				ids = append(ids, id)
				targets[id] = tc.n
			}
			slots := monitorCadenceOrder(targets, ids, start, tc.period)
			require.Len(t, slots, tc.groups*tc.n)
			spaceMonitorCadence(slots, ready, end, (tc.period-monitorDispatchMargin)/time.Duration(2*len(slots)))
			seen := map[int64]map[int]time.Time{}
			for i, s := range slots {
				if i > 0 {
					require.True(t, s.plannedAt.After(slots[i-1].plannedAt))
				}
				require.False(t, s.plannedAt.Before(ready))
				require.True(t, s.plannedAt.Before(end))
				if seen[s.groupID] == nil {
					seen[s.groupID] = map[int]time.Time{}
				}
				_, duplicate := seen[s.groupID][s.slot]
				require.False(t, duplicate)
				seen[s.groupID][s.slot] = s.plannedAt
			}
			for _, id := range ids {
				group := seen[id]
				require.Len(t, group, tc.n)
				require.Greater(t, group[tc.n].Sub(group[1]), (tc.period-tc.delay)/2)
			}
		})
	}
}

func TestMonitorCadenceRecoversShortPause(t *testing.T) {
	for _, tc := range []struct {
		name   string
		period time.Duration
		resume int
	}{
		{"one minute, ten second pause", time.Minute, 27}, {"five minutes, five second pause", 5 * time.Minute, 104},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
			slots := monitorCadenceOrder(map[int64]int{1: 1, 2: 1, 3: 1}, []int64{1, 2, 3}, start, tc.period)
			pending := slots[1:]
			at := start.Add(time.Duration(tc.resume) * time.Second)
			spaceMonitorCadence(pending, at, start.Add(tc.period), (tc.period-monitorDispatchMargin)/6)
			require.Equal(t, at, pending[0].plannedAt)
			require.True(t, pending[1].plannedAt.After(at.Add(time.Second)))
			require.True(t, pending[1].plannedAt.Before(start.Add(tc.period)))
			require.NotEqual(t, pending[0].groupID, pending[1].groupID)
		})
	}
}

func TestMonitorCadencePreclaimsDistinctDispatchTimes(t *testing.T) {
	start := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	slots := monitorCadenceOrder(map[int64]int{1: 30, 2: 30, 3: 30, 4: 30}, []int64{1, 2, 3, 4}, start, time.Minute)
	spaceMonitorCadence(slots, start, start.Add(time.Minute), (time.Minute-monitorDispatchMargin)/240)
	require.Equal(t, start, slots[0].plannedAt)
	require.True(t, slots[1].plannedAt.After(slots[0].plannedAt))
	require.True(t, slots[2].plannedAt.After(slots[1].plannedAt))
	require.False(t, slots[2].plannedAt.After(start.Add(monitorProbeTick)))
	require.True(t, slots[3].plannedAt.After(start.Add(monitorProbeTick)))
}
