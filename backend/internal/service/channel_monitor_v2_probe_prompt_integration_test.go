//go:build integration

package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Select the shared fixture account while exercising the real gateway's wire codec.
type promptTestGateway struct {
	*OpenAIGatewayService
	account *Account
}

func (g promptTestGateway) selectMonitorProbeAccount(context.Context, *int64, string, string, map[int64]struct{}) (*Account, error) {
	return g.account, nil
}

func TestChannelMonitorV2ScheduledCustomPromptOnWire(t *testing.T) {
	ctx, db := t.Context(), testChannelMonitorProbeDB(t)
	const prompt = "提示词甲\n请给出完整句子。"
	start := time.Date(2031, 1, 3, 10, 0, 0, 0, time.UTC)
	cfg := cadenceTestConfig(t, db, start, start.Add(time.Minute), 3, 3, time.Minute)
	for i := range cfg.LowTrafficDisplay.PublishedGroups {
		g := &cfg.LowTrafficDisplay.PublishedGroups[i]
		g.CustomPromptEnabled = g.GroupID != 2
		g.CustomPrompt = prompt
		g.ProbeModel = fmt.Sprintf("model-%d", g.GroupID)
	}
	// Group 3 has an unsuccessful real request and remains below the threshold.
	_, err := db.ExecContext(ctx, `INSERT INTO channel_monitor_v2_metrics_1m(group_id,bucket_start,error_requests) VALUES(3,$1,1)`, start.Add(-time.Minute))
	require.NoError(t, err)

	type sent struct {
		model, prompt string
		limit         int64
	}
	requests := make(chan sent, 9)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		limit := gjson.GetBytes(body, "max_tokens").Int()
		requests <- sent{gjson.GetBytes(body, "model").String(), gjson.GetBytes(body, "messages.0.content").String(), limit}
		content, tokens := "OK", 1
		if limit > 1 {
			content, tokens = "A longer test reply.", 5
		}
		// Even a loopback response must span a clock tick to supply a measured duration.
		time.Sleep(5 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"object":"chat.completion","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":%q}}],"usage":{"prompt_tokens":8,"completion_tokens":%d,"total_tokens":%d}}`, content, tokens, 8+tokens)
	}))
	defer server.Close()
	gateway := promptTestGateway{
		OpenAIGatewayService: &OpenAIGatewayService{
			cfg: &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{AllowInsecureHTTP: true}}},
			httpUpstream: &systemOneHTTPUpstream{do: func(req *http.Request) (*http.Response, error) {
				if err := MarkMonitorProbeDispatched(req.Context()); err != nil {
					return nil, err
				}
				return server.Client().Do(req)
			}},
		},
		account: &Account{
			ID: 101, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
			GroupIDs:    cfg.GroupIDs,
			Credentials: map[string]any{"api_key": "test", "base_url": server.URL},
			Extra:       map[string]any{"openai_responses_supported": false},
		},
	}
	worker := &ChannelMonitorV2ProbeWorker{db: db}
	sender := &monitorProbeGatewaySender{openai: gateway, concurrency: &monitorProbeAccountSlotStub{allowed: true}}
	counts := map[int64]int{}
	for at := start; at.Before(start.Add(time.Minute)); at = at.Add(time.Second) {
		jobs, err := worker.schedule(ctx, cfg, at)
		require.NoError(t, err)
		for _, job := range jobs {
			executor := monitorProbeExecutor{
				groups: monitorProbeGroupReaderStub{group: &Group{ID: job.groupID, Platform: PlatformOpenAI, Status: StatusActive}},
				sender: sender,
			}
			result := executor.run(ctx, job, job.enabledPlatforms)
			require.Equal(t, "success", result.status, result.reason)
			require.NotNil(t, result.DurationMs, "mock upstream response must span a measurable interval")
			var got sent
			select {
			case got = <-requests:
			default:
				t.Fatal("upstream did not receive probe")
			}
			require.Equal(t, job.model, got.model)
			wantTokens := int64(1)
			if job.groupID == 1 {
				require.Equal(t, prompt, got.prompt)
				require.Greater(t, got.limit, int64(1))
				wantTokens = 5
			} else {
				require.Equal(t, "Reply with OK.", got.prompt)
				require.EqualValues(t, 1, got.limit)
			}
			require.NoError(t, worker.finishProbe(ctx, job, result))
			var tokens int64
			var ms float64
			require.NoError(t, db.QueryRowContext(ctx, `SELECT output_tokens,duration_ms FROM channel_monitor_v2_probe_attempts WHERE group_id=$1 AND round_start=$2 AND ordinal=$3`, job.groupID, job.round, job.ordinal).Scan(&tokens, &ms))
			require.Equal(t, wantTokens, tokens)
			require.Positive(t, ms)
			counts[job.groupID]++
		}
	}
	require.Equal(t, map[int64]int{1: 3, 2: 3, 3: 3}, counts)
}
