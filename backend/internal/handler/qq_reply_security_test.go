package handler

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestQQReplyMutationOriginAndJSONBoundary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tt := range []struct {
		name, origin, site string
		want               bool
	}{
		{"same origin", "https://site.example", "same-origin", true},
		{"cross site", "https://attacker.example", "cross-site", false},
		{"wrong port", "https://site.example:444", "same-site", false},
		{"null origin", "null", "cross-site", false},
		{"missing origin", "", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "https://site.example/action", strings.NewReader(`{"text":"reply"}`))
			c.Request.Header.Set("Origin", tt.origin)
			c.Request.Header.Set("Sec-Fetch-Site", tt.site)
			require.Equal(t, tt.want, qqReplyMutationAllowed(c, "https://site.example", nil))
		})
	}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/", strings.NewReader(`{"text":"reply","user_id":999}`))
	c.Request.Header.Set("Content-Type", "application/json")
	var input struct {
		Text string `json:"text"`
	}
	require.Error(t, qqReplyTemplateDecode(c, &input), "unknown user identity must not be accepted")
	c.Request = httptest.NewRequest("POST", "/", strings.NewReader(`{"text":"reply"} {"text":"retry"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	require.Error(t, qqReplyTemplateDecode(c, &input), "multiple JSON objects must be rejected")
	c.Request = httptest.NewRequest("POST", "/", strings.NewReader(`{"text":"reply"}`))
	c.Request.Header.Set("Content-Type", "text/plain")
	require.Error(t, qqReplyTemplateDecode(c, &input), "simple cross-site request must not mutate")
	c.Request = httptest.NewRequest("POST", "/", strings.NewReader(`{"text":"reply"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	require.NoError(t, qqReplyTemplateDecode(c, &input))
	require.Equal(t, "reply", input.Text)
}
func TestQQReplyMutationOriginUsesOnlyConfiguredTrustedProxy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tt := range []struct {
		name, target, origin, peer, frontendURL string
		trusted                                 []string
		configured                              bool
		forwarded                               []string
		want                                    bool
	}{
		{name: "direct HTTP", target: "http://site.example/action", origin: "http://site.example", want: true},
		{name: "direct TLS", target: "https://site.example/action", origin: "https://site.example", want: true},
		{name: "trusted TLS proxy", origin: "https://site.example", peer: "127.0.0.1:1234", trusted: []string{"127.0.0.1/32"}, configured: true, forwarded: []string{"https"}, want: true},
		{name: "trusted IPv6 TLS proxy", origin: "https://site.example", peer: "[::1]:1234", trusted: []string{"::1"}, configured: true, forwarded: []string{"https"}, want: true},
		{name: "untrusted protocol spoof", origin: "https://site.example", peer: "192.0.2.10:1234", trusted: []string{"127.0.0.1"}, configured: true, forwarded: []string{"https"}},
		{name: "unconfigured trust list", origin: "https://site.example", peer: "127.0.0.1:1234", trusted: []string{"127.0.0.1"}, forwarded: []string{"https"}},
		{name: "explicit empty trust list", origin: "https://site.example", peer: "127.0.0.1:1234", configured: true, forwarded: []string{"https"}},
		{name: "invalid trust list", origin: "https://site.example", peer: "127.0.0.1:1234", trusted: []string{"127.0.0.1", "invalid"}, configured: true, forwarded: []string{"https"}},
		{name: "unknown peer", origin: "https://site.example", peer: "unknown", trusted: []string{"127.0.0.1"}, configured: true, forwarded: []string{"https"}},
		{name: "missing proxy scheme", origin: "https://site.example", peer: "127.0.0.1:1234", trusted: []string{"127.0.0.1"}, configured: true},
		{name: "ambiguous proxy scheme list", origin: "http://site.example", peer: "127.0.0.1:1234", trusted: []string{"127.0.0.1"}, configured: true, forwarded: []string{"https,http"}},
		{name: "duplicate proxy scheme headers", origin: "http://site.example", peer: "127.0.0.1:1234", trusted: []string{"127.0.0.1"}, configured: true, forwarded: []string{"https", "http"}},
		{name: "unknown proxy scheme", origin: "http://site.example", peer: "127.0.0.1:1234", trusted: []string{"127.0.0.1"}, configured: true, forwarded: []string{"ftp"}},
		{name: "proxy cannot replace host", origin: "https://attacker.example", peer: "127.0.0.1:1234", trusted: []string{"127.0.0.1"}, configured: true, forwarded: []string{"https"}},
		{name: "explicit frontend URL", origin: "https://site.example", frontendURL: "https://site.example", peer: "192.0.2.10:1234", forwarded: []string{"http"}, want: true},
		{name: "explicit frontend URL rejects wrong origin", origin: "https://attacker.example", frontendURL: "https://site.example", peer: "127.0.0.1:1234", trusted: []string{"127.0.0.1"}, configured: true, forwarded: []string{"https"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			target := tt.target
			if target == "" {
				target = "http://site.example/action"
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("PUT", target, nil)
			if tt.peer != "" {
				c.Request.RemoteAddr = tt.peer
			}
			c.Request.Header.Set("Origin", tt.origin)
			c.Request.Header.Set("Sec-Fetch-Site", "same-origin")
			c.Request.Header.Set("X-Forwarded-Host", "attacker.example")
			for _, value := range tt.forwarded {
				c.Request.Header.Add("X-Forwarded-Proto", value)
			}
			h := &QQReplyTemplateHandler{cfg: &config.Config{Server: config.ServerConfig{FrontendURL: tt.frontendURL, TrustedProxies: tt.trusted, TrustedProxiesConfigured: tt.configured}}}
			require.Equal(t, tt.want, h.mutation(c))
		})
	}
}
