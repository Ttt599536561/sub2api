package repository

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

// Simulate a successful 243 history entry with stale checks in the target schema.
// Keep a second tenant with a newer provider to detect cross-schema rewrites.
func TestOllamaProviderRepairUsesCurrentSchema(t *testing.T) {
	migration, err := migrations.FS.ReadFile("279_repair_ollama_monitor_provider_checks.sql")
	require.NoError(t, err)
	ctx := t.Context()
	db := upstreamAC1B8F1TestDatabase(t, ctx)
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	for _, schema := range []string{"upgraded", "stale"} {
		_, err = tx.ExecContext(ctx, "CREATE SCHEMA "+schema+"; SET LOCAL search_path TO "+schema)
		require.NoError(t, err)
		providers := "'openai'"
		if schema == "upgraded" {
			providers += ", 'ollama_cloud', 'future_provider'"
		}
		for _, table := range []string{"channel_monitors", "channel_monitor_request_templates"} {
			_, err = tx.ExecContext(ctx, "CREATE TABLE "+table+" (provider text CONSTRAINT "+table+"_provider_check CHECK(provider IN ("+providers+")))")
			require.NoError(t, err)
			_, err = tx.ExecContext(ctx, "INSERT INTO "+table+" VALUES ('openai')")
			require.NoError(t, err)
		}
	}
	for _, schema := range []string{"stale", "stale", "upgraded"} {
		_, err = tx.ExecContext(ctx, "SET LOCAL search_path TO "+schema)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, string(migration))
		require.NoError(t, err)
	}
	for _, table := range []string{"channel_monitors", "channel_monitor_request_templates"} {
		_, err = tx.ExecContext(ctx, "INSERT INTO stale."+table+" VALUES ('ollama_cloud'); INSERT INTO upgraded."+table+" VALUES ('future_provider')")
		require.NoError(t, err)
		var count int
		require.NoError(t, tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM stale."+table).Scan(&count))
		require.Equal(t, 2, count)
	}
}
