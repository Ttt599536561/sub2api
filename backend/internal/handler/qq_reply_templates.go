package handler

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/qqreply"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type QQReplyTemplateHandler struct {
	store    qqReplyTemplateManager
	settings *service.SettingService
	cfg      *config.Config
}

func (h *QQReplyTemplateHandler) admin(c *gin.Context) (int64, bool) {
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "User not authenticated")
		return 0, false
	}
	role, ok := middleware.GetUserRoleFromContext(c)
	if !ok || role != service.RoleAdmin {
		response.Forbidden(c, "Administrator access required")
		return 0, false
	}
	return subject.UserID, true
}
func (h *QQReplyTemplateHandler) mutation(c *gin.Context) bool {
	origin := ""
	if h.settings != nil {
		origin = h.settings.GetFrontendURL(c.Request.Context())
	} else if h.cfg != nil {
		origin = h.cfg.Server.FrontendURL
	}
	if !qqReplyMutationAllowed(c, origin, h.cfg) {
		response.Forbidden(c, "Same-origin request required")
		return false
	}
	return true
}

type qqReplyTemplateManager interface {
	GetReplyTemplates(context.Context) (*qqreply.ReplyTemplateSnapshot, error)
	SaveReplyTemplates(context.Context, int64, map[string]string, int64) (*qqreply.ReplyTemplateSnapshot, error)
	RollbackReplyTemplates(context.Context, int64, int64, int64) (*qqreply.ReplyTemplateSnapshot, error)
	ListReplyTemplateRevisions(context.Context) ([]qqreply.ReplyTemplateRevisionInfo, error)
	GetReplyTemplateRevision(context.Context, int64) (*qqreply.ReplyTemplateRevision, error)
}

// Template revisions may contain multi-byte text across the whole catalog.
func qqReplyTemplateDecode(c *gin.Context, target any) error {
	typ, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || typ != "application/json" {
		return errors.New("json_body_required")
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 256<<10)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err = decoder.Decode(&extra); err != io.EOF {
		return errors.New("single_json_body_required")
	}
	return nil
}

