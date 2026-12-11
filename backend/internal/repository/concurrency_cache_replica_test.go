package repository

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func newSlotTestCache(t *testing.T) (*concurrencyCache, *miniredis.Miniredis) {
	t.Helper()
	server := miniredis.RunT(t)
	server.SetTime(time.Unix(1700000000, 0))
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cache, ok := NewConcurrencyCache(client, 30, 120).(*concurrencyCache)
	require.True(t, ok)
	return cache, server
}

func TestConcurrencyStartupPreservesOtherReplica(t *testing.T) {
	cache, _ := newSlotTestCache(t)
	ctx := context.Background()
	ok, err := cache.AcquireAccountSlot(ctx, 11, 1, "other-1")
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = cache.AcquireUserSlot(ctx, 12, 1, "other-2")
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = cache.IncrementWaitCount(ctx, 12, 1)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = cache.IncrementAccountWaitCount(ctx, 11, 1)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, cache.CleanupStaleProcessSlots(ctx, "starting"))
	ok, err = cache.AcquireAccountSlot(ctx, 11, 1, "starting-1")
	require.NoError(t, err)
	require.False(t, ok, "another replica still owns the account slot")
	ok, err = cache.AcquireUserSlot(ctx, 12, 1, "starting-2")
	require.NoError(t, err)
	require.False(t, ok, "another replica still owns the user slot")
	ok, err = cache.IncrementWaitCount(ctx, 12, 1)
	require.NoError(t, err)
	require.False(t, ok, "another replica is queued")
	ok, err = cache.IncrementAccountWaitCount(ctx, 11, 1)
	require.NoError(t, err)
	require.False(t, ok, "another replica is queued")
}

func TestConcurrencyStartupPreservesUnindexedWaiters(t *testing.T) {
	cache, _ := newSlotTestCache(t)
	ctx := context.Background()
	for _, key := range []string{accountWaitKey(11), waitQueueKey(12)} {
		require.NoError(t, cache.rdb.Set(ctx, key, 2, time.Minute).Err())
	}
	require.NoError(t, cache.CleanupStaleProcessSlots(ctx, "starting"))
	for _, key := range []string{accountWaitKey(11), waitQueueKey(12)} {
		require.Equal(t, "2", cache.rdb.Get(ctx, key).Val())
	}
}

func TestConcurrencyCrashedReplicaStopsBlockingRequests(t *testing.T) {
	cache, server := newSlotTestCache(t)
	ctx := context.Background()
	svc := service.NewConcurrencyService(cache)
	slot, err := svc.AcquireAccountSlot(ctx, 11, 1)
	require.NoError(t, err)
	require.True(t, slot.Acquired)
	defer slot.ReleaseFunc()
	// Simulate a dead process by advancing Redis without any refresh.
	server.SetTime(time.Unix(1700000061, 0))
	server.FastForward(61 * time.Second)
	require.NoError(t, cache.CleanupStaleProcessSlots(ctx, "restarted"))
	replacement, err := svc.AcquireAccountSlot(ctx, 11, 1)
	require.NoError(t, err)
	require.True(t, replacement.Acquired, "a crashed replica must not block traffic for 30 minutes")
	defer replacement.ReleaseFunc()
}

