package service

import (
	"context"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type probeFallbackGatewayFixture struct {
	*OpenAIGatewayService
	forwarded []int64
}

func (s *probeFallbackGatewayFixture) ForwardAsChatCompletions(ctx context.Context, c *gin.Context, a *Account, body []byte, hash, model string) (*OpenAIForwardResult, error) {
	s.forwarded = append(s.forwarded, a.ID)
	c.JSON(200, gin.H{})
	return &OpenAIForwardResult{}, nil
}

func TestChannelMonitorV2ProbeRoutesToFreeAccountInSharedGroup(t *testing.T) {
	repo := stubOpenAIAccountRepo{accounts: []Account{
		{ID: 11, GroupIDs: []int64{1, 2}, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 1},
		{ID: 12, GroupIDs: []int64{1, 2}, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 2}}}
	cache := stubConcurrencyCache{acquireResults: map[int64]bool{11: false, 12: true}}
	slots := NewConcurrencyService(cache)
	gw := &probeFallbackGatewayFixture{OpenAIGatewayService: &OpenAIGatewayService{accountRepo: repo, cache: &stubGatewayCache{}, concurrencyService: slots}}
	sender := monitorProbeGatewaySender{openai: gw, concurrency: slots}
	for _, group := range []int64{1, 2} {
		resp, err := sender.Probe(t.Context(), group, PlatformOpenAI, "gpt-4", newMonitorProbeCandidates())
		require.NoError(t, err)
		require.EqualValues(t, 12, resp.AccountID)
	}
	require.Equal(t, []int64{12, 12}, gw.forwarded)
}

func TestSlowMonitorClaimCommitRetainsSeparation(t *testing.T) {
	start := time.Now()
	jobs := make([]monitorProbeJob, 5)
	for i := range jobs {
		jobs[i] = monitorProbeJob{ordinal: i + 1, notBefore: start.Add(time.Duration(i) * 250 * time.Millisecond)}
	}
	for _, tc := range []struct {
		elapsed  time.Duration
		returned int
	}{
		{50 * time.Millisecond, 0}, {525 * time.Millisecond, 2}, {740 * time.Millisecond, 3}, {2 * time.Second, 4},
	} {
		ready, overdue := splitOverdueMonitorClaims(jobs, start.Add(tc.elapsed))
		require.Len(t, overdue, tc.returned)
		require.Equal(t, jobs[tc.returned:], ready)
	}
}

type compositeProbeForwardFixture struct {
	*OpenAIGatewayService
	selected        []int64
	forwardPlatform string
}

func (f *compositeProbeForwardFixture) ForwardAsChatCompletions(ctx context.Context, c *gin.Context, account *Account, body []byte, _, _ string) (*OpenAIForwardResult, error) {
	if err := MarkMonitorProbeDispatched(ctx); err != nil {
		return nil, err
	}
	f.forwardPlatform, _ = ResolvedTargetPlatformFromContext(ctx)
	f.selected = append(f.selected, account.ID)
	c.JSON(200, gin.H{"choices": []gin.H{{"finish_reason": "stop", "message": gin.H{"content": "OK"}}}})
	return &OpenAIForwardResult{}, nil
}

func TestChannelMonitorV2ProbeCompositeAccountOwnership(t *testing.T) {
	const model = "probe-alias"
	group := newGenericPoolTestGroup(42)
	mk := func(id int64, platform, claim string, priority int) Account {
		return genericPoolTestAccount(id, platform, group.ID, priority,
			map[string]any{"model_mapping": map[string]any{claim: "gpt-4.1-mini"}}, nil)
	}
	accounts := []Account{
		mk(101, PlatformAnthropic, model, 0),
		mk(102, PlatformOpenAI, "*", 1),
		mk(103, PlatformOpenAI, model, 2),
	}
	for _, tc := range []struct {
		name       string
		source     string
		platform   string
		candidates []string
		enabled    []string
		wantSend   bool
	}{
		{"pool filters disabled provider and weaker claim", CompositeRouteSourceAccountPool, "", []string{PlatformAnthropic, PlatformOpenAI}, []string{PlatformOpenAI}, true},
		{"pool has no enabled candidates", CompositeRouteSourceAccountPool, "", []string{PlatformAnthropic, PlatformOpenAI}, []string{PlatformGemini}, false},
		{"single platform retains required claim", CompositeRouteSourceAccount, PlatformOpenAI, nil, []string{PlatformOpenAI}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := &compositePoolTestCache{}
			gw, _ := newGenericPoolTestService(accounts, group, cache, nil)
			openai := &compositeProbeForwardFixture{OpenAIGatewayService: &OpenAIGatewayService{
				accountRepo: stubOpenAIAccountRepo{accounts: accounts}, cache: cache,
			}}
			slots := &monitorProbeAccountSlotStub{allowed: true}
			e := monitorProbeExecutor{groups: monitorProbeGroupReaderStub{group: group},
				resolver: monitorProbeRouteResolverStub{decision: CompositeRouteDecision{
					Matched: true, GroupID: group.ID, PublicModel: model, Source: tc.source, TargetPlatform: tc.platform,
					UpstreamModel: model, CandidatePlatforms: tc.candidates, RequiredClaimStrength: CompositeClaimExplicit,
				}},
				sender: &monitorProbeGatewaySender{gateway: gw, openai: openai, concurrency: slots},
			}
			got := e.run(t.Context(), monitorProbeJob{groupID: group.ID, model: model}, tc.enabled)
			if tc.wantSend {
				require.Equal(t, "success", got.status)
				require.Equal(t, []int64{103}, openai.selected)
				require.Equal(t, PlatformOpenAI, openai.forwardPlatform)
				require.EqualValues(t, 103, slots.accountID)
				require.True(t, slots.released)
			} else {
				require.Equal(t, "not_dispatched", got.reason)
				require.Empty(t, openai.selected)
				require.Zero(t, slots.accountID)
			}
			require.Empty(t, cache.setKeys)
			require.Empty(t, cache.delKeys)
		})
	}
}

