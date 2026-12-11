package repository

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestHTTPUpstreamTimingIsOptInAndPreservesReuse(t *testing.T) {
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(20 * time.Millisecond)
		_, _ = io.WriteString(w, "reply")
	}))
	defer srv.Close()
	cfg := &config.Config{}
	client := NewHTTPUpstream(cfg).(*httpUpstreamService)
	req, err := http.NewRequestWithContext(t.Context(), "GET", srv.URL, nil)
	require.NoError(t, err)
	original, trace := client.traceUpstream(req)
	require.Same(t, req, original)
	require.Nil(t, trace)

	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(old)
	cfg.Gateway.UpstreamTimingSamplePercent = 100
	var observed atomic.Int32
	for range 2 {
		parent := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { observed.Add(1) }})
		req, err := http.NewRequestWithContext(parent, http.MethodPost, srv.URL+"/private-path?key=private-token", strings.NewReader("private-prompt"))
		require.NoError(t, err)
		req.Header.Set("Authorization", "private-auth")
		resp, err := client.Do(req, "", 37, 1)
		require.NoError(t, err)
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		require.Equal(t, "reply", string(data))
	}
	require.Equal(t, int32(2), count.Load())
	require.Equal(t, int32(2), observed.Load())
	require.NotContains(t, logs.String(), "private-")
	require.NotContains(t, logs.String(), srv.URL)
	var samples []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if !strings.Contains(l, "gateway.upstream_timing") {
			continue
		}
		var event map[string]any
		require.NoError(t, json.Unmarshal([]byte(l), &event))
		samples = append(samples, event)
		t.Log(l)
	}
	require.Len(t, samples, 2)
	for i, event := range samples {
		require.Equal(t, float64(37), event["account_id"])
		require.Equal(t, i == 1, event["reused"])
		require.Equal(t, float64(1), event["conn_attempts"])
		require.GreaterOrEqual(t, event["acquire_ms"].(float64), 0.0)
		require.Greater(t, event["wait_first_byte_ms"].(float64), 0.0)
		require.GreaterOrEqual(t, event["ttfb_ms"].(float64), event["wait_first_byte_ms"].(float64))
	}
}

func TestUpstreamTimingUnknownIntervals(t *testing.T) {
	now := time.Now()
	require.Equal(t, -1.0, upstreamTimingMS(time.Time{}, now))
	require.Equal(t, -1.0, upstreamTimingMS(now, now.Add(-time.Millisecond)))
	require.Equal(t, 1.25, upstreamTimingMS(now, now.Add(1250*time.Microsecond)))
}
