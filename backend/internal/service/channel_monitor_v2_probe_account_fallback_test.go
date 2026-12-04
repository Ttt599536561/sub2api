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
		resp, err := sender.Probe(t.Context(), group, PlatformOpenAI, "gpt-4", "")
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