type probePrivacyAccountRepo struct {
	*genericPoolTestAccountRepo
	flagged []int64
}

func (r *probePrivacyAccountRepo) SetError(_ context.Context, id int64, _ string) error {
	r.flagged = append(r.flagged, id)
	return nil
}
func TestChannelMonitorV2ProbePoolRejectsPrivacyMismatchWithoutMutatingAccount(t *testing.T) {
	const model = "probe-alias"
	group := newGenericPoolTestGroup(42)
	group.RequirePrivacySet = true
	credentials := map[string]any{"model_mapping": map[string]any{model: "gpt-4.1-mini"}}
	accounts := []Account{
		genericPoolTestAccount(1, PlatformOpenAI, 42, 1, credentials, nil),
		genericPoolTestAccount(2, PlatformOpenAI, 42, 2, credentials, map[string]any{"privacy_mode": PrivacyModeTrainingOff}),
	}
	gw, accountsRepo := newGenericPoolTestService(accounts, group, &compositePoolTestCache{}, nil)
	privacyRepo := &probePrivacyAccountRepo{genericPoolTestAccountRepo: accountsRepo}
	gw.accountRepo = privacyRepo
	openai := &compositeProbeForwardFixture{}
	e := monitorProbeExecutor{groups: monitorProbeGroupReaderStub{group: group}, resolver: monitorProbeRouteResolverStub{decision: CompositeRouteDecision{
		Matched: true, GroupID: group.ID, PublicModel: model, Source: CompositeRouteSourceAccountPool, CandidatePlatforms: []string{PlatformOpenAI, PlatformAnthropic}, RequiredClaimStrength: CompositeClaimExplicit,
	}}, sender: &monitorProbeGatewaySender{gateway: gw, openai: openai, concurrency: &monitorProbeAccountSlotStub{allowed: true}}}
	got := e.run(t.Context(), monitorProbeJob{groupID: group.ID, model: model}, []string{PlatformOpenAI, PlatformAnthropic})
	require.Equal(t, "success", got.status)
	require.Equal(t, []int64{2}, openai.selected)
	require.Empty(t, privacyRepo.flagged)
	account, err := gw.SelectAccountForModelWithExclusions(genericPoolTestContext([]string{PlatformOpenAI, PlatformAnthropic}), &group.ID, "", model, nil)
	require.NoError(t, err)
	require.EqualValues(t, 2, account.ID)
	require.Equal(t, []int64{1}, privacyRepo.flagged)
}
