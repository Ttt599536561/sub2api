package service

import (
	"context"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/google/uuid"
)

// InflightBalanceReservationCache 余额在途预留的缓存能力（可选）。
// BillingCache 的 Redis 实现同时实现此接口；未实现时在途预留自动关闭（fail-open）。
type InflightBalanceReservationCache interface {
	// ReserveInflightBalance 原子地：清理过期预留；若用户已有在途预留且
	// balance - sum(在途) < amount 则拒绝；否则登记 requestID 的预留（ttl 后自动失效）。
	// 返回是否放行以及登记前的在途合计。
	ReserveInflightBalance(ctx context.Context, userID int64, requestID string, amount, balance float64, ttl time.Duration) (bool, float64, error)
	// ReleaseInflightBalance 释放 requestID 的预留（幂等）。
	ReleaseInflightBalance(ctx context.Context, userID int64, requestID string) error
}

// InflightScopeReservationCache 订阅 / API Key 维度在途预留的缓存能力（可选），用于扣费前即可确定金额的费用；
// 未实现时这两个维度不登记预留（fail-open），准入仍按库中用量校验。
type InflightScopeReservationCache interface {
	// ReserveInflightScope 原子地清理 scope 下的过期预留并登记 requestID 的预留（ttl 后自动失效），
	// 返回登记前该 scope 下其他在途预留的合计。
	ReserveInflightScope(ctx context.Context, scope, requestID string, amount float64, ttl time.Duration) (float64, error)
	// ReleaseInflightScope 释放 scope 下 requestID 的预留（幂等）。
	ReleaseInflightScope(ctx context.Context, scope, requestID string) error
}

// Supplement credit is monetary state: its holds must survive long requests.
type InflightScopeReservationRenewer interface {
	RenewInflightScope(context.Context, string, string, time.Duration) (bool, error)
}

// InflightBalanceReservationRenewer 可选：续期仍存活的预留（流式长请求期间防止 TTL 过期）。
type InflightBalanceReservationRenewer interface {
	// RenewInflightBalance 若 requestID 仍存在则把其过期时间推迟到 now+ttl；返回是否仍存在。
	RenewInflightBalance(ctx context.Context, userID int64, requestID string, ttl time.Duration) (bool, error)
}

const (
	defaultInflightReservationTTL          = 15 * time.Minute
	defaultInflightDefaultMaxTokens        = 8192
	defaultInflightMultiTurnMaxInputTokens = 200000
	inflightReservationReleaseTimeout      = 2 * time.Second
	inflightReservationReserveTimeout      = 2 * time.Second
	inflightReservationRenewTimeout        = 2 * time.Second
	inflightInputBytesPerTokenEstimate     = 4
	inflightUnpricedLogInterval            = time.Minute
)

// InflightReservation 一次请求的在途预留句柄。
//
// 生命周期（引用计数，归零时释放一次）：
//   - 创建时持有 1 个「handler」引用，并启动续期协程（每 ttl/3 续期一次）。
//   - handler 提交计费任务时通过 Acquire 再取一个引用，由计费任务在余额缓存
//     实际扣减之后归还（任务被丢弃时由提交方立即归还）。
//   - handler 返回时调用 HandlerDone：停止续期并归还 handler 引用。
//
// 因此预留会一直保持到「handler 结束 且 所有计费任务已完成扣减」，
// 从而消除「handler 已返回、异步计费尚未落地」窗口内的透支。handler 结束后
// 不再续期，所以最长持有时间受 TTL 约束（计费任务卡死时预留自动过期）。
// 所有方法对 nil 接收者安全。
type InflightReservation struct {
	// cache 为 nil 表示未登记余额维度的预留。
	cache     InflightBalanceReservationCache
	userID    int64
	requestID string
	amount    float64
	ttl       time.Duration
	// Supplement holds continue renewing while an async billing owner remains.
	// Legacy cash reservations retain their existing handler-scoped renewal.
	renewUntilReleased    bool
	supplementHoldRepo    SubscriptionSupplementReservationRepository
	supplementTransferred atomic.Bool
	// scopes 是同一金额在订阅 / API Key 维度登记的预留（与余额维度共用 requestID），不续期。
	scopeCache InflightScopeReservationCache
	scopes     []string

	refs        atomic.Int64
	releaseOnce sync.Once
	stopOnce    sync.Once
	closeOnce   sync.Once
	stopRenew   chan struct{}
	renewDone   chan struct{}
}

// Amount 预留金额。
func (r *InflightReservation) Amount() float64 {
	if r == nil {
		return 0
	}
	return r.amount
}

// Acquire 为一个异步计费任务增加引用；返回的 done 幂等，必须在任务结束（或被丢弃）时调用。
// 预留已释放时返回 no-op。
func (r *InflightReservation) Acquire() func() {
	if r == nil {
		return noopRelease
	}
	for {
		cur := r.refs.Load()
		if cur <= 0 {
			return noopRelease
		}
		if r.refs.CompareAndSwap(cur, cur+1) {
			break
		}
	}
	var once sync.Once
	return func() { once.Do(r.decRef) }
}

// HandlerDone handler 结束：停止续期并归还 handler 引用（幂等）。
func (r *InflightReservation) HandlerDone() {
	if r == nil {
		return
	}
	r.stopOnce.Do(func() {
		if !r.renewUntilReleased {
			r.stopRenewal()
		}
		r.decRef()
	})
}

// Release 立即释放预留（幂等），不论引用计数。
func (r *InflightReservation) Release() {
	if r == nil {
		return
	}
	r.stopRenewal()
	r.releaseOnce.Do(func() {
		r.refs.Store(0)
		relCtx, relCancel := context.WithTimeout(context.Background(), inflightReservationReleaseTimeout)
		defer relCancel()
		if r.supplementHoldRepo != nil && !r.supplementTransferred.Load() {
			if err := r.supplementHoldRepo.ReleaseSubscriptionSupplementReservation(relCtx, r.requestID); err != nil {
				logger.LegacyPrintf("service.billing_cache", "Warning: durable supplement hold release failed (expires by ttl): %v", err)
			}
		}
		if r.cache != nil {
			if err := r.cache.ReleaseInflightBalance(relCtx, r.userID, r.requestID); err != nil {
				logger.LegacyPrintf("service.billing_cache", "Warning: inflight reservation release failed for user %d (expires by ttl): %v", r.userID, err)
			}
		}
		for _, scope := range r.scopes {
			if err := r.scopeCache.ReleaseInflightScope(relCtx, scope, r.requestID); err != nil {
				logger.LegacyPrintf("service.billing_cache", "Warning: inflight reservation release failed for %s (expires by ttl): %v", scope, err)
			}
		}
	})
}

func (r *InflightReservation) decRef() {
	if r.refs.Add(-1) <= 0 {
		r.Release()
	}
}

func (r *InflightReservation) stopRenewal() {
	if r.stopRenew == nil {
		return
	}
	r.closeOnce.Do(func() { close(r.stopRenew) })
	<-r.renewDone
}

func (r *InflightReservation) startRenewal(renewer InflightBalanceReservationRenewer) {
	r.startRenewalCallback(func(ctx context.Context) (bool, error) {
		return renewer.RenewInflightBalance(ctx, r.userID, r.requestID, r.ttl)
	})
}

func (r *InflightReservation) startRenewalCallback(renew func(context.Context) (bool, error)) {
	interval := r.ttl / 3
	if interval < 10*time.Millisecond {
		interval = 10 * time.Millisecond
	}
	r.stopRenew = make(chan struct{})
	r.renewDone = make(chan struct{})
	go func() {
		defer close(r.renewDone)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-r.stopRenew:
				return
			case <-ticker.C:
				ctx, cancel := context.WithTimeout(context.Background(), inflightReservationRenewTimeout)
				alive, err := renew(ctx)
				cancel()
				if err != nil {
					logger.LegacyPrintf("service.billing_cache", "Warning: inflight reservation renew failed for user %d: %v", r.userID, err)
					continue
				}
				if !alive {
					return
				}
			}
		}
	}()
}

type inflightReservationCtxKey struct{}

// WithInflightReservation 把预留句柄挂到 context 上，供计费任务提交时交接。
func WithInflightReservation(ctx context.Context, r *InflightReservation) context.Context {
	if r == nil {
		return ctx
	}
	return WithSubscriptionSupplementHoldID(context.WithValue(ctx, inflightReservationCtxKey{}, r), r.SupplementHoldID())
}

// InflightReservationFromContext 读取 context 中的预留句柄（可能为 nil）。
func InflightReservationFromContext(ctx context.Context) *InflightReservation {
	if ctx == nil {
		return nil
	}
	r, _ := ctx.Value(inflightReservationCtxKey{}).(*InflightReservation)
	return r
}

func noopRelease() {}

func (s *BillingCacheService) inflightReservationConfig() (config.InflightReservationConfig, bool) {
	if s == nil || s.cfg == nil {
		return config.InflightReservationConfig{}, false
	}
	cfg := s.cfg.Billing.InflightReservation
	if !cfg.Enabled || s.cfg.RunMode == config.RunModeSimple {
		return cfg, false
	}
	return cfg, true
}

