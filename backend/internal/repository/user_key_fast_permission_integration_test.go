//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUserKeyFastPermission_Repository(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	groups := newGroupRepositoryWithSQL(integrationEntClient, integrationDB)
	keys := newAPIKeyRepositoryWithSQL(integrationEntClient, integrationDB)
	group := mustCreateGroup(t, integrationEntClient, &service.Group{Name: "key-fast-grant", Platform: service.PlatformOpenAI, RateMultiplier: 1})
	user := mustCreateUser(t, integrationEntClient, &service.User{Email: "fast-consent@example.invalid", Concurrency: 5})
	t.Cleanup(func() {
		_, _ = integrationDB.Exec("DELETE FROM api_keys WHERE user_id=$1", user.ID)
		_, _ = integrationDB.Exec("DELETE FROM users WHERE id=$1", user.ID)
		_, _ = integrationDB.Exec("DELETE FROM groups WHERE id=$1", group.ID)
	})
	createKey := func(name string) *service.APIKey {
		k := &service.APIKey{UserID: user.ID, GroupID: &group.ID, Name: name, Key: "sk-consent-" + name, Status: service.StatusActive}
		require.NoError(t, keys.Create(ctx, k))
		return k
	}
	k1, k2 := createKey("K1"), createKey("K2")
	// This second reader keeps its authentication cache and receives no invalidations.
	cfg := &config.Config{APIKeyAuth: config.APIKeyAuthCacheConfig{L1Size: 128, L1TTLSeconds: 300}}
	auth := service.NewAPIKeyService(keys, nil, groups, nil, nil, nil, cfg)
	earlier, err := auth.GetByKey(ctx, k1.Key)
	require.NoError(t, err)
	require.False(t, earlier.IsUserFastEnabled())
	// Ristretto installs a new entry asynchronously. Confirm a cache hit
	// before changing the policy, so this specifically exercises a stale entry.
	require.Eventually(t, func() bool {
		before := auth.AuthLookupMetrics().Total
		_, err := auth.GetByKey(ctx, k1.Key)
		return err == nil && auth.AuthLookupMetrics().Total == before+1
	}, time.Second, time.Millisecond)
	warmLookups := auth.AuthLookupMetrics().Total

	fastOnly := service.APIKeyUpdateFields{UserFastEnabled: true}
	k1.UserFastEnabled = true
	require.ErrorIs(t, keys.Update(ctx, k1, fastOnly), service.ErrUserFastNotAllowed)
	oldGroup, err := groups.GetByIDLite(ctx, group.ID)
	require.NoError(t, err)
	enable := service.GroupPolicyUpdate{AllowUserKeyFast: new(true)}
	require.NoError(t, groups.UpdateWithPolicies(ctx, group, enable))
	oldGroup.Description = "earlier form saved after granting Fast"
	require.NoError(t, groups.Update(ctx, oldGroup))
	require.True(t, oldGroup.AllowUserKeyFast)
	require.NoError(t, keys.Update(ctx, k1, fastOnly))
	opted, err := auth.GetByKey(ctx, k1.Key)
	require.NoError(t, err)
	require.True(t, opted.IsUserFastEnabled())
	turnPriceSnapshot, err := auth.GetByKeyForWSTurnBilling(ctx, k1.Key)
	require.NoError(t, err)
	require.False(t, turnPriceSnapshot.UserFastEnabled, "price refresh should reuse the warm cache without reading the new consent")
	require.False(t, earlier.IsUserFastEnabled(), "in-flight snapshot changed")
	p1, err := keys.GetAPIKeyFastPolicy(ctx, k1.ID)
	require.NoError(t, err)
	require.True(t, p1.AllowUserKeyFast && p1.UserFastEnabled)
	require.False(t, p1.ResponsesPromptCacheKeyEnabled)
	_, err = integrationDB.ExecContext(ctx, "UPDATE groups SET responses_prompt_cache_key_enabled=true WHERE id=$1", group.ID)
	require.NoError(t, err)
	p2, err := keys.GetAPIKeyFastPolicy(ctx, k2.ID)
	require.NoError(t, err)
	require.True(t, p2.AllowUserKeyFast)
	require.True(t, p2.ResponsesPromptCacheKeyEnabled)
	require.False(t, p2.UserFastEnabled)

	// A revoke holding the group row lock must win against an in-flight
	// opt-in that read the old grant, without leaving a dormant paid option.
	tx, err := integrationDB.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	var pid int
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid))
	_, err = tx.ExecContext(ctx, "UPDATE groups SET allow_user_key_fast=false WHERE id=$1", group.ID)
	require.NoError(t, err)
	ch := make(chan error, 1)
	k2.UserFastEnabled = true
	go func() { ch <- keys.Update(ctx, k2, fastOnly) }()
	require.Eventually(t, func() bool {
		var waiting bool
		err := integrationDB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))", pid).Scan(&waiting)
		return err == nil && waiting
	}, 4*time.Second, 10*time.Millisecond)
	require.NoError(t, tx.Commit())
	require.ErrorIs(t, <-ch, service.ErrUserFastNotAllowed)
	revoked, err := auth.GetByKey(ctx, k1.Key)
	require.NoError(t, err)
	require.False(t, revoked.IsUserFastEnabled())
	require.True(t, opted.IsUserFastEnabled(), "previously admitted request lost its snapshot")
	require.Equal(t, warmLookups+2, auth.AuthLookupMetrics().Total, "two policy reads, no full reload or extra WS lookup")
	require.NoError(t, groups.UpdateWithPolicies(ctx, group, enable))
	for _, k := range []*service.APIKey{k1, k2} {
		stored, err := keys.GetByKeyForAuth(ctx, k.Key)
		require.NoError(t, err)
		require.True(t, stored.Group.AllowUserKeyFast)
		require.False(t, stored.UserFastEnabled)
	}
	require.NoError(t, keys.Update(ctx, k1, fastOnly))
	k1.GroupID = nil
	require.NoError(t, keys.Update(ctx, k1, service.APIKeyUpdateFields{GroupID: true}))
	// The binding changed after the service read its copy. Neither direction
	// of a pending UI toggle can write into the new binding.
	stale := *k1
	stale.GroupID = &group.ID
	for _, enabled := range []bool{true, false} {
		stale.UserFastEnabled = enabled
		err = keys.Update(ctx, &stale, service.APIKeyUpdateFields{UserFastEnabled: true, ExpectedGroupID: &group.ID})
		require.ErrorIs(t, err, service.ErrFastGroupChanged)
	}
	k1.GroupID = &group.ID
	require.NoError(t, keys.Update(ctx, k1, service.APIKeyUpdateFields{GroupID: true}))
	stored, err := keys.GetByID(ctx, k1.ID)
	require.NoError(t, err)
	require.False(t, stored.UserFastEnabled)
}
