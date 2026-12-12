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

func TestChannelMonitorV2TPSWindowFallback(t *testing.T) {
	ctx, tx := t.Context(), testTx(t)
	repo := channelMonitorV2Repository{snapshot: tx}
	user, account, group, key := createMonitorUsageFixture(t, ctx, tx, "tps-window", service.PlatformOpenAI)
	var overnight, retained int64
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO groups(name,platform) VALUES ('tps-overnight','openai') RETURNING id").Scan(&overnight))
	require.NoError(t, tx.QueryRowContext(ctx, "INSERT INTO groups(name,platform) VALUES ('tps-retained','openai') RETURNING id").Scan(&retained))
	// 08:00 Beijing on a past day. Align the windows as ParseFilter does.
	asOf := time.Now().UTC().Truncate(24 * time.Hour).Add(-24 * time.Hour)
	cfg := service.ChannelMonitorV2Config{
		Platforms: []service.ChannelMonitorV2PlatformConfig{{Platform: "openai", Enabled: true}},
		TPSReferenceRanges: service.ChannelMonitorV2TPSReferenceRanges{
			group:     {Min: 88.8, Max: 88.8},
			overnight: {Min: 0, Max: 0},
			retained:  {Min: 75, Max: 170},
		},
		LowTrafficDisplay: &service.ChannelMonitorV2LowTrafficConfig{Enabled: true, PublishedGroups: []service.ChannelMonitorV2PublishedGroup{
			{GroupID: group}, {GroupID: overnight}, {GroupID: retained},
		}},
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO usage_logs
		(user_id,api_key_id,account_id,group_id,created_at,model,request_id,request_type,duration_ms,output_tokens,billing_mode)
		VALUES ($1,$2,$3,$4,$6,'text','today-0115',1,2000,120,'token'),
		       ($1,$2,$3,$5,$7,'text','yesterday-2135',1,2000,80,'token'),
		       ($1,$2,$3,$4,$8,'other','no-output',1,150,0,'token'),
		       ($1,$2,$3,$4,$8,'other','no-duration',1,NULL,50,'token'),
		       ($1,$2,$3,$4,$8,'other','zero-duration',1,0,50,'token'),
		       ($1,$2,$3,$4,$8,'other','image',1,1000,70,'image')`,
		user, key, account, group, overnight, asOf.Add(-6*time.Hour-45*time.Minute), asOf.Add(-10*time.Hour-25*time.Minute), asOf.Add(-time.Minute))
	require.NoError(t, err)
	// This group's original logs have expired. Only the hourly sums remain.
	_, err = tx.ExecContext(ctx, `INSERT INTO channel_monitor_v2_tps_1h
		(group_id,bucket_start,source,account_id,model,rate_sum,sample_count,latest_finish)
		VALUES ($1,$3,'usage',$2,'text',40,1,$3), ($1,$4,'usage',$2,'text',80,1,$4)`,
		retained, account, asOf.Add(-3*24*time.Hour), asOf.Add(-15*24*time.Hour))
	require.NoError(t, err)
	for _, span := range []string{"90m", "24h", "7d", "30d"} {
		t.Run(span, func(t *testing.T) {
			f, err := service.NewChannelMonitorV2Service(&repo).ParseFilter(span, nil, nil, nil)
			require.NoError(t, err)
			width := f.End.Sub(f.Start)
			f.AsOf = asOf
			f.End = asOf.Truncate(f.Bucket).Add(f.Bucket)
			f.Start = f.End.Add(-width)
			f.RestrictGroups, f.AllowedGroupIDs = true, []int64{group, overnight, retained}
			check := func(wantRates map[int64]float64) {
				t.Helper()
				assertTPS := func(id int64, average, reference *float64) {
					t.Helper()
					if rate, ok := wantRates[id]; ok {
						require.Equal(t, &rate, average)
						require.Nil(t, reference)
					} else {
						require.Nil(t, average)
						require.Contains(t, cfg.TPSReferenceRanges, id)
						require.Equal(t, new(cfg.TPSReferenceRanges[id].Draw(id, asOf, cfg.RefreshIntervalSeconds)), reference)
					}
				}
				matrix, err := repo.GetMatrix(ctx, f, cfg, service.ChannelMonitorV2GroupByPlatformGroup, false)
				require.NoError(t, err)
				require.Len(t, matrix.Items, 3)
				for _, item := range matrix.Items {
					assertTPS(*item.GroupID, item.Metrics.AverageTPS, item.Metrics.ReferenceTPS)
				}
				published := &service.ChannelMonitorV2GroupSummaries{}
				require.NoError(t, repo.populateGroupSummaries(ctx, f, cfg, asOf, published))
				require.Len(t, published.Items, 3)
				for _, item := range published.Items {
					assertTPS(item.GroupID, item.Metrics.AverageTPS, item.Metrics.ReferenceTPS)
				}
			}
			switch span {
			case "90m":
				check(nil)
			case "24h":
				check(map[int64]float64{group: 60, overnight: 40})
			case "7d":
				check(map[int64]float64{group: 60, overnight: 40, retained: 40})
			case "30d":
				check(map[int64]float64{group: 60, overnight: 40, retained: 60})
			}
			f.Models = []string{"other"}
			check(nil)
		})
	}
}

func TestChannelMonitorV2TPSWindowEdges(t *testing.T) {
	ctx, tx := t.Context(), testTx(t)
	repo := channelMonitorV2Repository{snapshot: tx}
	user, account, group, key := createMonitorUsageFixture(t, ctx, tx, "tps-edges", service.PlatformOpenAI)
	// The final bucket extends past the observation time. A delayed read must
	// keep the original cutoff for both samples and the reference draw.
	end := time.Now().UTC().Truncate(time.Hour).Add(15 * time.Minute).Add(-time.Hour)
	f := service.ChannelMonitorV2Filter{
		Range: "90m", Start: end.Add(-90 * time.Minute), End: end, AsOf: end.Add(-time.Minute),
		Bucket: 5 * time.Minute, RestrictGroups: true, AllowedGroupIDs: []int64{group},
	}
	cfg := service.ChannelMonitorV2Config{
		Platforms:          []service.ChannelMonitorV2PlatformConfig{{Platform: "openai", Enabled: true}},
		TPSReferenceRanges: service.ChannelMonitorV2TPSReferenceRanges{group: {Min: 75, Max: 170}},
	}
	add := func(at time.Time, output, ms int) {
		t.Helper()
		_, err := tx.ExecContext(ctx, `INSERT INTO usage_logs
			(user_id,api_key_id,account_id,group_id,created_at,model,request_id,request_type,duration_ms,output_tokens)
			VALUES ($1,$2,$3,$4,$5,'text',$6,1,$7,$8)`, user, key, account, group, at, fmt.Sprintf("edge-%d", at.UnixMicro()), ms, output)
		require.NoError(t, err)
	}
	check := func(want *float64) {
		t.Helper()
		matrix, err := repo.GetMatrix(ctx, f, cfg, service.ChannelMonitorV2GroupByPlatformGroup, false)
		require.NoError(t, err)
		require.Len(t, matrix.Items, 1)
		m := matrix.Items[0].Metrics
		require.Equal(t, want, m.AverageTPS)
		if want == nil {
			require.Equal(t, new(cfg.TPSReferenceRanges[group].Draw(group, f.AsOf, cfg.RefreshIntervalSeconds)), m.ReferenceTPS)
		} else {
			require.Nil(t, m.ReferenceTPS)
		}
	}
	add(f.Start.Add(-time.Microsecond), 500, 1000)
	add(f.AsOf.Add(time.Microsecond), 500, 1000)
	add(f.End, 500, 1000)
	check(nil)
	add(f.Start, 1, 30000)
	check(new(0.0)) // A very slow measurement is still a measurement.
	f.Start = f.Start.Add(5 * time.Minute)
	check(nil)
	// Two samples in a complete hour and one at the partial edge.
	add(end.Add(-65*time.Minute), 20, 1000)
	add(end.Add(-30*time.Minute), 40, 1000)
	add(f.AsOf, 90, 1000)
	check(new(50.0))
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
				interval := cfg.TPSReferenceRanges[id]
				require.Equal(t, new(interval.Draw(id, now, cfg.RefreshIntervalSeconds)), rows[id].reference)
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
					for _, id := range []int64{1, 2} {
						require.Nil(t, got[id].average)
						ref := cfg.TPSReferenceRanges[id]
						require.Equal(t, new(ref.Draw(id, now, cfg.RefreshIntervalSeconds)), got[id].reference)
					}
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
