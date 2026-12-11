package repository

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"time"
	"weak"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

// New requests share the existing slot keys, limits and TTL with older
// replicas. Only tagged members promise a periodic heartbeat.
const requestLeasePrefix = "lease:"

type requestSlot struct {
	key    string
	member string
	kind   service.RequestSlotKind
	id     int64

	// Serializes only a lost-lease recovery with this owner's release. Never
	// hold the global registry lock across Redis I/O.
	mu       sync.Mutex
	released bool
}

type requestSlotLeases struct {
	mu sync.Mutex
	// The release closure owns its slot. If the caller loses the closure
	// (e.g. panic), a weak registry cannot renew it forever.
	active map[weak.Pointer[requestSlot]]struct{}
	timer  *time.Timer
}

var _ service.RequestSlotLeaseCache = (*concurrencyCache)(nil)

func (c *concurrencyCache) AcquireRequestSlot(ctx context.Context, kind service.RequestSlotKind, id int64, limit int, requestID string) (*service.AcquireResult, error) {
	slot := &requestSlot{member: requestLeasePrefix + requestID, kind: kind, id: id}
	var release func(context.Context, int64, string) error
	var acquired bool
	var err error
	switch kind {
	case service.RequestSlotAccount:
		slot.key, release = accountSlotKey(id), c.ReleaseAccountSlot
		acquired, err = c.AcquireAccountSlot(ctx, id, limit, slot.member)
	case service.RequestSlotUser:
		slot.key, release = userSlotKey(id), c.ReleaseUserSlot
		acquired, err = c.AcquireUserSlot(ctx, id, limit, slot.member)
	case service.RequestSlotAPIKey:
		slot.key, release = apiKeySlotKey(id), c.ReleaseAPIKeySlot
		err = c.TrackAPIKeySlot(ctx, id, slot.member)
		acquired = err == nil
	default:
		return nil, fmt.Errorf("invalid request slot kind %d", kind)
	}
	if err != nil {
		return nil, err
	}
	if !acquired {
		return &service.AcquireResult{}, nil
	}

	leases := &c.leases
	ref := weak.Make(slot)
	leases.mu.Lock()
	if leases.active == nil {
		leases.active = make(map[weak.Pointer[requestSlot]]struct{})
	}
	leases.active[ref] = struct{}{}
	if leases.timer == nil {
		leases.timer = time.AfterFunc(service.RequestSlotRefreshInterval, c.runSlotRefresh)
	}
	leases.mu.Unlock()

	return &service.AcquireResult{
		Acquired: true,
		ReleaseFunc: sync.OnceFunc(func() {
			leases.mu.Lock()
			delete(leases.active, ref)
			if len(leases.active) == 0 && leases.timer != nil && leases.timer.Stop() {
				leases.timer = nil
			}
			leases.mu.Unlock()
			slot.mu.Lock()
			slot.released = true
			slot.mu.Unlock()
			releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := release(releaseCtx, id, slot.member); err != nil {
				logger.LegacyPrintf("repository.concurrency", "Warning: release request slot %s failed: %v", slot.key, err)
			}
		}),
	}, nil
}

func (c *concurrencyCache) runSlotRefresh() {
	c.refreshRequestSlots()
	leases := &c.leases
	leases.mu.Lock()
	defer leases.mu.Unlock()
	if len(leases.active) == 0 {
		leases.timer = nil
		return
	}
	leases.timer.Reset(service.RequestSlotRefreshInterval)
}

func (c *concurrencyCache) refreshRequestSlots() {
	leases := &c.leases
	leases.mu.Lock()
	slots := make([]*requestSlot, 0, len(leases.active))
	for ref := range leases.active {
		if slot := ref.Value(); slot != nil {
			slots = append(slots, slot)
		} else {
			delete(leases.active, ref)
		}
	}
	leases.mu.Unlock()

	// No lock is held during Redis I/O. The existing ownership check in
	// refreshLiveLeaseScript prevents a late refresh resurrecting a release.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for len(slots) > 0 {
		n := min(len(slots), activeIndexPipelineChunkSize)
		pipe := c.rdb.Pipeline()
		for _, slot := range slots[:n] {
			refreshLiveLeaseScript.Eval(ctx, pipe, []string{slot.key}, c.slotTTLSeconds, slot.member)
		}
		results, err := pipe.Exec(ctx)
		if err != nil {
			logger.LegacyPrintf("repository.concurrency", "Warning: refresh request slots failed: %v", err)
			return
		}
		for i, result := range results {
			cmd, ok := result.(*redis.Cmd)
			if !ok {
				logger.LegacyPrintf("repository.concurrency", "Warning: unexpected slot renewal result %T", result)
				continue
			}
			if renewed, err := cmd.Int(); err == nil && renewed == 0 {
				c.restoreActiveRequestSlot(ctx, slots[i])
			}
		}
		slots = slots[n:]
	}
}

// Redis can lose a slot during a failover or a long process suspension.
// Account for work already running even if other requests have since been
// admitted. A release that wins the race must never be undone.
func (c *concurrencyCache) restoreActiveRequestSlot(ctx context.Context, slot *requestSlot) {
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.released || ctx.Err() != nil {
		return
	}
	if err := trackSlotScript.Run(ctx, c.rdb, []string{slot.key}, c.slotTTLSeconds, slot.member).Err(); err != nil {
		logger.LegacyPrintf("repository.concurrency", "Warning: restore lost request slot %s failed: %v", slot.key, err)
		return
	}
	switch slot.kind {
	case service.RequestSlotAccount:
		c.refreshAccountActiveIndex(ctx, slot.id)
	case service.RequestSlotUser:
		c.refreshUserActiveIndex(ctx, slot.id)
	}
}

// No peer is assumed dead based on a different process ID. A tagged slot
// receives a full renewal window before it can be reclaimed after a crash.
var cleanupAbandonedRequestSlotsScript = redis.NewScript(`
    redis.replicate_commands()
    local now = tonumber(redis.call('TIME')[1])
    local cutoff = now - tonumber(ARGV[1])
    local prefix = ARGV[2]
    local old = redis.call('ZRANGEBYSCORE', KEYS[1], '-inf', cutoff)
    for _, member in ipairs(old) do
        if string.sub(member, 1, string.len(prefix)) == prefix then
            redis.call('ZREM', KEYS[1], member)
        end
    end
    return 1
`)

func (c *concurrencyCache) cleanupAbandonedRequestSlots(ctx context.Context, spec slotIndexSpec) error {
	var cursor uint64
	for {
		entries, next, err := c.rdb.ZScan(ctx, spec.indexKey, cursor, "*", activeIndexPipelineChunkSize).Result()
		if err != nil {
			return fmt.Errorf("read slot index %s: %w", spec.indexKey, err)
		}
		pipe := c.rdb.Pipeline()
		for i := 0; i < len(entries); i += 2 {
			id, err := strconv.ParseInt(entries[i], 10, 64)
			if err != nil || id <= 0 {
				continue
			}
			cleanupAbandonedRequestSlotsScript.Eval(ctx, pipe, []string{spec.slotKey(id)}, int(service.RequestSlotRecoveryWindow/time.Second), requestLeasePrefix)
		}
		if _, err := pipe.Exec(ctx); err != nil {
			return fmt.Errorf("clean up stale slots for %s: %w", spec.indexKey, err)
		}
		if next == 0 {
			return nil
		}
		cursor = next
	}
}
