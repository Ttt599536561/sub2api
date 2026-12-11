//go:build unit

package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// upsertCapturingQuotaRepo 实现 service.UserPlatformQuotaRepository，捕获 UpsertForUser 调用。
type upsertCapturingQuotaRepo struct {
	service.UserPlatformQuotaRepository
	listRecords []service.UserPlatformQuotaRecord
	listErr     error
	upsertCalls []upsertCall
	upsertErr   error
	resetCalls  []resetCall
	resetErr    error
	snapshots   []service.UserPlatformQuotaSnapshot
}

type upsertCall struct {
	preserved []string
	userID    int64
	records   []service.UserPlatformQuotaRecord
}
type resetCall struct {
	userID   int64
	platform string
	window   string
	newStart time.Time
}

func (r *upsertCapturingQuotaRepo) ListByUser(_ context.Context, _ int64) ([]service.UserPlatformQuotaRecord, error) {
	return r.listRecords, r.listErr
}
func (r *upsertCapturingQuotaRepo) UpsertForUser(_ context.Context, userID int64, records []service.UserPlatformQuotaRecord, preserveMissing ...string) error {
	cloned := make([]service.UserPlatformQuotaRecord, len(records))
	copy(cloned, records)
	r.upsertCalls = append(r.upsertCalls, upsertCall{userID: userID, records: cloned, preserved: preserveMissing})
	return r.upsertErr
}
func (r *upsertCapturingQuotaRepo) ResetExpiredWindow(_ context.Context, userID int64, platform string, window string, newStart time.Time) error {
	r.resetCalls = append(r.resetCalls, resetCall{userID, platform, window, newStart})
	return r.resetErr
}

func (r *upsertCapturingQuotaRepo) BatchSnapshotUsage(_ context.Context, snapshots []service.UserPlatformQuotaSnapshot, _ time.Time) error {
	r.snapshots = append(r.snapshots, snapshots...)
	return nil
}

// billingCacheStub 实现 service.BillingCache 中本测试关心的 Delete 方法；其他方法 panic。
type billingCacheStub struct {
	service.BillingCache
	deleteCalls []deleteCall
	deleteErr   error
}

type deleteCall struct {
	userID   int64
	platform string
}

func (b *billingCacheStub) DeleteUserPlatformQuotaCache(_ context.Context, userID int64, platform string) error {
	b.deleteCalls = append(b.deleteCalls, deleteCall{userID, platform})
	return b.deleteErr
}

func buildTestHandler(repo service.UserPlatformQuotaRepository, cache service.BillingCache) *UserHandler {
	return &UserHandler{
		userPlatformQuotaRepo: repo,
		billingCache:          cache,
		adminService:          newStubAdminService(),
	}
}

