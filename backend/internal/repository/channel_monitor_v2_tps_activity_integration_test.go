//go:build integration

package repository

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestChannelMonitorV2TPSReferenceActivity(t *testing.T) {
	ctx, tx := t.Context(), testTx(t)
	repo := channelMonitorV2Repository{snapshot: tx}
	user, account, group, key := createMonitorUsageFixture(t, ctx, tx, "tps-reference-activity", service.PlatformOpenAI)
	var idleGroup int64
	require.NoError(t, tx.QueryRowContext(ctx, `INSERT INTO groups(name,platform) VALUES ('tps-reference-idle','openai') RETURNING id`).Scan(&idleGroup))
	// Midnight in Beijing is 16:00 UTC, regardless of the server's configured day.
	midnight := time.Now().UTC().Truncate(24 * time.Hour).Add(-8 * time.Hour)
	asOf := midnight.Add(3 * time.Hour)
	ids := []int64{group, idleGroup}
	short := service.ChannelMonitorV2Filter{Range: "90m", Start: asOf.Add(-90 * time.Minute), End: asOf.Add(5 * time.Minute), Models: []string{"other"}, Platforms: []string{"gemini"}}
	check := func(f service.ChannelMonitorV2Filter, want bool) {
		t.Helper()
		got, err := repo.hasChannelMonitorV2TPSActivity(ctx, ids, f, asOf)
		require.NoError(t, err)
		require.Equal(t, want, got[group])
		require.False(t, got[idleGroup], "activity must stay within its group")
	}
	ops := func(at time.Time, status int, countTokens bool) {
		t.Helper()
		_, err := tx.ExecContext(ctx, `INSERT INTO ops_error_logs(user_id,api_key_id,account_id,group_id,created_at,platform,model,error_phase,error_type,status_code,is_count_tokens)
			VALUES($1,$2,$3,$4,$5,'openai','text','upstream','upstream_error',$6,$7)`, user, key, account, group, at, status, countTokens)
		require.NoError(t, err)
	}
	ops(midnight.Add(-time.Microsecond), 502, false)
	ops(asOf.Add(time.Microsecond), 502, false)
	ops(asOf.Add(-time.Minute), 502, true)
	ops(asOf.Add(-time.Minute), 200, false)
	check(short, false)
	ops(midnight, 502, false)
	check(short, true) // real failure outside the display window, no metered output
	_, err := tx.ExecContext(ctx, "DELETE FROM ops_error_logs WHERE group_id=$1", group)
	require.NoError(t, err)

	_, err = tx.ExecContext(ctx, `INSERT INTO usage_logs(user_id,api_key_id,account_id,group_id,created_at,model,request_id,request_type,duration_ms)
		VALUES ($1,$2,$3,$4,$5,'text','tps-reference-unmetered',1,150)`, user, key, account, group, asOf)
	require.NoError(t, err)
	check(short, true) // real request with only elapsed time: no metering and no Ops error
	_, err = tx.ExecContext(ctx, "DELETE FROM usage_logs WHERE group_id=$1", group)
	require.NoError(t, err)

	historical := midnight.Add(-12 * 24 * time.Hour)
	_, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_metrics_rollup
		(bucket_start,bucket_seconds,platform,group_id,model,error_requests) VALUES ($1,3600,'openai',$2,'text',1)`, historical, group)
	require.NoError(t, err)
	check(short, false)
	long := short
	long.Range, long.Start = "7d", asOf.Truncate(12*time.Hour).Add(-7*24*time.Hour+12*time.Hour)
	check(long, false)
	long.Range, long.Start = "30d", asOf.Truncate(24*time.Hour).Add(-29*24*time.Hour)
	check(long, true) // archive of a failed user request after raw log retention
}
