//go:build integration

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChannelMonitorV2ReadSummaryRoundsPreservesHistoricalThresholdAndLatestRound(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	require.NotNil(t, integrationDB, "integration TestMain must initialize PostgreSQL")

	tx, err := integrationDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()

	var groupID int64
	name := fmt.Sprintf("channel-monitor-v2-summary-%d", time.Now().UnixNano())
	err = tx.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES ($1,'openai') RETURNING id`, name).Scan(&groupID)
	require.NoError(t, err)

	start := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	rounds := []struct {
		start, end time.Time
		minimum    int64
		cache      int
		ttft       int64
	}{
		{start.Add(time.Minute), start.Add(2 * time.Minute), 20, 500, 100},
		{start.Add(3 * time.Minute), start.Add(4 * time.Minute), 3, 700, 200},
		{start.Add(6 * time.Minute), start.Add(7 * time.Minute), 7, 900, 300},
	}
	for _, round := range rounds {
		_, err := tx.ExecContext(ctx, `
INSERT INTO channel_monitor_v2_display_rounds
    (group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
VALUES ($1,$2,$3,1,$4,1,$5,$6,'test-model')`, groupID, round.start, round.end, round.minimum, round.cache, round.ttft)
		require.NoError(t, err)
	}

	filter := service.ChannelMonitorV2Filter{Start: start, End: start.Add(10 * time.Minute), Bucket: 5 * time.Minute}
	group := &summaryGroup{buckets: make([]summaryEvidence, 2)}
	groups := summaryGroups{groupID: group}
	repo := &channelMonitorV2Repository{snapshot: tx}
	err = repo.readSummaryRounds(ctx, filter, start.Add(9*time.Minute), []int64{groupID}, groups)
	require.NoError(t, err)

	require.Equal(t, int64(3), group.buckets[0].input.MinimumRealRequests, "bucket threshold must come from its latest display round")
	require.Equal(t, int64(7), group.buckets[1].input.MinimumRealRequests)
	require.Equal(t, 700, *group.buckets[0].input.CacheTenths)
	require.Equal(t, int64(200), *group.buckets[0].input.DisplayTTFTMs)

	// Five real requests meet the threshold saved by the latest round in the
	// first display bucket. The current setting is 10, so using it by mistake
	// would incorrectly show the synthetic 70% cache value instead of real 50%.
	real := newMetricAccumulator()
	real.success = 5
	real.input = 100
	real.cacheRead = 100
	real.ttftCount = 5
	real.hist["ttft"][42] = 5
	group.buckets[0].real = real
	metrics, _, _ := group.buckets[0].result(service.DefaultChannelMonitorV2HealthThresholds(), 10)
	require.InDelta(t, 0.5, *metrics.CacheRate, 1e-10)
	require.Equal(t, int64(42), *metrics.TTFTP50Ms)

	// The overall card uses the newest round in the selected window even after
	// that round has ended; otherwise its cache/TTFT fallback goes blank.
	require.Equal(t, 900, *group.total.input.CacheTenths)
	require.Equal(t, int64(300), *group.total.input.DisplayTTFTMs)
	probeStart := start.Add(8 * time.Minute)
	for ordinal, status := range []string{"success", "failure", "abandoned"} {
		at := probeStart.Add(time.Duration(ordinal) * time.Second)
		_, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_probe_attempts
(group_id,round_start,ordinal,planned_at,started_at,finished_at,status)
VALUES ($1,$2,$3,$4,$4,$5,$6)`, groupID, rounds[0].start, ordinal+1, at, at.Add(time.Second), status)
		require.NoError(t, err)
	}
	err = repo.readSummaryProbes(ctx, filter, start.Add(9*time.Minute), []int64{groupID}, groups)
	require.NoError(t, err)
	require.EqualValues(t, 1, group.buckets[1].input.ProbeSuccess)
	require.EqualValues(t, 1, group.buckets[1].input.ProbeFailure)
	// Abandoned attempts are retained for audit/budget accounting but excluded
	// from public availability, since no upstream request was dispatched.
}