func (h *QQReplyTemplateHandler) replyTemplateManager(c *gin.Context) (qqReplyTemplateManager, bool) {
	if h.store == nil {
		response.Error(c, 503, "QQ reply templates are unavailable")
		return nil, false
	}
	return h.store, true
}
func (h *QQReplyTemplateHandler) replyTemplateMutation(c *gin.Context) (int64, bool) {
	actor, ok := h.admin(c)
	if !ok {
		return 0, false
	}
	if !h.mutation(c) {
		return 0, false
	}
	return actor, true
}
func replyTemplateInvalid(c *gin.Context, issues []string) {
	c.JSON(http.StatusBadRequest, gin.H{"code": http.StatusBadRequest, "message": "Invalid QQ reply templates", "reason": "QQ_REPLY_TEMPLATE_INVALID", "errors": issues})
}
func replyTemplateResult(c *gin.Context, result any, err error) {
	var invalid *qqreply.ReplyTemplateValidationError
	if errors.As(err, &invalid) {
		replyTemplateInvalid(c, invalid.Errors)
		return
	}
	switch {
	case err == nil:
		response.Success(c, result)
	case errors.Is(err, qqreply.ErrConflict):
		response.ErrorWithDetails(c, 409, "Reply template revision changed", "QQ_IMAGE_CONFLICT", nil)
	case errors.Is(err, qqreply.ErrInvalid):
		replyTemplateInvalid(c, []string{"invalid_request"})
	default:
		response.Error(c, http.StatusInternalServerError, "Reply template operation could not be completed")
	}
}
func (h *QQReplyTemplateHandler) AdminReplyTemplates(c *gin.Context) {
	if _, ok := h.admin(c); !ok {
		return
	}
	manager, ok := h.replyTemplateManager(c)
	if !ok {
		return
	}
	result, err := manager.GetReplyTemplates(c.Request.Context())
	replyTemplateResult(c, result, err)
}
func (h *QQReplyTemplateHandler) SaveAdminReplyTemplates(c *gin.Context) {
	actor, ok := h.replyTemplateMutation(c)
	if !ok {
		return
	}
	var input struct {
		ExpectedRevision *int64             `json:"expected_revision"`
		Overrides        *map[string]string `json:"overrides"`
	}
	if qqReplyTemplateDecode(c, &input) != nil || input.ExpectedRevision == nil || *input.ExpectedRevision < 0 || input.Overrides == nil {
		replyTemplateInvalid(c, []string{"invalid_request"})
		return
	}
	clean, err := qqreply.ValidateReplyTemplateOverrides(*input.Overrides)
	if err != nil {
		replyTemplateResult(c, nil, err)
		return
	}
	manager, ok := h.replyTemplateManager(c)
	if !ok {
		return
	}
	result, err := manager.SaveReplyTemplates(c.Request.Context(), *input.ExpectedRevision, clean, actor)
	replyTemplateResult(c, result, err)
}
func (h *QQReplyTemplateHandler) PreviewAdminReplyTemplate(c *gin.Context) {
	if _, ok := h.replyTemplateMutation(c); !ok {
		return
	}
	var input struct {
		Key  string `json:"key"`
		Text string `json:"text"`
	}
	if qqReplyTemplateDecode(c, &input) != nil {
		replyTemplateInvalid(c, []string{"invalid_request"})
		return
	}
	// Fake values are generated in-process. No store, user data, QQ or provider
	// client is consulted, including when the templates table is unavailable.
	// Successful draft previews are read-only and may run after every edit.
	// Failures before authentication, origin checks or decoding remain audited.
	middleware.SkipAudit(c)
	response.Success(c, qqreply.PreviewReplyTemplate(input.Key, input.Text))
}
func (h *QQReplyTemplateHandler) AdminReplyTemplateRevisions(c *gin.Context) {
	if _, ok := h.admin(c); !ok {
		return
	}
	manager, ok := h.replyTemplateManager(c)
	if !ok {
		return
	}
	result, err := manager.ListReplyTemplateRevisions(c.Request.Context())
	replyTemplateResult(c, result, err)
}
func (h *QQReplyTemplateHandler) AdminReplyTemplateRevision(c *gin.Context) {
	if _, ok := h.admin(c); !ok {
		return
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		replyTemplateInvalid(c, []string{"invalid_revision"})
		return
	}
	manager, ok := h.replyTemplateManager(c)
	if !ok {
		return
	}
	result, err := manager.GetReplyTemplateRevision(c.Request.Context(), id)
	replyTemplateResult(c, result, err)
}
func (h *QQReplyTemplateHandler) RollbackAdminReplyTemplates(c *gin.Context) {
	actor, ok := h.replyTemplateMutation(c)
	if !ok {
		return
	}
	var input struct {
		ExpectedRevision *int64 `json:"expected_revision"`
		Revision         int64  `json:"revision"`
	}
	if qqReplyTemplateDecode(c, &input) != nil || input.ExpectedRevision == nil || *input.ExpectedRevision < 0 || input.Revision <= 0 {
		replyTemplateInvalid(c, []string{"invalid_request"})
		return
	}
	manager, ok := h.replyTemplateManager(c)
	if !ok {
		return
	}
	result, err := manager.RollbackReplyTemplates(c.Request.Context(), *input.ExpectedRevision, input.Revision, actor)
	replyTemplateResult(c, result, err)
}

// PublishedReplyTemplates uses a separate deployment secret. Admin cookies,
// JWTs, QQ app credentials and public config are deliberately not involved.
func (h *QQReplyTemplateHandler) PublishedReplyTemplates(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	secret := os.Getenv("QQ_REPLY_TEMPLATE_SYNC_TOKEN")
	if len(secret) < 32 || strings.TrimSpace(secret) != secret {
		response.Error(c, 503, "Reply template synchronization is not configured")
		return
	}
	parts := strings.SplitN(c.GetHeader("Authorization"), " ", 2)
	provided := ""
	if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
		provided = parts[1]
	}
	expectedHash, providedHash := sha256.Sum256([]byte(secret)), sha256.Sum256([]byte(provided))
	if subtle.ConstantTimeCompare(expectedHash[:], providedHash[:]) != 1 {
		response.Unauthorized(c, "Invalid synchronization token")
		return
	}
	manager, ok := h.replyTemplateManager(c)
	if !ok {
		return
	}
	snapshot, err := manager.GetReplyTemplates(c.Request.Context())
	if err != nil || snapshot == nil {
		response.Error(c, 503, "Reply template synchronization is unavailable")
		return
	}
	// This is a standalone JSON document consumed with a 64 KiB body limit.
	// Encode validated text as UTF-8 instead of expanding HTML and JS characters.
	payload, err := jsonv2.Marshal(snapshot.Published(), jsonv2.Deterministic(true))
	if err != nil {
		response.Error(c, http.StatusServiceUnavailable, "Reply template synchronization is unavailable")
		return
	}
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, "application/json; charset=utf-8", payload)
}
