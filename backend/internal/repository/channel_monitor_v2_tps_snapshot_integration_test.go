//go:build integration

package repository

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// Release a pending writer after the first SELECT has obtained its PostgreSQL
// snapshot. Both queries and their isolation level are the production ones.
type monitorTPSAfterReadConnector struct {
	driver.Connector
	afterRead func()
}

func (c monitorTPSAfterReadConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &monitorTPSAfterReadConn{Conn: conn, afterRead: c.afterRead}, nil
}

type monitorTPSAfterReadConn struct {
	driver.Conn
	afterRead func()
}

func (c *monitorTPSAfterReadConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

func (c *monitorTPSAfterReadConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err == nil {
		c.afterRead()
	}
	return rows, err
}

func TestChannelMonitorV2ReferenceTPSConcurrentFirstRequest(t *testing.T) {
	ctx := t.Context()
	tx, err := integrationDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	user, account, group, key := createMonitorUsageFixture(t, ctx, tx, "tps-concurrent-first-request", service.PlatformOpenAI)
	t.Cleanup(func() {
		for _, target := range []struct {
			table string
			id    int64
		}{{"users", user}, {"accounts", account}, {"groups", group}} {
			_, err := integrationDB.Exec("DELETE FROM "+target.table+" WHERE id=$1", target.id)
			require.NoError(t, err)
		}
	})

	midnight := time.Now().UTC().Add(8 * time.Hour).Truncate(24 * time.Hour).Add(-8 * time.Hour)
	asOf := midnight.Add(15 * time.Minute)
	f := service.ChannelMonitorV2Filter{Range: "90m", Start: asOf.Add(-85 * time.Minute), End: asOf.Add(5 * time.Minute), Bucket: 5 * time.Minute}
	ref := service.ChannelMonitorV2TPSRange{Min: 20, Max: 30}
	cfg := service.ChannelMonitorV2Config{
		Platforms:          []service.ChannelMonitorV2PlatformConfig{{Platform: "openai", Enabled: true}},
		TPSReferenceRanges: service.ChannelMonitorV2TPSReferenceRanges{group: ref},
	}
	insert := func(writer *sql.Tx, at time.Time, tokens int, requestID string) {
		t.Helper()
		_, err := writer.ExecContext(ctx, `INSERT INTO usage_logs
			(user_id,api_key_id,account_id,group_id,created_at,model,request_id,request_type,duration_ms,output_tokens)
			VALUES($1,$2,$3,$4,$5,'text',$6,1,1000,$7)`, user, key, account, group, at, requestID, tokens)
		require.NoError(t, err)
	}
	insert(tx, midnight.Add(-20*time.Minute), 40, "tps-yesterday")
	require.NoError(t, tx.Commit())
	pending, err := integrationDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = pending.Rollback() }()
	insert(pending, asOf.Add(-time.Millisecond), 100, "tps-today")

	connector, err := pq.NewConnector(integrationDSN)
	require.NoError(t, err)
	afterRead := sync.OnceFunc(func() { require.NoError(t, pending.Commit()) })
	db := sql.OpenDB(monitorTPSAfterReadConnector{Connector: connector, afterRead: afterRead})
	defer func() { _ = db.Close() }()
	repo := channelMonitorV2Repository{db: db}
	ids := []int64{group}
	first, err := repo.loadGroupAverageTPS(ctx, f, cfg, ids, asOf)
	require.NoError(t, err)
	require.Nil(t, first[group].average, "yesterday's 40 must not be combined with today's newly committed activity")
	require.Equal(t, new(ref.Draw(group, asOf, cfg.RefreshIntervalSeconds)), first[group].reference)
	next, err := repo.loadGroupAverageTPS(ctx, f, cfg, ids, asOf)
	require.NoError(t, err)
	require.NotNil(t, next[group].average)
	require.Equal(t, 70.0, *next[group].average)
	require.Nil(t, next[group].reference)
}

// TRUNCATE and partition DROP need stronger locks than ordinary row deletion.
// The archive and raw rows must switch ownership before or after a card read.
func TestChannelMonitorV2SnapshotLocksRetentionSources(t *testing.T) {
	ctx := t.Context()
	repo := channelMonitorV2Repository{db: integrationDB}
	tx, err := repo.beginReadSnapshot(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var held []string
	err = tx.QueryRowContext(ctx, `SELECT array_agg(relation::regclass::text ORDER BY relation::regclass::text)
		FROM pg_locks WHERE pid=pg_backend_pid() AND mode='AccessShareLock' AND granted
		  AND relation IN ('usage_logs'::regclass,'ops_error_logs'::regclass)`).Scan(pq.Array(&held))
	require.NoError(t, err)
	require.Equal(t, []string{"ops_error_logs", "usage_logs"}, held)
}