func TestChannelMonitorV2LegacyScopeUpdateKeepsPublishedPolicyReadable(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	repo := &channelMonitorV2Repository{db: integrationDB}

	var original []byte
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT to_jsonb(c) FROM channel_monitor_v2_config c WHERE id=1`).Scan(&original))
	t.Cleanup(func() {
		_, err := integrationDB.Exec(`UPDATE channel_monitor_v2_config AS c
SET (version,enabled,refresh_interval_seconds,platforms,group_ids,ignored_error_categories,health_thresholds,updated_at,updated_by,low_traffic_display,tps_reference_ranges) =
    (old.version,old.enabled,old.refresh_interval_seconds,old.platforms,old.group_ids,old.ignored_error_categories,old.health_thresholds,old.updated_at,old.updated_by,old.low_traffic_display,old.tps_reference_ranges)
FROM jsonb_populate_record(NULL::channel_monitor_v2_config,$1::jsonb) AS old WHERE c.id=1`, string(original))
		require.NoError(t, err)
	})

	var published, retained int64
	for index, target := range []*int64{&published, &retained} {
		name := fmt.Sprintf("channel-monitor-v2-legacy-scope-%d-%d", time.Now().UnixNano(), index)
		err := integrationDB.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES($1,'openai') RETURNING id`, name).Scan(target)
		require.NoError(t, err)
		id := *target
		t.Cleanup(func() {
			_, err := integrationDB.Exec(`DELETE FROM groups WHERE id=$1`, id)
			require.NoError(t, err)
		})
	}
	cfg, err := repo.GetConfig(ctx)
	require.NoError(t, err)
	cfg.Enabled = true
	cfg.Platforms = []service.ChannelMonitorV2PlatformConfig{{Platform: "openai", Enabled: true}}
	cfg.GroupIDs = []int64{published, retained}
	cfg.TPSReferenceRanges = service.ChannelMonitorV2TPSReferenceRanges{retained: {Min: 15, Max: 25.5}}
	cfg.LowTrafficDisplay = &service.ChannelMonitorV2LowTrafficConfig{
		Enabled: true, MinimumRealRequests: 20,
		PublishedGroups: []service.ChannelMonitorV2PublishedGroup{{GroupID: published, ProbesPerRound: 1, ProbeModel: "probe"}},
	}
	configured, err := repo.UpdateConfig(ctx, *cfg, cfg.Version)
	require.NoError(t, err)
	// A policy saved by the old prompt editor must still load through the admin config API.
	_, err = integrationDB.ExecContext(ctx, `UPDATE channel_monitor_v2_config SET low_traffic_display =
		jsonb_set(low_traffic_display, '{published_groups,0}', (low_traffic_display #> '{published_groups,0}')
			|| '{"custom_prompt_enabled":true,"custom_prompt":"legacy text"}'::jsonb) WHERE id=1`)
	require.NoError(t, err)
	fromOldEditor, err := repo.GetConfig(ctx)
	require.NoError(t, err)
	require.Equal(t, configured, fromOldEditor)
	var originalGeneration int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT probe_generation FROM channel_monitor_v2_config").Scan(&originalGeneration))
	fromOldEditor.TPSReferenceRanges[retained] = service.ChannelMonitorV2TPSRange{Min: 10, Max: 20}
	configured, err = repo.UpdateConfig(ctx, *fromOldEditor, configured.Version)
	require.NoError(t, err)
	var rangeGeneration int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT probe_generation FROM channel_monitor_v2_config").Scan(&rangeGeneration))
	require.Equal(t, originalGeneration, rangeGeneration, "a range-only PUT preserves an old editor's normalized policy")
	cfg.TPSReferenceRanges = fromOldEditor.TPSReferenceRanges

	start := time.Now().UTC().Truncate(5 * time.Minute)
	end := start.Add(10 * time.Minute)
	filter := service.ChannelMonitorV2Filter{Start: start, End: end, Bucket: 5 * time.Minute}
	asOf := end.Add(-time.Minute)
	_, err = integrationDB.ExecContext(ctx, `INSERT INTO channel_monitor_v2_display_rounds
(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
VALUES ($1,$2,$2::timestamptz + interval '1 minute',$3,20,1,853,420,'probe')`, published, start.Add(5*time.Minute), rangeGeneration)
	require.NoError(t, err)

	summary, err := repo.GetGroupSummaries(ctx, filter, asOf)
	require.NoError(t, err)
	require.Equal(t, "published", summary.Mode)
	require.Len(t, summary.Items, 1, "an active but unlisted group stays private")
	card := summary.Items[0]
	require.Equal(t, published, card.GroupID)
	require.Nil(t, card.Metrics.Availability)
	require.InDelta(t, 0.853, *card.Metrics.CacheRate, 1e-10)
	require.EqualValues(t, 420, *card.Metrics.TTFTP50Ms)
	require.Len(t, card.Buckets, 2)
	require.Nil(t, card.Buckets[0].CacheRate)
	require.Equal(t, "no-data", card.Buckets[0].Health)
	require.InDelta(t, 0.853, *card.Buckets[1].CacheRate, 1e-10)

	legacy := *configured
	legacy.GroupIDs = []int64{retained}
	legacy.LowTrafficDisplay = nil
	legacy.TPSReferenceRanges = nil
	updated, err := repo.UpdateConfig(ctx, legacy, configured.Version)
	require.NoError(t, err)
	require.Equal(t, configured.Version+1, updated.Version)
	require.Equal(t, configured.LowTrafficDisplay, updated.LowTrafficDisplay)
	require.Equal(t, cfg.TPSReferenceRanges, updated.TPSReferenceRanges)
	require.Equal(t, []int64{retained}, updated.GroupIDs)
	_, err = repo.UpdateConfig(ctx, legacy, configured.Version)
	require.ErrorIs(t, err, service.ErrChannelMonitorV2ConfigConflict)

	readBack, err := repo.GetConfig(ctx)
	require.NoError(t, err)
	require.Equal(t, updated, readBack)
	summary, err = repo.GetGroupSummaries(ctx, filter, asOf)
	require.NoError(t, err)
	require.Equal(t, "published", summary.Mode)
	require.Empty(t, summary.Items, "stored policy cannot override the narrowed monitoring scope")
	legacy.TPSReferenceRanges = service.ChannelMonitorV2TPSReferenceRanges{}
	cleared, err := repo.UpdateConfig(ctx, legacy, updated.Version)
	require.NoError(t, err)
	require.NotNil(t, cleared.TPSReferenceRanges)
	require.Empty(t, cleared.TPSReferenceRanges)

	// An unrelated edit keeps this range even if its group was later removed.
	// Validate only newly introduced or changed entries, under the same CAS.
	legacy.TPSReferenceRanges = service.ChannelMonitorV2TPSReferenceRanges{retained: {Min: 10, Max: 30}}
	withRange, err := repo.UpdateConfig(ctx, legacy, cleared.Version)
	require.NoError(t, err)
	var oldGeneration int
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT probe_generation FROM channel_monitor_v2_config WHERE id=1").Scan(&oldGeneration))
	require.Equal(t, updated.Version, oldGeneration, "clearing and setting ranges leave the probe generation intact")
	const missingGroup = 9223372036854775807
	legacy.TPSReferenceRanges[missingGroup] = service.ChannelMonitorV2TPSRange{Min: 0, Max: 20}
	_, err = repo.UpdateConfig(ctx, legacy, withRange.Version)
	require.ErrorIs(t, err, service.ErrChannelMonitorV2InvalidConfig)
	delete(legacy.TPSReferenceRanges, missingGroup)
	_, err = integrationDB.ExecContext(ctx, "UPDATE groups SET deleted_at=now() WHERE id=$1", retained)
	require.NoError(t, err)
	legacy.TPSReferenceRanges[published] = service.ChannelMonitorV2TPSRange{Min: 20, Max: 30}
	next, err := repo.UpdateConfig(ctx, legacy, withRange.Version)
	require.NoError(t, err)
	require.Len(t, next.TPSReferenceRanges, 2)
	legacy.TPSReferenceRanges[retained] = service.ChannelMonitorV2TPSRange{Min: 11, Max: 30}
	_, err = repo.UpdateConfig(ctx, legacy, next.Version)
	require.ErrorIs(t, err, service.ErrChannelMonitorV2InvalidConfig)
	delete(legacy.TPSReferenceRanges, retained)
	_, err = repo.UpdateConfig(ctx, legacy, withRange.Version)
	require.ErrorIs(t, err, service.ErrChannelMonitorV2ConfigConflict)
	removed, err := repo.UpdateConfig(ctx, legacy, next.Version)
	require.NoError(t, err)
	require.NotContains(t, removed.TPSReferenceRanges, retained)
}