// InflightReservationEnabled 是否启用余额在途预留。
func (s *BillingCacheService) InflightReservationEnabled() bool {
	_, ok := s.inflightReservationConfig()
	return ok
}

// InflightReservationFailClosedOnUnpriced 无法估算费用时是否拒绝请求（默认 false = fail-open）。
func (s *BillingCacheService) InflightReservationFailClosedOnUnpriced() bool {
	cfg, ok := s.inflightReservationConfig()
	return ok && cfg.FailClosedOnUnpriced
}

// ReserveInflightBalance 简化封装：返回释放函数，不续期、不做计费交接（预留最长存活 TTL）。
func (s *BillingCacheService) ReserveInflightBalance(ctx context.Context, user *User, group *Group, subscription *UserSubscription, estimate float64) (func(), error) {
	r, err := s.reserveInflight(ctx, user, group, subscription, estimate, false, true)
	if err != nil {
		return noopRelease, err
	}
	if r == nil {
		return noopRelease, nil
	}
	return r.Release, nil
}

// ReserveInflight 在余额模式下为本次请求登记在途预留。
//
// 必须在 CheckBillingEligibility 通过后调用。返回的句柄可能为 nil（未预留）；
// 调用方须在 handler 结束时调用 HandlerDone（nil 安全）。
//
// 以下情况直接放行且不登记预留（fail-open，保持旧行为）：
// 开关关闭 / 简易模式 / 订阅模式 / estimate <= 0 / 缓存不支持 / 余额读取失败 / Redis 执行失败。
// 仅当 Redis 明确判定 缓存余额 - 在途合计 < estimate（且已有在途请求）时返回 ErrInsufficientBalance。
func (s *BillingCacheService) ReserveInflight(ctx context.Context, user *User, group *Group, subscription *UserSubscription, estimate float64) (*InflightReservation, error) {
	return s.reserveInflight(ctx, user, group, subscription, estimate, true, true)
}

// inflightSubscriptionScope / inflightAPIKeyScope 是订阅 / API Key 维度在途预留的 scope 名。
func inflightSubscriptionScope(subscriptionID int64) string {
	return "sub:" + strconv.FormatInt(subscriptionID, 10)
}

func inflightAPIKeyScope(apiKeyID int64) string {
	return "apikey:" + strconv.FormatInt(apiKeyID, 10)
}

// reserveInflightScope 在 scope 维度为 amount 登记在途预留并挂到 res 上（res 为 nil 时新建句柄），
// 返回句柄与登记前该 scope 下其他在途预留的合计。开关关闭 / 缓存不支持 / Redis 执行失败时不登记（fail-open），合计按 0。
func (s *BillingCacheService) reserveInflightScope(ctx context.Context, res *InflightReservation, userID int64, scope string, amount float64) (*InflightReservation, float64) {
	cfg, ok := s.inflightReservationConfig()
	if !ok {
		return res, 0
	}
	sc, ok := s.cache.(InflightScopeReservationCache)
	if !ok || sc == nil {
		return res, 0
	}
	if res == nil {
		ttl := defaultInflightReservationTTL
		if cfg.TTLSeconds > 0 {
			ttl = time.Duration(cfg.TTLSeconds) * time.Second
		}
		res = &InflightReservation{userID: userID, requestID: uuid.NewString(), amount: amount, ttl: ttl}
		res.refs.Store(1)
	}
	reserveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), inflightReservationReserveTimeout)
	pending, err := sc.ReserveInflightScope(reserveCtx, scope, res.requestID, amount, res.ttl)
	cancel()
	if err != nil {
		logger.LegacyPrintf("service.billing_cache", "Warning: inflight reservation failed for %s (fail-open): %v", scope, err)
		return res, 0
	}
	res.scopeCache = sc
	res.scopes = append(res.scopes, scope)
	return res, pending
}

func (s *BillingCacheService) reserveInflight(ctx context.Context, user *User, group *Group, subscription *UserSubscription, estimate float64, renew, capped bool) (*InflightReservation, error) {
	if s != nil && (s.cfg == nil || s.cfg.RunMode != config.RunModeSimple) && group != nil && group.IsSubscriptionType() && subscription.HasSubscriptionSupplement() {
		return s.reserveSubscriptionSupplement(ctx, user, group, subscription, estimate)
	}
	cfg, ok := s.inflightReservationConfig()
	if !ok || user == nil {
		return nil, nil
	}
	if group != nil && group.IsSubscriptionType() && subscription != nil {
		return nil, nil
	}
	if capped && cfg.MaxReservationUSD > 0 && estimate > cfg.MaxReservationUSD {
		estimate = cfg.MaxReservationUSD
	}
	if estimate <= 0 || math.IsNaN(estimate) || math.IsInf(estimate, 0) {
		return nil, nil
	}
	rc, ok := s.cache.(InflightBalanceReservationCache)
	if !ok || rc == nil {
		return nil, nil
	}

	balance, err := s.GetUserBalance(ctx, user.ID)
	if err != nil {
		logger.LegacyPrintf("service.billing_cache", "Warning: inflight reservation balance read failed for user %d (fail-open): %v", user.ID, err)
		return nil, nil
	}

	ttl := defaultInflightReservationTTL
	if cfg.TTLSeconds > 0 {
		ttl = time.Duration(cfg.TTLSeconds) * time.Second
	}
	requestID := uuid.NewString()
	reserveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), inflightReservationReserveTimeout)
	allowed, inflight, err := rc.ReserveInflightBalance(reserveCtx, user.ID, requestID, estimate, balance, ttl)
	cancel()
	if err != nil {
		logger.LegacyPrintf("service.billing_cache", "Warning: inflight reservation failed for user %d (fail-open): %v", user.ID, err)
		return nil, nil
	}
	if !allowed && s.userRepo != nil {
		// A credit followed by a delayed cache debit can leave a positive but
		// understated balance. Recheck a rejection against a fresh DB snapshot;
		// retry atomically so concurrent reservations are still included. Do not
		// refill Redis here or replace the existing rejection if the read fails.
		freshBalance, refreshErr := s.loadUserBalanceWithoutCache(ctx, user.ID)
		if refreshErr == nil && freshBalance > balance && !math.IsInf(freshBalance, 0) {
			balance = freshBalance
			retryCtx, retryCancel := context.WithTimeout(context.WithoutCancel(ctx), inflightReservationReserveTimeout)
			allowed, inflight, err = rc.ReserveInflightBalance(retryCtx, user.ID, requestID, estimate, balance, ttl)
			retryCancel()
			if err != nil {
				logger.LegacyPrintf("service.billing_cache", "Warning: inflight reservation retry failed for user %d (fail-open): %v", user.ID, err)
				return nil, nil
			}
		}
	}
	if !allowed {
		logger.LegacyPrintf("service.billing_cache", "inflight reservation rejected: user=%d balance=%.6f inflight=%.6f estimate=%.6f", user.ID, balance, inflight, estimate)
		return nil, ErrInsufficientBalance
	}

	r := &InflightReservation{cache: rc, userID: user.ID, requestID: requestID, amount: estimate, ttl: ttl}
	r.refs.Store(1)
	if renewer, ok := s.cache.(InflightBalanceReservationRenewer); renew && ok && renewer != nil {
		r.startRenewal(renewer)
	}
	return r, nil
}

// ============================================
// 费用估算
// ============================================

// InflightEstimateKind 估算口径。
type InflightEstimateKind int

const (
	// InflightEstimateToken 文本/对话类：输入估算 + 输出上限（按次渠道定价时按次计）。
	InflightEstimateToken InflightEstimateKind = iota
	// InflightEstimateImage 图片生成：按张计（取所有尺寸档最高单价）。
	InflightEstimateImage
	// InflightEstimatePerRequest 按次类（独立搜索等）：仅按渠道/分组按次价与搜索附加费，不做 token 估算。
	InflightEstimatePerRequest
	// InflightEstimateVideo 视频生成：按秒 × 条数（分组/模型视频价）。
	InflightEstimateVideo
	// InflightEstimateAudio 语音（tts/stt/realtime）：按 AudioMode/AudioUnits 计。
	InflightEstimateAudio
)

