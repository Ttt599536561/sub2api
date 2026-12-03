//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestChannelMonitorV2ProbeOAuthDoesNotRefreshOrWriteCredentials(t *testing.T) {
	type tokenGetter interface {
		GetAccessToken(context.Context, *Account) (string, error)
	}

	for _, platform := range []string{PlatformOpenAI, PlatformAnthropic, PlatformGemini, PlatformAntigravity, PlatformGrok} {
		t.Run(platform, func(t *testing.T) {
			cache := newOpenAITokenCacheStub()
			providers := map[string]tokenGetter{
				PlatformOpenAI:      &OpenAITokenProvider{tokenCache: cache},
				PlatformAnthropic:   &ClaudeTokenProvider{tokenCache: cache},
				PlatformGemini:      &GeminiTokenProvider{tokenCache: cache},
				PlatformAntigravity: &AntigravityTokenProvider{tokenCache: cache},
				PlatformGrok:        &GrokTokenProvider{tokenCache: cache},
			}
			account := &Account{
				ID: 42, Type: AccountTypeOAuth, Platform: platform,
				Status: StatusActive, Schedulable: true,
				Credentials: map[string]any{
					"access_token": "existing-token", "refresh_token": "refresh-token",
					"expires_at": time.Now().Add(time.Minute).Format(time.RFC3339),
				},
			}
			token, err := providers[platform].GetAccessToken(withMonitorProbeContext(context.Background()), account)
			require.NoError(t, err)
			require.Equal(t, "existing-token", token)
			require.Zero(t, cache.lockCalled, "the background refresh service owns token refresh")
			require.Zero(t, cache.setCalled, "a probe should not publish to the shared credential cache")
		})
	}
}

func TestChannelMonitorV2ProbeExpiredOpenAICredentialDoesNotDisableAccount(t *testing.T) {
	account := &Account{
		ID: 42, Type: AccountTypeOAuth, Platform: PlatformOpenAI,
		Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{
			"access_token": "expired-token",
			"expires_at":   time.Now().Add(-time.Minute).Format(time.RFC3339),
		},
	}
	repo := &tokenRefreshAccountRepo{}
	provider := NewOpenAITokenProvider(repo, nil, nil)
	token, err := provider.GetAccessToken(withMonitorProbeContext(context.Background()), account)
	require.Error(t, err)
	require.Empty(t, token)
	require.Zero(t, repo.setErrorCalls, "an expired probe credential must not disable a shared account")
}
