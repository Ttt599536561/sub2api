//go:build integration

package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Select the fixture account while exercising the real gateway's wire codec.
type measurementTestGateway struct {
	*OpenAIGatewayService
	account *Account
}

func (g measurementTestGateway) selectMonitorProbeAccount(context.Context, *int64, string, string, map[int64]struct{}) (*Account, error) {
	return g.account, nil
}

func TestChannelMonitorV2ScheduledDefaultProbeMeasurements(t *testing.T) {
	ctx, db := t.Context(), testChannelMonitorProbeDB(t)
	start := time.Date(2031, 1, 3, 10, 0, 0, 0, time.UTC)
	cfg := cadenceTestConfig(t, db, start, start.Add(time.Minute), 1, 3, time.Minute)
	// Read a previously saved policy for a group with no real requests last round.
	const oldPolicy = `{"enabled":true,"minimum_real_requests":20,"published_groups":[
		{"group_id":1,"probe_model":"model-1","probes_per_round":3,"custom_prompt_enabled":true,"custom_prompt":"legacy text"}]}`
	require.NoError(t, json.Unmarshal([]byte(oldPolicy), &cfg.LowTrafficDisplay))
	require.NoError(t, cfg.LowTrafficDisplay.validate(cfg.GroupIDs))

	type sent struct {
		model, prompt string
		limit         int64
	}
	requests := make(chan sent, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		limit := gjson.GetBytes(body, "max_tokens").Int()
		requests <- sent{gjson.GetBytes(body, "model").String(), gjson.GetBytes(body, "messages.0.content").String(), limit}
		// Even a loopback response must span a clock tick to supply a measured duration.
		time.Sleep(5 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"object":"chat.completion","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"OK"}}],"usage":{"prompt_tokens":8,"completion_tokens":1,"total_tokens":9}}`)
	}))
	defer server.Close()
	gateway := measurementTestGateway{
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
	count := 0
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
			require.Equal(t, "model-1", got.model)
			require.Equal(t, "Reply with OK.", got.prompt)
			require.EqualValues(t, 1, got.limit)
			require.NoError(t, worker.finishProbe(ctx, job, result))
			var tokens int64
			var ms float64
			require.NoError(t, db.QueryRowContext(ctx, `SELECT output_tokens,duration_ms FROM channel_monitor_v2_probe_attempts WHERE group_id=$1 AND round_start=$2 AND ordinal=$3`, job.groupID, job.round, job.ordinal).Scan(&tokens, &ms))
			require.EqualValues(t, 1, tokens)
			require.GreaterOrEqual(t, ms, float64(5), "duration includes the wait for the upstream response")
			count++
		}
	}
	require.Equal(t, 3, count)
}
