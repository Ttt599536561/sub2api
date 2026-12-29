//go:build integration

package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

func migrationUpgradeHistoryQuery(t *testing.T, fixture fs.FS) string {
	t.Helper()
	names, err := fs.Glob(fixture, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for i, name := range names {
		names[i] = "'" + strings.ReplaceAll(name, "'", "''") + "'"
	}
	return "SELECT jsonb_agg(to_jsonb(t) ORDER BY filename)::text FROM schema_migrations t WHERE filename IN (" + strings.Join(names, ",") + ")"
}

// Apply new defaults to the expected rows only. The actual snapshots must
// still contain every old field unchanged and every new field at its default.
func migrationUpgradeExpectedGroupDefaults(t *testing.T, snapshot string) string {
	t.Helper()
	var groups []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(snapshot), &groups))
	require.NotEmpty(t, groups, "the historical fixture must contain existing groups")
	for _, group := range groups {
		require.NotContains(t, group, "i18n", "the pinned source fixture must predate group translations")
		group["i18n"] = json.RawMessage(`{}`)
		require.NotContains(t, group, "image_price_8k", "the pinned source fixture must predate 8K image pricing")
		group["image_price_8k"] = json.RawMessage(`null`)
		require.NotContains(t, group, "force_openai_ultrafast", "the pinned source fixture must predate Ultrafast")
		group["force_openai_ultrafast"] = json.RawMessage(`false`)
		require.NotContains(t, group, "responses_prompt_cache_key_enabled", "the pinned source fixture must predate migration 281")
		group["responses_prompt_cache_key_enabled"] = json.RawMessage(`false`)
		require.NotContains(t, group, "allow_user_key_fast", "the pinned source fixture must predate migration 282")
		group["allow_user_key_fast"] = json.RawMessage(`false`)
	}
	expected, err := json.Marshal(groups)
	require.NoError(t, err)
	return string(expected)
}

func migrationUpgradeExpectedKeyDefaults(t *testing.T, snapshot string) string {
	t.Helper()
	var keys []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(snapshot), &keys))
	require.NotEmpty(t, keys, "the historical fixture must contain existing API keys")
	for _, key := range keys {
		require.NotContains(t, key, "user_fast_enabled", "the pinned source fixture must predate migration 282")
		key["user_fast_enabled"] = json.RawMessage(`false`)
	}
	expected, err := json.Marshal(keys)
	require.NoError(t, err)
	return string(expected)
}

// These fixtures predate welfare entitlements and paid renewal accounting.
// Add their defaults to the expected snapshot so every migrated column is checked.
func migrationUpgradeExpectedSubscriptionDefaults(t *testing.T, snapshot string) string {
	t.Helper()
	var subscriptions []map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(snapshot), &subscriptions))
	require.NotEmpty(t, subscriptions, "the historical fixture must contain existing subscriptions")
	defaults := map[string]json.RawMessage{
		"entitlement_kind":               json.RawMessage(`"standard"`),
		"welfare_daily_limit_usd":        json.RawMessage(`null`),
		"welfare_weekly_limit_usd":       json.RawMessage(`null`),
		"welfare_monthly_limit_usd":      json.RawMessage(`null`),
		"welfare_grant_count":            json.RawMessage(`0`),
		"welfare_cycle_closed":           json.RawMessage(`false`),
		"paid_monthly_limit_usd":         json.RawMessage(`null`),
		"paid_monthly_legacy_expires_at": json.RawMessage(`null`),
		"paid_monthly_legacy_limit_usd":  json.RawMessage(`null`),
	}
	for _, subscription := range subscriptions {
		for field, value := range defaults {
			require.NotContains(t, subscription, field, "the pinned source fixture must predate subscription field %s", field)
			subscription[field] = value
		}
	}
	expected, err := json.Marshal(subscriptions)
	require.NoError(t, err)
	return string(expected)
}

