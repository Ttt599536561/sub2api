package handler

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
)

func (h *ChannelMonitorV2Handler) GroupSummaries(c *gin.Context) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "login required")
		return
	}
	// Scope is owned by the published-group directory. This endpoint accepts only range.
	filter, err := h.service.ParseFilter(c.Query("range"), nil, nil, nil)
	if err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	summaries, err := h.service.GroupSummaries(c.Request.Context(), filter)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, summaries)
}
