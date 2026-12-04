//go:build integration

package repository

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAccountCacheRatesBatch(t *testing.T) {
	ctx := t.Context()
	tx := testTx(t)
	user, account, group, key := createMonitorUsageFixture(t, ctx, tx, "account-cache-rate", service.PlatformOpenAI)
	repo := newUsageLogRepositoryWithSQL(nil, tx)

	end := time.Date(2030, 1, 1, 18, 47, 0, 0, time.UTC)
	start := end.Add(-24 * time.Hour)
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := tx.ExecContext(ctx, q, args...)
		require.NoError(t, err)
	}
	newAccount := func(name, platform, kind string) int64 {
		t.Helper()
		var id int64
		require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO accounts (name, platform, type) VALUES ($1,$2,$3) RETURNING id", name, platform, kind).Scan(&id))
		return id
	}
	zero := newAccount("cache-write-only", "openai", "oauth")
	inactive := newAccount("only-test-traffic", "openai", "oauth")
	failed := newAccount("failed-with-usage", "openai", "oauth")
	ungrouped := newAccount("ungrouped", "openai", "oauth")
	otherPlatform := newAccount("different-platform", "gemini", "oauth")
	otherKind := newAccount("different-type", "openai", "apikey")
	for _, id := range []int64{account, zero, inactive, failed, otherPlatform, otherKind} {
		exec("INSERT INTO account_groups (account_id,group_id) VALUES ($1,$2)", id, group)
	}
	usage := func(id int64, at time.Time, requestID string, kind service.RequestType, input, read, write, output int) {
		t.Helper()
		exec(`INSERT INTO usage_logs (user_id,api_key_id,account_id,group_id,created_at,request_id,model,request_type,input_tokens,cache_read_tokens,cache_creation_tokens,output_tokens,actual_cost)
			VALUES ($1,$2,$3,$4,$5,$6,'model',$7,$8,$9,$10,$11,0)`, user, key, id, group, at, requestID, kind, input, read, write, output)
	}
	usage(account, start, "left-boundary", service.RequestTypeSync, 10, 90, 0, 1000)
	usage(account, end.Add(-time.Microsecond), "last", service.RequestTypeStream, 900, 0, 0, 2000)
	usage(account, start.Add(-time.Microsecond), "too-old", service.RequestTypeSync, 0, 500, 0, 0)
	usage(account, end, "exclusive-end", service.RequestTypeSync, 0, 500, 0, 0)
	usage(zero, start, "write-only", service.RequestTypeSync, 0, 0, 100, 600)
	usage(inactive, start, "placeholder", service.RequestTypeSync, 0, 0, 0, 0)
	usage(inactive, start, "output-only", service.RequestTypeSync, 0, 0, 0, 500)
	usage(failed, start, "client:failed-stream", service.RequestTypeStream, 25, 25, 0, 0)
	terminalError := func(id int64, correlation string, status int, stream bool) {
		t.Helper()
		exec(`INSERT INTO ops_error_logs (user_id,api_key_id,account_id,group_id,created_at,client_request_id,platform,model,error_phase,error_type,status_code,stream)
			VALUES ($1,$2,$3,$4,$5,$6,'openai','model','upstream','upstream_error',$7,$8)`, user, key, id, group, start, correlation, status, stream)
	}
	terminalError(zero, "write-followed-by-error", 502, false)
	terminalError(inactive, "error-without-usage", 502, false)
	terminalError(failed, "failed-stream", 504, true)
	// Group monitor probes and scheduled admin tests have their own storage.
	exec(`INSERT INTO channel_monitor_v2_display_rounds
		(group_id,round_start,round_end,config_version,minimum_real_requests,probes_per_round,cache_tenths,ttft_ms,probe_model)
		VALUES ($1,$2,$3,1,20,1,900,100,'model')`, group, start, start.Add(time.Minute))
	exec(`INSERT INTO channel_monitor_v2_probe_attempts (group_id,round_start,ordinal,planned_at,started_at,finished_at,status,account_id)
		VALUES ($1,$2,1,$2,$2,$3,'success',$4)`, group, start, start.Add(time.Second), inactive)
	exec(`WITH plan AS (INSERT INTO scheduled_test_plans(account_id) VALUES ($1) RETURNING id)
		INSERT INTO scheduled_test_results(plan_id,status,started_at,finished_at) SELECT id,'success',$2,$3 FROM plan`, inactive, start, start.Add(time.Second))

	result, err := repo.GetAccountCacheRates(ctx, []int64{account, zero, inactive, failed, account, ungrouped}, start, end)
	require.NoError(t, err)
	require.Len(t, result, 5)
	require.Zero(t, result[ungrouped].SampleCount)
	require.Nil(t, result[ungrouped].CacheRate)
	require.EqualValues(t, 2, result[account].SampleCount)
	require.Equal(t, .09, *result[account].CacheRate)
	require.EqualValues(t, 1, result[zero].SampleCount)
	require.Equal(t, 0.0, *result[zero].CacheRate)
	require.Zero(t, result[inactive].SampleCount)
	require.Nil(t, result[inactive].CacheRate)
	require.EqualValues(t, 1, result[failed].SampleCount)
	require.Equal(t, .5, *result[failed].CacheRate)

	restricted := adminaccess.WithPrincipal(ctx, &adminaccess.Principal{Policy: adminaccess.Policy{Rules: []adminaccess.Rule{{
		Permissions: []string{"accounts.stats.read"}, GroupIDs: []int64{group}, Platforms: []string{"openai"}, AccountTypes: []string{"oauth"},
	}}}})
	permitted, err := repo.GetAccountCacheRates(restricted, []int64{account, failed}, start, end)
	require.NoError(t, err)
	require.Equal(t, result[account], permitted[account])
	for _, id := range []int64{ungrouped, otherPlatform, otherKind, 9223372036854775807} {
		result, err := repo.GetAccountCacheRates(restricted, []int64{account, id}, start, end)
		require.ErrorIs(t, err, infraerrors.NotFound("SCOPED_ACCOUNT_NOT_FOUND", "账户不存在"))
		require.Empty(t, result)
	}
	noRules := adminaccess.WithPrincipal(ctx, &adminaccess.Principal{})
	result, err = repo.GetAccountCacheRates(noRules, []int64{account}, start, end)
	require.ErrorIs(t, err, infraerrors.NotFound("SCOPED_ACCOUNT_NOT_FOUND", "账户不存在"))
	require.Empty(t, result)
}