func TestChannelMonitorV2ReadSummaryRealClipsPartialRollupsToCoverage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tx, err := integrationDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var id int64
	name := fmt.Sprintf("channel-monitor-v2-partial-rollup-%d", time.Now().UnixNano())
	require.NoError(t, tx.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES($1,'openai') RETURNING id`, name).Scan(&id))
	start := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct{ minute, requests int }{{1, 100}, {3, 3}, {6, 4}, {11, 5}, {13, 100}} {
		_, err := tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_metrics_1m(bucket_start,platform,group_id,model,success_requests)
VALUES($1,'openai',$2,'probe',$3)`, start.Add(time.Duration(row.minute)*time.Minute), id, row.requests)
		require.NoError(t, err)
	}
	repo := &channelMonitorV2Repository{snapshot: tx}
	require.NoError(t, repo.recomputeFixedRollups(ctx, tx, start, start.Add(15*time.Minute)))
	display := service.ChannelMonitorV2Filter{
		Start: start, End: start.Add(15 * time.Minute), Bucket: 5 * time.Minute,
		RestrictGroups: true, AllowedGroupIDs: []int64{id},
	}
	source := display
	source.Start, source.End = start.Add(2*time.Minute), start.Add(12*time.Minute)
	group := &summaryGroup{buckets: make([]summaryEvidence, 3)}
	groups := summaryGroups{id: group}
	cfg := service.ChannelMonitorV2Config{Platforms: []service.ChannelMonitorV2PlatformConfig{{Platform: "openai", Enabled: true}}}
	require.NoError(t, repo.readSummaryReal(ctx, source, display, cfg, groups))

	require.NotNil(t, group.buckets[0].real)
	require.EqualValues(t, 3, group.buckets[0].real.success)
	require.EqualValues(t, 4, group.buckets[1].real.success)
	require.EqualValues(t, 5, group.buckets[2].real.success)
	require.EqualValues(t, 12, group.total.real.success)
}

// Use the aggregation transaction for all fixture rows so accounts and groups
// cannot become visible to unrelated routing or scheduler tests.
func createMonitorUsageFixture(t *testing.T, ctx context.Context, tx *sql.Tx, name, platform string) (userID, accountID, groupID, keyID int64) {
	t.Helper()
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO users (email, password_hash) VALUES ($1, 'test') RETURNING id", name+"@example.test").Scan(&userID))
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO accounts (name, platform, type) VALUES ($1, $2, 'oauth') RETURNING id", name, platform).Scan(&accountID))
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO groups (name, platform) VALUES ($1, $2) RETURNING id", name, platform).Scan(&groupID))
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO api_keys (name, key, user_id) VALUES ($1, $1, $2) RETURNING id", name, userID).Scan(&keyID))
	return
}

