//go:build unit

package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type promptCacheCountingGroupRepo struct {
	service.GroupRepository
	reads int
}

func (r *promptCacheCountingGroupRepo) GetResponsesPromptCacheKeyEnabled(context.Context, int64) (bool, error) {
	r.reads++
	return true, nil
}

func TestRejectedRequestsDoNotReadResponsesPromptCachePolicy(t *testing.T) {
	repo := &promptCacheCountingGroupRepo{}
	snapshot := service.NewSchedulerSnapshotService(nil, nil, nil, repo, nil)
	gateway := service.NewOpenAIGatewayService(nil, nil, nil, nil, nil, nil, nil, nil, snapshot, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	openAI := newOpenAIImageChatRejectionHandler(t)
	openAI.gatewayService = gateway
	generic := &GatewayHandler{openAIGatewayService: gateway, gatewayService: &service.GatewayService{}}
	for _, tc := range []struct {
		name, path, body string
		handle           func(*gin.Context)
	}{
		{"invalid Responses JSON", "/v1/responses", "{", openAI.Responses},
		{"invalid Responses stream", "/v1/responses", `{"model":"gpt-5.4","stream":"invalid"}`, openAI.Responses},
		{"missing Chat model", "/v1/chat/completions", "{}", openAI.ChatCompletions},
		{"missing Messages model", "/v1/messages", "{}", openAI.Messages},
		{"missing search model", "/v1/alpha/search", "{}", openAI.AlphaSearch},
		{"invalid image JSON", "/v1/images/generations", "{", openAI.Images},
		{"missing generic Responses model", "/v1/responses", "{}", generic.Responses},
		{"missing generic Chat model", "/v1/chat/completions", "{}", generic.ChatCompletions},
		{"missing generic Messages model", "/v1/messages", "{}", generic.Messages},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, tc.path, bytes.NewBufferString(tc.body))
			c.Request.Header.Set("Content-Type", "application/json")
			setImageChatTestAuth(c)
			group := &service.Group{ID: 7, Platform: service.PlatformOpenAI, AllowMessagesDispatch: true}
			key, _ := middleware.GetAPIKeyFromContext(c)
			key.GroupID, key.Group = &group.ID, group
			tc.handle(c)
			require.Equal(t, http.StatusBadRequest, recorder.Code)
			require.Zero(t, repo.reads)
		})
	}
}
