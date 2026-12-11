//go:build integration

package repository

import (
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/lib/pq"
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

func TestChannelMonitorV2UnmeteredActivitySurvivesRetention(t *testing.T) {
	ctx, tx := t.Context(), testTx(t)
	r := channelMonitorV2Repository{snapshot: tx}
	u, account, durationOnly, key := createMonitorUsageFixture(t, ctx, tx, "tps-archive", service.PlatformOpenAI)
	var blocked int64
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO groups(name,platform) VALUES ('tps-archive-blocked','openai') RETURNING id").Scan(&blocked))
	now := time.Now().UTC()
	at := now.Add(-12 * 24 * time.Hour).Truncate(time.Hour)
	_, err := tx.ExecContext(ctx, `INSERT INTO usage_logs(user_id,api_key_id,account_id,group_id,created_at,model,request_id,request_type,duration_ms,input_tokens)
		VALUES ($1,$2,$3,$4,$6,'text','duration-only',1,150,0),($1,$2,$3,$5,$6,'text','blocked-input',4,150,50)`, u, key, account, durationOnly, blocked, at)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, fmt.Sprintf(channelMonitorV2UsageMetricsSQL, channelMonitorV2PlatformSQL, channelMonitorV2ModelSQL), at, at.Add(time.Hour))
	require.NoError(t, err)
	require.NoError(t, r.recomputeFixedRollups(ctx, tx, at, at.Add(time.Hour)))
	cfg := service.ChannelMonitorV2Config{
		Platforms:          []service.ChannelMonitorV2PlatformConfig{{Platform: "openai", Enabled: true}},
		TPSReferenceRanges: service.ChannelMonitorV2TPSReferenceRanges{durationOnly: {Min: 20, Max: 30}, blocked: {Min: 4, Max: 5}},
	}
	ids := []int64{durationOnly, blocked}
	svc := service.NewChannelMonitorV2Service(&r)
	check := func() {
		t.Helper()
		for _, span := range []string{"30d", "7d"} {
			f, e := svc.ParseFilter(span, nil, nil, nil)
			require.NoError(t, e)
			rows, e := r.loadGroupAverageTPS(ctx, f, cfg, ids, now)
			require.NoError(t, e)
			for _, id := range ids {
				require.Nil(t, rows[id].average)
				if span == "30d" {
					require.Nil(t, rows[id].reference)
				} else {
					interval := cfg.TPSReferenceRanges[id]
					require.Equal(t, new(interval.Draw(id, now, cfg.RefreshIntervalSeconds)), rows[id].reference)
				}
			}
		}
	}
	check()
	cleaner := newDashboardAggregationRepositoryWithSQL(tx)
	for range 2 {
		require.NoError(t, cleaner.CleanupUsageLogs(ctx, now.Add(-7*24*time.Hour)))
		check()
	}
	var archived int
	require.NoError(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM channel_monitor_v2_archived_activity WHERE group_id IN ($1,$2) AND first_request_at=$3`, durationOnly, blocked, at).Scan(&archived))
	require.Equal(t, 2, archived)
	// Simulate a pre-upgrade bucket whose only remaining evidence is a
	// zero-counter hourly fact. Conversely the other group may have no rollup
	// if retention ran before the passive aggregator.
	_, err = tx.ExecContext(ctx, `DELETE FROM channel_monitor_v2_archived_activity WHERE group_id=$1`, durationOnly)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `DELETE FROM channel_monitor_v2_metrics_rollup WHERE group_id=$1`, blocked)
	require.NoError(t, err)
	check()

}

func TestChannelMonitorV2TerminalOpsActivitySurvivesRetention(t *testing.T) {
	ctx := t.Context()
	for _, mode := range []string{"batch", "zero-day"} {
		t.Run(mode, func(t *testing.T) {
			schema := fmt.Sprintf("monitor_ops_retention_%d", time.Now().UnixNano())
			_, err := integrationDB.ExecContext(ctx, "CREATE SCHEMA "+pq.QuoteIdentifier(schema))
			require.NoError(t, err)
			t.Cleanup(func() { _, _ = integrationDB.Exec("DROP SCHEMA " + pq.QuoteIdentifier(schema) + " CASCADE") })
			db := openGroupUsageRollupSchemaDB(t, schema, "UTC")
			exec := func(q string, args ...any) {
				t.Helper()
				_, e := db.ExecContext(ctx, q, args...)
				require.NoError(t, e)
			}
			for _, table := range []string{"usage_logs", "ops_error_logs", "channel_monitor_v2_metrics_rollup", "channel_monitor_v2_tps_1h", "groups", "accounts"} {
				exec("CREATE TABLE " + table + " (LIKE public." + table + " INCLUDING DEFAULTS)")
			}
			migration, err := migrations.FS.ReadFile("276_channel_monitor_v2_archived_activity.sql")
			require.NoError(t, err)
			exec(string(migration))
			exec("INSERT INTO groups(id,name,platform) VALUES (1,'failed','openai'),(2,'internal','openai')")
			now := time.Now().UTC()
			later := now.Add(-3 * 24 * time.Hour).Truncate(time.Hour)
			earlier := later.Add(-15 * time.Minute)
			add := func(group, status int, at time.Time, countTokens bool, reqID string) {
				exec(`INSERT INTO ops_error_logs(group_id,created_at,request_id,client_request_id,model,platform,request_type,error_phase,error_type,status_code,is_count_tokens)
					VALUES($1,$2,$3,$3,'text','openai',1,'upstream','upstream_error',$4,$5)`, group, at, reqID, status, countTokens)
			}
			// The terminal event is inserted first (smaller ID). Retaining one
			// row per batch must still avoid archiving the earlier duplicate.
			add(1, 502, later, false, "one-request")
			add(1, 502, earlier, false, "one-request")
			add(2, 502, earlier, true, "count-tokens")
			add(2, 200, earlier, false, "recovered")
			cfg := service.ChannelMonitorV2Config{Platforms: []service.ChannelMonitorV2PlatformConfig{{Platform: "openai", Enabled: true}},
				TPSReferenceRanges: service.ChannelMonitorV2TPSReferenceRanges{1: {Min: 20, Max: 30}, 2: {Min: 4, Max: 5}}}
			reader := &channelMonitorV2Repository{db: db}
			svc := service.NewChannelMonitorV2Service(reader)
			check := func() {
				t.Helper()
				for _, span := range []string{"7d", "30d"} {
					f, e := svc.ParseFilter(span, nil, nil, nil)
					require.NoError(t, e)
					got, e := reader.loadGroupAverageTPS(ctx, f, cfg, []int64{1, 2}, now)
					require.NoError(t, e)
					require.Nil(t, got[1].average)
					require.Nil(t, got[1].reference)
					ref := cfg.TPSReferenceRanges[2]
					require.Equal(t, new(ref.Draw(2, now, cfg.RefreshIntervalSeconds)), got[2].reference)
				}
			}
			check()
			cutoff := now.Add(-24 * time.Hour)
			if mode == "zero-day" {
				cutoff = time.Time{}
			}
			cleaner := &opsRepository{db: db}
			for _, want := range []int64{4, 0} {
				n, e := cleaner.CleanupErrorLogs(ctx, cutoff, 1)
				require.NoError(t, e)
				require.Equal(t, want, n)
				check()
				var count int
				var first time.Time
				require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*),min(first_request_at) FROM channel_monitor_v2_archived_activity").Scan(&count, &first))
				require.Equal(t, 1, count)
				require.True(t, first.Equal(later))
			}
		})
	}
}
