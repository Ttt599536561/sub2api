package routes

import (
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/gin-gonic/gin"
)

func registerQQReplyTemplatesAdminRoutes(admin *gin.RouterGroup, h *handler.QQReplyTemplateHandler) {
	if h == nil {
		return
	}
	q := admin.Group("/qq-image")
	q.GET("/reply-templates", h.AdminReplyTemplates)
	q.PUT("/reply-templates", h.SaveAdminReplyTemplates)
	q.POST("/reply-templates/preview", h.PreviewAdminReplyTemplate)
	q.GET("/reply-templates/revisions", h.AdminReplyTemplateRevisions)
	q.GET("/reply-templates/revisions/:id", h.AdminReplyTemplateRevision)
	q.POST("/reply-templates/rollback", h.RollbackAdminReplyTemplates)
}

func RegisterQQReplyTemplatesPublicRoutes(v1 *gin.RouterGroup, h *handler.Handlers) {
	if h == nil || h.QQReplyTemplates == nil {
		return
	}
	v1.GET("/qq-image/reply-templates/published", h.QQReplyTemplates.PublishedReplyTemplates)
}
