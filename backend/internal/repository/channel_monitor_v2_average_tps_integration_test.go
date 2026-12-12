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
	// Probe-only groups must have no measured TPS in any selectable window.
	checkWindows := func() {
		t.Helper()
		for _, window := range []struct {
			name             string
			duration, bucket time.Duration
		}{
			{"90m", 90 * time.Minute, 5 * time.Minute},
			{"24h", 24 * time.Hour, time.Hour},
			{"7d", 7 * 24 * time.Hour, 12 * time.Hour},
			{"30d", 30 * 24 * time.Hour, 24 * time.Hour},
		} {
			filter := f
			filter.Range, filter.Start, filter.Bucket = window.name, end.Add(-window.duration), window.bucket
			check(filter, want)
		}
	}
	checkWindows()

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
	checkWindows()

	// The 30-day window still prefers the old real request after a site's
	// 7-day retention job removes its raw log. The probe-only 7-day card stays empty.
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
	check(retained, map[int64]*float64{b: nil})

	// A single real output token is eligible.
	addUsage(b, early, 1, 500, service.RequestTypeSync, "token")
	short := 2.0
	want[b] = &short

	// The "other models" filter must use the display mapping for actual usage.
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
	// public card still carries its own measured speed.
	_, err = tx.ExecContext(ctx, "UPDATE groups SET platform='composite' WHERE id=$1", c)
	require.NoError(t, err)
	cfg.Platforms = append(cfg.Platforms, service.ChannelMonitorV2PlatformConfig{Platform: "gemini", Enabled: true})
	addUsage(c, early, 17, 1000, service.RequestTypeStream, "token")
	openAIRate := 17.0
	want[c] = &openAIRate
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
	assertCard(earlyMatrix.Items[0].Metrics, &openAIRate)

	// Once the group has provider-specific matrix rows, real
	// requests on both providers contribute to the shared group rate.
	err = tx.QueryRowContext(ctx, "INSERT INTO accounts(name,platform,type) VALUES ('tps-composite-gemini','gemini','oauth') RETURNING id").Scan(&account)
	require.NoError(t, err)
	addUsage(c, early, 31, 1000, service.RequestTypeStream, "token")
	compositeOnly := f
	compositeOnly.GroupIDs = []int64{c}
	compositeOnly.Platforms = []string{"gemini", "openai"}
	compositeMatrix, err := repo.GetMatrix(ctx, compositeOnly, cfg, service.ChannelMonitorV2GroupByPlatformGroup, false)
	require.NoError(t, err)
	combined := 24.0
	var earlyProviders []string
	for _, item := range compositeMatrix.Items {
		earlyProviders = append(earlyProviders, item.Platform)
		assertCard(item.Metrics, &combined)
	}
	require.ElementsMatch(t, []string{"openai", "gemini"}, earlyProviders)

	combined = 29.3
	addUsage(c, early, 40, 1000, service.RequestTypeStream, "token")
	_, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_metrics_1m
		(bucket_start,platform,group_id,model,success_requests,error_requests)
		VALUES ($1,'openai',$2,'text',1,0),($1,'gemini',$2,'text',1,0),($1,'openai',$2,'selected-model',0,1)`, early, c)
	require.NoError(t, err)
	require.NoError(t, repo.recomputeFixedRollups(ctx, tx, f.Start, f.End))
	_, err = tx.ExecContext(ctx, `UPDATE channel_monitor_v2_watermarks SET usage_coverage_start=$1,error_coverage_start=$1,data_through=$2,last_successful_at=$2 WHERE id=1`, f.Start, f.End)
	require.NoError(t, err)
	// Only the failed model is selected. Keep its existing provider row and
	// fall back without borrowing a speed from the other model.
	cfg.TPSReferenceRanges = service.ChannelMonitorV2TPSReferenceRanges{c: {Min: 88.8, Max: 88.8}}
	onlyFailures := f
	onlyFailures.GroupIDs = []int64{c}
	onlyFailures.Models = []string{"selected-model"}
	failed, err := repo.GetMatrix(ctx, onlyFailures, cfg, service.ChannelMonitorV2GroupByPlatformGroup, false)
	require.NoError(t, err)
	require.Len(t, failed.Items, 1)
	require.Equal(t, "openai", failed.Items[0].Platform)
	require.Nil(t, failed.Items[0].Metrics.AverageTPS)
	require.Equal(t, new(88.8), failed.Items[0].Metrics.ReferenceTPS)
	onlyFailures.AllowedGroupIDs = []int64{a, b}
	hidden, err := repo.GetMatrix(ctx, onlyFailures, cfg, service.ChannelMonitorV2GroupByPlatformGroup, false)
	require.NoError(t, err)
	require.Empty(t, hidden.Items)

	matrix, err := repo.GetMatrix(ctx, f, cfg, service.ChannelMonitorV2GroupByPlatformGroup, false)
	require.NoError(t, err)
	var providers []string
	for _, item := range matrix.Items {
		if *item.GroupID == c {
			providers = append(providers, item.Platform)
			assertCard(item.Metrics, &combined)
			require.Nil(t, item.Metrics.ReferenceTPS)
		}
	}
	require.ElementsMatch(t, []string{"openai", "gemini"}, providers)
	published := &service.ChannelMonitorV2GroupSummaries{}
	require.NoError(t, repo.populateGroupSummaries(ctx, f, cfg, f.End, published))
	for _, item := range published.Items {
		if item.GroupID == c {
			assertCard(item.Metrics, &combined)
		}
	}
	f.Platforms = []string{"openai"}
	matrix, err = repo.GetMatrix(ctx, f, cfg, service.ChannelMonitorV2GroupByPlatformGroup, false)
	require.NoError(t, err)
	for _, item := range matrix.Items {
		if *item.GroupID == c {
			require.Equal(t, "openai", item.Platform)
			assertCard(item.Metrics, &openAIRate)
		}
	}
	f.RestrictGroups = false
	f.GroupIDs = []int64{b}
	cfg.GroupIDs = []int64{a}
	matrix, err = repo.GetMatrix(ctx, f, cfg, service.ChannelMonitorV2GroupByPlatformGroup, true)
	require.NoError(t, err)
	require.Empty(t, matrix.Items)
}

func TestChannelMonitorV2ReferenceTPSOnIdleGroups(t *testing.T) {
	ctx := t.Context()
	tx := testTx(t)
	repo := &channelMonitorV2Repository{snapshot: tx}
	user, account, a, key := createMonitorUsageFixture(t, ctx, tx, "reference-tps", service.PlatformOpenAI)
	var b, c int64
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO groups(name,platform) VALUES ('probe only','openai') RETURNING id").Scan(&b))
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO groups(name,platform) VALUES ('idle composite','composite') RETURNING id").Scan(&c))
	firstRange := service.ChannelMonitorV2TPSRange{Min: 20, Max: 30}
	secondRange := service.ChannelMonitorV2TPSRange{Min: 0, Max: 4.5}
	cfg := service.ChannelMonitorV2Config{
		Platforms:              []service.ChannelMonitorV2PlatformConfig{{Platform: "openai", Enabled: true}},
		RefreshIntervalSeconds: 60,
		TPSReferenceRanges:     map[int64]service.ChannelMonitorV2TPSRange{a: firstRange, c: secondRange},
		LowTrafficDisplay:      &service.ChannelMonitorV2LowTrafficConfig{Enabled: true},
	}
	ids := []int64{a, b, c}
	for _, id := range ids {
		cfg.LowTrafficDisplay.PublishedGroups = append(cfg.LowTrafficDisplay.PublishedGroups, service.ChannelMonitorV2PublishedGroup{GroupID: id})
	}
	asOf := time.Now().UTC().Truncate(time.Microsecond)
	for _, id := range []int64{a, b} {
		_, err := tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_display_rounds
			(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
			VALUES($1,$2,$2::timestamptz+interval '1 minute',1,1,1,0,0,'text')`, id, asOf.Add(-time.Minute))
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_probe_attempts
			(group_id,round_start,ordinal,planned_at,started_at,finished_at,status,account_id,output_tokens,duration_ms)
			VALUES ($1,$2,1,$2,$2,$2::timestamptz+interval '1 second','success',$3,26,1000)`, id, asOf.Add(-time.Minute), account)
		require.NoError(t, err)
	}
	addUsage := func(at time.Time) {
		t.Helper()
		_, err := tx.ExecContext(ctx, `INSERT INTO usage_logs (user_id,api_key_id,account_id,group_id,request_id,created_at,model,output_tokens,duration_ms,request_type,billing_mode)
			VALUES ($1,$2,$3,$4,$5,$6,'text',80,2000,$7,'token')`, user, key, account, a, fmt.Sprintf("ref-%d", at.UnixNano()), at, service.RequestTypeStream)
		require.NoError(t, err)
	}
	checkCards := func(window string, wantAverage *float64, wantRange *service.ChannelMonitorV2TPSRange) {
		t.Helper()
		f, err := service.NewChannelMonitorV2Service(repo).ParseFilter(window, nil, nil, nil)
		require.NoError(t, err)
		f.AsOf = asOf
		f.RestrictGroups, f.AllowedGroupIDs = true, ids
		matrix, err := repo.GetMatrix(ctx, f, cfg, service.ChannelMonitorV2GroupByPlatformGroup, false)
		require.NoError(t, err)
		published := &service.ChannelMonitorV2GroupSummaries{}
		require.NoError(t, repo.populateGroupSummaries(ctx, f, cfg, asOf, published))
		assertValues := func(id int64, avg, ref *float64) {
			t.Helper()
			switch id {
			case a:
				require.Equal(t, wantAverage, avg)
				if wantRange == nil {
					require.Nil(t, ref)
				} else {
					require.NotNil(t, ref)
					require.GreaterOrEqual(t, *ref, wantRange.Min)
					require.LessOrEqual(t, *ref, wantRange.Max)
				}
			case b:
				require.Nil(t, avg)
				require.Nil(t, ref)
			case c:
				require.Nil(t, avg)
				require.NotNil(t, ref)
				require.GreaterOrEqual(t, *ref, secondRange.Min)
				require.LessOrEqual(t, *ref, secondRange.Max)
			default:
				t.Fatalf("unexpected group %d", id)
			}
		}
		var ordinaryIDs, publishedIDs []int64
		for _, item := range matrix.Items {
			ordinaryIDs = append(ordinaryIDs, *item.GroupID)
			assertValues(*item.GroupID, item.Metrics.AverageTPS, item.Metrics.ReferenceTPS)
			if item.Metrics.ReferenceTPS != nil {
				id := *item.GroupID
				require.Equal(t, cfg.TPSReferenceRanges[id].Draw(id, asOf, cfg.RefreshIntervalSeconds), *item.Metrics.ReferenceTPS)
			}
		}
		for _, item := range published.Items {
			publishedIDs = append(publishedIDs, item.GroupID)
			assertValues(item.GroupID, item.Metrics.AverageTPS, item.Metrics.ReferenceTPS)
			if item.Metrics.ReferenceTPS != nil {
				want := cfg.TPSReferenceRanges[item.GroupID].Draw(item.GroupID, asOf, cfg.RefreshIntervalSeconds)
				require.Equal(t, want, *item.Metrics.ReferenceTPS)
			}
		}
		require.ElementsMatch(t, ids, ordinaryIDs)
		require.ElementsMatch(t, ids, publishedIDs)
	}

	for _, window := range []string{"90m", "24h", "7d", "30d"} {
		checkCards(window, nil, &firstRange)
	}
	// A configured reference alone must not synthesize a provider row
	// for a composite group under a platform or model filter.
	for _, filter := range []service.ChannelMonitorV2Filter{
		{Platforms: []string{"openai"}}, {Models: []string{"text"}},
	} {
		filter.GroupIDs = []int64{c}
		filter.Start, filter.End, filter.Bucket = asOf.Add(-90*time.Minute), asOf, 5*time.Minute
		matrix, err := repo.GetMatrix(ctx, filter, cfg, service.ChannelMonitorV2GroupByPlatformGroup, false)
		require.NoError(t, err)
		require.Empty(t, matrix.Items)
	}
	real := 40.0
	addUsage(asOf.Add(-3 * 24 * time.Hour))
	checkCards("90m", nil, &firstRange)
	checkCards("24h", nil, &firstRange)
	checkCards("7d", &real, nil)
	checkCards("30d", &real, nil)
	checkCards(" 7d ", &real, nil)
	checkCards("\t30d ", &real, nil)

	// A terminal error is not a speed sample. Keep the range fallback, never
	// use the probe speed or the measured speed from a different window.
	_, err := tx.ExecContext(ctx, `INSERT INTO ops_error_logs (user_id,api_key_id,account_id,group_id,created_at,platform,model,error_phase,error_type,status_code)
			VALUES ($1,$2,$3,$4,$5,'openai','text','upstream','upstream_error',502)`, user, key, account, a, asOf)
	require.NoError(t, err)
	checkCards("90m", nil, &firstRange)
	checkCards("24h", nil, &firstRange)
	checkCards("7d", &real, nil)
	addUsage(asOf)
	for _, window := range []string{"90m", "24h", "7d", "30d"} {
		checkCards(window, &real, nil)
	}

	// Midnight in Beijing does not invalidate a sample still in the window.
	midnight := asOf.Add(8 * time.Hour).Truncate(24 * time.Hour).Add(-8 * time.Hour)
	_, err = tx.ExecContext(ctx, `INSERT INTO usage_logs
		(user_id,api_key_id,account_id,group_id,created_at,request_id,model,output_tokens,duration_ms,request_type,billing_mode)
		VALUES ($1,$2,$3,$4,$5,'reference-midnight','text',80,2000,$6,'token')`,
		user, key, account, b, midnight.Add(-30*time.Minute), service.RequestTypeStream)
	require.NoError(t, err)
	cfg.TPSReferenceRanges[b] = firstRange
	for _, stamp := range []time.Time{midnight.Add(-10 * time.Minute), midnight.Add(10 * time.Minute)} {
		end := stamp.Truncate(5 * time.Minute).Add(5 * time.Minute)
		f := service.ChannelMonitorV2Filter{Range: "90m", Start: end.Add(-90 * time.Minute), End: end, Bucket: 5 * time.Minute}
		got, err := repo.loadGroupAverageTPS(ctx, f, cfg, []int64{b}, stamp)
		require.NoError(t, err)
		require.Equal(t, &real, got[b].average)
		require.Nil(t, got[b].reference)
	}
}