// InflightEstimateRequest 单请求估算输入。
type InflightEstimateRequest struct {
	Model     string
	BodyBytes int
	MaxTokens int
	Kind      InflightEstimateKind
	// Reasoning fields are captured after ingress rewriting and before any
	// account-specific conversion. Do not substitute the client's audit value.
	ReasoningEffort     string
	NestedReasoning     bool
	ReasoningMode       string
	PersistentReasoning bool // Public Responses reasoning.experimental.persistent object.
	persistentUpdate    bool // A disabled input update is active only on GPT-6.3.
	OutputEffort        string
	ThinkingType        string
	// SkipForcedServiceTier retains standard token estimates for dedicated non-generation endpoints.
	SkipForcedServiceTier bool
	// OpenAIHTTPResponses distinguishes HTTP body transformations from WS and Chat routes.
	OpenAIHTTPResponses bool
	// ImageOnlyRequest exempts flat image fees, not token prices, from forced Ultrafast.
	ImageOnlyRequest bool
	// ImageToolModel may survive the image bridge instead of the account-mapped model.
	ImageToolModel string
	// OpenAICompactPath selects the legacy compact route; native fallback keeps the normal first attempt.
	OpenAICompactPath        bool
	OpenAICompactionFallback bool
	// OpenAIRequiredCapability is the capability used to select a Responses account.
	OpenAIRequiredCapability OpenAIEndpointCapability
	// Turns 多轮服务端循环（如 video_read）的最大推理轮次数；<=1 表示普通单轮。
	Turns int
	// ExtraTurnBodyBytes 后续轮次（turn >= 1）附加的帧/工具上下文预算字节数。
	ExtraTurnBodyBytes int
	// ServiceTier 请求声明的服务层级（如 priority / fast），用于在单轮和多轮估算中计入高阶层倍率。
	ServiceTier string
	// Units 按次/按张数量（<=0 视为 1）。
	Units int
	// SearchCalls 叠加的搜索次数（按分组 search_price_per_1k 计）。
	SearchCalls int
	// 视频：分辨率与时长（秒）。
	VideoResolution      string
	VideoDurationSeconds int
	// 音频：模式（tts/stt/realtime）与计量单位（百万字符/小时/分钟）。
	AudioMode  string
	AudioUnits float64
}

// inflightEstimateDeps 两种网关 service 共用的估算依赖。
type inflightEstimateDeps struct {
	cfg            *config.Config
	billing        *BillingService
	resolver       *ModelPricingResolver
	resolveMapping func(ctx context.Context, groupID int64, model string) ChannelMappingResult
	channel        *ChannelService
	snapshot       *SchedulerSnapshotService
	gateway        *GatewayService
	openAI         *OpenAIGatewayService
	userGroupRate  func(ctx context.Context, userID, groupID int64, groupDefault float64) float64
	// accountMappedModels 返回调度器可选账号对 model 的账号级映射结果（去重，不含 model 本身）。
	// 准入时账号尚未选定，计费侧 billableModelWithFallback 会回退到实际转发模型（UpstreamModel，
	// 即账号映射后的模型），因此这里取所有候选映射模型的最高估算。
	// 在候选无法定价或 composite 分组时调用；实现只读调度器快照，
	// 不在请求路径上直接查库，也不按模型名缓存（内存不随请求模型名增长）。
	accountMappedModels func(ctx context.Context, apiKey *APIKey, model string) []string
	// imageRouteModels lists the possible forwarded models only when every account retains an image route.
	imageRouteModels func(ctx context.Context, apiKey *APIKey, model string) []string
}

// inflightSnapshotLister 调度器快照读取（与账号选择同源：Redis 快照，未命中时由快照服务自身回源并回填）。
type inflightSnapshotLister func(ctx context.Context, groupID *int64, platform string, hasForcePlatform bool) ([]Account, error)

// inflightAccountMappedModelsFromSnapshot 基于调度器快照在内存中匹配账号级映射（支持通配规则）。
// resolvePlatform 返回可能携带 composite 池决策的 ctx 及目标平台；无分组 API Key 使用调度器的未分组账号池（groupID=nil）。
func inflightAccountMappedModelsFromSnapshot(list inflightSnapshotLister, resolvePlatform func(ctx context.Context, apiKey *APIKey, model string) (context.Context, string, bool, bool)) func(ctx context.Context, apiKey *APIKey, model string) []string {
	if list == nil || resolvePlatform == nil {
		return nil
	}
	return func(ctx context.Context, apiKey *APIKey, model string) []string {
		model = strings.TrimSpace(model)
		if apiKey == nil || model == "" {
			return nil
		}
		resolvedCtx, platform, forced, ok := resolvePlatform(ctx, apiKey, model)
		if !ok || platform == "" {
			return nil
		}
		accounts, err := list(resolvedCtx, apiKey.GroupID, platform, forced)
		if err != nil {
			return nil
		}
		return accountMappedModelsFrom(accounts, model)
	}
}

func inflightImageRouteModelsFromSnapshot(list inflightSnapshotLister, resolvePlatform func(context.Context, *APIKey, string) (context.Context, string, bool, bool)) func(context.Context, *APIKey, string) []string {
	return func(ctx context.Context, apiKey *APIKey, model string) []string {
		if list == nil || resolvePlatform == nil || apiKey == nil || !isOpenAIImageGenerationModel(model) {
			return nil
		}
		resolvedCtx, platform, forced, ok := resolvePlatform(ctx, apiKey, model)
		if !ok || platform != PlatformOpenAI {
			return nil
		}
		accounts, err := list(resolvedCtx, apiKey.GroupID, platform, forced)
		if err != nil {
			return nil
		}
		var models []string
		seen := make(map[string]bool)
		for i := range accounts {
			account := &accounts[i]
			if account.Platform != PlatformOpenAI || account.IsOpenAIPassthroughEnabled() {
				return nil
			}
			upstream := resolveOpenAIAccountUpstreamModelForRequest(account, model, false)
			// Only native Responses forwarding runs the image-only model bridge.
			if !isOpenAIImageGenerationModel(upstream) || resolveUpstreamProtocol(account, APIProtocolResponses, upstream, nil) != APIProtocolResponses {
				return nil
			}
			if !seen[upstream] {
				models = append(models, upstream)
				seen[upstream] = true
			}
		}
		return models
	}
}

func accountMappedModelsFrom(accounts []Account, model string) []string {
	var seen map[string]struct{}
	var out []string
	for i := range accounts {
		mapped, matched := accounts[i].ResolveMappedModel(model)
		mapped = strings.TrimSpace(mapped)
		if !matched || mapped == "" || mapped == model {
			continue
		}
		if seen == nil {
			seen = map[string]struct{}{}
		}
		if _, dup := seen[mapped]; dup {
			continue
		}
		seen[mapped] = struct{}{}
		out = append(out, mapped)
	}
	return out
}

var inflightUnpricedLastLog atomic.Int64

func logInflightUnpriced(model string, groupID *int64) {
	now := time.Now().UnixNano()
	last := inflightUnpricedLastLog.Load()
	if now-last < int64(inflightUnpricedLogInterval) || !inflightUnpricedLastLog.CompareAndSwap(last, now) {
		return
	}
	var gid int64
	if groupID != nil {
		gid = *groupID
	}
	logger.LegacyPrintf("service.billing_cache", "Warning: incomplete inflight pricing for model=%q group=%d (throttled log)", model, gid)
}

// inflightBillingModelCandidates 与计费路径一致地挑选计费模型：
// 返回 primary（计费侧首选的计费模型）与 fallbacks（计费侧 billableModelWithFallback
// 在首选模型查无价时回退到的实际转发模型：渠道映射模型 → 账号级映射模型）。
//   - channel_mapped（默认）→ 映射后模型（同时估算请求模型，取较高者）；
//   - requested → 请求模型；
//   - upstream / response_model 在准入时未知 → 取请求模型与映射模型两者较高估算。
func inflightBillingModelCandidates(ctx context.Context, deps inflightEstimateDeps, apiKey *APIKey, model string) (primary, fallbacks []string, upstreamInput, fixedBillingModel string) {
	upstreamInput = model
	primary = []string{model}
	if apiKey == nil || apiKey.GroupID == nil {
		return primary, nil, upstreamInput, fixedBillingModel
	}
	// Composite WebSocket ingress retains the public alias in the frame, while
	// forwarding and billing use the already-resolved route before channel and
	// account mappings. HTTP ingress may already have rewritten model to that
	// route target. Do not resolve a new route here or use a stale decision for
	// another model (for example after a group fallback).
	if apiKey.Group != nil && apiKey.Group.Platform == PlatformComposite {
		if routed, ok := ResolvedUpstreamModelFromContext(ctx); ok {
			public, _ := RequestedPublicModelFromContext(ctx)
			if model == public || model == routed {
				upstreamInput = routed
				if routed != model {
					primary = append(primary, routed)
				}
			}
		}
	}
	if deps.resolveMapping != nil {
		m := deps.resolveMapping(ctx, *apiKey.GroupID, upstreamInput)
		// RecordUsage pins requested pricing even for identity routes. Channel
		// pricing pins a model only when the handler actually rewrites the name.
		switch m.BillingModelSource {
		case BillingModelSourceRequested:
			fixedBillingModel = model
		case BillingModelSourceChannelMapped:
			if m.Mapped && m.MappedModel != model {
				fixedBillingModel = m.MappedModel
			}
		}
		if mapped := m.MappedModel; mapped != "" && mapped != upstreamInput {
			upstreamInput = mapped
			if m.BillingModelSource == BillingModelSourceRequested {
				fallbacks = append(fallbacks, mapped)
			} else {
				primary = append([]string{mapped}, primary...)
			}
		}
	}
	return primary, fallbacks, upstreamInput, fixedBillingModel
}

func inflightPricingAt(ctx context.Context) time.Time {
	if ts := RequestPricingAtFromContext(ctx); !ts.IsZero() {
		return ts
	}
	return timezone.Now()
}