func putReq(t *testing.T, body string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req, _ := http.NewRequest(http.MethodPut, "/", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Params = []gin.Param{{Key: "id", Value: "42"}}
	return c, w
}

func TestUpdateUserPlatformQuotas_Success(t *testing.T) {
	repo := &upsertCapturingQuotaRepo{}
	cache := &billingCacheStub{}
	h := buildTestHandler(repo, cache)

	body := `{"quotas":[
		{"platform":"anthropic","daily_limit_usd":10.0,"weekly_limit_usd":null,"monthly_limit_usd":100.0},
		{"platform":"openai","daily_limit_usd":80.0,"weekly_limit_usd":300.0,"monthly_limit_usd":null},
		{"platform":"gemini","daily_limit_usd":null,"weekly_limit_usd":null,"monthly_limit_usd":null},
		{"platform":"antigravity","daily_limit_usd":null,"weekly_limit_usd":null,"monthly_limit_usd":null},
		{"platform":"grok","daily_limit_usd":null,"weekly_limit_usd":null,"monthly_limit_usd":null}
	]}`
	c, w := putReq(t, body)
	h.UpdateUserPlatformQuotas(c)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if len(repo.upsertCalls) != 1 {
		t.Fatalf("UpsertForUser should be called once, got %d", len(repo.upsertCalls))
	}
	// upsert 记录数 = 请求体中至少配置了一档限额的平台数；三档全空的平台不落库，
	// 由 UpsertForUser 的"不在列表里就软删"分支处理。
	if repo.upsertCalls[0].userID != 42 || len(repo.upsertCalls[0].records) != 2 {
		t.Errorf("unexpected upsert call: %+v", repo.upsertCalls[0])
	}
	for _, r := range repo.upsertCalls[0].records {
		if r.Platform != "anthropic" && r.Platform != "openai" {
			t.Errorf("platform %q has no configured limit and must not be upserted", r.Platform)
		}
	}
	for _, platform := range service.AllowedQuotaPlatforms {
		call := deleteCall{userID: 42, platform: platform}
		if platform == service.PlatformOllamaCloud {
			require.NotContains(t, cache.deleteCalls, call)
		} else {
			require.Contains(t, cache.deleteCalls, call)
		}
	}
}

func TestLegacyQuotaSavePreservesPendingOllamaUsageForFlush(t *testing.T) {
	ctx := t.Context()
	const platform = service.PlatformOllamaCloud
	limit := 10.0
	repo := &upsertCapturingQuotaRepo{listRecords: []service.UserPlatformQuotaRecord{
		{UserID: 42, Platform: platform, DailyLimitUSD: &limit, DailyUsageUSD: 3},
	}}
	server := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	cache := repository.NewBillingCache(rdb)
	now := time.Now().UTC().Truncate(time.Second)
	entry := &service.UserPlatformQuotaCacheEntry{
		SchemaVersion: service.UserPlatformQuotaCacheSchemaV1, DailyLimitUSD: &limit,
		DailyUsageUSD: 3, WeeklyUsageUSD: 3, MonthlyUsageUSD: 3,
		DailyWindowStart: &now, WeeklyWindowStart: &now, MonthlyWindowStart: &now,
	}
	require.NoError(t, cache.SetUserPlatformQuotaCache(ctx, 42, platform, entry, time.Hour))
	require.NoError(t, cache.IncrUserPlatformQuotaUsageCache(ctx, 42, platform, 2, time.Hour, true))

	c, w := putReq(t, `{"quotas":[{"platform":"openai","daily_limit_usd":20}]}`)
	buildTestHandler(repo, cache).UpdateUserPlatformQuotas(c)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, []string{platform}, repo.upsertCalls[0].preserved)

	wheel, err := service.NewTimingWheelService()
	require.NoError(t, err)
	t.Cleanup(wheel.Stop)
	cfg := &config.Config{}
	cfg.Database.UserPlatformQuotaFlusherEnabled = true
	cfg.Database.UserPlatformQuotaFlushIntervalMs = 60000
	flusher := service.NewUserPlatformQuotaUsageFlusher(cfg, cache, repo, wheel)
	flusher.Start()
	flusher.Stop() // Synchronously flush the pending batch.
	require.Len(t, repo.snapshots, 1)
	require.Equal(t, service.UserPlatformQuotaSnapshot{
		UserID: 42, Platform: platform, DailyUsageUSD: 5, WeeklyUsageUSD: 5, MonthlyUsageUSD: 5,
		DailyWindowStart: now, WeeklyWindowStart: now, MonthlyWindowStart: now,
	}, repo.snapshots[0])
}