func TestChannelMonitorV2CountsCompletedFreeRequests(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tx := testTx(t)
	userID, accountID, groupID, keyID := createMonitorUsageFixture(t, ctx, tx, "monitor-free-traffic", service.PlatformOpenAI)
	var secondKeyID int64
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO api_keys (name, key, user_id) VALUES ('free-second', 'free-second', $1) RETURNING id", userID).Scan(&secondKeyID))
	start := time.Now().UTC().Truncate(5 * time.Minute).Add(-5 * time.Minute)
	// Requests from different API keys may have the same client request ID.
	// A failure placeholder does not qualify even if it carried a duration.
	_, err := tx.ExecContext(ctx, `
INSERT INTO usage_logs (user_id, api_key_id, account_id, group_id, created_at, request_id,
  model, request_type, input_tokens, output_tokens, cache_read_tokens, first_token_ms, duration_ms, billing_mode)
VALUES
  ($1,$2,$3,$4,$5,'free-token','probe',2,10,5,10,400,1000,'token'),
  ($1,$6,$3,$4,$5,'free-token','probe',2,10,5,10,400,1000,'token'),
  ($1,$2,$3,$4,$5,'free-live','probe',5,0,0,0,NULL,1000,NULL),
  ($1,$2,$3,$4,$5,'failed-placeholder','probe',1,0,0,0,NULL,1000,NULL),
  ($1,$2,$3,$4,$5,'cyber-billing','probe',4,20,0,10,200,1000,'token')`,
		userID, keyID, accountID, groupID, start, secondKeyID)
	require.NoError(t, err)
	end := start.Add(5 * time.Minute)
	for _, query := range []string{channelMonitorV2UsageMetricsSQL, channelMonitorV2UserMetricsSQL} {
		_, err = tx.ExecContext(ctx, fmt.Sprintf(query, channelMonitorV2PlatformSQL, channelMonitorV2ModelSQL), start, end)
		require.NoError(t, err)
	}
	histograms := fmt.Sprintf(channelMonitorV2HistogramSQL, channelMonitorV2PlatformSQL, channelMonitorV2ModelSQL, channelMonitorV2HistogramBoundSQL("latency.value_ms"))
	_, err = tx.ExecContext(ctx, histograms, start, end)
	require.NoError(t, err)
	repo := &channelMonitorV2Repository{snapshot: tx}
	require.NoError(t, repo.recomputeFixedRollups(ctx, tx, start, end))

	filter := service.ChannelMonitorV2Filter{
		Start: start, End: end, Bucket: 5 * time.Minute,
		RestrictGroups: true, AllowedGroupIDs: []int64{groupID},
	}
	summary := &summaryGroup{buckets: make([]summaryEvidence, 1)}
	cfg := service.ChannelMonitorV2Config{Platforms: []service.ChannelMonitorV2PlatformConfig{{Platform: service.PlatformOpenAI, Enabled: true}}}
	require.NoError(t, repo.readSummaryReal(ctx, filter, filter, cfg, summaryGroups{groupID: summary}))
	require.NotNil(t, summary.total.real)
	require.EqualValues(t, 3, summary.total.real.success)
	var userSuccess int64
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT success_requests FROM channel_monitor_v2_user_metrics_1m
WHERE group_id=$1 AND user_id=$2 AND bucket_start=$3`, groupID, userID, start).Scan(&userSuccess))
	require.EqualValues(t, 3, userSuccess)
	metrics, _, _ := summary.total.result(service.DefaultChannelMonitorV2HealthThresholds(), 3)
	require.InDelta(t, 30.0/70.0, *metrics.CacheRate, 1e-10)
	require.EqualValues(t, 500, *metrics.TTFTP50Ms)
	require.EqualValues(t, 1, *metrics.Availability)
}

// A billed stream can have metered usage and a separate terminal error. Billing
// workers and the Ops writer timestamp their rows independently.
func TestChannelMonitorV2InterruptedStreamRequestCount(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tx := testTx(t)
	userID, accountID, groupID, keyID := createMonitorUsageFixture(t, ctx, tx, "monitor-partial", service.PlatformOpenAI)
	var otherGroupID, otherKeyID int64
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO groups (name, platform) VALUES ('monitor-other', 'openai') RETURNING id").Scan(&otherGroupID))
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO api_keys (name, key, user_id) VALUES ('partial-other', 'partial-other', $1) RETURNING id", userID).Scan(&otherKeyID))
	start := time.Now().UTC().Truncate(time.Minute).Add(-3 * time.Minute)
	split := start.Add(time.Minute)
	end := split.Add(time.Minute)

	usage := func(id string, keyID, groupID int64) {
		t.Helper()
		_, err := tx.ExecContext(ctx, `
INSERT INTO usage_logs (user_id,api_key_id,account_id,group_id,created_at,request_id,
  model,request_type,stream,input_tokens,actual_cost)
VALUES ($1,$2,$3,$4,$5,$6,'partial-model',2,true,12,1)`, userID, keyID, accountID, groupID, split, id)
		require.NoError(t, err)
	}
	ops := func(clientID, requestID string, keyID, groupID int64, status int, at time.Time, countTokens bool) {
		t.Helper()
		_, err := tx.ExecContext(ctx, `
INSERT INTO ops_error_logs (user_id,api_key_id,account_id,group_id,created_at,client_request_id,request_id,
  platform,model,error_phase,error_type,status_code,stream,is_count_tokens)
VALUES ($1,$2,$3,$4,$5,$6,$7,'openai','partial-model','upstream','upstream_error',$8,true,$9)`,
			userID, keyID, accountID, groupID, at, clientID, requestID, status, countTokens)
		require.NoError(t, err)
	}

	early := split.Add(-time.Second)
	usage("client:partial", keyID, groupID)
	ops("partial", "caller-id", keyID, groupID, 504, early, false)
	usage("client:partial", otherKeyID, groupID) // unrelated API key
	usage("client:successful", keyID, groupID)
	ops("successful", "caller-id", keyID, groupID, 200, early, false) // recovered attempt
	ops("second-failure", "caller-id", keyID, groupID, 503, early, false)
	ops("second-failure", "caller-id", keyID, groupID, 504, split, false) // duplicate across buckets
	ops("third-failure", "caller-id", otherKeyID, groupID, 503, early, false)
	usage("local:caller-id", keyID, groupID) // caller-controlled header alone is ambiguous
	usage("client:count-tokens", keyID, groupID)
	ops("count-tokens", "caller-id", keyID, groupID, 500, early, true)
	usage("client:other-group", keyID, groupID)
	ops("other-group", "caller-id", keyID, otherGroupID, 503, early, false)

	// Both identifiers belong to the WebSocket handshake. Individual turns can
	// share a nonempty header or have no request_id at all.
	_, err := tx.ExecContext(ctx, `
INSERT INTO ops_error_logs (user_id,api_key_id,account_id,group_id,created_at,client_request_id,request_id,
  platform,model,error_phase,error_type,status_code,stream,request_type)
SELECT $1,$2,$3,$4,$5,connection_id,request_id,'openai','ws-model','upstream','upstream_error',504,true,3
FROM (VALUES ('ws-null', NULL), ('ws-empty',''), ('ws-header','handshake-header')) ids(connection_id,request_id)
CROSS JOIN generate_series(1,2) AS turns`, userID, keyID, accountID, groupID, early)
	require.NoError(t, err)

	for _, window := range [][2]time.Time{{start, split}, {split, end}} {
		for _, query := range []string{channelMonitorV2UsageMetricsSQL, channelMonitorV2UserMetricsSQL} {
			_, err = tx.ExecContext(ctx, fmt.Sprintf(query, channelMonitorV2PlatformSQL, channelMonitorV2ModelSQL), window[0], window[1])
			require.NoError(t, err)
		}
		_, err := tx.ExecContext(ctx, channelMonitorV2ErrorAggregationSQL, window[0], window[1])
		require.NoError(t, err)
	}
	for _, table := range []string{"channel_monitor_v2_metrics_1m", "channel_monitor_v2_user_metrics_1m"} {
		var success, failures, tokens int64
		require.NoError(t, tx.QueryRowContext(ctx,
			"SELECT SUM(success_requests),SUM(error_requests),SUM(input_tokens) FROM "+table+" WHERE group_id=$1 AND model='partial-model'",
			groupID).Scan(&success, &failures, &tokens))
		assert.EqualValues(t, 5, success, table)
		assert.EqualValues(t, 3, failures, table)
		assert.EqualValues(t, 72, tokens, table)
		var wsFailures int64
		require.NoError(t, tx.QueryRowContext(ctx,
			"SELECT SUM(error_requests) FROM "+table+" WHERE group_id=$1 AND model='ws-model'", groupID).Scan(&wsFailures))
		assert.EqualValues(t, 6, wsFailures, table)
	}
}

func TestChannelMonitorV2MeteredSyncFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tx := testTx(t)
	userID, accountID, groupID, keyID := createMonitorUsageFixture(t, ctx, tx, "monitor-sync", service.PlatformGemini)
	var emptyGroupID int64
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO groups (name, platform) VALUES ('monitor-empty-candidates', 'gemini') RETURNING id").Scan(&emptyGroupID))

	start := time.Now().UTC().Truncate(time.Minute).Add(-3 * time.Minute)
	split := start.Add(time.Minute)
	end := split.Add(time.Minute)
	// Each row represents a separate pair of log records. Model is used only
	// to inspect each result after both production aggregation queries run.
	cases := []struct {
		model, usageID, opsClientID    string
		usageType, opsType, status     int
		usageStream, wsMode, opsStream bool
		success, failures              int
	}{
		{"empty-candidates", "client:empty", "empty", 1, 1, 502, false, false, false, 0, 1},
		{"legacy-sync", "client:legacy", "legacy", 0, 0, 502, false, false, false, 0, 1},
		{"recovered", "client:recovered", "recovered", 1, 1, 200, false, false, false, 1, 0},
		{"caller-id", "local:header", "header", 1, 1, 502, false, false, false, 1, 1},
		{"other-http-call", "client:other", "unrelated", 1, 1, 502, false, false, false, 1, 1},
		{"ws-turn", "client:ws", "ws", 3, 3, 502, true, true, true, 1, 1},
		{"legacy-ws-turn", "client:legacy-ws", "legacy-ws", 0, 3, 502, true, true, true, 1, 1},
		{"ws-error", "client:ws-error", "ws-error", 2, 3, 502, true, false, true, 1, 1},
		{"live-session", "client:live", "live", 5, 1, 502, false, false, false, 1, 1},
	}

	for _, tc := range cases {
		caseGroupID := groupID
		if tc.model == "empty-candidates" {
			caseGroupID = emptyGroupID
		}
		_, err := tx.ExecContext(ctx, `
INSERT INTO usage_logs (user_id,api_key_id,account_id,group_id,created_at,request_id,model,
  request_type,stream,openai_ws_mode,input_tokens,actual_cost,duration_ms)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,3,0,117)`,
			userID, keyID, accountID, caseGroupID, split, tc.usageID, tc.model, tc.usageType, tc.usageStream, tc.wsMode)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, `
INSERT INTO ops_error_logs (user_id,api_key_id,account_id,group_id,created_at,client_request_id,request_id,
  platform,model,error_phase,error_type,status_code,stream,request_type)