func (d inflightEstimateDeps) rates(ctx context.Context, apiKey *APIKey, pricingAt time.Time) (text, image float64) {
	rate := 1.0
	if d.cfg != nil && d.cfg.Default.RateMultiplier > 0 {
		rate = d.cfg.Default.RateMultiplier
	}
	if apiKey != nil && apiKey.GroupID != nil && apiKey.Group != nil {
		rate = apiKey.Group.RateMultiplier
		if d.userGroupRate != nil && apiKey.User != nil {
			rate = d.userGroupRate(ctx, apiKey.User.ID, *apiKey.GroupID, rate)
		}
	}
	return computePeakAwareMultipliers(apiKey, rate, pricingAt)
}

func tokenCounts(cfg config.InflightReservationConfig, bodyBytes, maxTokens int) (int, int) {
	inputTokens := 0
	if bodyBytes > 0 {
		inputTokens = bodyBytes / inflightInputBytesPerTokenEstimate
	}
	if cfg.MaxInputTokens > 0 && inputTokens > cfg.MaxInputTokens {
		inputTokens = cfg.MaxInputTokens
	}
	outputTokens := maxTokens
	if outputTokens <= 0 {
		outputTokens = cfg.DefaultMaxTokens
		if outputTokens <= 0 {
			outputTokens = defaultInflightDefaultMaxTokens
		}
	}
	if cfg.MaxOutputTokens > 0 && outputTokens > cfg.MaxOutputTokens {
		outputTokens = cfg.MaxOutputTokens
	}
	return inputTokens, outputTokens
}

func maxPerRequestPrice(resolved *ResolvedPricing) float64 {
	if resolved == nil {
		return 0
	}
	p := resolved.DefaultPerRequestPrice
	for _, tier := range resolved.RequestTiers {
		if tier.PerRequestPrice != nil && *tier.PerRequestPrice > p {
			p = *tier.PerRequestPrice
		}
	}
	return p
}

func satAddInt(a, b int) int {
	if a <= 0 {
		return b
	}
	if b <= 0 {
		return a
	}
	if a > math.MaxInt-b {
		return math.MaxInt
	}
	return a + b
}

func satMulInt(a, b int) int {
	if a <= 0 || b <= 0 {
		return 0
	}
	if a > math.MaxInt/b {
		return math.MaxInt
	}
	return a * b
}

func validCost(v float64) bool { return v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) }

// explicitlyFreeInflightMedia distinguishes configured zero prices from missing
// token prices and unsupported audio modes. Search is only a complete price for
// standalone requests; a free surcharge cannot price an unknown token model.
func explicitlyFreeInflightMedia(apiKey *APIKey, model string, req InflightEstimateRequest, resolved *ResolvedPricing) bool {
	if apiKey == nil || apiKey.Group == nil {
		return false
	}
	group := apiKey.Group
	isZero := func(price *float64) bool { return price != nil && *price == 0 }
	configuredToken := resolved != nil && resolved.Mode == BillingModeToken &&
		(resolved.Source == PricingSourceGroup || resolved.Source == PricingSourceChannel)
	switch req.Kind {
	case InflightEstimateImage:
		// Explicit token rules supersede flat image prices at settlement. The
		// estimate checks every size tier, so each applicable tier must explicitly be free.
		return !configuredToken && isZero(group.ImagePrice1K) && isZero(group.ImagePrice2K) && isZero(group.ImagePrice4K) &&
			((group.ImagePrice8K == nil && !isGeminiNanoBanana3Model(model)) || isZero(group.ImagePrice8K))
	case InflightEstimateVideo:
		return !configuredToken && isZero(group.GetVideoPriceForModel(model, req.VideoResolution))
	case InflightEstimateAudio:
		switch strings.ToLower(req.AudioMode) {
		case "tts":
			return isZero(group.AudioTTSPricePerMillionChars)
		case "stt":
			return isZero(group.AudioSTTPricePerHour)
		case "realtime":
			return isZero(group.AudioRealtimePricePerMin)
		}
	case InflightEstimatePerRequest:
		return req.SearchCalls > 0 && isZero(group.SearchPricePer1k)
	}
	return false
}

func inflightImageTiers(cfg *ImagePriceConfig, model string) []string {
	tiers := []string{ImageBillingSize1K, ImageBillingSize2K, ImageBillingSize4K}
	if (cfg != nil && cfg.Price8K != nil) || isGeminiNanoBanana3Model(model) {
		tiers = append(tiers, ImageBillingSize8K)
	}
	return tiers
}

// flatImageEstimate follows calculateOpenAIImageCost's precedence for each size.
// A configured token model, or an unknown image price, keeps the usual estimate.
func (d inflightEstimateDeps) flatImageEstimate(ctx context.Context, apiKey *APIKey, model string, units int, imageRate float64) (float64, bool) {
	if d.billing == nil || d.resolver == nil {
		return 0, false
	}
	resolved := d.resolver.Resolve(ctx, PricingInput{Model: model, GroupID: apiKey.GroupID, Group: apiKey.Group})
	configured := resolved.Source == PricingSourceGroup || resolved.Source == PricingSourceChannel
	if configured && resolved.Mode == BillingModeToken {
		return 0, false
	}
	flatRule := configured && (resolved.Mode == BillingModePerRequest || resolved.Mode == BillingModeImage)
	effort := ""
	if flatRule && resolved.channelPricing != nil {
		// Account policy may change the forwarded effort. Reserve the highest configured rate.
		multipliers := resolved.channelPricing.ReasoningEffortMultipliers
		for candidate := range multipliers {
			if reasoningEffortBillingMultiplier(candidate, multipliers) > reasoningEffortBillingMultiplier(effort, multipliers) {
				effort = candidate
			}
		}
	}
	var best float64
	confirmed := true
	for _, size := range inflightImageTiers(imagePriceConfigFromAPIKey(apiKey), model) {
		groupSize := apiKeyHasConfiguredImagePrice(apiKey, size)
		if flatRule && (resolved.Source == PricingSourceGroup || !groupSize) {
			quote, err := d.billing.CalculateCostUnified(CostInput{
				Ctx: ctx, Model: model, GroupID: apiKey.GroupID, Group: apiKey.Group, RequestCount: units,
				SizeTier: size, RateMultiplier: imageRate, ReasoningEffort: effort, Resolver: d.resolver, Resolved: resolved,
			})
			if err == nil {
				best = math.Max(best, quote.ActualCost)
				continue
			}
		}
		if !groupSize {
			// Keep the published/default image cost as a floor and also try the conservative text estimate.
			confirmed = false
		}
		cost := d.billing.CalculateImageCost(model, size, units, imagePriceConfigFromAPIKey(apiKey), imageRate)
		best = math.Max(best, cost.ActualCost)
	}
	return best, confirmed
}

