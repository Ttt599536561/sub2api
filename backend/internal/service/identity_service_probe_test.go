package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestChannelMonitorV2ProbeAgentIdentityUsesExistingTaskOnly(t *testing.T) {
	var registrations atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		registrations.Add(1)
		_, _ = io.WriteString(w, `{"task_id":"registered"}`)
	}))
	defer server.Close()
	oldBase := openAIAgentIdentityAuthAPIBaseURL
	openAIAgentIdentityAuthAPIBaseURL = server.URL
	t.Cleanup(func() { openAIAgentIdentityAuthAPIBaseURL = oldBase })

	key, privateKey := newTestAgentIdentityKey(t)
	for _, task := range []string{"", "existing-task"} {
		t.Run("task="+task, func(t *testing.T) {
			account := &Account{
				ID: 31, Type: AccountTypeOAuth, Platform: PlatformOpenAI,
				Credentials: map[string]any{
					"auth_mode":         OpenAIAuthModeAgentIdentity,
					"agent_private_key": privateKey,
					"agent_runtime_id":  key.runtimeID,
					"task_id":           task,
				},
			}
			repo := &agentIdentityCredentialsRepo{account: account}
			event := `data: {"type":"response.completed","response":{"id":"resp_probe","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"OK"}]}]}}` + "\n\n"
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(event)),
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, accountRepo: repo, httpUpstream: upstream}
			pool := svc.getOpenAIWSConnPool()
			defer pool.Close()
			wsAccount := pool.getOrCreateAccountPool(account.ID)

			ctx := withMonitorProbeContext(context.Background())
			body := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"Reply with OK."}],"max_tokens":1,"stream":false}`)
			c, _ := newMonitorProbeContext(ctx, "/v1/chat/completions", body)
			before := registrations.Load()
			_, err := svc.ForwardAsChatCompletions(ctx, c, account, body, "", "")
			assert.Equal(t, before, registrations.Load())
			assert.Zero(t, len(repo.credentials), "probe must not persist credentials")
			assert.Equal(t, task, account.GetCredential("task_id"))
			wsAccount.mu.Lock()
			generation := wsAccount.generation
			wsAccount.mu.Unlock()
			assert.Zero(t, generation, "normal WebSocket connections remain usable")
			if task == "" {
				require.Error(t, err)
				require.Empty(t, upstream.requests, "skip before dispatch")
				require.False(t, MonitorProbeWasDispatched(ctx))
			} else {
				require.NoError(t, err)
				require.Len(t, upstream.requests, 1)
				require.Equal(t, task, decodeAgentAssertionTask(t, upstream.lastReq.Header.Get("Authorization")))
			}
		})
	}
}

type monitorProbeIdentityCache struct {
	stubIdentityCache
	session       string
	sessionWrites int
}

func (c *monitorProbeIdentityCache) GetMaskedSessionID(context.Context, int64) (string, error) {
	return c.session, nil
}

func (c *monitorProbeIdentityCache) SetMaskedSessionID(_ context.Context, _ int64, id string) error {
	c.session = id
	c.sessionWrites++
	return nil
}

func TestChannelMonitorV2ProbeClaudeOAuthLeavesUserIdentityUntouched(t *testing.T) {
	const accountUUID = "9231541f-1979-499d-a614-3ea04866ef7f"
	const session = "2492562d-57bd-4b7d-b27d-50b235517bd5"
	const response = `{"type":"message","role":"assistant","content":[{"type":"text","text":"OK"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`
	gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{})
	t.Cleanup(func() { gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{}) })
	for _, warm := range []bool{false, true} {
		name := "cold"
		if warm {
			name = "existing"
		}
		t.Run(name, func(t *testing.T) {
			cache := &monitorProbeIdentityCache{}
			if warm {
				fp := defaultFingerprint()
				fp.ClientID = generateClientID()
				fp.UpdatedAt = time.Now().Add(-48 * time.Hour).Unix()
				cache.fingerprint = &fp
				cache.session = session
			}
			upstream := &anthropicHTTPUpstreamRecorder{}
			svc := newForwardPartialUsageServiceForTest(upstream)
			svc.identityService = NewIdentityService(cache)
			svc.settingService = NewSettingService(&gatewayTTLSettingRepo{}, svc.cfg)
			account := newAnthropicOAuthAccountForPartialUsageTest()
			account.Extra = map[string]any{"account_uuid": accountUUID, "session_id_masking_enabled": true}
			forward := func(ctx context.Context, userAgent string) *ParsedUserID {
				t.Helper()
				body := []byte(`{"model":"claude-haiku-4-5","max_tokens":1,"messages":[{"role":"user","content":"Reply with OK."}],"stream":false}`)
				c, _ := newMonitorProbeContext(ctx, "/v1/messages", body)
				if userAgent != "" {
					c.Request.Header.Set("User-Agent", userAgent)
					c.Request.Header.Set("X-Stainless-OS", "MacOS")
				}
				parsed, err := ParseGatewayRequest(NewRequestBodyRef(body), PlatformAnthropic)
				require.NoError(t, err)
				upstream.resp = &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(response)),
				}
				_, err = svc.Forward(ctx, c, account, parsed)
				require.NoError(t, err)
				id := ParseMetadataUserID(gjson.GetBytes(upstream.lastBody, "metadata.user_id").String())
				require.NotNil(t, id)
				require.NotEmpty(t, id.DeviceID)
				require.NotEmpty(t, id.SessionID)
				require.Equal(t, accountUUID, id.AccountUUID)
				return id
			}
			probe := forward(withMonitorProbeContext(context.Background()), "")
			assert.Zero(t, cache.setCalls, "probe must not initialize or renew an account fingerprint")
			assert.Zero(t, cache.sessionWrites, "probe must not initialize or renew a user session")
			if warm {
				assert.Equal(t, cache.fingerprint.ClientID, probe.DeviceID)
				assert.NotEqual(t, session, probe.SessionID)
			}
			user := forward(context.Background(), defaultFingerprint().UserAgent)
			require.Positive(t, cache.setCalls)
			require.Equal(t, 1, cache.sessionWrites)
			require.Equal(t, cache.session, user.SessionID)
			require.Equal(t, cache.fingerprint.ClientID, user.DeviceID)
			if warm {
				require.Equal(t, session, user.SessionID)
			} else {
				require.Equal(t, "MacOS", cache.fingerprint.StainlessOS)
			}
		})
	}
}
