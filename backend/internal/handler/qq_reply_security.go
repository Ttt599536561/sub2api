package handler

import (
	"net"
	"net/url"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/gin-gonic/gin"
)

// All template writes and previews require a matching browser origin.
func qqReplyMutationAllowed(c *gin.Context, frontendURL string, cfg *config.Config) bool {
	if strings.EqualFold(c.GetHeader("Sec-Fetch-Site"), "cross-site") {
		return false
	}
	origin := c.GetHeader("Origin")
	if origin == "" {
		return false
	}
	got, err := url.Parse(origin)
	if err != nil || got.User != nil || got.Host == "" || got.Path != "" || got.RawQuery != "" || got.Fragment != "" || (got.Scheme != "https" && got.Scheme != "http") {
		return false
	}
	expected, err := url.Parse(frontendURL)
	if err != nil || expected.Host == "" {
		scheme := "http"
		if c.Request.TLS != nil {
			scheme = "https"
		} else if qqReplyTrustedProxy(c, cfg) {
			// Only the configured direct proxy may describe the public scheme.
			// Lists or duplicate values are ambiguous; never infer it from Origin.
			values := c.Request.Header.Values("X-Forwarded-Proto")
			if len(values) > 0 {
				if len(values) != 1 {
					return false
				}
				scheme = strings.ToLower(strings.TrimSpace(values[0]))
				if scheme != "http" && scheme != "https" {
					return false
				}
			}
		}
		expected = &url.URL{Scheme: scheme, Host: c.Request.Host}
	}
	return strings.EqualFold(got.Host, expected.Host) && got.Scheme == expected.Scheme
}

// Match the explicit server.trusted_proxies policy used by Gin. The legacy
// forwarded-client-IP switch is not authority for browser origin validation.
func qqReplyTrustedProxy(c *gin.Context, cfg *config.Config) bool {
	if cfg == nil || !cfg.Server.TrustedProxiesConfigured || len(ip.ValidateIPPatterns(cfg.Server.TrustedProxies)) != 0 {
		return false
	}
	peer, _, err := net.SplitHostPort(strings.TrimSpace(c.Request.RemoteAddr))
	return err == nil && ip.MatchesAnyPattern(peer, cfg.Server.TrustedProxies)
}