VALUES ($1,$2,$3,$4,$5,$6,'header','gemini',$7,'upstream','upstream_error',$8,$9,$10)`,
			userID, keyID, accountID, caseGroupID, split.Add(-time.Second), tc.opsClientID, tc.model, tc.status, tc.opsStream, tc.opsType)
		require.NoError(t, err)
	}

	for _, window := range [][2]time.Time{{start, split}, {split, end}} {
		for _, query := range []string{channelMonitorV2UsageMetricsSQL, channelMonitorV2UserMetricsSQL} {
			_, err := tx.ExecContext(ctx, fmt.Sprintf(query, channelMonitorV2PlatformSQL, channelMonitorV2ModelSQL), window[0], window[1])
			require.NoError(t, err)
		}
		_, err := tx.ExecContext(ctx, channelMonitorV2ErrorAggregationSQL, window[0], window[1])
		require.NoError(t, err)
	}
	for _, tc := range cases {
		t.Run(tc.model, func(t *testing.T) {
			for _, table := range []string{"channel_monitor_v2_metrics_1m", "channel_monitor_v2_user_metrics_1m"} {
				var successes, failures, tokens, duration, samples int64
				require.NoError(t, tx.QueryRowContext(ctx, `SELECT SUM(success_requests),SUM(error_requests),
