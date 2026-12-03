package routes

import (
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestQQReplyTemplatesRoutesOnlyExposeTemplates(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := &handler.Handlers{QQReplyTemplates: &handler.QQReplyTemplateHandler{}}
	v1 := r.Group("/api/v1")
	pass := func(c *gin.Context) { c.Next() }
	RegisterUserRoutes(v1, h, pass, pass, nil, nil)
	registerQQReplyTemplatesAdminRoutes(v1.Group("/admin"), h.QQReplyTemplates)
	RegisterQQReplyTemplatesPublicRoutes(v1, h)

	var found []string
	var accountEmailBinding bool
	for _, route := range r.Routes() {
		if strings.Contains(route.Path, "/qq-image/") {
			found = append(found, route.Method+" "+route.Path)
		}
		if route.Method == "POST" && route.Path == "/api/v1/user/account-bindings/email/send-code" {
			accountEmailBinding = true
		}
	}
	require.True(t, accountEmailBinding)
	require.ElementsMatch(t, []string{
		"GET /api/v1/qq-image/reply-templates/published",
		"GET /api/v1/admin/qq-image/reply-templates", "PUT /api/v1/admin/qq-image/reply-templates",
		"POST /api/v1/admin/qq-image/reply-templates/preview", "GET /api/v1/admin/qq-image/reply-templates/revisions",
		"GET /api/v1/admin/qq-image/reply-templates/revisions/:id", "POST /api/v1/admin/qq-image/reply-templates/rollback",
	}, found)
}
