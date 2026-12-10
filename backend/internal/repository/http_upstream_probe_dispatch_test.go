package repository

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
)

func TestHTTPUpstreamMarksProbeDispatchedAtNetworkBoundary(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)

	ctx := service.WithMonitorProbeContext(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, nil)
	require.NoError(t, err)
	require.False(t, service.MonitorProbeWasDispatched(ctx), "preflight has not reached upstream transport")

	resp, err := NewHTTPUpstream(nil).Do(req, "", 99231, 1)
	require.NoError(t, err)
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	require.True(t, service.MonitorProbeWasDispatched(ctx), "the actual HTTP upstream round-trip consumes the probe budget")
	require.NoError(t, resp.Body.Close())
}

// Both transports can admit a probe while another request owns the only
// connection. Throughput starts with the outgoing headers after that wait.
func TestHTTPUpstreamProbeDurationExcludesConnectionWait(t *testing.T) {
	for _, withTLS := range []bool{false, true} {
		t.Run(fmt.Sprintf("tls=%t", withTLS), func(t *testing.T) {
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/probe" {
					time.Sleep(5 * time.Millisecond)
				}
				_, _ = io.WriteString(w, "OK")
			}))
			if withTLS {
				server.StartTLS()
			} else {
				server.Start()
			}
			defer server.Close()
			_, send := lifecycleClient(t, server, withTLS)
			first, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
			require.NoError(t, err)
			holding, err := send(first)
			require.NoError(t, err)
			defer func() { _ = holding.Body.Close() }()

			waiting := make(chan struct{})
			ctx := service.WithMonitorProbeContext(t.Context())
			ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GetConn: func(string) { close(waiting) }})
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/probe", nil)
			require.NoError(t, err)
			finished := make(chan error, 1)
			go func() {
				resp, err := send(req)
				if err == nil {
					_, err = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
				finished <- err
			}()
			select {
			case <-waiting:
			case <-time.After(5 * time.Second):
				t.Fatal("probe did not reach connection pool")
			}
			require.True(t, service.MonitorProbeWasDispatched(ctx))
			select {
			case err := <-finished:
				t.Fatalf("probe finished while the connection was held: %v", err)
			case <-time.After(50 * time.Millisecond):
			}
			released := time.Now()
			_, err = io.Copy(io.Discard, holding.Body)
			require.NoError(t, err)
			require.NoError(t, holding.Body.Close())
			require.NoError(t, <-finished)
			duration := service.MonitorProbeTransportDuration(ctx)
			require.GreaterOrEqual(t, duration, 5*time.Millisecond)
			require.LessOrEqual(t, duration, time.Since(released), "pool wait must be excluded")
		})
	}
}

func TestHTTPUpstreamProbeMeasuresHTTP2(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			http.Error(w, "expected HTTP/2", http.StatusBadRequest)
			return
		}
		time.Sleep(5 * time.Millisecond)
		_, _ = io.WriteString(w, "OK")
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	_, send := lifecycleClient(t, server, true)
	ctx := service.WithMonitorProbeContext(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, nil)
	require.NoError(t, err)
	resp, err := send(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	_, err = io.Copy(io.Discard, resp.Body)
	require.NoError(t, err)
	require.GreaterOrEqual(t, service.MonitorProbeTransportDuration(ctx), 5*time.Millisecond)
}

func TestHTTPUpstreamProbeDoesNotFollowRedirects(t *testing.T) {
	var destinationCalls int
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		destinationCalls++
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(destination.Close)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", destination.URL)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusFound)
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[]}}\n\n")
	}))
	t.Cleanup(source.Close)

	ctx := service.WithMonitorProbeContext(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, source.URL, nil)
	require.NoError(t, err)
	resp, err := NewHTTPUpstream(nil).Do(req, "", 99232, 1)
	require.ErrorContains(t, err, "redirect status 302")
	require.Nil(t, resp, "a redirect body must not be interpreted as a completed generation")
	require.True(t, service.MonitorProbeWasDispatched(ctx))
	require.Zero(t, destinationCalls, "a probe dispatch must not hide a redirect as a second upstream request")
}

func TestHTTPUpstreamProbeCannotStartASecondRequest(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	ctx := service.WithMonitorProbeContext(t.Context())
	upstream := NewHTTPUpstream(nil)
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, nil)
		require.NoError(t, err)
		resp, err := upstream.Do(req, "", 99233, 1)
		if resp != nil {
			require.NoError(t, resp.Body.Close())
		}
		if attempt == 0 {
			require.NoError(t, err)
		} else {
			require.Error(t, err)
		}
	}
	require.Equal(t, int32(1), calls.Load())
}

