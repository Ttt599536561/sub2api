package repository

import (
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptrace"
	"sync"
	"time"
)

// Trace a sample of the shared HTTP transport without reading or retaining
// bodies, headers, URLs or credentials. Trace callbacks may outlive Do.
type upstreamTiming struct {
	mu                            sync.Mutex
	start, get, got, wrote, first time.Time
	connections                   int
	reused                        bool
}

func (s *httpUpstreamService) traceUpstream(req *http.Request) (*http.Request, *upstreamTiming) {
	if req == nil || s.cfg == nil || s.cfg.Gateway.UpstreamTimingSamplePercent <= 0 ||
		rand.IntN(100) >= s.cfg.Gateway.UpstreamTimingSamplePercent {
		return req, nil
	}
	t := &upstreamTiming{start: time.Now()}
	hooks := &httptrace.ClientTrace{
		GetConn: func(string) {
			t.mu.Lock()
			t.get = time.Now()
			t.connections++
			t.mu.Unlock()
		},
		GotConn: func(info httptrace.GotConnInfo) {
			t.mu.Lock()
			t.got, t.reused = time.Now(), info.Reused
			t.mu.Unlock()
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				t.mu.Lock()
				t.wrote = time.Now()
				t.mu.Unlock()
			}
		},
		GotFirstResponseByte: func() {
			t.mu.Lock()
			t.first = time.Now()
			t.mu.Unlock()
		},
	}
	return req.WithContext(httptrace.WithClientTrace(req.Context(), hooks)), t
}

func upstreamTimingMS(start, end time.Time) float64 {
	if start.IsZero() || end.Before(start) {
		return -1
	}
	return float64(end.Sub(start).Microseconds()) / 1000
}

func (t *upstreamTiming) log(accountID int64, proxied bool, resp *http.Response, err error) {
	if t == nil {
		return
	}
	end := time.Now()
	status, major := 0, 0
	if resp != nil {
		status, major = resp.StatusCode, resp.ProtoMajor
	}
	t.mu.Lock()
	get, got, wrote, first, count, reused := t.get, t.got, t.wrote, t.first, t.connections, t.reused
	t.mu.Unlock()
	// A redirect or internal retry may span different connections. Do not
	// subtract callbacks belonging to different exchanges.
	if count != 1 {
		get, got, wrote, first = time.Time{}, time.Time{}, time.Time{}, time.Time{}
	}
	slog.Info("gateway.upstream_timing",
		"account_id", accountID, "proxy", proxied, "http_major", major, "status", status, "failed", err != nil,
		"conn_attempts", count, "reused", reused, "pre_conn_ms", upstreamTimingMS(t.start, get),
		"acquire_ms", upstreamTimingMS(get, got), "write_ms", upstreamTimingMS(got, wrote),
		"wait_first_byte_ms", upstreamTimingMS(wrote, first), "ttfb_ms", upstreamTimingMS(t.start, first),
		"do_ms", upstreamTimingMS(t.start, end))
}