SUM(input_tokens),SUM(duration_sum_ms),SUM(duration_count) FROM `+table+` WHERE group_id IN ($1,$2) AND model=$3`, groupID, emptyGroupID, tc.model).
					Scan(&successes, &failures, &tokens, &duration, &samples))
				assert.EqualValues(t, tc.success, successes, table)
				assert.EqualValues(t, tc.failures, failures, table)
				assert.EqualValues(t, 3, tokens, table)
				assert.EqualValues(t, 117, duration, table)
				assert.EqualValues(t, 1, samples, table)
			}
		})
	}

	// The empty-candidate request alone must show 0% availability and stay
	// below the two-request threshold for replacing the round's cache value.
	filter := service.ChannelMonitorV2Filter{
		Start: start, End: end, Bucket: time.Minute,
		RestrictGroups: true, AllowedGroupIDs: []int64{emptyGroupID},
	}
	card := &summaryGroup{buckets: make([]summaryEvidence, 2)}
	cfg := service.ChannelMonitorV2Config{Platforms: []service.ChannelMonitorV2PlatformConfig{{Platform: service.PlatformGemini, Enabled: true}}}
	repo := &channelMonitorV2Repository{snapshot: tx}
	require.NoError(t, repo.readSummaryReal(ctx, filter, filter, cfg, summaryGroups{emptyGroupID: card}))
	cacheTenths := 853
	card.total.input.CacheTenths = &cacheTenths
	metrics, _, _ := card.total.result(service.DefaultChannelMonitorV2HealthThresholds(), 2)
	require.NotNil(t, metrics.Availability)
	require.Zero(t, *metrics.Availability)
	require.NotNil(t, metrics.CacheRate)
	require.InDelta(t, 0.853, *metrics.CacheRate, 1e-10)
}

func TestChannelMonitorV2GroupSummaryLatestProbeAndMixedHistory(t *testing.T) {
	ctx := t.Context()
	tx := testTx(t)
	repo := &channelMonitorV2Repository{snapshot: tx}
	start := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	period := 5 * time.Minute
	var group int64
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO groups(name,platform) VALUES ('summary-current-probe','openai') RETURNING id").Scan(&group))
	cfg := service.ChannelMonitorV2Config{
		Enabled: true, Platforms: []service.ChannelMonitorV2PlatformConfig{{Platform: "openai", Enabled: true}},
		GroupIDs: []int64{group}, LowTrafficDisplay: &service.ChannelMonitorV2LowTrafficConfig{Enabled: true, MinimumRealRequests: 20, PublishedGroups: []service.ChannelMonitorV2PublishedGroup{{GroupID: group}}},
	}
	filter := service.ChannelMonitorV2Filter{Start: start, End: start.Add(2 * period), Bucket: period}
	_, err := tx.ExecContext(ctx, "INSERT INTO channel_monitor_v2_display_rounds(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model) VALUES ($1,$2,$3,1,20,5,853,400,'probe')", group, start, filter.End)
	require.NoError(t, err)
	add := func(ordinal int, began, finished time.Duration, status string) {
		t.Helper()
		var done any
		if finished != 0 {
			done = start.Add(finished)
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,planned_at,started_at,finished_at,status) VALUES ($1,$2,$3,$4,$4,$5,$6)", group, start, ordinal, start.Add(began), done, status)
		require.NoError(t, err)
	}
	read := func(at time.Duration) service.ChannelMonitorV2GroupSummary {
		t.Helper()
		var result service.ChannelMonitorV2GroupSummaries
		require.NoError(t, repo.populateGroupSummaries(ctx, filter, cfg, start.Add(at), &result))
		require.Len(t, result.Items, 1)
		return result.Items[0]
	}
	// The badge looks back from asOf independently of the displayed history.
	// This successful probe is just outside a narrow window's left edge.
	previousRound := start.Add(-period)
	previous := start.Add(-time.Minute)
	_, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_display_rounds(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
VALUES ($1,$2,$3,1,20,5,853,400,'probe')`, group, previousRound, start)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,planned_at,started_at,finished_at,status)
VALUES ($1,$2,1,$3,$3,$4,'success')`, group, previousRound, previous, previous.Add(time.Second))
	require.NoError(t, err)
	narrow := read(0)
	require.Equal(t, "healthy", narrow.Health)
	require.Nil(t, narrow.Metrics.Availability)
	require.Equal(t, "no-data", narrow.Buckets[0].Health)
	filter.Start = previousRound
	wide := read(0)
	require.Equal(t, narrow.Health, wide.Health)
	require.Equal(t, 1.0, *wide.Metrics.Availability)
	filter.Start = start
	require.Equal(t, "healthy", read(89*time.Minute).Health)
	require.Equal(t, "no-data", read(89*time.Minute+time.Microsecond).Health)
	// The earlier-starting failed request finishes last. Before it finishes,
	// only the newer-starting success belongs to the first bucket.
	add(1, time.Minute, 5*time.Minute+2*time.Second, "failure")
	// A manual attempt can share the auto ordinal; both results belong in the history.
	_, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_manual_probe_attempts
(group_id,round_start,ordinal,planned_at,started_at,finished_at,status,manual_actor,manual_key_hash,manual_config_version)
VALUES ($1,$2,1,$3,$3,$4,'success','admin:1',repeat('a',64),1)`,
		group, start, start.Add(3*time.Minute), start.Add(3*time.Minute+time.Second))
	require.NoError(t, err)
	add(3, 4*time.Minute, 0, "running")
	add(4, 4*time.Minute, 4*time.Minute+time.Second, "abandoned")
	before := read(5 * time.Minute)
	require.Equal(t, "healthy", before.Health)
	require.Equal(t, 1.0, *before.Metrics.Availability)
	card := read(5*time.Minute + 3*time.Second)
	require.Equal(t, "healthy", card.Health)
	require.Equal(t, .5, *card.Metrics.Availability)
	require.Equal(t, "warning", card.Buckets[0].Health)
	require.Equal(t, "no-data", card.Buckets[1].Health)
	// An attempt on the boundary is shown only in the second bucket.
	add(5, 5*time.Minute, 5*time.Minute+4*time.Second, "failure")
	card = read(6 * time.Minute)
	require.Equal(t, "critical", card.Health)
	require.Equal(t, "warning", card.Buckets[0].Health)
	require.Equal(t, "critical", card.Buckets[1].Health)
	require.Zero(t, *card.Metrics.Availability, "the second bucket contains only a failure")
	require.Equal(t, "critical", card.MetricHealth.Availability)
	// A later ordinal breaks an identical start time deterministically.
	add(6, 5*time.Minute, 5*time.Minute+5*time.Second, "success")
	card = read(6 * time.Minute)
	require.Equal(t, "healthy", card.Health)
	require.Equal(t, "warning", card.Buckets[1].Health)
	require.Equal(t, .5, *card.Metrics.Availability)
	// The current badge expires while the selected historical window remains intact.
	card = read(96 * time.Minute)
	require.Equal(t, "no-data", card.Health)
	require.Equal(t, "warning", card.Buckets[0].Health)
	require.Equal(t, .5, *card.Metrics.Availability)
	// Real requests retain the original health and scoring rules. The same
	// latest successful probe must not turn this group's real failures green.
	_, err = tx.ExecContext(ctx, `UPDATE channel_monitor_v2_watermarks SET usage_coverage_start=$1, error_coverage_start=$1, data_through=$2, last_successful_at=$2 WHERE id=1`, start, filter.End)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_metrics_1m(bucket_start, platform, group_id, model, error_requests) VALUES ($1, 'openai', $2, 'probe', 2)`, start, group)
	require.NoError(t, err)
	require.NoError(t, repo.recomputeFixedRollups(ctx, tx, start, filter.End))
	card = read(10 * time.Minute)
	require.Equal(t, "critical", card.Health)
	require.Equal(t, "critical", card.Buckets[0].Health)
	require.Equal(t, .5, *card.Metrics.Availability, "older failures affect health but not the latest bucket's availability")
	cfg.LowTrafficDisplay.MinimumRealRequests = 2
	cfg.HealthThresholds = service.DefaultChannelMonitorV2HealthThresholds()
	cfg.HealthThresholds.MinimumSample = 2
	card = read(10 * time.Minute)
	require.Equal(t, "critical", card.Health)
	require.Equal(t, card.Buckets[1].Availability, card.Metrics.Availability)
	require.Equal(t, .5, *card.Metrics.Availability)
	// Falling back to a reference speed must leave the outage visible.
	cfg.TPSReferenceRanges = service.ChannelMonitorV2TPSReferenceRanges{group: {Min: 88.8, Max: 88.8}}
	withReference := read(10 * time.Minute)
	require.Equal(t, new(88.8), withReference.Metrics.ReferenceTPS)
	withReference.Metrics.ReferenceTPS = nil
	require.Equal(t, card, withReference)
}

func TestChannelMonitorV2CardCacheUsesProbeBucketDrawWithoutRealTraffic(t *testing.T) {
	ctx := t.Context()
	tx := testTx(t)
	var group int64
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO groups(name,platform) VALUES('probe-only-card-cache','openai') RETURNING id").Scan(&group))
	start := time.Date(2031, 1, 3, 12, 0, 0, 0, time.UTC)
	period := 5 * time.Minute
	cfg := service.ChannelMonitorV2Config{
		Enabled: true, Platforms: []service.ChannelMonitorV2PlatformConfig{{Platform: "openai", Enabled: true}},
		GroupIDs: []int64{group}, LowTrafficDisplay: &service.ChannelMonitorV2LowTrafficConfig{
			Enabled: true, MinimumRealRequests: 20, PublishedGroups: []service.ChannelMonitorV2PublishedGroup{{
				GroupID: group, CacheMinTenths: 600, CacheMaxTenths: 900,
			}},
		},
	}
	for i, draw := range []int{650, 900, 713} {
		at := start.Add(time.Duration(i) * period)
		_, err := tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_display_rounds
(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
VALUES($1,$2,$3,1,20,1,$4,400,'test')`, group, at, at.Add(period), draw)
		require.NoError(t, err)
		if i < 2 {
			_, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_probe_attempts
(group_id,round_start,ordinal,planned_at,started_at,finished_at,status)
VALUES($1,$2,1,$2,$2,$3,'success')`, group, at, at.Add(time.Second))
			require.NoError(t, err)
		}
	}
	filter := service.ChannelMonitorV2Filter{Start: start, End: start.Add(3 * period), Bucket: period}
	repo := &channelMonitorV2Repository{snapshot: tx}
	var result service.ChannelMonitorV2GroupSummaries
	require.NoError(t, repo.populateGroupSummaries(ctx, filter, cfg, filter.End, &result))
	require.Len(t, result.Items, 1)
	card := result.Items[0]
	require.Len(t, card.Buckets, 3)
	require.Equal(t, "healthy", card.Buckets[1].Health)
	require.Equal(t, "no-data", card.Buckets[2].Health)
	require.NotNil(t, card.Metrics.Availability)
	require.Equal(t, 1.0, *card.Metrics.Availability)
	require.NotNil(t, card.Buckets[1].CacheRate)
	require.Equal(t, 0.9, *card.Buckets[1].CacheRate)
	require.NotNil(t, card.Metrics.CacheRate)
	require.Equal(t, *card.Buckets[1].CacheRate, *card.Metrics.CacheRate,
		"an empty later round must not replace the saved draw of the latest completed probe bucket")
}

func TestChannelMonitorV2HourlyProbeTotals(t *testing.T) {
	tx := testTx(t)
	ctx := t.Context()
	start := time.Date(2031, 1, 3, 12, 0, 0, 0, time.UTC)
	var group int64
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO groups(name,platform) VALUES('hourly-probe-totals','openai') RETURNING id").Scan(&group))
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := tx.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO channel_monitor_v2_display_rounds
	 (group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
	 VALUES ($1,$2,$2::timestamptz + interval '5 minutes',1,1,5,0,0,'test')`, group, start)
	exec(`INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,planned_at,started_at,finished_at,status)
	 VALUES ($1,$2,1,$2,$2,$2,'success'), ($1,$2,2,$2,$2,NULL,'running'), ($1,$2,3,$2,$2,$2,'abandoned')`, group, start)
	exec(`INSERT INTO channel_monitor_v2_manual_probe_attempts(group_id,round_start,ordinal,planned_at,started_at,finished_at,status,manual_actor,manual_key_hash,manual_config_version)
	 VALUES ($1,$2,1,$2,$2,$2::timestamptz + interval '1 minute','failure','admin','hourly-test',1)`, group, start)
	// Simulate an in-flight attempt crossing the hour, including correction of
	// the reserved start time when the worker publishes its terminal outcome.
	exec(`UPDATE channel_monitor_v2_probe_attempts SET started_at=$3,finished_at=$4,status='success'
	 WHERE group_id=$1 AND round_start=$2 AND ordinal=2`, group, start, start.Add(time.Hour), start.Add(time.Hour+time.Second))
	f := service.ChannelMonitorV2Filter{Start: start, End: start.Add(2 * time.Hour), Bucket: time.Hour}
	r := &channelMonitorV2Repository{snapshot: tx}
	check := func(asOf time.Time, want [2][2]int64) {
		t.Helper()
		g := &summaryGroup{buckets: make([]summaryEvidence, 2)}
		err := r.readSummaryProbes(ctx, f, asOf, []int64{group}, summaryGroups{group: g})
		require.NoError(t, err)
		for i, b := range g.buckets {
			require.Equal(t, want[i], [2]int64{b.input.ProbeSuccess, b.input.ProbeFailure})
		}
	}
	check(start, [2][2]int64{{1, 0}, {0, 0}})
	check(start.Add(time.Hour), [2][2]int64{{1, 1}, {0, 0}})
	check(start.Add(2*time.Hour), [2][2]int64{{1, 1}, {1, 0}})
	exec(`UPDATE channel_monitor_v2_probe_attempts SET started_at=$3,status='failure' WHERE group_id=$1 AND round_start=$2 AND ordinal=2`, group, start, start.Add(59*time.Minute))
	check(start.Add(2*time.Hour), [2][2]int64{{1, 2}, {0, 0}})
	exec("DELETE FROM channel_monitor_v2_display_rounds WHERE group_id=$1 AND round_start=$2", group, start)
	check(start.Add(2*time.Hour), [2][2]int64{})
	var remaining int
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT count(*) FROM channel_monitor_v2_probe_totals_1h WHERE group_id=$1", group).Scan(&remaining))
	require.Zero(t, remaining)
}

