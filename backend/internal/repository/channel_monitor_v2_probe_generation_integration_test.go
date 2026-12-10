//go:build integration

package repository

import (
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

func TestChannelMonitorV2MigrateFutureReferenceID(t *testing.T) {
	ctx, tx := t.Context(), testTx(t)
	schema := fmt.Sprintf("tps_config_%d", time.Now().UnixNano())
	_, err := tx.ExecContext(ctx, "CREATE SCHEMA "+schema+"; SET LOCAL search_path TO "+schema)
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, `CREATE TABLE groups(id bigint PRIMARY KEY,deleted_at timestamptz);
		CREATE TABLE channel_monitor_v2_config(id integer PRIMARY KEY,version integer,
			enabled boolean,refresh_interval_seconds integer,group_ids bigint[],platforms jsonb,
			low_traffic_display jsonb,health_thresholds jsonb,tps_reference_ranges jsonb);
		INSERT INTO groups VALUES (7,NULL);
		INSERT INTO channel_monitor_v2_config VALUES (1,8,true,300,'{}','[]',NULL,'{}',
			'{"7":{"min":0,"max":2},"8":{"min":20,"max":30}}')`)
	require.NoError(t, err)
	migration, err := migrations.FS.ReadFile("277_channel_monitor_v2_probe_generation.sql")
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, string(migration))
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "INSERT INTO groups VALUES (8,NULL)")
	require.NoError(t, err)
	var version, generation int
	var ranges string
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT version,probe_generation,tps_reference_ranges FROM channel_monitor_v2_config").Scan(&version, &generation, &ranges))
	require.Equal(t, 9, version)
	require.Equal(t, 8, generation)
	require.JSONEq(t, `{"7":{"min":0,"max":2}}`, ranges)
	// A response issued before migration cannot restore the future group's range
	// even after the ID exists. This is the old binary's original CAS predicate.
	result, err := tx.ExecContext(ctx, `UPDATE channel_monitor_v2_config SET version=version+1,
		tps_reference_ranges='{"8":{"min":20,"max":30}}' WHERE id=1 AND version=8`)
	require.NoError(t, err)
	n, err := result.RowsAffected()
	require.NoError(t, err)
	require.Zero(t, n)
}
