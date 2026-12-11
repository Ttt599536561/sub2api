//go:build unit

package service

import (
	"context"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"net/http/httptest"
	"testing"
)

type authCachePolicyRepo struct {
	*authRepoStub
	policy APIKeyFastPolicy
	calls  int
}

func (r *authCachePolicyRepo) GetAPIKeyFastPolicy(context.Context, int64) (APIKeyFastPolicy, error) {
	r.calls++
	return r.policy, nil
}

func TestResponsesAuthPolicyEliminatesSecondReadOnlyForSameHTTPRequest(t *testing.T) {
	group := int64(2)
	repo := &authCachePolicyRepo{authRepoStub: &authRepoStub{}, policy: APIKeyFastPolicy{GroupID: group, Platform: PlatformOpenAI, ResponsesPromptCacheKeyEnabled: true}}
	cache := &authCacheStub{getAuthCache: func(context.Context, string) (*APIKeyAuthCacheEntry, error) {
		return &APIKeyAuthCacheEntry{Snapshot: &APIKeyAuthSnapshot{Version: apiKeyAuthSnapshotVersion, APIKeyID: 7, UserID: 8, GroupID: &group, Group: &APIKeyAuthGroupSnapshot{ID: group, Platform: PlatformOpenAI}}}, nil
	}}
	auth := NewAPIKeyService(repo, nil, nil, nil, nil, cache, &config.Config{APIKeyAuth: config.APIKeyAuthCacheConfig{L2TTLSeconds: 60}})
	store := &responsesPolicyTestStore{enabled: map[int64]bool{2: false, 3: true}}
	gw := &OpenAIGatewayService{responsesPromptCacheReader: store}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	read := func(key *APIKey, frame bool) bool {
		t.Helper()
		c.Set("api_key", key)
		ctx := gw.captureResponsesPromptCachePolicy(c.Request.Context(), c, []byte(`{"model":"gpt-5.1"}`), frame)
		p, ok := ctx.Value(responsesPromptCachePolicyContextKey{}).(responsesPromptCachePolicy)
		require.True(t, ok)
		require.NoError(t, p.readErr)
		return p.enabled
	}
	first, err := auth.GetByKey(c.Request.Context(), "warm")
	require.NoError(t, err)
	repo.policy.ResponsesPromptCacheKeyEnabled = false
	second, err := auth.GetByKey(c.Request.Context(), "warm")
	require.NoError(t, err)
	require.True(t, read(first, false))
	require.False(t, read(second, false))
	require.Equal(t, 2, repo.calls)
	require.Zero(t, store.reads)
	require.False(t, read(first, true), "WS must not use handshake policy")
	store.enabled[2] = true
	require.True(t, read(first, true))
	second.GroupID = new(int64(3))
	require.True(t, read(second, false), "a rebound request must recheck its own group")
	require.Equal(t, 3, store.reads)
}