// Start from the upstream migration set, with existing customer data, rather
// than merely checking that the customized schema installs into an empty DB.
// The source fixture stays pinned to upstream a3eb7ef302 (0.2.8), even as
// ApplyMigrations gains new official files in later releases.
func TestSubscriptionDailyResetUpgradeReview3_ExistingUpstreamDataAndMigrationHistory(t *testing.T) {
	upstream := migrationUpgradeFixture(t, upstreamV028MigrationBaseline)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	container, err := tcpostgres.Run(ctx, selectDockerImage(ctx, postgresImageTag),
		tcpostgres.WithDatabase("upgrade_review3"), tcpostgres.WithUsername("postgres"),
		tcpostgres.WithPassword("postgres"), tcpostgres.BasicWaitStrategies())
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		_ = container.Terminate(cleanupCtx)
	})
	dsn, err := container.ConnectionString(ctx, "sslmode=disable", "TimeZone=UTC")
	require.NoError(t, err)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	const customMigration = "235_subscription_daily_reset.sql"
	const welfareMigration = "239_welfare_center.sql"
	const subscriptionRewardsMigration = "240_welfare_subscription_rewards.sql"
	require.NoError(t, applyMigrationsFS(ctx, db, upstream))

	// These are old-schema writes: none mentions a customized field.
	var userID, groupID, subscriptionID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users
		(email,password_hash,balance,status) VALUES ('upgrade-review3@example.com','existing-hash',123.45,'active') RETURNING id`).Scan(&userID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups
		(name,status,subscription_type,daily_limit_usd,weekly_limit_usd,monthly_limit_usd,model_allowlist)
		VALUES ('upgrade-review3','active','subscription',100,1000,5000,'{"enabled":true,"models":["gpt-5.5"]}') RETURNING id`).Scan(&groupID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO user_subscriptions
		(user_id,group_id,starts_at,expires_at,status,daily_window_start,weekly_window_start,monthly_window_start,
		daily_usage_usd,weekly_usage_usd,monthly_usage_usd)
		VALUES ($1,$2,now()-interval '1 day',now()+interval '30 days','active',date_trunc('day',now()),now(),now(),42.5,200.5,800.5)
		RETURNING id`, userID, groupID).Scan(&subscriptionID))
	_, err = db.ExecContext(ctx, `INSERT INTO api_keys (user_id,group_id,key,name,status)
		VALUES ($1,$2,'sk-upgrade-review3-existing-key','Existing key','active')`, userID, groupID)
	require.NoError(t, err)

	snapshot := func(query string) string {
		t.Helper()
		var value string
		require.NoError(t, db.QueryRowContext(ctx, query).Scan(&value))
		return value
	}
	queries := map[string]string{
		"users":             "SELECT jsonb_agg(to_jsonb(t) ORDER BY id)::text FROM users t",
		"groups":            "SELECT jsonb_agg(to_jsonb(t)-ARRAY['allow_subscription_day_reset','image_count_billing'] ORDER BY id)::text FROM groups t",
		"subscriptions":     "SELECT jsonb_agg(to_jsonb(t)-ARRAY['auto_daily_reset_enabled','daily_reset_version','preserve_calendar_daily_reset'] ORDER BY id)::text FROM user_subscriptions t",
		"keys":              "SELECT jsonb_agg(to_jsonb(t) ORDER BY id)::text FROM api_keys t",
		"migration_history": migrationUpgradeHistoryQuery(t, upstream),
	}
	before := map[string]string{}
	for name, query := range queries {
		before[name] = snapshot(query)
	}
	before["groups"] = migrationUpgradeExpectedGroupDefaults(t, before["groups"])
	before["keys"] = migrationUpgradeExpectedKeyDefaults(t, before["keys"])
	before["subscriptions"] = migrationUpgradeExpectedSubscriptionDefaults(t, before["subscriptions"])

	require.NoError(t, ApplyMigrations(ctx, db))
	require.Equal(t, "0", snapshot("SELECT count(*)::text FROM groups WHERE image_count_billing IS DISTINCT FROM false"),
		"upgrading must leave image-count billing disabled for every existing group")
	for name, query := range queries {
		require.JSONEq(t, before[name], snapshot(query), "%s must survive upgrade unchanged", name)
	}
	var allowed, automatic, calendar bool
	var version int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT g.allow_subscription_day_reset,
		s.auto_daily_reset_enabled,s.preserve_calendar_daily_reset,s.daily_reset_version
		FROM groups g JOIN user_subscriptions s ON s.group_id=g.id WHERE s.id=$1`, subscriptionID).
		Scan(&allowed, &automatic, &calendar, &version))
	require.False(t, allowed, "upgrading must not authorize paid resets")
	require.False(t, automatic, "upgrading must not opt customers into paid resets")
	require.False(t, calendar)
	require.Zero(t, version)
	require.Equal(t, "0", snapshot("SELECT count(*)::text FROM subscription_daily_reset_events"))
	var rewardsEnabled, hasLaunch bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT enabled,launch_at IS NOT NULL FROM welfare_programs WHERE id=1`).Scan(&rewardsEnabled, &hasLaunch))
	require.False(t, rewardsEnabled, "upgrading must not enable welfare awards")
	require.False(t, hasLaunch, "upgrading must not set the welfare spend boundary")
	require.Equal(t, "0", snapshot("SELECT count(*)::text FROM welfare_wallets"), "existing users must not receive synthetic welfare balances")
	require.Equal(t, "0", snapshot("SELECT count(*)::text FROM welfare_subscription_rewards"), "upgrading must not grant draws for historical purchases")

	// The numerical prefix is shared; both complete filenames must be recorded.
	for _, name := range []string{
		"235_group_model_allowlist.sql", customMigration,
		"239_channel_reasoning_effort_multipliers.sql", welfareMigration,
		"240_affiliate_ledger_operation_id.sql", subscriptionRewardsMigration,
		"242_drop_platform_check_constraints.sql", "242_group_i18n.sql",
	} {
		contents, readErr := migrations.FS.ReadFile(name)
		require.NoError(t, readErr)
		var checksum string
		require.NoError(t, db.QueryRowContext(ctx, "SELECT checksum FROM schema_migrations WHERE filename=$1", name).Scan(&checksum))
		require.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte(strings.TrimSpace(string(contents))))), checksum)
	}

	// A second application/startup cannot overwrite user choices or rewrite history.
	_, err = db.ExecContext(ctx, "UPDATE groups SET allow_subscription_day_reset=true WHERE id=$1", groupID)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, "UPDATE user_subscriptions SET auto_daily_reset_enabled=true WHERE id=$1", subscriptionID)
	require.NoError(t, err)
	historyAfterUpgrade := snapshot("SELECT jsonb_agg(to_jsonb(t) ORDER BY filename)::text FROM schema_migrations t")
	require.NoError(t, ApplyMigrations(ctx, db))
	require.JSONEq(t, historyAfterUpgrade, snapshot("SELECT jsonb_agg(to_jsonb(t) ORDER BY filename)::text FROM schema_migrations t"))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT g.allow_subscription_day_reset,s.auto_daily_reset_enabled
		FROM groups g JOIN user_subscriptions s ON s.group_id=g.id WHERE s.id=$1`, subscriptionID).Scan(&allowed, &automatic))
	require.True(t, allowed)
	require.True(t, automatic)
}