func TestHTTPUpstreamProbeSkipsGrokCompatibilityReplay(t *testing.T) {
	var hosts []string
	transport := &grokAccessDeniedFallbackTransport{
		base: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			hosts = append(hosts, req.URL.Hostname())
			status, body := http.StatusOK, "{}"
			if req.URL.Hostname() == grokCLIProxyHost {
				status, body = http.StatusForbidden, "{\"error\":\"Access denied\"}"
			}
			return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		}),
	}
	ctx := service.WithMonitorProbeContext(t.Context())
	require.NoError(t, service.MarkMonitorProbeDispatched(ctx))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+grokCLIProxyHost+"/v1/responses", bytes.NewBufferString("{}"))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer mock")
	req.Header.Set("X-XAI-Token-Auth", "xai-grok-cli")
	resp, err := transport.RoundTrip(req)
	require.NoError(t, err)
	defer func() { require.NoError(t, resp.Body.Close()) }()
	require.Equal(t, []string{grokCLIProxyHost}, hosts)
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
}

func TestHTTPUpstreamProbeDoesNotReplayRefusedHTTP2Stream(t *testing.T) {
	for _, name := range []string{"ordinary request", "monitor probe"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				clientConn, peerConn := net.Pipe()
				defer func() { require.NoError(t, clientConn.Close()) }()
				defer func() { require.NoError(t, peerConn.Close()) }()
				calls := 0
				peerDone := make(chan error, 1)
				go func() { peerDone <- serveHTTP2RefusedStreamPeer(peerConn, &calls) }()

				tr, err := buildUpstreamTransport(http2KeepAliveTestPoolSettings(), nil, upstreamProtocolModeOpenAIH2)
				require.NoError(t, err)
				defer tr.CloseIdleConnections()
				tr.Protocols.SetHTTP1(false)
				tr.Protocols.SetUnencryptedHTTP2(true)
				tr.DialContext = func(context.Context, string, string) (net.Conn, error) { return clientConn, nil }
				client := &http.Client{Transport: tr, Timeout: 5 * time.Second}
				ctx := t.Context()
				probe := name == "monitor probe"
				if probe {
					ctx = service.WithMonitorProbeContext(ctx)
					require.NoError(t, service.MarkMonitorProbeDispatched(ctx))
				}
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.test/v1/responses", strings.NewReader(`{"stream":true}`))
				require.NoError(t, err)
				resp, err := doUpstreamRequest(client, req)
				if resp != nil {
					require.NoError(t, resp.Body.Close())
				}
				require.NoError(t, clientConn.Close())
				require.NoError(t, <-peerDone)
				if probe {
					require.Equal(t, 1, calls)
					require.Error(t, err)
					return
				}
				require.Equal(t, 2, calls)
				require.NoError(t, err)
				require.Equal(t, http.StatusOK, resp.StatusCode)
			})
		})
	}
}

func serveHTTP2RefusedStreamPeer(conn net.Conn, calls *int) error {
	framer := http2.NewFramer(conn, conn)
	type readResult struct {
		frame http2.Frame
		err   error
	}
	frames := make(chan readResult, 8)
	done := make(chan struct{})
	defer close(done)
	go func() {
		preface := make([]byte, len(http2.ClientPreface))
		_, err := io.ReadFull(conn, preface)
		for {
			var frame http2.Frame
			if err == nil {
				frame, err = framer.ReadFrame()
			}
			select {
			case frames <- readResult{frame, err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	for {
		read := <-frames
		if errors.Is(read.err, io.EOF) || errors.Is(read.err, net.ErrClosed) || errors.Is(read.err, io.ErrClosedPipe) {
			return nil
		}
		if read.err != nil {
			return read.err
		}
		// Read the whole first request before sending the settings and reset.
		data, ok := read.frame.(*http2.DataFrame)
		if !ok || !data.StreamEnded() {
			continue
		}
		(*calls)++
		if *calls == 1 {
			if err := framer.WriteSettings(); err != nil {
				return err
			}
			if err := framer.WriteRSTStream(data.StreamID, http2.ErrCodeRefusedStream); err != nil {
				return err
			}
			continue
		}
		// The HPACK static table encodes :status 200 at index 8.
		if err := framer.WriteHeaders(http2.HeadersFrameParam{StreamID: data.StreamID, BlockFragment: []byte{0x88}, EndHeaders: true, EndStream: true}); err != nil {
			return err
		}
	}
}
