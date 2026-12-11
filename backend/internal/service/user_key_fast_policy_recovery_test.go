//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type recoveringKeyFastSettings struct {
	openAIFastPolicyRepoStub
	err   error
	reads int
}

func (r *recoveringKeyFastSettings) GetValue(ctx context.Context, name string) (string, error) {
	r.reads++
	if r.err != nil {
		return "", r.err
	}
	return r.openAIFastPolicyRepoStub.GetValue(ctx, name)
}

func TestUserKeyFastFailedReadDoesNotAuthorizeOrPoisonConnection(t *testing.T) {
	group := &Group{ID: 8, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, AllowUserKeyFast: true}
	key := &APIKey{Group: group, GroupID: &group.ID, UserFastEnabled: true}
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	raw := []byte(`{"type":"response.create","model":"gpt-5.4"}`)
	for _, action := range []string{BetaPolicyActionFilter, BetaPolicyActionBlock} {
		t.Run(action, func(t *testing.T) {
			ctx := ApplyAPIKeyFastModeToContext(context.WithValue(context.Background(), ctxkey.Group, group), key)
			repo := &recoveringKeyFastSettings{err: errors.New("policy read unavailable")}
			svc := &OpenAIGatewayService{settingService: NewSettingService(repo, nil)}
			require.Nil(t, requestOpenAIFastPolicy(ctx, svc.settingService), "prefetch during outage")
			_, err := svc.applyOpenAIFastPolicyToBody(ctx, account, "gpt-5.4", raw)
			var blocked *OpenAIFastBlockedError
			require.ErrorAs(t, err, &blocked)
			require.Contains(t, blocked.Message, "temporarily unavailable")
			repo.err = nil
			repo.values = map[string]string{SettingKeyOpenAIFastPolicySettings: "{"}
			_, denied, err := svc.applyOpenAIFastPolicyToWSResponseCreate(ctx, account, "gpt-5.4", raw)
			require.NoError(t, err)
			require.NotNil(t, denied)
			policy := openAIFastFilterPriorityPolicy()
			policy.Rules[0].Action = action
			encoded, err := json.Marshal(policy)
			require.NoError(t, err)
			repo.values[SettingKeyOpenAIFastPolicySettings] = string(encoded)
			for range 2 {
				out, denied, err := svc.applyOpenAIFastPolicyToWSResponseCreate(ctx, account, "gpt-5.4", raw)
				require.NoError(t, err)
				if action == BetaPolicyActionBlock {
					require.NotNil(t, denied)
				} else {
					require.Nil(t, denied)
					require.False(t, gjson.GetBytes(out, "service_tier").Exists())
				}
				repo.err = errors.New("successful snapshot must be reused")
			}
			require.Equal(t, 4, repo.reads)
		})
	}
}

func TestUserKeyFastStrictReadValidatesStoredRules(t *testing.T) {
	repo := &recoveringKeyFastSettings{}
	svc := NewSettingService(repo, nil)
	for _, raw := range []string{
		" null ",
		`{"rules":[{"scope":"all","action":"bad"}]}`,
		`{"rules":[{"scope":"wrong","action":"filter"}]}`,
		`{"rules":[{"scope":"all","action":"pass","fallback_action":"oops"}]}`,
	} {
		repo.values = map[string]string{SettingKeyOpenAIFastPolicySettings: raw}
		policy, err := svc.readOpenAIFastPolicySettings(t.Context(), true)
		require.Error(t, err, raw)
		require.Nil(t, policy)
	}
	repo.values[SettingKeyOpenAIFastPolicySettings] = `{"rules":[]}`
	policy, err := svc.readOpenAIFastPolicySettings(t.Context(), true)
	require.NoError(t, err)
	require.Empty(t, policy.Rules)
}

func TestUserKeyFastAuditMatchesLedger(t *testing.T) {
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	defer slog.SetDefault(previous)
	for _, id := range []string{"", "upstream-example"} {
		buf.Reset()
		logs := &openAIRecordUsageLogRepoStub{inserted: true}
		svc := newOpenAIRecordUsageServiceForTest(logs, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
		user := &User{ID: 1}
		group := &Group{ID: 2, Platform: PlatformOpenAI, RateMultiplier: 1, AllowUserKeyFast: true}
		key := &APIKey{ID: 3, GroupID: &group.ID, Group: group, User: user, UserFastEnabled: true}
		result := &OpenAIForwardResult{RequestID: id, Model: "gpt-5.4", ServiceTier: new("priority"), UpstreamResponseServiceTier: "default", userKeyFastPolicy: true, Usage: OpenAIUsage{InputTokens: 100}}
		ctx := context.Background()
		if id != "" {
			ctx = context.WithValue(ctx, ctxkey.ClientRequestID, "original-42")
		}
		err := svc.RecordUsage(ctx, &OpenAIRecordUsageInput{User: user, APIKey: key, Account: &Account{ID: 4, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, Result: result})
		require.NoError(t, err)
		require.NotNil(t, logs.lastLog)
		require.NotEmpty(t, logs.lastLog.RequestID)
		found := false
		for _, line := range bytes.Split(buf.Bytes(), []byte("\n")) {
			event := gjson.ParseBytes(line)
			if event.Get("msg").String() != "billing.user_key_fast_settled" {
				continue
			}
			require.Equal(t, logs.lastLog.RequestID, event.Get("request_id").String())
			require.True(t, event.Get("upstream_request_id").Exists())
			require.Equal(t, id, event.Get("upstream_request_id").String())
			found = true
		}
		require.True(t, found, buf.String())
	}
}
