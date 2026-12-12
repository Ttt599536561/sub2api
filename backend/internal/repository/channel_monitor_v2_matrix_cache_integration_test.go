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

func TestChannelMonitorV2OrdinaryMatrixCacheRateAvailability(t *testing.T) {
	ctx := t.Context()
	tx := testTx(t)
	userID, accountID, groupID, keyID := createMonitorUsageFixture(t, ctx, tx, "ordinary-cache", service.PlatformOpenAI)
	start := time.Date(2031, 1, 4, 12, 0, 0, 0, time.UTC)
	period := 5 * time.Minute

	// Each terminal error gets its own bucket after an earlier 90% observation.
	errors := []struct {
		category string
		status   int
		message  string
	}{
		{"upstream_5xx", 502, "bad gateway"},
		{"authentication", 401, "unauthorized"},
		{"upstream_forbidden", 403, "forbidden"},
		{"not_found", 404, "not found"},
		{"context_limit", 400, "context length exceeded"},
		{"invalid_request", 400, "invalid request"},
		{"model_unsupported", 400, "unsupported model"},
		{"content_policy", 200, "content policy"},
		{"group_access", 403, "group not allowed"},
		{"quota_or_balance", 402, "insufficient balance"},
		{"account_pool_unavailable", 503, "no available accounts"},
		{"rate_or_capacity", 429, "rate limit"},
		{"timeout", 408, "timeout"},
		{"timeout", 504, "deadline exceeded"},
		{"transport_or_stream", 502, "unexpected eof"},
		{"client_cancelled", 499, "client cancelled"},
		{"internal", 500, "internal error"},
		{"other", 409, "conflict"},
	}
	addError := func(slot, status int, errorType, message string, countTokens bool) {
		t.Helper()
		at := start.Add(time.Duration(slot) * period)
		var upstreamStatus any
		if message == "bad gateway" {
			upstreamStatus = status
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO ops_error_logs
			(user_id,api_key_id,account_id,group_id,created_at,client_request_id,platform,model,error_phase,error_type,error_message,status_code,upstream_status_code,is_count_tokens)
			VALUES ($1,$2,$3,$4,$5,$6,'openai','cache-model','upstream',$7,$8,$9,$10,$11)`,
			userID, keyID, accountID, groupID, at, fmt.Sprintf("error-%d", slot), errorType, message, status,
			upstreamStatus, countTokens)
		require.NoError(t, err)
	}
	addUsage := func(slot int, requestID string, kind service.RequestType, input, output, cached int) {
		t.Helper()
		at := start.Add(time.Duration(slot) * period)
		_, err := tx.ExecContext(ctx, `INSERT INTO usage_logs
			(user_id,api_key_id,account_id,group_id,created_at,request_id,model,request_type,input_tokens,output_tokens,cache_read_tokens,actual_cost,rate_multiplier)
			VALUES($1,$2,$3,$4,$5,$6,'cache-model',$7,$8,$9,$10,0,0)`,
			userID, keyID, accountID, groupID, at, requestID, kind, input, output, cached)
		require.NoError(t, err)
	}

	addUsage(0, "previous", service.RequestTypeSync, 10, 5, 90)
	for i, tc := range errors {
		errorType := "upstream_error"
		if tc.category == "content_policy" {
			errorType = "cyber_policy"
		}
		addError(i+1, tc.status, errorType, tc.message, false)
	}
	zeroHit := len(errors) + 1
	mixed := zeroHit + 1
	meteredFailure := mixed + 1
	outputOnly := meteredFailure + 1
	addUsage(zeroHit, "zero-hit", service.RequestTypeSync, 100, 2, 0)
	addUsage(mixed, "mixed-success", service.RequestTypeSync, 30, 2, 30)
	addError(mixed, 503, "upstream_error", "unavailable", false)
	addUsage(meteredFailure, fmt.Sprintf("client:error-%d", meteredFailure), service.RequestTypeSync, 100, 2, 0)
	addError(meteredFailure, 504, "upstream_error", "deadline exceeded", false)
	addUsage(outputOnly, "output-only", service.RequestTypeSync, 0, 25, 0)
	// Type 4 is an upstream policy rejection. Free billing can still have measured input.
	freePolicy := []struct {
		name          string
		input, cached int
		available     bool
		rate          float64
	}{
		{"zero_hit", 100, 0, true, 0},
		{"half_cached", 25, 25, true, .5},
		{"no_input", 0, 0, false, 0},
	}
	for i, tc := range freePolicy {
		slot := outputOnly + i + 1
		addUsage(slot, fmt.Sprintf("client:error-%d", slot), service.RequestTypeCyberBlocked, tc.input, 0, tc.cached)
		addError(slot, 200, "cyber_policy", "content policy", false)
	}
	// A metered policy rejection without a terminal record has tokens but
	// no availability denominator. Zero counted errors alone cannot tell.
	lastRecorded := outputOnly + len(freePolicy) + 1
	addUsage(lastRecorded, "tokens-only", service.RequestTypeCyberBlocked, 10, 0, 90)
	// A recovered upstream attempt and a count-tokens call do not create a record.
	addError(lastRecorded+1, 200, "upstream_error", "recovered", false)
	addError(lastRecorded+2, 502, "upstream_error", "bad gateway", true)
	// A duration-only usage placeholder has neither a terminal result nor metered usage.
	placeholder := start.Add(time.Duration(lastRecorded+3) * period)
	_, err := tx.ExecContext(ctx, `INSERT INTO usage_logs
		(user_id,api_key_id,account_id,group_id,created_at,request_id,model,request_type,duration_ms)
		VALUES ($1,$2,$3,$4,$5,'placeholder','cache-model',1,1000)`, userID, keyID, accountID, groupID, placeholder)
	require.NoError(t, err)
	end := placeholder.Add(period)
	_, err = tx.ExecContext(ctx, fmt.Sprintf(channelMonitorV2UsageMetricsSQL, channelMonitorV2PlatformSQL, channelMonitorV2ModelSQL), start, end)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, channelMonitorV2ErrorAggregationSQL, start, end)
	require.NoError(t, err)
	repo := &channelMonitorV2Repository{snapshot: tx}
	require.NoError(t, repo.recomputeFixedRollups(ctx, tx, start, end))
	_, err = tx.ExecContext(ctx, `UPDATE channel_monitor_v2_watermarks SET usage_coverage_start=$1, error_coverage_start=$1, data_through=$2, last_successful_at=$2 WHERE id=1`, start, end)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `UPDATE channel_monitor_v2_config SET enabled=true, platforms='[{"platform":"openai","enabled":true}]', group_ids=ARRAY[$1::bigint], ignored_error_categories=ARRAY['content_policy'] WHERE id=1`, groupID)
	require.NoError(t, err)
	filter := service.ChannelMonitorV2Filter{Start: start, End: end, Bucket: period, RestrictGroups: true, AllowedGroupIDs: []int64{groupID}}
	matrix, err := service.NewChannelMonitorV2Service(repo).Matrix(ctx, filter, service.ChannelMonitorV2GroupByPlatformGroup, false)
	require.NoError(t, err)
	require.Len(t, matrix.Items, 1)
	buckets := matrix.Items[0].Buckets
	require.Len(t, buckets, lastRecorded+1)
	assertBucket := func(t *testing.T, slot int, available bool, rate, errorRate float64) {
		t.Helper()
		bucket := buckets[slot]
		require.Equal(t, start.Add(time.Duration(slot)*period), bucket.BucketStart.UTC())
		require.Equal(t, errorRate, bucket.Metrics.ErrorRate)
		require.Zero(t, bucket.Metrics.RequestCount)
		require.Equal(t, slot != lastRecorded, bucket.Metrics.ErrorRateAvailable)
		require.Zero(t, bucket.Metrics.CacheRateDenominator, "public matrix must redact exact token counts")
		require.Zero(t, bucket.Metrics.CacheRateNumerator)
		encoded, err := json.Marshal(bucket.Metrics)
		require.NoError(t, err)
		var public struct {
			Available *bool   `json:"cache_rate_available"`
			Rate      float64 `json:"cache_rate"`
		}
		require.NoError(t, json.Unmarshal(encoded, &public))
		require.NotNil(t, public.Available)
		require.Equal(t, available, *public.Available)
		require.Equal(t, rate, public.Rate)
	}
	for i, tc := range errors {
		t.Run(fmt.Sprintf("%s_%d", tc.category, tc.status), func(t *testing.T) {
			var category string
			require.NoError(t, tx.QueryRowContext(ctx, `SELECT error_category FROM channel_monitor_v2_error_metrics_1m
				WHERE group_id=$1 AND bucket_start=$2`, groupID, start.Add(time.Duration(i+1)*period)).Scan(&category))
			require.Equal(t, tc.category, category)
			errorRate := 1.0
			if tc.category == "content_policy" {
				errorRate = 0
			} // explicitly ignored in this configuration
			assertBucket(t, i+1, false, 0, errorRate)
		})
	}
	assertBucket(t, 0, true, .9, 0)
	assertBucket(t, zeroHit, true, 0, 0)
	assertBucket(t, mixed, true, .5, .5)
	assertBucket(t, meteredFailure, true, 0, 1)
	assertBucket(t, outputOnly, false, 0, 0)
	assertBucket(t, lastRecorded, true, .9, 0)
	for i, tc := range freePolicy {
		t.Run("free_policy_"+tc.name, func(t *testing.T) {
			slot := outputOnly + i + 1
			var successes, failures int64
			require.NoError(t, tx.QueryRowContext(ctx, `SELECT success_requests, error_requests FROM channel_monitor_v2_metrics_1m
				WHERE group_id=$1 AND bucket_start=$2`, groupID, start.Add(time.Duration(slot)*period)).Scan(&successes, &failures))
			require.Zero(t, successes)
			require.EqualValues(t, 1, failures)
			assertBucket(t, slot, tc.available, tc.rate, 0) // content_policy excluded from the displayed error rate
		})
	}
}

func TestChannelMonitorV2CacheCreationBreakdownAcrossCards(t *testing.T) {
	ctx := t.Context()
	tx := testTx(t)
	user, account, group, key := createMonitorUsageFixture(t, ctx, tx, "card-cache-breakdown", service.PlatformOpenAI)
	start := time.Date(2031, 1, 5, 12, 0, 0, 0, time.UTC)
	period := 5 * time.Minute
	end := start.Add(3 * period)
	// Detail-only totals, an authoritative aggregate, and a write-only historical row.
	for i, tc := range []struct{ read, aggregate int }{{250, 0}, {100, 100}, {0, 0}} {
		_, err := tx.ExecContext(ctx, `INSERT INTO usage_logs (user_id,api_key_id,account_id,group_id,created_at,model,cache_read_tokens,cache_creation_tokens,cache_creation_5m_tokens,cache_creation_1h_tokens)
			VALUES ($1,$2,$3,$4,$5,'model',$6,$7,50,200)`, user, key, account, group, start.Add(time.Duration(i)*period), tc.read, tc.aggregate)
		require.NoError(t, err)
	}
	for _, query := range []string{channelMonitorV2UsageMetricsSQL, channelMonitorV2UserMetricsSQL} {
		_, err := tx.ExecContext(ctx, fmt.Sprintf(query, channelMonitorV2PlatformSQL, channelMonitorV2ModelSQL), start, end)
		require.NoError(t, err)
	}
	repo := &channelMonitorV2Repository{snapshot: tx}
	require.NoError(t, repo.recomputeFixedRollups(ctx, tx, start, end))
	_, err := tx.ExecContext(ctx, `UPDATE channel_monitor_v2_watermarks SET usage_coverage_start=$1,error_coverage_start=$1,data_through=$2,last_successful_at=$2 WHERE id=1`, start, end)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `UPDATE channel_monitor_v2_config SET enabled=true,platforms='[{"platform":"openai","enabled":true}]',group_ids=ARRAY[$1::bigint] WHERE id=1`, group)
	require.NoError(t, err)
	filter := service.ChannelMonitorV2Filter{Start: start, End: end, Bucket: period, RestrictGroups: true, AllowedGroupIDs: []int64{group}}
	matrix, err := service.NewChannelMonitorV2Service(repo).Matrix(ctx, filter, service.ChannelMonitorV2GroupByPlatformGroup, false)
	require.NoError(t, err)
	require.Len(t, matrix.Items, 1)
	require.Len(t, matrix.Items[0].Buckets, 3)
	cfg, err := repo.GetConfig(ctx)
	require.NoError(t, err)
	summary := &summaryGroup{buckets: make([]summaryEvidence, 3)}
	require.NoError(t, repo.readSummaryReal(ctx, filter, filter, *cfg, summaryGroups{group: summary}))
	accounts := newUsageLogRepositoryWithSQL(nil, tx)
	for i, want := range []float64{0.5, 0.5, 0} {
		at := start.Add(time.Duration(i) * period)
		rows, err := accounts.GetAccountCacheRates(ctx, []int64{account}, at, at.Add(period))
		require.NoError(t, err)
		require.Equal(t, want, *rows[account].CacheRate)
		require.True(t, matrix.Items[0].Buckets[i].Metrics.CacheRateAvailable)
		require.Equal(t, want, matrix.Items[0].Buckets[i].Metrics.CacheRate)
		metrics, _, _ := summary.buckets[i].result(service.DefaultChannelMonitorV2HealthThresholds(), 1)
		require.NotNil(t, metrics.CacheRate)
		require.Equal(t, want, *metrics.CacheRate)
		var written int
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT cache_creation_tokens FROM channel_monitor_v2_user_metrics_1m WHERE group_id=$1 AND user_id=$2 AND bucket_start=$3`, group, user, at).Scan(&written))
		require.Equal(t, []int{250, 100, 250}[i], written)
	}
}