func TestConcurrencyRequestSlotsRenewUntilRelease(t *testing.T) {
	cache, server := newSlotTestCache(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := service.NewConcurrencyService(cache)
	account, err := svc.AcquireAccountSlot(ctx, 11, 1)
	require.NoError(t, err)
	require.True(t, account.Acquired)
	defer account.ReleaseFunc()
	user, err := svc.AcquireUserSlot(ctx, 12, 1)
	require.NoError(t, err)
	require.True(t, user.Acquired)
	defer user.ReleaseFunc()
	releaseKey := svc.TrackAPIKeySlot(ctx, 13)
	defer releaseKey()
	cancel() // the queue context expires before the request
	ctx = context.Background()
	for tick := int64(1); tick <= 91; tick++ {
		server.SetTime(time.Unix(1700000000+tick*20, 0))
		server.FastForward(20 * time.Second)
		cache.refreshRequestSlots()
	}
	accounts, err := cache.GetAccountConcurrencyBatch(ctx, []int64{11})
	require.NoError(t, err)
	require.Equal(t, 1, accounts[11])
	users, err := cache.GetUserConcurrency(ctx, 12)
	require.NoError(t, err)
	require.Equal(t, 1, users)
	keys, err := cache.GetAPIKeyConcurrencyBatch(ctx, []int64{13})
	require.NoError(t, err)
	require.Equal(t, 1, keys[13])
	account.ReleaseFunc()
	user.ReleaseFunc()
	releaseKey()
	users, err = cache.GetUserConcurrency(ctx, 12)
	require.NoError(t, err)
	require.Zero(t, users)
	accounts, err = cache.GetAccountConcurrencyBatch(ctx, []int64{11})
	require.NoError(t, err)
	require.Zero(t, accounts[11])
	keys, err = cache.GetAPIKeyConcurrencyBatch(ctx, []int64{13})
	require.NoError(t, err)
	require.Zero(t, keys[13])
}

func TestConcurrencyLeaseRecoveryKeepsLiveMembersAndConfiguredTTL(t *testing.T) {
	cache, server := newSlotTestCache(t)
	svc := service.NewConcurrencyService(cache)
	ctx := context.Background()
	slot, err := svc.AcquireAccountSlot(ctx, 11, 2)
	require.NoError(t, err)
	require.True(t, slot.Acquired)
	defer slot.ReleaseFunc()
	key := accountSlotKey(11)
	require.Equal(t, 30*time.Minute, server.TTL(key))
	require.NoError(t, cache.rdb.ZAdd(ctx, key, redis.Z{Member: requestLeasePrefix + "dead", Score: 1700000000}).Err())
	for tick := int64(1); tick <= 3; tick++ {
		server.SetTime(time.Unix(1700000000+20*tick, 0))
		server.FastForward(20 * time.Second)
		cache.refreshRequestSlots()
	}
	require.NoError(t, cache.CleanupStaleProcessSlots(ctx, "new-process"))
	count, err := cache.GetAccountConcurrency(ctx, 11)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	require.Equal(t, 30*time.Minute, server.TTL(key))
	require.ErrorIs(t, cache.rdb.ZScore(ctx, key, requestLeasePrefix+"dead").Err(), redis.Nil)
	members, err := cache.rdb.ZRange(ctx, key, 0, -1).Result()
	require.NoError(t, err)
	require.Len(t, members, 1)
	slot.ReleaseFunc()
	// A Redis pipeline prepared before ReleaseFunc must not recreate the member.
	renewed, err := refreshLiveLeaseScript.Run(ctx, cache.rdb, []string{key}, cache.slotTTLSeconds, members[0]).Int()
	require.NoError(t, err)
	require.Zero(t, renewed)
	require.False(t, server.Exists(key))
	cache.leases.mu.Lock()
	defer cache.leases.mu.Unlock()
	require.Empty(t, cache.leases.active)
	require.Nil(t, cache.leases.timer)
}

func TestConcurrencyLeaseRecoveryAfterRedisDataLoss(t *testing.T) {
	cache, server := newSlotTestCache(t)
	svc := service.NewConcurrencyService(cache)
	ctx := t.Context()
	owner, err := svc.AcquireAccountSlot(ctx, 11, 1)
	require.NoError(t, err)
	require.True(t, owner.Acquired)
	defer owner.ReleaseFunc()
	var slot *requestSlot
	cache.leases.mu.Lock()
	for ref := range cache.leases.active {
		slot = ref.Value()
	}
	cache.leases.mu.Unlock()
	require.NotNil(t, slot)
	server.FlushAll()
	// A second replica may have already filled the gap while Redis was down.
	acquired, err := cache.AcquireAccountSlot(ctx, 11, 1, "other")
	require.NoError(t, err)
	require.True(t, acquired)
	cache.refreshRequestSlots()
	count, err := cache.GetAccountConcurrency(ctx, 11)
	require.NoError(t, err)
	require.Equal(t, 2, count, "both actual forwards must be visible after recovery")
	owner.ReleaseFunc()
	cache.restoreActiveRequestSlot(ctx, slot)
	require.Equal(t, []string{"other"}, cache.rdb.ZRange(ctx, accountSlotKey(11), 0, -1).Val())
}

func TestConcurrencyDroppedReleaseStopsRenewing(t *testing.T) {
	cache, server := newSlotTestCache(t)
	svc := service.NewConcurrencyService(cache)
	ctx := context.Background()
	func() {
		abandoned, err := svc.AcquireUserSlot(ctx, 12, 1)
		require.NoError(t, err)
		require.True(t, abandoned.Acquired)
		// Simulate an early exit that lost the release closure.
	}()
	require.Eventually(t, func() bool {
		runtime.GC()
		cache.refreshRequestSlots()
		cache.leases.mu.Lock()
		defer cache.leases.mu.Unlock()
		return len(cache.leases.active) == 0
	}, 3*time.Second, 10*time.Millisecond)
	server.FastForward(30 * time.Minute)
	require.False(t, server.Exists(userSlotKey(12)))
}