// estimateOne 估算单个候选计费模型，返回含倍率的费用及是否已定价（显式零价也算已定价）。
func (d inflightEstimateDeps) estimateOne(ctx context.Context, apiKey *APIKey, model string, req InflightEstimateRequest, textRate, imageRate float64, forceGroupUltrafast bool) (float64, bool) {
	cfg := inflightReservationCfg(d.cfg)
	units := req.Units
	if units <= 0 {
		units = 1
	}
	var resolved *ResolvedPricing
	if d.resolver != nil {
		in := PricingInput{Model: model}
		if apiKey != nil {
			in.GroupID = apiKey.GroupID
			in.Group = apiKey.Group
		}
		resolved = d.resolver.Resolve(ctx, in)
	}

	inputTokens, outputTokens := tokenCounts(cfg, req.BodyBytes, req.MaxTokens)
	priced := d.billing != nil && explicitlyFreeInflightMedia(apiKey, model, req, resolved)
	pricingAt := inflightPricingAt(ctx)
	tokenCostForTurn := func(inTok, outTok int) float64 {
		if d.billing == nil {
			return 0
		}
		// Apply settlement rules to the estimated token counts, including the
		// group's context-pricing switch,
		// catalog ladders and channel/official time pricing.
		costRequest := TokenCostRequest{
			Ctx: ctx, Model: model, ServiceTier: req.ServiceTier,
			Tokens:         UsageTokens{InputTokens: inTok, OutputTokens: outTok},
			RateMultiplier: textRate, PricingAt: pricingAt, ReasoningEffort: req.ReasoningEffort,
			Resolver: d.resolver, Resolved: resolved,
		}
		if apiKey != nil {
			costRequest.Group = apiKey.Group
		}
		if forceGroupUltrafast {
			multiplier := 8.0
			costRequest.ServiceTier = OpenAIFastTierUltrafast
			costRequest.UltrafastMultiplierOverride = &multiplier
		}
		cost, err := d.billing.CalculateTokenCostForRequest(costRequest)
		if err != nil || cost == nil {
			return 0
		}
		priced = true
		return cost.ActualCost
	}
	tokenCost := func() float64 {
		if req.Turns <= 1 && req.ExtraTurnBodyBytes <= 0 {
			return tokenCostForTurn(inputTokens, outputTokens)
		}
		turns := req.Turns
		if turns <= 1 {
			turns = 1
		}
		extra := req.ExtraTurnBodyBytes
		if extra < 0 {
			extra = 0
		}
		extraTokens := min(extra/inflightInputBytesPerTokenEstimate, defaultInflightMultiTurnMaxInputTokens)
		var sum float64
		for turn := 0; turn < turns; turn++ {
			if turn > 0 {
				replayTokens := satMulInt(turn, outputTokens)
				tIn := satAddInt(inputTokens, satAddInt(extraTokens, replayTokens))
				sum += tokenCostForTurn(tIn, outputTokens)
				continue
			}
			sum += tokenCostForTurn(inputTokens, outputTokens)
		}
		return sum
	}

	var cost float64
	perRequestMode := resolved != nil && (resolved.Mode == BillingModePerRequest || resolved.Mode == BillingModeImage || resolved.Mode == BillingModeVideo)
	if perRequestMode {
		priced = true
	}
	switch req.Kind {
	case InflightEstimateImage:
		if perRequestMode {
			cost = maxPerRequestPrice(resolved) * float64(units) * imageRate
		}
		if d.billing != nil {
			cfgImg := imagePriceConfigFromAPIKey(apiKey)
			for _, tier := range inflightImageTiers(cfgImg, model) {
				if b := d.billing.CalculateImageCost(model, tier, units, cfgImg, imageRate); b != nil && b.ActualCost > cost {
					cost = b.ActualCost
				}
			}
		}
		if cost <= 0 && !priced {
			cost = tokenCost()
		}
	case InflightEstimateVideo:
		if perRequestMode {
			cost = maxPerRequestPrice(resolved) * float64(units) * math.Max(textRate, imageRate)
		}
		if d.billing != nil {
			if b := d.billing.CalculateVideoCost(model, req.VideoResolution, units, req.VideoDurationSeconds, videoPriceConfigFromAPIKey(apiKey), math.Max(textRate, imageRate)); b != nil && b.ActualCost > cost {
				cost = b.ActualCost
			}
		}
	case InflightEstimateAudio:
		if perRequestMode && resolved.Mode == BillingModePerRequest {
			u := req.AudioUnits
			if u <= 0 {
				u = 1
			}
			cost = maxPerRequestPrice(resolved) * u * textRate
		}
		if d.billing != nil && req.AudioUnits > 0 {
			if b := d.billing.CalculateAudioCost(req.AudioMode, req.AudioUnits, groupAudioPriceConfigFromAPIKey(apiKey), textRate); b != nil && b.ActualCost > cost {
				cost = b.ActualCost
			}
		}
	default:
		if perRequestMode {
			rate := textRate
			if resolved.Mode == BillingModeImage {
				rate = imageRate
			}
			cost = maxPerRequestPrice(resolved) * float64(units) * rate
			if req.Kind == InflightEstimateToken && resolved.channelPricing != nil {
				cost *= reasoningEffortBillingMultiplier(req.ReasoningEffort, resolved.channelPricing.ReasoningEffortMultipliers)
			}
			if forceGroupUltrafast && resolved.Mode == BillingModePerRequest {
				cost *= 8
			}
		} else if req.Kind != InflightEstimatePerRequest {
			cost = tokenCost()
		}
	}
	cost += d.searchCost(apiKey, req.SearchCalls, textRate)
	if !validCost(cost) {
		return 0, priced && cost == 0
	}
	return cost, true
}

func (d inflightEstimateDeps) searchCost(apiKey *APIKey, calls int, rate float64) float64 {
	if calls > 0 && d.billing != nil {
		if b := d.billing.CalculateSearchCost(calls, groupSearchPricePer1kFromAPIKey(apiKey), rate); b != nil && b.ActualCost > 0 {
			return b.ActualCost
		}
	}
	return 0
}

// estimate 返回已知候选的最高预估费用（USD，已乘倍率）及定价是否完整。
func (d inflightEstimateDeps) estimate(ctx context.Context, apiKey *APIKey, req InflightEstimateRequest) (float64, bool) {
	if apiKey == nil || apiKey.User == nil {
		return 0, false
	}
	if req.Model == "" || (req.Kind == InflightEstimateAudio && req.AudioUnits <= 0) {
		// 非计量请求（媒体状态查询、custom-voices 等）：无需预留，也不算「无法定价」。
		return 0, true
	}
	pricingAt := inflightPricingAt(ctx)
	textRate, imageRate := d.rates(ctx, apiKey, pricingAt)
	if textRate <= 0 && imageRate <= 0 {
		// 免费分组：不计费，也无需预留。
		return 0, true
	}
	keyFast := req.Kind == InflightEstimateToken && !req.SkipForcedServiceTier && apiKey.IsUserFastEnabled()
	checkTier := req.Kind == InflightEstimateToken && !req.SkipForcedServiceTier &&
		(QuotaPlatform(ctx, apiKey) == PlatformOpenAI || PlatformFromAPIKey(apiKey) == PlatformComposite)
	if (keyFast || checkTier) && openAIFastPolicySettingsFromContext(ctx) == nil {
		var settings *SettingService
		if d.openAI != nil {
			settings = d.openAI.settingService
		} else if d.gateway != nil {
			settings = d.gateway.settingService
		}
		if settings != nil && settings.settingRepo != nil {
			ctx = withOpenAIFastPolicyContext(ctx, requestOpenAIFastPolicy(ctx, settings))
		}
	}
	composite := apiKey.Group != nil && apiKey.Group.Platform == PlatformComposite
	var candidates []string
	if composite {
		candidates = CompositeCandidatePlatformsFromContext(ctx)
		source, _ := CompositeRouteSourceFromContext(ctx)
		if platform, pinned := ResolvedTargetPlatformFromContext(ctx); pinned && (len(candidates) > 0 || source == CompositeRouteSourceAccount || source == CompositeRouteSourceExplicit || source == CompositeRouteSourceDetector) {
			candidates = []string{platform}
		}
	} else if _, messages := openAIMessagesRoutingFromContext(ctx); d.openAI != nil && messages {
		// Ordinary Messages uses the same account-specific conversions and group
		// dispatch fallback as the dedicated composite handler.
		platform, ok := ResolvedTargetPlatformFromContext(ctx)
		if !ok {
			platform = PlatformFromAPIKey(apiKey)
		}
		candidates = []string{NormalizeOpenAICompatiblePlatform(platform)}
	}
	// A scoped global filter can give two accounts forwarding the same billing
	// model different outbound tiers. Price each eligible route before taking the maximum.
	// A Persistent request can acquire a billable fixed effort only after
	// account mapping to GPT-6.3, even when the public alias has its own price.
	if len(candidates) == 0 && QuotaPlatform(ctx, apiKey) == PlatformOpenAI &&
		(keyFast || d.needsEffortRoute(ctx, apiKey, req) ||
			(req.needsTierRoute(ctx, apiKey) && (d.snapshot != nil || (d.openAI != nil && d.openAI.accountRepo != nil)))) {
		candidates = []string{PlatformOpenAI}
	}
	if len(candidates) > 0 {
		if d.openAI != nil {
			ctx = d.openAI.withOpenAIWSPoolChannelModels(ctx, apiKey.GroupID, req.Model)
		}
		best := 0.0
		anyEligible, allPriced := false, true
		for _, platform := range candidates {
			if compositePoolPlatformDenied(ctx, platform) {
				continue
			}
			quote := d.estimatePoolPlatform(ctx, apiKey, req, textRate, imageRate, platform)
			if quote.eligible {
				anyEligible = true
				allPriced = allPriced && quote.priced
				best = math.Max(best, quote.cost)
			}
		}
		if !anyEligible || !allPriced {
			logInflightUnpriced(req.Model, apiKey.GroupID)
			return best, false
		}
		return best, true
	}
	best, priced := d.estimateForContext(ctx, apiKey, req, textRate, imageRate, composite)
	if !priced {
		logInflightUnpriced(req.Model, apiKey.GroupID)
		return 0, false
	}
	return best, true
}

// A policy may upgrade an omitted tier, or strip an explicitly requested
// priority tier. Use the same account scope and wire model as forwarding.
func (req InflightEstimateRequest) needsTierRoute(ctx context.Context, key *APIKey) bool {
	if req.Kind != InflightEstimateToken || req.SkipForcedServiceTier || key.IsUserFastEnabled() ||
		(key.Group != nil && key.Group.ForceOpenAIUltrafast) {
		return false
	}
	settings := openAIFastPolicySettingsFromContext(ctx)
	return settings != nil && len(settings.Rules) > 0
}

func (req InflightEstimateRequest) reservationTier(ctx context.Context, key *APIKey, account *Account, wireModel string) string {
	// Key-selected Fast is applied once, separately, after route pricing.
	if req.Kind != InflightEstimateToken || req.SkipForcedServiceTier || key.IsUserFastEnabled() ||
		QuotaPlatform(ctx, key) != PlatformOpenAI || (account != nil && account.Platform != PlatformOpenAI) {
		return ""
	}
	group := key.Group
	tier := normalizedOpenAIServiceTierValue(req.ServiceTier)
	if group != nil && group.ForceOpenAIFast {
		tier = OpenAIFastTierPriority
	}
	if req.needsTierRoute(ctx, key) {
		if account == nil {
			// Without a snapshot either credential type may serve the request.
			oauth := req.reservationTier(ctx, key, &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}, wireModel)
			api := req.reservationTier(ctx, key, &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, wireModel)
			if oauth == OpenAIFastTierUltrafast || api == OpenAIFastTierUltrafast {
				return OpenAIFastTierUltrafast
			}
			if oauth != "" {
				return oauth
			}
			return api
		}
		match := tier
		if req.ServiceTier == "" && tier == "" {
			match = OpenAIFastTierMissing
		}
		action, _ := evaluateOpenAIFastPolicyWithSettings(openAIFastPolicySettingsFromContext(ctx), key.User.ID, account, wireModel, match)
		switch action {
		case BetaPolicyActionFilter, BetaPolicyActionBlock:
			return ""
		case OpenAIFastPolicyActionForcePriority:
			tier = OpenAIFastTierPriority
		}
	}
	if tier == OpenAIFastTierUltrafast || (tier == OpenAIFastTierPriority && (group == nil || !group.FreeOpenAIFast)) {
		return tier
	}
	return ""
}