func TestAccountCacheRatesCacheCreationBreakdown(t *testing.T) {
	ctx := t.Context()
	tx := testTx(t)
	user, account, group, key := createMonitorUsageFixture(t, ctx, tx, "account-cache-ttl", service.PlatformAntigravity)
	repo := newUsageLogRepositoryWithSQL(nil, tx)
	start := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, tc := range []struct {
		name                                                string
		read, aggregate, short5m, long1h, short30m, long12h int64
		want                                                float64
	}{
		{name: "historical write only", short5m: 50, long1h: 200, want: 0},
		{name: "historical write and read", read: 250, short5m: 50, long1h: 200, want: .5},
		{name: "aggregate takes precedence over mismatched details", read: 100, aggregate: 100, short5m: 50, long1h: 200, want: .5},
		{name: "OpenAI TTL details already included in aggregate", read: 250, aggregate: 250, short30m: 50, long12h: 200, want: .5},
		{name: "detail sum exceeds int32", read: 1500000000, short5m: 1500000000, long1h: 1500000000, want: 1.0 / 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := start.Add(time.Duration(i) * time.Hour)
			_, err := tx.ExecContext(ctx, `INSERT INTO usage_logs (user_id,api_key_id,account_id,group_id,created_at,model,
				cache_read_tokens,cache_creation_tokens,cache_creation_5m_tokens,cache_creation_1h_tokens,cache_creation_30m_tokens,cache_creation_12h_tokens)
				VALUES ($1,$2,$3,$4,$5,'model',$6,$7,$8,$9,$10,$11)`, user, key, account, group, at,
				tc.read, tc.aggregate, tc.short5m, tc.long1h, tc.short30m, tc.long12h)
			require.NoError(t, err)
			rows, err := repo.GetAccountCacheRates(ctx, []int64{account}, at, at.Add(time.Hour))
			require.NoError(t, err)
			metric := rows[account]
			require.EqualValues(t, 1, metric.SampleCount)
			require.NotNil(t, metric.CacheRate)
			require.InDelta(t, tc.want, *metric.CacheRate, 1e-12)
		})
	}
}
