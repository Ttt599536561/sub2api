//go:build integration

package repository

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUsageLog_UpstreamModelMismatchFilterAndPartialIndex(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	client := tx.Client()
	repo := newUsageLogRepositoryWithSQL(client, tx)

	user := mustCreateUser(t, client, &service.User{Email: "model-audit@test.com"})
	apiKey := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: "sk-model-audit", Name: "model-audit"})
	account := mustCreateAccount(t, client, &service.Account{Name: "model-audit-account"})
	now := time.Now().UTC()
	responseModel := "gpt-5.4"
	for _, mismatch := range []bool{true, false} {
		mismatchValue := mismatch
		_, err := repo.Create(ctx, &service.UsageLog{
			UserID: user.ID, APIKeyID: apiKey.ID, AccountID: account.ID,
			Model: "gpt-5.5", InputTokens: 1, OutputTokens: 1,
			UpstreamResponseModel: &responseModel, UpstreamModelMismatch: &mismatchValue,
			CreatedAt: now,
		})
		require.NoError(t, err)
	}

	start := now.Add(-time.Hour)
	end := now.Add(time.Hour)
	trueValue := true
	stats, err := repo.GetStatsWithFilters(ctx, usagestats.UsageLogFilters{
		UserID: user.ID, StartTime: &start, EndTime: &end, UpstreamModelMismatch: &trueValue,
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), stats.TotalRequests)
	require.Equal(t, []usagestats.EndpointStat{{
		Endpoint: "unknown", Requests: 1, TotalTokens: 2,
	}}, stats.Endpoints)
	require.Equal(t, []usagestats.EndpointStat{{
		Endpoint: "unknown", Requests: 1, TotalTokens: 2,
	}}, stats.UpstreamEndpoints)
	require.Equal(t, []usagestats.EndpointStat{{
		Endpoint: "unknown -> unknown", Requests: 1, TotalTokens: 2,
	}}, stats.EndpointPaths)

	trend, err := repo.GetUsageTrendWithUsageFilters(ctx, start, end, "hour", usagestats.UsageLogFilters{
		UserID: user.ID, UpstreamModelMismatch: &trueValue,
	})
	require.NoError(t, err)
	require.Len(t, trend, 1)
	require.Equal(t, int64(1), trend[0].Requests)

	_, err = tx.ExecContext(ctx, "SET LOCAL enable_seqscan = off")
	require.NoError(t, err)
	assertPlanUsesIndex := func(query, indexName string, args ...any) {
		rows, queryErr := tx.QueryContext(ctx, query, args...)
		require.NoError(t, queryErr)
		var planLines []string
		for rows.Next() {
			var line string
			require.NoError(t, rows.Scan(&line))
			planLines = append(planLines, line)
		}
		require.NoError(t, rows.Err())
		require.NoError(t, rows.Close())
		require.Contains(t, strings.Join(planLines, "\n"), indexName)
	}
	assertPlanUsesIndex(`
EXPLAIN (COSTS OFF)
SELECT id
FROM usage_logs
WHERE upstream_model_mismatch IS TRUE
ORDER BY created_at DESC, id DESC
LIMIT 100
`, usageLogsUpstreamModelMismatchIndex)
	assertPlanUsesIndex(`
EXPLAIN (COSTS OFF)
SELECT id
FROM usage_logs
WHERE COALESCE(NULLIF(TRIM(requested_model), ''), model) = $1
  AND created_at >= $2 AND created_at < $3
ORDER BY created_at DESC, id DESC
LIMIT 100
`, usageLogsEffectiveRequestedModelIndex, "gpt-5.5", start, end)
	assertPlanUsesIndex(`
EXPLAIN (COSTS OFF)
SELECT id
FROM usage_logs
WHERE COALESCE(NULLIF(TRIM(upstream_model), ''), model) = $1
  AND created_at >= $2 AND created_at < $3
ORDER BY created_at DESC, id DESC
LIMIT 100
`, usageLogsEffectiveUpstreamModelIndex, "gpt-5.5", start, end)
}