func TestChannelMonitorV2LegacyCooldownRefund(t *testing.T) {
	tx := testTx(t)
	ctx := t.Context()
	// The first two records straddle Shanghai midnight. The legacy refund must
	// ignore both a newer unbudgeted slot and old reservations known unsent.
	start := time.Date(2031, 1, 3, 16, 0, 0, 0, time.UTC)
	var group int64
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO groups(name,platform) VALUES('refund-cooldown','openai') RETURNING id").Scan(&group))
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := tx.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO channel_monitor_v2_display_rounds
	 (group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
	 VALUES ($1,$2,$2::timestamptz + interval '5 minutes',1,1,5,0,0,'test')`, group, start)
	exec(`INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,cadence_slot,planned_at,started_at,finished_at,status,reason)
	 VALUES ($1,$2,1,NULL,$2,$2::timestamptz - interval '1 second',$2,'success',''),
	        ($1,$2,2,NULL,$2,$2,$2,'failure',''),
	        ($1,$2,3,NULL,$2,$2::timestamptz + interval '1 second',$2,'abandoned','not_dispatched'),
	        ($1,$2,4,4,$2,$2::timestamptz + interval '2 seconds',$2,'success','')`, group, start)
	exec("INSERT INTO channel_monitor_v2_probe_budget_days(budget_date,used_attempts) VALUES('2031-01-04',3)")
	refund := func() sql.NullTime {
		t.Helper()
		var next sql.NullTime
		// Old binaries explicitly set the cooldown to their unfiltered maximum.
		require.NoError(t, tx.QueryRowContext(ctx, `UPDATE channel_monitor_v2_probe_budget_days
		 SET used_attempts=used_attempts-1,next_allowed_at=$1 WHERE budget_date='2031-01-04' RETURNING next_allowed_at`, start.Add(time.Hour)).Scan(&next))
		return next
	}
	next := refund()
	require.True(t, next.Valid && next.Time.Equal(start.Add(14*time.Minute+24*time.Second)))
	exec("DELETE FROM channel_monitor_v2_probe_attempts WHERE group_id=$1 AND ordinal=2", group)
	// Old manual refunds don't touch next_allowed_at.
	exec("UPDATE channel_monitor_v2_probe_budget_days SET used_attempts=used_attempts-1 WHERE budget_date='2031-01-04'")
	var still time.Time
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT next_allowed_at FROM channel_monitor_v2_probe_budget_days WHERE budget_date='2031-01-04'").Scan(&still))
	require.True(t, still.Equal(next.Time))
	require.False(t, refund().Valid)
}

func TestChannelMonitorV2ConcurrentProbeTotals(t *testing.T) {
	ctx := t.Context()
	var group int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES($1,'openai') RETURNING id`, fmt.Sprintf("concurrent-probe-totals-%d", time.Now().UnixNano())).Scan(&group))
	t.Cleanup(func() {
		_, err := integrationDB.Exec("DELETE FROM groups WHERE id=$1", group)
		require.NoError(t, err)
	})
	start := time.Date(2031, 1, 3, 12, 0, 0, 0, time.UTC)
	_, err := integrationDB.ExecContext(ctx, `INSERT INTO channel_monitor_v2_display_rounds
	 (group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
	 VALUES($1,$2,$2::timestamptz+interval '1 minute',1,1,24,0,0,'test')`, group, start)
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, `INSERT INTO channel_monitor_v2_probe_attempts(group_id,round_start,ordinal,cadence_slot,planned_at,started_at,status)
	 SELECT $1,$2,ordinal,ordinal,$2,$2,'running' FROM generate_series(1,24) AS ordinal`, group, start)
	require.NoError(t, err)
	// Independent terminal transactions for the same group/hour must merge.
	errs := make(chan error, 24)
	for i := 1; i <= 24; i++ {
		go func() {
			_, err := integrationDB.ExecContext(ctx, `UPDATE channel_monitor_v2_probe_attempts
			    SET status=CASE WHEN ordinal%2=0 THEN 'success' ELSE 'failure' END,finished_at=$2
			    WHERE group_id=$1 AND round_start=$2 AND ordinal=$3 AND status='running'`, group, start, i)
			errs <- err
		}()
	}
	for range 24 {
		assert.NoError(t, <-errs)
	}
	var successes, failures int64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT successes,failures FROM channel_monitor_v2_probe_totals_1h
	 WHERE group_id=$1 AND bucket_start=$2`, group, start).Scan(&successes, &failures))
	require.EqualValues(t, 12, successes)
	require.EqualValues(t, 12, failures)
}

func TestChannelMonitorV2CardAvailabilityUsesLatestMeasuredBucket(t *testing.T) {
	ctx, tx := t.Context(), testTx(t)
	repo := &channelMonitorV2Repository{snapshot: tx}
	var id int64
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO groups(name,platform) VALUES ('latest-availability','openai') RETURNING id").Scan(&id))
	start := time.Date(2031, 1, 5, 12, 0, 0, 0, time.UTC)
	filter := service.ChannelMonitorV2Filter{Start: start, End: start.Add(20 * time.Minute), Bucket: 5 * time.Minute}
	cfg := service.ChannelMonitorV2Config{
		Enabled: true, Platforms: []service.ChannelMonitorV2PlatformConfig{{Platform: "openai", Enabled: true}},
		LowTrafficDisplay: &service.ChannelMonitorV2LowTrafficConfig{Enabled: true, MinimumRealRequests: 1, PublishedGroups: []service.ChannelMonitorV2PublishedGroup{{GroupID: id}}},
		HealthThresholds:  service.DefaultChannelMonitorV2HealthThresholds(),
	}
	cfg.HealthThresholds.MinimumSample = 1
	cfg.HealthThresholds.WarningErrorRate = .05
	cfg.HealthThresholds.CriticalErrorRate = .2
	_, err := tx.ExecContext(ctx, `UPDATE channel_monitor_v2_watermarks
		SET usage_coverage_start=$1,error_coverage_start=$1,data_through=$2,last_successful_at=$2 WHERE id=1`, start, filter.End)
	require.NoError(t, err)
	read := func() service.ChannelMonitorV2GroupSummary {
		t.Helper()
		require.NoError(t, repo.recomputeFixedRollups(ctx, tx, start, filter.End))
		var result service.ChannelMonitorV2GroupSummaries
		require.NoError(t, repo.populateGroupSummaries(ctx, filter, cfg, filter.End, &result))
		require.Len(t, result.Items, 1)
		return result.Items[0]
	}
	empty := read()
	require.Nil(t, empty.Metrics.Availability)
	require.Equal(t, "no-data", empty.MetricHealth.Availability)

	_, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_metrics_1m
		(bucket_start,platform,group_id,model,success_requests,error_requests)
		VALUES ($1,'openai',$3,'model',33,67),($2,'openai',$3,'model',99,1)`, start, start.Add(5*time.Minute), id)
	require.NoError(t, err)
	recovered := read()
	require.Len(t, recovered.Buckets, 4)
	require.InDelta(t, .33, *recovered.Buckets[0].Availability, 1e-12)
	require.Nil(t, recovered.Buckets[2].Availability)
	require.Nil(t, recovered.Buckets[3].Availability)
	require.Equal(t, .99, *recovered.Metrics.Availability)
	require.Equal(t, "healthy", recovered.MetricHealth.Availability)

	_, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_metrics_1m
		(bucket_start,platform,group_id,model,error_requests) VALUES ($1,'openai',$2,'model',1)`, start.Add(10*time.Minute), id)
	require.NoError(t, err)
	failed := read()
	require.Zero(t, *failed.Metrics.Availability)
	require.Equal(t, "critical", failed.MetricHealth.Availability)
	require.Equal(t, recovered.Buckets[:2], failed.Buckets[:2])
}

func TestChannelMonitorV2CardCacheUsesLastRecordedBucket(t *testing.T) {
	ctx := t.Context()
	tx := testTx(t)
	repo := &channelMonitorV2Repository{snapshot: tx}
	start := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	filter := service.ChannelMonitorV2Filter{Start: start, End: start.Add(15 * time.Minute), Bucket: 5 * time.Minute}
	var id int64
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO groups(name,platform) VALUES ('latest-card-cache','openai') RETURNING id").Scan(&id))
	cfg := service.ChannelMonitorV2Config{
		Enabled: true, Platforms: []service.ChannelMonitorV2PlatformConfig{{Platform: "openai", Enabled: true}},
		LowTrafficDisplay: &service.ChannelMonitorV2LowTrafficConfig{Enabled: true, MinimumRealRequests: 1, PublishedGroups: []service.ChannelMonitorV2PublishedGroup{{GroupID: id}}},
		HealthThresholds:  service.DefaultChannelMonitorV2HealthThresholds(),
	}
	cfg.HealthThresholds.MinimumSample = 1
	cfg.HealthThresholds.WarningCacheRate = .8
	cfg.HealthThresholds.CriticalCacheRate = .5
	_, err := tx.ExecContext(ctx, `UPDATE channel_monitor_v2_watermarks
		SET usage_coverage_start=$1,error_coverage_start=$1,data_through=$2,last_successful_at=$2 WHERE id=1`, start, filter.End)
	require.NoError(t, err)
	// The full window contains 100 cached and 2,000 total input tokens (5%).
	// The later recorded bucket alone contains 90 cached out of 100 (90%).
	_, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_metrics_1m
		(bucket_start,platform,group_id,model,success_requests,input_tokens,cache_read_tokens)
		VALUES ($1,'openai',$3,'model',9,1890,10),($2,'openai',$3,'model',1,10,90)`, start, start.Add(6*time.Minute), id)
	require.NoError(t, err)
	read := func() service.ChannelMonitorV2GroupSummary {
		t.Helper()
		require.NoError(t, repo.recomputeFixedRollups(ctx, tx, start, filter.End))
		var result service.ChannelMonitorV2GroupSummaries
		require.NoError(t, repo.populateGroupSummaries(ctx, filter, cfg, filter.End, &result))
		require.Len(t, result.Items, 1)
		return result.Items[0]
	}
	card := read()
	require.Len(t, card.Buckets, 3)
	require.Equal(t, "no-data", card.Buckets[2].Health)
	require.Equal(t, .9, *card.Buckets[1].CacheRate)
	require.Equal(t, card.Buckets[1].CacheRate, card.Metrics.CacheRate)
	require.Equal(t, "healthy", card.MetricHealth.Cache)
	require.Equal(t, 1.0, *card.Metrics.Availability)

	// A real request with zero cached input is a measured zero. A recorded
	// error without input tokens has no rate; neither inherits an older value.
	_, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_metrics_1m
		(bucket_start,platform,group_id,model,success_requests,input_tokens)
		VALUES ($1,'openai',$2,'model',1,100)`, start.Add(11*time.Minute), id)
	require.NoError(t, err)
	card = read()
	require.Equal(t, 0.0, *card.Buckets[2].CacheRate)
	require.Equal(t, card.Buckets[2].CacheRate, card.Metrics.CacheRate)
	require.Equal(t, "critical", card.MetricHealth.Cache)

	_, err = tx.ExecContext(ctx, `UPDATE channel_monitor_v2_metrics_1m
		SET success_requests=0,error_requests=1,input_tokens=0 WHERE group_id=$1 AND bucket_start=$2`, id, start.Add(11*time.Minute))
	require.NoError(t, err)
	card = read()
	require.Nil(t, card.Buckets[2].CacheRate)
	require.Nil(t, card.Metrics.CacheRate)
	require.Equal(t, "no-data", card.MetricHealth.Cache)
}