// With no account snapshot, take the highest possible quote across OpenAI
// credential types. A policy that filters every route still gets Standard.
func inflightUserFastFactor(ctx context.Context, key *APIKey, account *Account, wireModel string) float64 {
	settings := openAIFastPolicySettingsFromContext(ctx)
	if settings == nil || len(settings.Rules) == 0 {
		return UserKeyFastChargeMultiplier
	}
	if account == nil {
		// Without a route, a model-specific filter on the public name
		// cannot establish the tier of an account mapping or a compact retry.
		for _, rule := range settings.Rules {
			if len(rule.ModelWhitelist) > 0 {
				return UserKeyFastChargeMultiplier
			}
		}
		oauth := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}
		apiKey := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		return math.Max(inflightUserFastFactor(ctx, key, oauth, wireModel), inflightUserFastFactor(ctx, key, apiKey, wireModel))
	}
	action, _ := evaluateOpenAIFastPolicyWithSettings(settings, key.User.ID, account, wireModel, OpenAIFastTierPriority)
	switch action {
	case BetaPolicyActionBlock:
		return 0
	case BetaPolicyActionFilter:
		return 1
	default:
		return UserKeyFastChargeMultiplier
	}
}

type inflightPoolQuote struct {
	cost             float64
	priced, eligible bool
}

// An account's fallback prices describe the same dispatch. Different accounts
// can settle at different prices even when they belong to a single provider.
func (d inflightEstimateDeps) estimatePoolPlatform(ctx context.Context, key *APIKey, req InflightEstimateRequest, textRate, imageRate float64, platform string) inflightPoolQuote {
	selectionCtx := ctx
	ctx = WithResolvedTargetPlatform(ctx, platform)
	public, routed := req.Model, req.Model
	original, _ := RequestedPublicModelFromContext(ctx)
	if target, ok := ResolvedUpstreamModelFromContext(ctx); ok && (req.Model == original || req.Model == target) {
		routed = target
		if original != "" {
			public = original
		}
	}
	mapping := ChannelMappingResult{MappedModel: routed}
	if d.channel != nil && key.GroupID != nil {
		mapping = d.channel.ResolveChannelMapping(ctx, *key.GroupID, routed)
		restrictionInput := routed
		if _, messages := openAIMessagesRoutingFromContext(ctx); messages {
			restrictionInput = public
		}
		basis := billingModelForRestriction(mapping.BillingModelSource, restrictionInput, mapping.MappedModel)
		if basis != "" && d.channel.IsModelRestricted(ctx, *key.GroupID, basis) {
			return inflightPoolQuote{}
		}
	}
	resolvePrice := func(model string) *ResolvedPricing {
		if d.resolver == nil || model == "" {
			return nil
		}
		return d.resolver.Resolve(ctx, PricingInput{Model: model, GroupID: key.GroupID, Group: key.Group})
	}
	fixed := ""
	switch mapping.BillingModelSource {
	case BillingModelSourceRequested:
		fixed = public
	case BillingModelSourceChannelMapped:
		if mapping.Mapped && mapping.MappedModel != public {
			fixed = mapping.MappedModel
		}
	}
	var searchCost float64
	if req.Kind == InflightEstimateToken && req.SearchCalls > 0 {
		// A known surcharge cannot supply the missing base token price.
		searchCost = d.searchCost(key, req.SearchCalls, textRate)
		req.SearchCalls = 0
	}
	type quoteKey struct{ model, effort, tier string }
	cache := make(map[quoteKey]inflightPoolQuote)
	forceGroupUltrafast := inflightForceGroupUltrafast(ctx, key, req)
	quoteModel := func(model, effort, tier string) inflightPoolQuote {
		id := quoteKey{model, effort, tier}
		if q, ok := cache[id]; ok {
			return q
		}
		routeReq := req
		routeReq.ReasoningEffort = effort
		routeReq.ServiceTier = tier
		cost, priced := d.estimateOne(ctx, key, model, routeReq, textRate, imageRate, forceGroupUltrafast)
		q := inflightPoolQuote{cost: cost + searchCost, priced: priced, eligible: true}
		cache[id] = q
		return q
	}
	pool := len(CompositeCandidatePlatformsFromContext(ctx)) > 0
	endpoint, _ := ctx.Value(compositeRouteEndpointKey{}).(string)
	var messagesFallback string
	if routing, ok := openAIMessagesRoutingFromContext(selectionCtx); d.openAI != nil && ok {
		endpoint, messagesFallback = CompositeRouteEndpointMessages, routing.dispatchModel
	} else if endpoint == CompositeRouteEndpointMessages {
		messagesFallback = key.Group.MessagesDispatchModelForRoute(selectionCtx, routed)
	}
	keyFast := platform == PlatformOpenAI && req.Kind == InflightEstimateToken && !req.SkipForcedServiceTier && key.IsUserFastEnabled()
	routeTier := platform == PlatformOpenAI && req.needsTierRoute(ctx, key)
	routeEffort := platform == PlatformOpenAI && (req.usesPersistentReasoning() ||
		strings.EqualFold(req.ReasoningEffort, "max"))
	quoteRoute := func(model string, account *Account, wireModel string, flatImage bool) inflightPoolQuote {
		effort := req.forwardedEffort(selectionCtx, key, account, endpoint, platform, mapping.MappedModel, wireModel)
		q := quoteModel(model, effort, req.reservationTier(ctx, key, account, wireModel))
		if flatImage {
			cost, confirmed := d.flatImageEstimate(ctx, key, model, max(1, req.Units), imageRate)
			// A Spark host can strip the image tool and settle as text. When
			// the route is unknown, either outcome is possible as well.
			if confirmed && account != nil && !isCodexSparkModel(wireModel) {
				q.cost, q.priced = cost+searchCost, true
			} else {
				q.cost = math.Max(q.cost, cost+searchCost)
			}
		}
		if keyFast && (account == nil || account.Platform == PlatformOpenAI) {
			if account != nil && endpoint == CompositeRouteEndpointMessages &&
				resolveUpstreamProtocol(account, APIProtocolAnthropic, wireModel, nil) == APIProtocolAnthropic {
				return q
			}
			q.cost *= inflightUserFastFactor(ctx, key, account, wireModel)
		}
		return q
	}
	// Even when the public price is fixed, the account can change the
	// billable effort (for example, max becomes xhigh on some wire models).
	fixedPricing := resolvePrice(fixed)
	fixedEffort := req.Kind == InflightEstimateToken && !req.SkipForcedServiceTier &&
		fixedPricing != nil && fixedPricing.channelPricing != nil && len(fixedPricing.channelPricing.ReasoningEffortMultipliers) > 0
	ordinaryMessages := d.openAI != nil && endpoint == CompositeRouteEndpointMessages && (key.Group == nil || key.Group.Platform != PlatformComposite)
	if fixed != "" && ordinaryMessages {
		// A configured source can fix the ordinary group's charge even at
		// catalog pricing. Hosted providers may still discard a Claude alias.
		allowed := d.openAI.filterCNProviderBillingModelCandidates(ctx, &Account{Platform: platform}, key, []string{fixed})
		if len(allowed) == 0 || !quoteModel(fixed, "", "").priced {
			fixed = ""
		} else if d.snapshot == nil && !keyFast && !fixedEffort {
			return quoteRoute(fixed, nil, mapping.MappedModel, false)
		}
	} else if fixed != "" && !compositeAliasHasExplicitChannelPrice(fixedPricing, fixed) {
		fixed = ""
	}
	if d.openAI != nil {
		selectionCtx = d.openAI.withOpenAIQuotaAutoPauseContext(selectionCtx)
	} else if d.gateway != nil {
		selectionCtx = d.gateway.withCompositePoolQuotaAutoPauseContext(selectionCtx)
	}
	var accounts []Account
	var err error
	hasRepository := (ordinaryMessages || keyFast || fixedEffort || routeEffort || routeTier) && d.openAI != nil && d.openAI.accountRepo != nil
	if d.snapshot != nil {
		// The generic pool forces single-platform buckets. A pinned native
		// route may also select a mixed-scheduling Antigravity account.
		accounts, _, err = d.snapshot.ListSchedulableAccounts(ctx, key.GroupID, platform, pool && d.openAI == nil)
	} else if hasRepository {
		// Match the scheduler's repository-only configuration. Read the same
		// bucket only when the charge still depends on which account forwards.
		accounts, err = d.openAI.listSchedulableOpenAIRepoBucket(ctx, key.GroupID, platform)
	}
	if (d.snapshot == nil && !hasRepository) || err != nil {
		model := mapping.MappedModel
		if fixed != "" {
			model = fixed
		}
		q := quoteRoute(model, nil, mapping.MappedModel, false)
		if keyFast && req.OpenAIHTTPResponses {
			// Keep known image and compact prices for fail-open admission.
			// Without an account we cannot prove which mappings, protocol
			// or model-specific Fast rule will be used.
			if req.ImageOnlyRequest {
				for _, imageModel := range []string{model, req.ImageToolModel} {
					if imageModel != "" {
						imageQuote := quoteRoute(imageModel, nil, "", true)
						q.cost = math.Max(q.cost, imageQuote.cost)
					}
				}
			}
			if fixed == "" && (req.OpenAICompactPath || req.OpenAICompactionFallback) {
				if compact := resolveOpenAICompactFallbackModelWithConfig(d.cfg, nil, mapping.MappedModel); compact != "" {
					q.cost = math.Max(q.cost, quoteRoute(compact, nil, compact, false).cost)
				}
			}
		}
		q.priced = q.priced && fixed != ""
		return q
	}

	result := inflightPoolQuote{priced: true}
	for i := range accounts {
		account := &accounts[i]
		if !d.poolQuoteAccountEligible(selectionCtx, account, platform, routed, mapping.MappedModel, endpoint, pool, req) {
			continue
		}
		openAI := d.openAI != nil || (account.IsOpenAICompatible() && account.CompositePoolDelegatesToOpenAI(endpoint))
		upstream := resolveAccountUpstreamModel(account, mapping.MappedModel)
		if openAI {
			upstream = resolveOpenAIRequestModelWithContext(ctx, account, mapping.MappedModel, req.OpenAICompactPath)
		}
		var textRoutes []compositeTextForwardModel
		if openAI {
			textRoutes = openAITextForwardModels(account, endpoint, mapping.MappedModel, messagesFallback)
		}
		if mapping.BillingModelSource == BillingModelSourceUpstream && d.channel != nil && key.GroupID != nil {
			if len(textRoutes) > 0 {
				if d.channel.compositeForwardModelsRestricted(ctx, *key.GroupID, textRoutes) {
					continue
				}
			} else if upstream != "" && d.channel.IsModelRestricted(ctx, *key.GroupID, upstream) {
				continue
			}
		}
		if fixed != "" && !keyFast && !fixedEffort && !routeTier {
			return quoteModel(fixed, "", req.reservationTier(ctx, key, account, upstream))
		}

		include := func(billingModel, wireModel string, flatImage bool) {
			if fixed != "" {
				q := quoteRoute(fixed, account, wireModel, flatImage)
				result.eligible = true
				result.cost = math.Max(result.cost, q.cost)
				result.priced = result.priced && q.priced
				return
			}
			candidates := d.poolAccountBillingModels(key.Group, account, openAI, public, mapping, billingModel, wireModel, resolvePrice)
			result.eligible = true
			for _, model := range candidates {
				q := quoteRoute(model, account, wireModel, flatImage)
				result.cost = math.Max(result.cost, q.cost)
				if q.priced {
					return
				}
			}
			result.priced = false
		}
		if len(textRoutes) > 0 {
			for _, route := range textRoutes {
				include(route.billing, route.wire, false)
			}
			continue
		}
		billingModel := upstream
		if _, custom := ctx.Value(openAIRequestModelResolverKey{}).(openAIRequestModelResolver); openAI && !custom {
			billingModel, upstream = resolveOpenAIForwardMappedModels(account, mapping.MappedModel, req.OpenAICompactPath)
		}
		if (!keyFast && !routeEffort && !routeTier) || !openAI || !req.OpenAIHTTPResponses || shouldForwardOpenAIResponsesViaRawChatCompletions(account) {
			include(billingModel, upstream, false)
			continue
		}
		compactModel := ""
		if req.OpenAICompactPath || req.OpenAICompactionFallback {
			compactModel = resolveOpenAICompactFallbackModelWithConfig(d.cfg, account, mapping.MappedModel)
		}
		if req.OpenAICompactPath && compactModel != "" {
			upstream = compactModel
		}
		// The image tool retains its own billing model. Fast policy sees
		// the text model that hosts the tool on non-passthrough Responses.
		flatImage := false
		if !req.OpenAICompactPath && !account.IsOpenAIPassthroughEnabled() && isOpenAIImageGenerationModel(upstream) {
			billingModel = upstream
			upstream = openAIImagesResponsesMainModelValue()
			flatImage = req.ImageOnlyRequest
			if req.ImageToolModel != "" && req.ImageToolModel != billingModel {
				include(req.ImageToolModel, upstream, flatImage)
			}
		}
		include(billingModel, upstream, flatImage)
		// A native compaction trigger may retry on the same account. A
		// locally blocked first attempt cannot reach that upstream retry.
		if req.OpenAICompactionFallback && compactModel != "" && compactModel != upstream &&
			(!keyFast || inflightUserFastFactor(ctx, key, account, upstream) != 0) {
			include(billingModel, compactModel, false)
		}
	}
	return result
}