func TestUsageLog_GetStatsWithFilters_CacheRateLegacyAndCurrent(t *testing.T) {
	ctx := t.Context()
	tx := testTx(t)
	user, account, group, key := createMonitorUsageFixture(t, ctx, tx, "usage-cache-rate", service.PlatformOpenAI)
	repo := newUsageLogRepositoryWithSQL(nil, tx)
	start := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	// The first record has only legacy TTL counts. The second stores the
	// same counts in the total and detail columns. Output cannot affect hits.
	_, err := tx.ExecContext(ctx, `INSERT INTO usage_logs
		(user_id,api_key_id,account_id,group_id,created_at,model,input_tokens,cache_creation_tokens,cache_read_tokens,
		 cache_creation_5m_tokens,cache_creation_1h_tokens,output_tokens,total_cost,actual_cost)
		VALUES ($1,$2,$3,$4,$5,'model',50,0,100,20,30,0,1.5,1),
		       ($1,$2,$3,$4,$5,'model',50,50,100,20,30,10000,2.5,2),
		       ($1,$2,$3,$4,$6,'model',20,0,900,0,0,0,9,9)`, user, key, account, group, start, end)
	require.NoError(t, err)
	filters := usagestats.UsageLogFilters{UserID: user, APIKeyID: key, GroupID: group, StartTime: &start, EndTime: &end}
	stats, err := repo.GetStatsWithFilters(ctx, filters)
	require.NoError(t, err)
	require.EqualValues(t, 2, stats.TotalRequests)
	require.EqualValues(t, 100, stats.TotalInputTokens)
	require.EqualValues(t, 200, stats.TotalCacheReadTokens)
	require.EqualValues(t, 50, stats.TotalCacheCreationTokens)
	require.EqualValues(t, 250, stats.TotalCacheTokens)
	require.EqualValues(t, 10350, stats.TotalTokens)
	require.Equal(t, 4., stats.TotalCost)
	require.Equal(t, 3., stats.TotalActualCost)
	require.Len(t, stats.Endpoints, 1)
	require.Equal(t, stats.TotalTokens, stats.Endpoints[0].TotalTokens)
	denominator := func(stats *usagestats.UsageStats) int64 {
		t.Helper()
		payload, err := json.Marshal(stats)
		require.NoError(t, err)
		var result struct {
			Input *int64 `json:"total_cache_rate_input_tokens"`
		}
		require.NoError(t, json.Unmarshal(payload, &result))
		require.NotNil(t, result.Input, "filtered stats must include the cache read denominator")
		return *result.Input
	}
	input := denominator(stats)
	require.EqualValues(t, 400, input)
	admin, err := repo.GetAccountCacheRates(ctx, []int64{account}, start, end)
	require.NoError(t, err)
	require.NotNil(t, admin[account].CacheRate)
	require.Equal(t, *admin[account].CacheRate, float64(stats.TotalCacheReadTokens)/float64(input))

	filters.Model = "outside-filter"
	empty, err := repo.GetStatsWithFilters(ctx, filters)
	require.NoError(t, err)
	require.Zero(t, denominator(empty))
}

func TestUsageLog_GetStatsWithFilters_InvalidCacheRateCounters(t *testing.T) {
	ctx := t.Context()
	tx := testTx(t)
	user, account, group, key := createMonitorUsageFixture(t, ctx, tx, "usage-invalid-rate", service.PlatformOpenAI)
	repo := newUsageLogRepositoryWithSQL(nil, tx)
	_, err := tx.ExecContext(ctx, `INSERT INTO usage_logs
		(user_id,api_key_id,account_id,group_id,created_at,model,input_tokens,cache_creation_tokens,cache_read_tokens)
		VALUES ($1,$2,$3,$4,now(),'input',-10,0,10), ($1,$2,$3,$4,now(),'input',90,0,10),
		       ($1,$2,$3,$4,now(),'write',50,-1,100),
		       ($1,$2,$3,$4,now(),'read',50,0,-1), ($1,$2,$3,$4,now(),'read',50,0,11)`, user, key, account, group)
	require.NoError(t, err)
	for model, reads := range map[string]int64{"input": 20, "write": 100, "read": 10} {
		stats, err := repo.GetStatsWithFilters(ctx, usagestats.UsageLogFilters{UserID: user, Model: model})
		require.NoError(t, err)
		require.Equal(t, reads, stats.TotalCacheReadTokens, model)
		require.Equal(t, new(int64(0)), stats.TotalCacheRateInputTokens, model)
	}
}

func TestUsageLog_GetStatsWithFilters_AggregatesAndEndpoints(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	client := tx.Client()
	repo := newUsageLogRepositoryWithSQL(client, tx)

	user := mustCreateUser(t, client, &service.User{Email: "stats@test.com"})
	apiKey := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: "sk-stats-1", Name: "k"})
	account := mustCreateAccount(t, client, &service.Account{Name: "acc-stats"})

	now := time.Now().UTC()
	inboundEndpoint := "/v1/messages"
	upstreamEndpoint := "/v1/responses"
	for i := 0; i < 3; i++ {
		_, err := repo.Create(ctx, &service.UsageLog{
			UserID: user.ID, APIKeyID: apiKey.ID, AccountID: account.ID,
			Model: "claude-3", InputTokens: 2, OutputTokens: 3,
			CacheCreationTokens: 4, CacheReadTokens: 5,
			TotalCost: 0.5, ActualCost: 0.4, CreatedAt: now,
			InboundEndpoint: &inboundEndpoint, UpstreamEndpoint: &upstreamEndpoint,
		})
		require.NoError(t, err)
	}

	start := now.Add(-1 * time.Hour)
	end := now.Add(1 * time.Hour)
	// 按本测试创建的 user 维度过滤:集成库为共享实例,其它用 testEntClient 的兄弟测试会留下
	// 已提交的 usage_log 行(含零 token 的失败请求),不限定 user 会把它们计入 TotalRequests。
	stats, err := repo.GetStatsWithFilters(ctx, usagestats.UsageLogFilters{UserID: user.ID, StartTime: &start, EndTime: &end})
	require.NoError(t, err)
	require.Equal(t, int64(3), stats.TotalRequests)
	require.Equal(t, int64(6), stats.TotalInputTokens)
	require.Equal(t, int64(9), stats.TotalOutputTokens)
	require.Equal(t, int64(27), stats.TotalCacheTokens)
	require.Equal(t, int64(12), stats.TotalCacheCreationTokens)
	require.Equal(t, int64(15), stats.TotalCacheReadTokens)
	require.InDelta(t, 1.2, stats.TotalActualCost, 1e-9)
	require.NotEmpty(t, stats.Endpoints)
	require.NotEmpty(t, stats.UpstreamEndpoints)
	require.NotEmpty(t, stats.EndpointPaths)
}