// TestUpdateUserPlatformQuotas_AllUnlimitedClearsRows 锁定：全部平台三档全空等价于清空，
// UpsertForUser 收到空列表（软删该用户所有活跃行），且 0 = 显式禁用仍算已配置。
func TestUpdateUserPlatformQuotas_AllUnlimitedClearsRows(t *testing.T) {
	repo := &upsertCapturingQuotaRepo{}
	cache := &billingCacheStub{}
	h := buildTestHandler(repo, cache)

	body := `{"quotas":[
		{"platform":"anthropic","daily_limit_usd":null,"weekly_limit_usd":null,"monthly_limit_usd":null},
		{"platform":"openai"}
	]}`
	c, w := putReq(t, body)
	h.UpdateUserPlatformQuotas(c)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if len(repo.upsertCalls) != 1 {
		t.Fatalf("UpsertForUser should be called once, got %d", len(repo.upsertCalls))
	}
	if len(repo.upsertCalls[0].records) != 0 {
		t.Errorf("all-unlimited input must upsert zero records, got %+v", repo.upsertCalls[0].records)
	}

	repo = &upsertCapturingQuotaRepo{}
	h = buildTestHandler(repo, &billingCacheStub{})
	c, w = putReq(t, `{"quotas":[{"platform":"gemini","daily_limit_usd":0}]}`)
	h.UpdateUserPlatformQuotas(c)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if len(repo.upsertCalls) != 1 || len(repo.upsertCalls[0].records) != 1 {
		t.Fatalf("zero limit is a configured limit and must be upserted: %+v", repo.upsertCalls)
	}
	if r := repo.upsertCalls[0].records[0]; r.Platform != "gemini" || r.DailyLimitUSD == nil || *r.DailyLimitUSD != 0 {
		t.Errorf("unexpected record: %+v", r)
	}
}