func (d inflightEstimateDeps) poolQuoteAccountEligible(ctx context.Context, a *Account, platform, routed, channelModel, endpoint string, pool bool, req InflightEstimateRequest) bool {
	mixed := !pool && d.gateway != nil && compositeMixedSchedulingExpandedAccount(ctx, a)
	if a.Platform != platform && !mixed {
		return false
	}
	var capability OpenAIEndpointCapability
	switch endpoint {
	case CompositeRouteEndpointEmbeddings:
		capability = OpenAIEndpointCapabilityEmbeddings
	case CompositeRouteEndpointMessages, CompositeRouteEndpointChatCompletions, CompositeRouteEndpointResponses:
		capability = OpenAIEndpointCapabilityChatCompletions
	}
	if req.OpenAIRequiredCapability != "" {
		capability = req.OpenAIRequiredCapability
	}
	if d.gateway != nil {
		return (!a.IsOpenAICompatible() || a.SupportsOpenAIEndpointCapability(capability)) &&
			(!GenericCompositePoolActive(ctx) || genericCompositePoolAllowsAccount(ctx, a)) &&
			d.gateway.isAccountSchedulableForModelSelection(ctx, a, routed) &&
			d.gateway.gatewaySchedulingModelSupported(ctx, a, routed)
	}
	if d.openAI == nil {
		return false
	}
	if transport, _ := ctx.Value(openAIRequestTransportKey{}).(OpenAIUpstreamTransport); transport != "" && !d.openAI.isOpenAIAccountTransportCompatible(a, transport) {
		return false
	}
	// HTTP pools select using the public input. Single-target OpenAI
	// routes select using the model after channel mapping.
	if openAICompositePoolActive(ctx) {
		channelModel = routed
	}
	if endpoint == CompositeRouteEndpointMessages {
		channelModel = NormalizeOpenAICompatRequestedModel(channelModel)
		if routing, ok := openAIMessagesRoutingFromContext(ctx); ok && routing.dispatchModel != "" {
			channelModel = routing.dispatchModel
		}
	}
	// Use snapshot-backed scheduling gates, including model cooldown and compact
	// capability. Slot contention and process-local runtime blocks can change
	// during selection and retries, so they do not discard a possible charge.
	return isOpenAICompatibleAccountEligibleForRequestBeforeProfit(ctx, a, platform, channelModel, req.OpenAICompactPath, capability)
}

func (d inflightEstimateDeps) poolAccountBillingModels(group *Group, a *Account, openAI bool, public string, mapping ChannelMappingResult, billingModel, upstream string, resolvePrice func(string) *ResolvedPricing) []string {
	var models []string
	if openAI {
		projected := OpenAIForwardResult{Model: mapping.MappedModel, BillingModel: billingModel, UpstreamModel: upstream}
		models = openAIUsageBillingModels(d.billing, group, &projected, mapping.ToUsageFields(public, upstream), resolvePrice)
	} else {
		models = []string{upstream, mapping.MappedModel}
		// Mirror recordUsageBillingModel's preference for an identified
		// native request model and its channel-mapped billing override.
		if !accountServesHostedModels(a) {
			if mapping.BillingModelSource == BillingModelSourceChannelMapped && !mapping.Mapped && compositeAliasHasExplicitChannelPrice(resolvePrice(public), public) {
				// ToUsageFields preserves the original public name when there
				// was no channel rewrite, including after an explicit route.
				models = []string{public, upstream, mapping.MappedModel}
			} else if d.billing != nil && d.billing.HasIdentifiedPositiveTokenPricing(mapping.MappedModel) {
				models = []string{mapping.MappedModel, upstream}
			}
		}
	}
	if accountServesHostedModels(a) {
		models = dropUnpricedClaudeBillingCandidates(models, func(m string) bool { return hasExplicitChannelOrGroupRate(resolvePrice(m)) })
	}
	return models
}

func inflightForceGroupUltrafast(ctx context.Context, apiKey *APIKey, req InflightEstimateRequest) bool {
	// Group-forced Ultrafast applies to every text model on the actual OpenAI
	// platform, independently of pricing aliases. Forced/resolved routes to
	// other platforms and media keep their existing rates.
	group := apiKey.Group
	return req.Kind == InflightEstimateToken && !req.SkipForcedServiceTier && group != nil &&
		group.Platform == PlatformOpenAI && group.ForceOpenAIUltrafast && QuotaPlatform(ctx, apiKey) == PlatformOpenAI
}

