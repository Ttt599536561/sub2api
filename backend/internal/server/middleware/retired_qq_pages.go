package middleware

import (
	"net/http"
	"path"
	"strings"

	"github.com/gin-gonic/gin"
)

// RetiredQQPageNotFound keeps legacy locators out of SPA subresource
// referrers and login redirects, including while the setup wizard is active.
func RetiredQQPageNotFound(c *gin.Context) {
	p := strings.ToLower(path.Clean(c.Request.URL.Path))
	if p == "/qq/bind" || p == "/qq/orders" || strings.HasPrefix(p, "/qq/orders/") ||
		p == "/archive/qq-images" || strings.HasPrefix(p, "/archive/qq-images/") {
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("Cache-Control", "no-store")
		http.NotFound(c.Writer, c.Request)
		c.Abort()
		return
	}
	c.Next()
}
