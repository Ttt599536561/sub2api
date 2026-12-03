package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRetiredQQPagesStopBeforeFrontendFallback(t *testing.T) {
	r := gin.New()
	r.Use(RetiredQQPageNotFound)
	r.NoRoute(func(c *gin.Context) { c.String(http.StatusOK, "fallback") })
	for _, target := range []string{"/qq/bind?request=old-locator", "/QQ/BIND/", "/qq/orders", "/qq/orders/old-id", "/archive/qq-images/old-id"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		require.Equal(t, http.StatusNotFound, w.Code, target)
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		require.Equal(t, "no-referrer", w.Header().Get("Referrer-Policy"))
		require.Empty(t, w.Header().Get("Location"))
		require.Equal(t, "404 page not found\n", w.Body.String())
	}
	for _, target := range []string{"/monitor", "/qq/orders-extra", "/api/v1/qq-image/reply-templates/published"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
		require.Equal(t, "fallback", w.Body.String(), target)
	}
}
