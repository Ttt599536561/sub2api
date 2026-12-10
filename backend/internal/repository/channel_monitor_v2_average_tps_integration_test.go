//go:build integration

package repository

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestChannelMonitorV2GroupAverageTPS(t *testing.T) {
	ctx := t.Context()
	tx := testTx(t)
	repo := &channelMonitorV2Repository{snapshot: tx}
	user, account, a, key := createMonitorUsageFixture(t, ctx, tx, "average-tps", service.PlatformOpenAI)
	var b, c int64
	for i, id := range []*int64{&b, &c} {
		require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO groups(name,platform) VALUES ($1,'openai') RETURNING id", fmt.Sprintf("tps-%d", i)).Scan(id))
	}
	end := time.Now().UTC().Truncate(24 * time.Hour)
	f := service.ChannelMonitorV2Filter{Start: end.Add(-90 * time.Minute), End: end, Bucket: 5 * time.Minute, RestrictGroups: true, AllowedGroupIDs: []int64{a, b, c}}
	cfg := service.ChannelMonitorV2Config{Platforms: []service.ChannelMonitorV2PlatformConfig{{Platform: "openai", Enabled: true}}, LowTrafficDisplay: &service.ChannelMonitorV2LowTrafficConfig{Enabled: true}}
	for _, id := range f.AllowedGroupIDs {
		cfg.LowTrafficDisplay.PublishedGroups = append(cfg.LowTrafficDisplay.PublishedGroups, service.ChannelMonitorV2PublishedGroup{GroupID: id})
	}
	assertCard := func(raw any, want *float64) {
		t.Helper()
		j, err := json.Marshal(raw)
		require.NoError(t, err)
		var fields map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(j, &fields))
		require.Contains(t, fields, "average_tps")
		var value *float64
		require.NoError(t, json.Unmarshal(fields["average_tps"], &value))
		require.Equal(t, want, value)
	}
	check := func(filter service.ChannelMonitorV2Filter, want map[int64]*float64) {
		t.Helper()
		ordinary, err := repo.GetMatrix(ctx, filter, cfg, service.ChannelMonitorV2GroupByPlatformGroup, false)
		require.NoError(t, err)
		require.Len(t, ordinary.Items, len(want))
		for _, item := range ordinary.Items {
			require.Contains(t, want, *item.GroupID)
			assertCard(item.Metrics, want[*item.GroupID])
		}
		published := &service.ChannelMonitorV2GroupSummaries{}
		require.NoError(t, repo.populateGroupSummaries(ctx, filter, cfg, filter.End, published))
		require.Len(t, published.Items, len(want))
		for _, item := range published.Items {
			require.Contains(t, want, item.GroupID)
			assertCard(item.Metrics, want[item.GroupID])
		}
	}
	want := map[int64]*float64{a: nil, b: nil, c: nil}
	check(f, want)
	addProbe := func(group int64, ordinal int, start, finish time.Time, status string, output, duration any) {
		t.Helper()
		_, err := tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_display_rounds
			(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
			VALUES ($1,$2,$2::timestamptz+interval '1 minute',1,10,3,0,0,'text') ON CONFLICT DO NOTHING`, group, start)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_probe_attempts
			(group_id,round_start,ordinal,planned_at,started_at,finished_at,status,account_id,output_tokens,duration_ms)
			VALUES ($1,$2,$3,$2,$2,$4,$5,$6,$7,$8)`, group, start, ordinal, finish, status, account, output, duration)
		require.NoError(t, err)
	}
	early := f.Start.Add(time.Minute)
	addProbe(a, 1, early, early.Add(time.Second), "success", 22, 1000)
	addProbe(a, 2, early, early.Add(2*time.Second), "success", 60, 2000)
	addProbe(b, 1, early, early.Add(time.Second), "success", 1, 500)
	addProbe(c, 1, early, early.Add(time.Second), "failure", 999, 10)
	addProbe(c, 2, early, early.Add(time.Second), "success", nil, 500)
	addProbe(c, 3, early, early.Add(time.Second), "success", 999, nil)
	expired := end.Add(-31 * 24 * time.Hour)
	addProbe(c, 4, expired, expired.Add(time.Second), "success", 999, 1000)
	addProbe(c, 5, early, end.Add(time.Minute), "success", 999, 1000)
	// A successful manual run has no upstream usage sample in the automatic table.
	_, err := tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_manual_probe_attempts
		(group_id,round_start,ordinal,planned_at,started_at,finished_at,status,account_id,manual_actor,manual_key_hash,manual_config_version)
		VALUES ($1,$2,1,$2,$2,$3,'success',$4,'test','manual-tps',1)`, c, early, early.Add(time.Second), account)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `INSERT INTO ops_error_logs (user_id,api_key_id,account_id,group_id,created_at,platform,model,error_phase,error_type,status_code)
	    VALUES ($1,$2,$3,$4,$5,'openai','text','upstream','upstream_error',502)`, user, key, account, a, early)
	require.NoError(t, err)
	// Distinct older samples prove both card queries use the selected window.
	for i, sample := range []struct {
		age    time.Duration
		tokens int
	}{{3 * time.Hour, 38}, {3 * 24 * time.Hour, 42}, {15 * 24 * time.Hour, 48}} {
		start := end.Add(-sample.age)
		addProbe(a, i+3, start, start.Add(time.Second), "success", sample.tokens, 1000)
	}
	short := 2.0
	want[b] = &short
	checkWindows := func(hasReal bool) {
		t.Helper()
		for _, window := range []struct {
			name             string
			duration, bucket time.Duration
			probeTPS         float64
		}{
			{"90m", 90 * time.Minute, 5 * time.Minute, 26},
			{"24h", 24 * time.Hour, time.Hour, 30},
			{"7d", 7 * 24 * time.Hour, 12 * time.Hour, 33},
			{"30d", 30 * 24 * time.Hour, 24 * time.Hour, 36},
		} {
			filter := f
			filter.Range, filter.Start, filter.Bucket = window.name, end.Add(-window.duration), window.bucket
			expected := window.probeTPS
			if hasReal {
				expected = 40
			}
			check(filter, map[int64]*float64{a: &expected, b: &short, c: nil})
		}
	}
	checkWindows(false)

	// Read a snapshot between two completions. The earlier probe contributes
	// immediately; the later one stays out until its response has finished.
	atCutoff, err := repo.loadGroupAverageTPS(ctx, f, cfg, []int64{a}, early.Add(1500*time.Millisecond))
	require.NoError(t, err)
	require.NotNil(t, atCutoff[a].average)
	require.Equal(t, 22.0, *atCutoff[a].average)
	addUsage := func(group int64, at time.Time, output int, duration any, kind service.RequestType, mode string) {
		t.Helper()
		_, err := tx.ExecContext(ctx, `INSERT INTO usage_logs (user_id,api_key_id,account_id,group_id,request_id,created_at,model,output_tokens,duration_ms,request_type,billing_mode)
			VALUES ($1,$2,$3,$4,$5,$6,'text',$7,$8,$9,$10)`, user, key, account, group, fmt.Sprintf("tps-%d", time.Now().UnixNano()), at, output, duration, kind, mode)
		require.NoError(t, err)
	}
	addUsage(a, early, 80, 2000, service.RequestTypeStream, "token")
	addUsage(a, early, 999, 100, service.RequestTypeSync, "image")
	addUsage(a, early, 999, nil, service.RequestTypeSync, "token")
	addUsage(b, early, 999, 100, service.RequestTypeLive, "token")
	addUsage(c, end, 999, 100, service.RequestTypeSync, "token")
	real := 40.0
	want[a] = &real
	checkWindows(true)

	// The 30-day window still prefers the old real request after a site's
	// 7-day retention job removes its raw log. The 7-day card uses the probe.
	addUsage(b, end.Add(-15*24*time.Hour), 80, 2000, service.RequestTypeSync, "token")
	retained := f
	retained.GroupIDs = []int64{b}
	retained.Start, retained.Bucket = end.Add(-30*24*time.Hour), 24*time.Hour
	check(retained, map[int64]*float64{b: &real})
	_, err = tx.ExecContext(ctx, `UPDATE usage_group_rollup_state SET expired_before=$1 WHERE id=1`, end.Add(-7*24*time.Hour))
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "DELETE FROM usage_logs WHERE group_id=$1 AND created_at<$2", b, end.Add(-7*24*time.Hour))
	require.NoError(t, err)
	check(retained, map[int64]*float64{b: &real})
	retained.Start, retained.Bucket = end.Add(-7*24*time.Hour), 12*time.Hour
	check(retained, map[int64]*float64{b: &short})

	// The "other models" filter must use the display mapping on both sources.
	cfg.Platforms[0].Models = []string{"selected-model"}
	filtered := f
	filtered.Models = []string{service.ChannelMonitorV2OtherModel}
	check(filtered, want)
	filtered.Models = []string{"selected-model"}
	check(filtered, map[int64]*float64{a: nil, b: nil, c: nil})

	// Round once after taking the arithmetic mean of the two per-request rates.
	addUsage(a, early, 1, 3000, service.RequestTypeSync, "token")
	rounded := 20.2
	want[a] = &rounded
	check(f, want)
	shorter := f
	shorter.Start = end.Add(-time.Hour)
	check(shorter, map[int64]*float64{a: nil, b: nil, c: nil})

	// An idle composite group has no per-provider matrix rows yet. Its
	// public card still carries its own probe speed.
	_, err = tx.ExecContext(ctx, "UPDATE groups SET platform='composite' WHERE id=$1", c)
	require.NoError(t, err)
	cfg.Platforms = append(cfg.Platforms, service.ChannelMonitorV2PlatformConfig{Platform: "gemini", Enabled: true})
	addProbe(c, 6, early, early.Add(time.Second), "success", 17, 1000)
	fallback := 17.0
	want[c] = &fallback
	check(f, want)

	// A composite group can have a metered result before any platform facts
	// are rolled up. An OpenAI filter must emit an OpenAI row for that result.
	openAIOnly := f
	openAIOnly.Platforms = []string{"openai"}
	openAIOnly.GroupIDs = []int64{c}
	earlyMatrix, err := repo.GetMatrix(ctx, openAIOnly, cfg, service.ChannelMonitorV2GroupByPlatformGroup, false)
	require.NoError(t, err)
	require.Len(t, earlyMatrix.Items, 1)
	require.Equal(t, "openai", earlyMatrix.Items[0].Platform)
	assertCard(earlyMatrix.Items[0].Metrics, &fallback)

	// Once the group has provider-specific matrix rows, a single real
	// request on either provider takes precedence on all of its cards.
	err = tx.QueryRowContext(ctx, "INSERT INTO accounts(name,platform,type) VALUES ('tps-composite-gemini','gemini','oauth') RETURNING id").Scan(&account)
	require.NoError(t, err)
	addProbe(c, 7, early, early.Add(time.Second), "success", 31, 1000)
	compositeOnly := f
	compositeOnly.GroupIDs = []int64{c}
	compositeOnly.Platforms = []string{"gemini", "openai"}
	probeMatrix, err := repo.GetMatrix(ctx, compositeOnly, cfg, service.ChannelMonitorV2GroupByPlatformGroup, false)
	require.NoError(t, err)
	combined := 24.0
	var probeProviders []string
	for _, item := range probeMatrix.Items {
		probeProviders = append(probeProviders, item.Platform)
		assertCard(item.Metrics, &combined)
	}
	require.ElementsMatch(t, []string{"openai", "gemini"}, probeProviders)

	addUsage(c, early, 40, 1000, service.RequestTypeStream, "token")
	_, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_metrics_1m
		(bucket_start,platform,group_id,model,success_requests) VALUES ($1,'openai',$2,'text',1),($1,'gemini',$2,'text',1)`, early, c)
	require.NoError(t, err)
	require.NoError(t, repo.recomputeFixedRollups(ctx, tx, f.Start, f.End))
	_, err = tx.ExecContext(ctx, `UPDATE channel_monitor_v2_watermarks SET usage_coverage_start=$1,error_coverage_start=$1,data_through=$2,last_successful_at=$2 WHERE id=1`, f.Start, f.End)
	require.NoError(t, err)
	matrix, err := repo.GetMatrix(ctx, f, cfg, service.ChannelMonitorV2GroupByPlatformGroup, false)
	require.NoError(t, err)
	var providers []string
	for _, item := range matrix.Items {
		if *item.GroupID == c {
			providers = append(providers, item.Platform)
			assertCard(item.Metrics, &real)
		}
	}
	require.ElementsMatch(t, []string{"openai", "gemini"}, providers)
	published := &service.ChannelMonitorV2GroupSummaries{}
	require.NoError(t, repo.populateGroupSummaries(ctx, f, cfg, f.End, published))
	for _, item := range published.Items {
		if item.GroupID == c {
			assertCard(item.Metrics, &real)
		}
	}
	f.Platforms = []string{"openai"}
	matrix, err = repo.GetMatrix(ctx, f, cfg, service.ChannelMonitorV2GroupByPlatformGroup, false)
	require.NoError(t, err)
	for _, item := range matrix.Items {
		if *item.GroupID == c {
			require.Equal(t, "openai", item.Platform)
			assertCard(item.Metrics, &fallback)
		}
	}
	f.RestrictGroups = false
	f.GroupIDs = []int64{b}
	cfg.GroupIDs = []int64{a}
	matrix, err = repo.GetMatrix(ctx, f, cfg, service.ChannelMonitorV2GroupByPlatformGroup, true)
	require.NoError(t, err)
	require.Empty(t, matrix.Items)
}
