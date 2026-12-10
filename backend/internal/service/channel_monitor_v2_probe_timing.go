package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"
)

// MonitorProbeTransportDuration returns zero when the transport supplied no measurement.
func MonitorProbeTransportDuration(ctx context.Context) time.Duration {
	if state := monitorProbeState(ctx); state != nil {
		return time.Duration(state.exchangeNanos.Load())
	}
	return 0
}

// MeasureMonitorProbeHTTP measures a local HTTP exchange at the wire boundary.
// Dispatch authorization happens earlier, before net/http waits for a connection.
func MeasureMonitorProbeHTTP(req *http.Request, send func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	state := monitorProbeState(req.Context())
	if state == nil {
		return send(req)
	}
	var sent atomic.Pointer[time.Time]
	trace := &httptrace.ClientTrace{WroteHeaders: func() {
		now := time.Now()
		sent.Store(&now)
	}}
	resp, err := send(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	if start := sent.Load(); err == nil && resp != nil && resp.Body != nil && start != nil {
		resp.Body = &monitorProbeTimedBody{ReadCloser: resp.Body, start: *start, state: state}
	}
	return resp, err
}

type monitorProbeTimedBody struct {
	io.ReadCloser
	start time.Time
	state *monitorProbeContextState
}

func (b *monitorProbeTimedBody) Read(buf []byte) (int, error) {
	n, err := b.ReadCloser.Read(buf)
	// Charge through the last payload bytes, including the terminal SSE frame.
	// A later empty EOF or local decoding must not extend a completed payload.
	if n > 0 {
		b.state.exchangeNanos.Store(int64(time.Since(b.start)))
	}
	return n, err
}