func (d inflightEstimateDeps) estimateForContext(ctx context.Context, apiKey *APIKey, req InflightEstimateRequest, textRate, imageRate float64, composite bool) (float64, bool) {
	primary, fallbacks, upstreamInput, fixedBillingModel := inflightBillingModelCandidates(ctx, d, apiKey, req.Model)
	forceGroupUltrafast := inflightForceGroupUltrafast(ctx, apiKey, req)
	req.ReasoningEffort = req.forwardedEffort(ctx, apiKey, nil, "", QuotaPlatform(ctx, apiKey), upstreamInput, upstreamInput)
	req.ServiceTier = req.reservationTier(ctx, apiKey, nil, upstreamInput)
	// A price alias is not proof of an image route. The request must remain
	// explicitly image-only after channel and every possible account mapping.
	// Compact routes and unknown snapshots keep the conservative text estimate.
	var routeModels []string
	var imageFloor float64
	if forceGroupUltrafast && req.ImageOnlyRequest && !req.OpenAICompactPath && !req.OpenAICompactionFallback &&
		!isCodexSparkModel(openAIImagesResponsesMainModelValue()) && isOpenAIImageGenerationModel(upstreamInput) && d.imageRouteModels != nil {
		routeModels = d.imageRouteModels(ctx, apiKey, upstreamInput)
		if len(routeModels) > 0 {
			billingModels := routeModels
			if fixedBillingModel != "" {
				billingModels = []string{fixedBillingModel}
			} else if req.ImageToolModel != "" {
				// Strip policies may remove the explicit tool and reinject the routed model.
				billingModels = append(billingModels, req.ImageToolModel)
			}
			allConfirmed := true
			for _, model := range billingModels {
				cost, confirmed := d.flatImageEstimate(ctx, apiKey, model, max(1, req.Units), imageRate)
				imageFloor = math.Max(imageFloor, cost)
				allConfirmed = allConfirmed && confirmed
			}
			if allConfirmed {
				return imageFloor + d.searchCost(apiKey, req.SearchCalls, textRate), true
			}
		}
	}

	bestOf := func(models []string) (float64, bool) {
		best := 0.0
		priced := false
		for _, m := range models {
			c, ok := d.estimateOne(ctx, apiKey, m, req, textRate, imageRate, forceGroupUltrafast)
			priced = priced || ok
			if c > best {
				best = c
			}
		}
		return best, priced
	}
	best, priced := bestOf(primary)
	// composite 分组：计费侧除非别名有显式渠道价，否则按实际转发的具体模型计费；
	// 别名本身可能命中家族模糊价（低估），因此与候选具体模型一起取最高。
	if !priced || composite {
		// 与 billableModelWithFallback 同口径：首选模型无价时回退到实际转发模型。
		c, ok := bestOf(fallbacks)
		priced = priced || ok
		if c > best {
			best = c
		}
		// 仅在仍无法定价或 composite 时读取账号映射，保留实际转发模型的价格回退。
		if (!priced || composite) && d.accountMappedModels != nil {
			if len(routeModels) == 0 {
				routeModels = d.accountMappedModels(ctx, apiKey, upstreamInput)
			}
			c, ok := bestOf(routeModels)
			priced = priced || ok
			if c > best {
				best = c
			}
		}
	}
	if imageFloor > 0 {
		best = math.Max(best, imageFloor+d.searchCost(apiKey, req.SearchCalls, textRate))
		priced = true
	}
	return best, priced
}

// EstimateInflightReservationCost 仅用基础定价的简化估算（保留给无 resolver 的调用方/测试）。
//
//	input_tokens  = min(bodyBytes / 4, max_input_tokens)
//	output_tokens = min(max_tokens 或 default_max_tokens, max_output_tokens)
//	cost = (input_tokens × 输入单价 + output_tokens × 输出单价) × rateMultiplier
//
// 无法取得定价时返回 (0, false)，调用方应 fail-open。
func EstimateInflightReservationCost(billing *BillingService, cfg config.InflightReservationConfig, model string, bodyBytes, maxTokens int, rateMultiplier float64) (float64, bool) {
	if billing == nil || model == "" || rateMultiplier <= 0 {
		return 0, false
	}
	pricing, err := billing.GetModelPricing(model)
	if err != nil || pricing == nil {
		return 0, false
	}
	inputTokens, outputTokens := tokenCounts(cfg, bodyBytes, maxTokens)
	cost := (float64(inputTokens)*pricing.InputPricePerToken + float64(outputTokens)*pricing.OutputPricePerToken) * rateMultiplier
	if !validCost(cost) {
		return 0, false
	}
	return cost, true
}

func inflightReservationCfg(cfg *config.Config) config.InflightReservationConfig {
	if cfg == nil {
		return config.InflightReservationConfig{}
	}
	return cfg.Billing.InflightReservation
}

func (s *GatewayService) inflightEstimateDeps() inflightEstimateDeps {
	d := inflightEstimateDeps{cfg: s.cfg, billing: s.billingService, resolver: s.resolver, channel: s.channelService, snapshot: s.schedulerSnapshot}
	if s.channelService != nil {
		d.resolveMapping = s.channelService.ResolveChannelMapping
	}
	d.gateway = s
	d.userGroupRate = s.getUserGroupRateMultiplier
	if s.schedulerSnapshot != nil {
		snap := s.schedulerSnapshot
		list := func(ctx context.Context, groupID *int64, platform string, forced bool) ([]Account, error) {
			if GenericCompositePoolActive(ctx) {
				return s.listSchedulableAccountsForCompositePool(ctx, groupID, CompositeCandidatePlatformsFromContext(ctx))
			}
			if len(CompositeCandidatePlatformsFromContext(ctx)) > 0 {
				forced = true
			}
			accounts, _, err := snap.ListSchedulableAccounts(ctx, groupID, platform, forced)
			return accounts, err
		}
		resolvePlatform := func(ctx context.Context, apiKey *APIKey, model string) (context.Context, string, bool, bool) {
			resolvedCtx, platform, forced, err := s.resolvePlatform(ctx, apiKey.GroupID, apiKey.Group, model)
			return resolvedCtx, platform, forced, err == nil
		}
		d.accountMappedModels = inflightAccountMappedModelsFromSnapshot(list, resolvePlatform)
		d.imageRouteModels = inflightImageRouteModelsFromSnapshot(list, resolvePlatform)
	}
	return d
}

// EstimateInflightReservation 与计费路径同口径（计费模型 / ModelPricingResolver / 倍率）估算在途预留金额。
// 第二个返回值为 false 表示无法定价（调用方 fail-open 或按配置 fail-closed）。
func (s *GatewayService) EstimateInflightReservation(ctx context.Context, apiKey *APIKey, req InflightEstimateRequest) (float64, bool) {
	if s == nil {
		return 0, false
	}
	return s.inflightEstimateDeps().estimate(ctx, apiKey, req)
}

func (s *OpenAIGatewayService) inflightEstimateDeps() inflightEstimateDeps {
	d := inflightEstimateDeps{cfg: s.cfg, billing: s.billingService, resolver: s.resolver, channel: s.channelService, snapshot: s.schedulerSnapshot}
	if s.channelService != nil {
		d.resolveMapping = s.channelService.ResolveChannelMapping
	}
	d.openAI = s
	d.userGroupRate = s.ResolveUserGroupRateMultiplier
	if s.schedulerSnapshot != nil {
		snap := s.schedulerSnapshot
		list := func(ctx context.Context, groupID *int64, platform string, forced bool) ([]Account, error) {
			if openAICompositePoolActive(ctx) {
				return s.listSchedulableAccountsForCompositePool(ctx, groupID, CompositeCandidatePlatformsFromContext(ctx))
			}
			accounts, _, err := snap.ListSchedulableAccounts(ctx, groupID, platform, forced)
			return accounts, err
		}
		resolvePlatform := func(ctx context.Context, apiKey *APIKey, model string) (context.Context, string, bool, bool) {
			platform := PlatformOpenAI
			if resolved, ok := ResolvedTargetPlatformFromContext(ctx); ok {
				platform = resolved
			} else if apiKey.Group != nil && apiKey.Group.Platform != "" && apiKey.Group.Platform != PlatformComposite {
				platform = apiKey.Group.Platform
			}
			return ctx, NormalizeOpenAICompatiblePlatform(platform), false, true
		}
		d.accountMappedModels = inflightAccountMappedModelsFromSnapshot(list, resolvePlatform)
		d.imageRouteModels = inflightImageRouteModelsFromSnapshot(list, resolvePlatform)
	}
	return d
}

// EstimateInflightReservation 同 GatewayService.EstimateInflightReservation（OpenAI 网关倍率口径）。
func (s *OpenAIGatewayService) EstimateInflightReservation(ctx context.Context, apiKey *APIKey, req InflightEstimateRequest) (float64, bool) {
	if s == nil {
		return 0, false
	}
	return s.inflightEstimateDeps().estimate(ctx, apiKey, req)
}
