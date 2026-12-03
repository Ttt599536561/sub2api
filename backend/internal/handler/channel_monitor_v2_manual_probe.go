package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type channelMonitorManualProber interface {
	RunManualProbe(ctx context.Context, groupID int64, configVersion int, actor, requestKey string) (string, error)
}

func (h *ChannelMonitorV2Handler) RunManualProbe(c *gin.Context) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "administrator login required")
		return
	}
	ctx := c.Request.Context()
	if !channelMonitorV2IsAdmin(c) || adminaccess.RestrictedFromContext(ctx) != nil {
		response.Forbidden(c, "administrator access required")
		return
	}
	groupID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || groupID <= 0 {
		response.BadRequest(c, "invalid group id")
		return
	}
	var input struct {
		ConfigVersion int `json:"config_version"`
	}
	if err := c.ShouldBindJSON(&input); err != nil || input.ConfigVersion < 1 {
		response.BadRequest(c, "a saved monitor configuration version is required")
		return
	}
	key, err := service.NormalizeIdempotencyKey(c.GetHeader("Idempotency-Key"))
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	if key == "" {
		response.ErrorFrom(c, service.ErrIdempotencyKeyRequired)
		return
	}
	actor := "admin:" + strconv.FormatInt(subject.UserID, 10)
	if principal := adminaccess.FromContext(ctx); principal != nil {
		actor = "admin-key:" + principal.KeyID
	} else if c.GetString("auth_method") == "admin_api_key" {
		actor = "admin-global-key"
	}
	status, err := h.manualProbe.RunManualProbe(ctx, groupID, input.ConfigVersion, actor, key)
	if errors.Is(err, service.ErrChannelMonitorV2ConfigConflict) {
		response.ErrorWithDetails(c, http.StatusConflict, err.Error(), "CHANNEL_MONITOR_CONFIG_CONFLICT", nil)
		return
	}
	if response.ErrorFrom(c, err) {
		return
	}
	response.Success(c, gin.H{"group_id": groupID, "status": status})
}
