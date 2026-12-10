//go:build integration

package repository

import (
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

// Exercise both the heap-table batch insert trigger and direct partition writes.
// The fixture uses the real dashboard retention path, including dropping a whole
// partition and deleting the expired portion of the boundary partition.
func TestChannelMonitorV2TPSRollupRetention(t *testing.T) {
	ctx := t.Context()
	useGroupUsageRepositoryTestTimezone(t, "UTC")
	for _, layout := range []string{"heap", "partitioned"} {
		t.Run(layout, func(t *testing.T) {
			partitioned := layout == "partitioned"
			schema := createGroupUsageRollupTriggerTestSchema(t, ctx, partitioned)
			tx := beginGroupUsageRollupTriggerTestTx(t, ctx, schema)
			defer func() { _ = tx.Rollback() }()
			exec := func(query string, args ...any) {
				t.Helper()
				_, err := tx.ExecContext(ctx, query, args...)
				require.NoError(t, err)
			}
			exec(`
                ALTER TABLE usage_logs ADD COLUMN account_id bigint DEFAULT 50,
                    ADD COLUMN model text DEFAULT 'model', ADD COLUMN requested_model text,
                    ADD COLUMN duration_ms int DEFAULT 500, ADD COLUMN output_tokens int DEFAULT 1,
                    ADD COLUMN billing_mode text,
                    ADD COLUMN image_count int DEFAULT 0, ADD COLUMN image_output_tokens int DEFAULT 0;
                CREATE TABLE channel_monitor_v2_display_rounds (
                    group_id bigint, round_start timestamptz, probe_model text, PRIMARY KEY(group_id,round_start)
                );
                CREATE TABLE channel_monitor_v2_probe_attempts (
                    group_id bigint, round_start timestamptz, started_at timestamptz, finished_at timestamptz,
                    account_id bigint, status text, output_tokens bigint, duration_ms numeric,
                    FOREIGN KEY (group_id,round_start) REFERENCES channel_monitor_v2_display_rounds ON DELETE CASCADE
                );
                INSERT INTO groups(id) VALUES (10);
                INSERT INTO users(id) VALUES (1);`)
			month := truncateToMonthUTC(time.Now())
			nextMonth := month.AddDate(0, 1, 0)
			leaf := "usage_logs_" + month.Format("200601")
			if partitioned {
				exec(fmt.Sprintf("CREATE TABLE %s PARTITION OF usage_logs FOR VALUES FROM ('%s') TO ('%s')",
					leaf, month.Format(time.DateOnly), nextMonth.Format(time.DateOnly)))
			}
			addUsage := func(table string, id int, at time.Time) {
				exec("INSERT INTO "+table+"(id,user_id,group_id,actual_cost,created_at) VALUES ($1,1,10,0,$2)", id, at)
			}
			early := nextMonth.Add(-time.Hour)
			addUsage("usage_logs", 1, early)
			exec("INSERT INTO channel_monitor_v2_display_rounds VALUES (10,$1,'probe')", early)
			exec("INSERT INTO channel_monitor_v2_probe_attempts VALUES (10,$1,$1,$2,50,'success',2,500)", early, early.Add(time.Second))
			migration, err := migrations.FS.ReadFile("274_channel_monitor_v2_tps_rollups.sql")
			require.NoError(t, err)
			exec(string(migration))
			check := func(source string, wantCount int, wantSum float64) {
				t.Helper()
				var count int
				var sum float64
				require.NoError(t, tx.QueryRowContext(ctx, "SELECT coalesce(sum(sample_count),0),coalesce(sum(rate_sum),0) FROM channel_monitor_v2_tps_1h WHERE source=$1", source).Scan(&count, &sum))
				require.Equal(t, wantCount, count)
				require.Equal(t, wantSum, sum)
			}
			check("usage", 1, 2)
			check("probe", 1, 4)
			table := "usage_logs"
			if partitioned {
				table = leaf
			}
			addUsage(table, 2, early)
			exec("UPDATE usage_logs SET output_tokens=4,requested_model='renamed' WHERE id=2")
			check("usage", 2, 10)
			exec("UPDATE usage_logs SET image_count=1 WHERE id=2")
			check("usage", 1, 2)
			exec("UPDATE usage_logs SET image_count=0 WHERE id=2")
			exec("DELETE FROM usage_logs WHERE id=2")
			check("usage", 1, 2)
			exec("UPDATE channel_monitor_v2_probe_attempts SET status='failure'")
			check("probe", 0, 0)
			exec("UPDATE channel_monitor_v2_probe_attempts SET status='success',duration_ms=250")
			exec("UPDATE channel_monitor_v2_display_rounds SET probe_model='new-probe'")
			check("probe", 1, 8)
			var model string
			require.NoError(t, tx.QueryRowContext(ctx, "SELECT model FROM channel_monitor_v2_tps_1h WHERE source='probe'").Scan(&model))
			require.Equal(t, "new-probe", model)
			exec("DELETE FROM channel_monitor_v2_display_rounds")
			check("probe", 0, 0)
			// A duration-only row in the retiring leaf still carries activity.
			exec("UPDATE usage_logs SET output_tokens=0 WHERE id=1")
			addUsage("usage_logs", 3, nextMonth.Add(time.Hour))
			addUsage("usage_logs", 4, nextMonth.AddDate(0, 0, 8))
			repo := newDashboardAggregationRepositoryWithSQL(tx)
			repo.clock = func() time.Time { return nextMonth.AddDate(0, 0, 10) }
			cutoff := nextMonth.AddDate(0, 0, 3)
			for range 2 {
				require.NoError(t, repo.CleanupUsageLogs(ctx, cutoff))
				check("usage", 2, 4)
				var hours int
				require.NoError(t, tx.QueryRowContext(ctx,
					"SELECT count(*) FROM channel_monitor_v2_archived_activity WHERE group_id=10 AND first_request_at IN ($1,$2)",
					early, nextMonth.Add(time.Hour)).Scan(&hours))
				require.Equal(t, 2, hours)
			}
			var remaining int
			require.NoError(t, tx.QueryRowContext(ctx, "SELECT count(*) FROM usage_logs").Scan(&remaining))
			require.Equal(t, 1, remaining)
			if partitioned {
				var dropped bool
				require.NoError(t, tx.QueryRowContext(ctx, "SELECT to_regclass($1) IS NULL", leaf).Scan(&dropped))
				require.True(t, dropped)
			}
			require.NoError(t, repo.CleanupMonitorTPS(ctx, cutoff))
			check("usage", 1, 2)
			var archived int
			require.NoError(t, tx.QueryRowContext(ctx, "SELECT count(*) FROM channel_monitor_v2_archived_activity").Scan(&archived))
			require.Zero(t, archived)
		})
	}
}
