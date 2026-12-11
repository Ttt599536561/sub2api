//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUserKeyFastReservation(t *testing.T) {
	const model = "gpt-5.4"
	price, userRate, catalogFast := 0.005, 0.6, 9.0
	svc := newOpenAIRecordUsageServiceForTest(&openAIRecordUsageLogRepoStub{}, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, &openAIUserGroupRateRepoStub{rate: &userRate})
	svc.resolver = NewModelPricingResolver(nil, svc.billingService)
	group := &Group{ID: 42, Platform: PlatformOpenAI, Hydrated: true, Status: StatusActive, RateMultiplier: 1, AllowUserKeyFast: true,
		ModelPricing: []ChannelModelPricing{{Models: []string{model}, BillingMode: BillingModeToken, InputPrice: &price, OutputPrice: &price, FastMultiplier: &catalogFast}}}
	user := &User{ID: 11}
	key := &APIKey{GroupID: &group.ID, Group: group, UserID: user.ID, User: user}
	account := Account{ID: 100, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true, Type: AccountTypeAPIKey}
	cache := &inflightSnapshotCacheStub{byBucket: map[string][]Account{inflightBucketKey(group.ID, PlatformOpenAI): {account}}}
	svc.schedulerSnapshot = NewSchedulerSnapshotService(cache, nil, &inflightCountingAccountRepo{}, nil, svc.cfg)
	for _, tc := range []struct {
		name          string
		enabled       bool
		action, scope string
		want          float64
	}{
		{"K2_standard", false, "", "", .60},
		{"K1_priority", true, "", "", 1.20},
		{"filtered_api_key", true, BetaPolicyActionFilter, BetaPolicyScopeAPIKey, .60},
		{"filter_other_credential_type", true, BetaPolicyActionFilter, BetaPolicyScopeOAuth, 1.20},
		{"blocked", true, BetaPolicyActionBlock, BetaPolicyScopeAll, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			if tc.action != "" {
				ctx = withOpenAIFastPolicyContext(ctx, &OpenAIFastPolicySettings{Rules: []OpenAIFastPolicyRule{{Action: tc.action, Scope: tc.scope, ServiceTier: OpenAIFastTierPriority, UserIDs: []int64{user.ID}}}})
			}
			key.UserFastEnabled = tc.enabled
			got, priced := svc.EstimateInflightReservation(ctx, key, InflightEstimateRequest{Model: model, BodyBytes: 400, MaxTokens: 100, Kind: InflightEstimateToken})
			require.True(t, priced)
			require.InDelta(t, tc.want, got, 1e-10)
		})
	}
}

func TestUserKeyFastRequestPolicySnapshot(t *testing.T) {
	repo := &openAIFastPolicyRepoStub{values: map[string]string{}}
	svc := &OpenAIGatewayService{settingService: NewSettingService(repo, nil)}
	group := &Group{ID: 8, Platform: PlatformOpenAI, AllowUserKeyFast: true}
	key := &APIKey{GroupID: &group.ID, Group: group, UserFastEnabled: true}
	first := ApplyAPIKeyFastModeToContext(context.Background(), key)
	require.Empty(t, requestOpenAIFastPolicy(first, svc.settingService).Rules)
	repo.values[SettingKeyOpenAIFastPolicySettings] = `{"rules":[{"action":"filter","service_tier":"priority","scope":"all"}]}`
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	action, _ := svc.evaluateOpenAIFastPolicy(first, account, "gpt-5.4", "priority")
	require.Equal(t, BetaPolicyActionPass, action)
	second := ApplyAPIKeyFastModeToContext(context.Background(), key)
	action, _ = svc.evaluateOpenAIFastPolicy(second, account, "gpt-5.4", "priority")
	require.Equal(t, BetaPolicyActionFilter, action)
}