func TestUpdateUserPlatformQuotas_RejectsDuplicatePlatform(t *testing.T) {
	h := buildTestHandler(&upsertCapturingQuotaRepo{}, &billingCacheStub{})
	body := `{"quotas":[
		{"platform":"anthropic","daily_limit_usd":1},
		{"platform":"anthropic","daily_limit_usd":2}
	]}`
	c, w := putReq(t, body)
	h.UpdateUserPlatformQuotas(c)
	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestUpdateUserPlatformQuotas_RejectsInvalidPlatform(t *testing.T) {
	h := buildTestHandler(&upsertCapturingQuotaRepo{}, &billingCacheStub{})
	body := `{"quotas":[{"platform":"unknown","daily_limit_usd":1}]}`
	c, w := putReq(t, body)
	h.UpdateUserPlatformQuotas(c)
	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestUpdateUserPlatformQuotas_RejectsNegativeLimit(t *testing.T) {
	h := buildTestHandler(&upsertCapturingQuotaRepo{}, &billingCacheStub{})
	body := `{"quotas":[{"platform":"anthropic","daily_limit_usd":-1}]}`
	c, w := putReq(t, body)
	h.UpdateUserPlatformQuotas(c)
	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestUpdateUserPlatformQuotas_RejectsTooManyEntries(t *testing.T) {
	h := buildTestHandler(&upsertCapturingQuotaRepo{}, &billingCacheStub{})
	body := `{"quotas":[
		{"platform":"anthropic"},{"platform":"openai"},{"platform":"gemini"},{"platform":"antigravity"},{"platform":"grok"},{"platform":"anthropic"}
	]}`
	c, w := putReq(t, body)
	h.UpdateUserPlatformQuotas(c)
	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d: %s", w.Code, w.Body.String())
	}
}

func TestUpdateUserPlatformQuotas_ReturnsLatestState(t *testing.T) {
	repo := &upsertCapturingQuotaRepo{
		listRecords: []service.UserPlatformQuotaRecord{
			{UserID: 42, Platform: "anthropic"},
		},
	}
	cache := &billingCacheStub{}
	h := buildTestHandler(repo, cache)

	body := `{"quotas":[{"platform":"anthropic","daily_limit_usd":10}]}`
	c, w := putReq(t, body)
	h.UpdateUserPlatformQuotas(c)
	if !strings.Contains(w.Body.String(), `"platform_quotas"`) {
		t.Errorf("response should contain platform_quotas array: %s", w.Body.String())
	}
}

// ───────── T4: Reset 测试 ─────────

func postReq(t *testing.T, body string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req, _ := http.NewRequest(http.MethodPost, "/", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Params = []gin.Param{{Key: "id", Value: "42"}}
	return c, w
}

func TestResetUserPlatformQuotaWindow_Success(t *testing.T) {
	repo := &upsertCapturingQuotaRepo{}
	cache := &billingCacheStub{}
	h := buildTestHandler(repo, cache)
	body := `{"platform":"anthropic","window":"daily"}`
	c, w := postReq(t, body)
	h.ResetUserPlatformQuotaWindow(c)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if len(repo.resetCalls) != 1 {
		t.Fatalf("ResetExpiredWindow should be called once, got %d", len(repo.resetCalls))
	}
	if repo.resetCalls[0].userID != 42 ||
		repo.resetCalls[0].platform != "anthropic" ||
		repo.resetCalls[0].window != "daily" {
		t.Errorf("unexpected reset call: %+v", repo.resetCalls[0])
	}
	if len(cache.deleteCalls) != 1 ||
		cache.deleteCalls[0].userID != 42 ||
		cache.deleteCalls[0].platform != "anthropic" {
		t.Errorf("expected 1 cache delete for anthropic, got %+v", cache.deleteCalls)
	}
}

func TestResetUserPlatformQuotaWindow_RejectsInvalidWindow(t *testing.T) {
	h := buildTestHandler(&upsertCapturingQuotaRepo{}, &billingCacheStub{})
	c, w := postReq(t, `{"platform":"anthropic","window":"yearly"}`)
	h.ResetUserPlatformQuotaWindow(c)
	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestResetUserPlatformQuotaWindow_RejectsInvalidPlatform(t *testing.T) {
	h := buildTestHandler(&upsertCapturingQuotaRepo{}, &billingCacheStub{})
	c, w := postReq(t, `{"platform":"unknown","window":"daily"}`)
	h.ResetUserPlatformQuotaWindow(c)
	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}
}

func TestResetUserPlatformQuotaWindow_NotFound(t *testing.T) {
	// handler 检查 service.ErrUserPlatformQuotaNotFound（由 adapter 包装而来）
	repo := &upsertCapturingQuotaRepo{resetErr: service.ErrUserPlatformQuotaNotFound}
	h := buildTestHandler(repo, &billingCacheStub{})
	c, w := postReq(t, `{"platform":"anthropic","window":"daily"}`)
	h.ResetUserPlatformQuotaWindow(c)
	if w.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d: %s", w.Code, w.Body.String())
	}
}

func TestUpdateUserPlatformQuotas_JSONErrorOnRepoFailure(t *testing.T) {
	repo := &upsertCapturingQuotaRepo{upsertErr: errors.New("db down")}
	cache := &billingCacheStub{}
	h := buildTestHandler(repo, cache)
	body := `{"quotas":[{"platform":"anthropic","daily_limit_usd":10}]}`
	c, w := putReq(t, body)
	h.UpdateUserPlatformQuotas(c)
	if w.Code < 500 {
		t.Errorf("expected 5xx, got %d", w.Code)
	}
	// 返回 JSON 错误响应
	var body2 map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body2); err != nil {
		t.Errorf("expected JSON error body, got: %s", w.Body.String())
	}
}

func TestUpdateUserPlatformQuotas_UserNotFound(t *testing.T) {
	repo := &upsertCapturingQuotaRepo{}
	cache := &billingCacheStub{}
	adminSvc := newStubAdminService()
	adminSvc.getUserErr = service.ErrUserNotFound
	h := &UserHandler{
		userPlatformQuotaRepo: repo,
		billingCache:          cache,
		adminService:          adminSvc,
	}
	body := `{"quotas":[{"platform":"anthropic","daily_limit_usd":10}]}`
	c, w := putReq(t, body)
	h.UpdateUserPlatformQuotas(c)
	if w.Code != http.StatusNotFound {
		t.Errorf("expected 404 when user not found, got %d: %s", w.Code, w.Body.String())
	}
}

func TestResetUserPlatformQuotaWindow_UserNotFound(t *testing.T) {
	repo := &upsertCapturingQuotaRepo{}
	cache := &billingCacheStub{}
	adminSvc := newStubAdminService()
	adminSvc.getUserErr = service.ErrUserNotFound
	h := &UserHandler{
		userPlatformQuotaRepo: repo,
		billingCache:          cache,
		adminService:          adminSvc,
	}
	c, w := postReq(t, `{"platform":"anthropic","window":"daily"}`)
	h.ResetUserPlatformQuotaWindow(c)
	if w.Code != http.StatusNotFound {
		t.Errorf("expected 404 when user not found, got %d: %s", w.Code, w.Body.String())
	}
}

func TestPlatformQuotasLegacyNullCannotClearOllama(t *testing.T) {
	limit := 10.0
	repo := &upsertCapturingQuotaRepo{listRecords: []service.UserPlatformQuotaRecord{
		{Platform: service.PlatformOllamaCloud, DailyLimitUSD: &limit},
	}}
	h := buildTestHandler(repo, nil)
	// A tab opened before this quota was configured synthesized an empty row.
	c, w := putReq(t, `{"quotas":[{"platform":"openai","daily_limit_usd":5},{"platform":"ollama_cloud"}]}`)
	h.UpdateUserPlatformQuotas(c)
	if w.Code != http.StatusConflict || len(repo.upsertCalls) != 0 {
		t.Fatalf("stale empty Ollama quota was accepted: %d, writes %d", w.Code, len(repo.upsertCalls))
	}
}

func TestPlatformQuotaReplacementScope(t *testing.T) {
	limit := 10.0
	legacy := make([]PlatformQuotaInput, 0, len(service.AllowedQuotaPlatforms)-1)
	for _, platform := range service.AllowedQuotaPlatforms {
		if platform != service.PlatformOllamaCloud {
			row := PlatformQuotaInput{Platform: platform}
			if platform == "openai" {
				row.DailyLimitUSD = &limit
			}
			legacy = append(legacy, row)
		}
	}
	for _, tc := range []struct {
		name      string
		rows      []PlatformQuotaInput
		protected bool
	}{
		{"old GET and old tab save other platforms", legacy, true},
		{"old tab clears its displayed platforms", []PlatformQuotaInput{{Platform: "openai"}}, true},
		{"confirmed clear of previously loaded row", []PlatformQuotaInput{{Platform: service.PlatformOllamaCloud, Clear: true}}, false},
		{"explicit Ollama limit edit", []PlatformQuotaInput{{Platform: service.PlatformOllamaCloud, DailyLimitUSD: &limit}}, false},
		{"API explicit full replacement with empty list", []PlatformQuotaInput{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &upsertCapturingQuotaRepo{listRecords: []service.UserPlatformQuotaRecord{
				{Platform: service.PlatformOllamaCloud, DailyLimitUSD: &limit},
			}}
			cache := &billingCacheStub{}
			h := buildTestHandler(repo, cache)
			body, err := json.Marshal(UpdateUserPlatformQuotasRequest{Quotas: tc.rows})
			if err != nil {
				t.Fatal(err)
			}
			c, w := putReq(t, string(body))
			h.UpdateUserPlatformQuotas(c)
			if w.Code != http.StatusOK || len(repo.upsertCalls) != 1 {
				t.Fatalf("save failed: %d %s", w.Code, w.Body.String())
			}
			preserved := repo.upsertCalls[0].preserved
			if tc.protected {
				require.NotContains(t, cache.deleteCalls, deleteCall{42, service.PlatformOllamaCloud})
				if len(preserved) != 1 || preserved[0] != service.PlatformOllamaCloud {
					t.Fatalf("preserved %v", preserved)
				}
			} else {
				require.Empty(t, preserved)
				require.Contains(t, cache.deleteCalls, deleteCall{42, service.PlatformOllamaCloud})
			}
		})
	}
}
