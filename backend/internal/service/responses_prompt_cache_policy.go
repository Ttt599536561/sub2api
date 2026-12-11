package service

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// ResponsesPromptCachePolicyReader reads the committed policy from the primary
// store. Authentication and scheduling snapshots may predate an admin save.
type ResponsesPromptCachePolicyReader interface {
	GetResponsesPromptCacheKeyEnabled(context.Context, int64) (bool, error)
}

type responsesPromptCachePolicyContextKey struct{}

type responsesPromptCachePolicy struct {
	groupID, apiKeyID  int64
	enabled            bool
	invalidClientKey   bool
	clientKey, session string
	readErr            error
}

// CaptureResponsesPromptCachePolicy snapshots the authenticated group's choice
// before scheduling or converting the request. A read error matters only when
// this request is ultimately sent using the Responses generation protocol.
func (s *OpenAIGatewayService) CaptureResponsesPromptCachePolicy(ctx context.Context, c *gin.Context, body []byte) context.Context {
	return s.captureResponsesPromptCachePolicy(ctx, c, body, false)
}

// CaptureResponsesPromptCacheFramePolicy also recognizes the WS event envelope.
func (s *OpenAIGatewayService) CaptureResponsesPromptCacheFramePolicy(ctx context.Context, c *gin.Context, body []byte) context.Context {
	return s.captureResponsesPromptCachePolicy(ctx, c, body, true)
}

func (s *OpenAIGatewayService) captureResponsesPromptCachePolicy(ctx context.Context, c *gin.Context, body []byte, frame bool) context.Context {
	if c == nil {
		return ctx
	}
	key := getAPIKeyFromContext(c)
	if key == nil || key.GroupID == nil {
		return ctx
	}
	if !frame && !mayForwardResponses(ctx, c, key) {
		return ctx
	}
	policy := responsesPromptCachePolicy{groupID: *key.GroupID, apiKeyID: key.ID}
	// Authentication already joined this group on the primary. A WS frame,
	// a changed binding or an unauthenticated internal request needs its own read.
	if !frame && policy.groupID > 0 && key.authResponsesCacheGroupID == policy.groupID {
		policy.enabled = key.authResponsesCacheEnabled
	} else if s != nil && s.responsesPromptCacheReader != nil {
		var err error
		policy.enabled, err = s.responsesPromptCacheReader.GetResponsesPromptCacheKeyEnabled(ctx, policy.groupID)
		if err != nil {
			policy.readErr = fmt.Errorf("%w: read group setting: %w", errPrepareResponsesCachePolicy, err)
		}
	} else if key.Group != nil {
		policy.enabled = key.Group.ResponsesPromptCacheKeyEnabled
	}
	if policy.enabled {
		view := parseRawJSONView(body)
		if frame && view.Get("type").Str == "response.create" && view.Get("response").IsObject() {
			view = view.Get("response")
		}
		key := view.Get("prompt_cache_key")
		switch {
		case key.Type != gjson.String && key.Type != gjson.Null:
			// Preserve the protocol's existing validation and compatibility handling.
			policy.invalidClientKey = true
		case strings.TrimSpace(key.Str) != "":
			policy.clientKey = strings.Clone(key.Str)
		default:
			// Explicit routing signals can be longer than the usage-log
			// column. Only their digest is included in a generated key.
			if c.Request != nil {
				policy.session = explicitOpenAIHeaderSessionID(c)
			}
			if policy.session == "" {
				policy.session = ExtractClientSessionID(c)
			}
			if policy.session == "" {
				policy.session = strings.Clone(strings.TrimSpace(view.Get("client_metadata.session_id").Str))
			}
			if policy.session == "" {
				userID := view.Get("metadata.user_id").Str
				if metadata := ParseMetadataUserID(userID); metadata != nil {
					policy.session = strings.Clone(metadata.SessionID)
				} else {
					policy.session = strings.Clone(claudeCodeSessionIDFromUserID(userID))
				}
			}
		}
	}
	return context.WithValue(ctx, responsesPromptCachePolicyContextKey{}, policy)
}

// A group with a scheduling fallback may still delegate to a different gateway.
func mayForwardResponses(ctx context.Context, c *gin.Context, key *APIKey) bool {
	if key.Group != nil && key.Group.ClaudeCodeOnly && key.Group.FallbackGroupID != nil {
		return true
	}
	// Most platforms forward HTTP /responses/compact to a separate endpoint.
	// Grok implements compaction as a normal Responses generation.
	canGenerate := domain.UsesOpenAIGateway
	if isOpenAIResponsesCompactPath(c) {
		canGenerate = func(platform string) bool { return platform == PlatformGrok }
	}
	if platform := QuotaPlatform(ctx, key); platform != "" {
		return canGenerate(platform)
	}
	candidates := CompositeCandidatePlatformsFromContext(ctx)
	for _, platform := range candidates {
		if canGenerate(platform) {
			return true
		}
	}
	// An unresolved group cannot rule out a Responses upstream yet.
	return len(candidates) == 0
}

// A WS turn always uses Responses. Fail before acquiring or retiring a healthy
// upstream connection when the local policy store is unavailable.
func responsesPromptCacheReadError(ctx context.Context) error {
	policy, _ := ctx.Value(responsesPromptCachePolicyContextKey{}).(responsesPromptCachePolicy)
	return policy.readErr
}

// applyResponsesPromptCachePolicy operates on the final serialized generation
// payload. Capturing the original client key separately keeps compatibility
// transforms from changing its precedence or supplying an account-scoped key.
func applyResponsesPromptCachePolicy(ctx context.Context, body []byte) ([]byte, error) {
	return applyResponsesPromptCachePayload(ctx, body, false)
}

func applyResponsesPromptCachePolicyToFrame(ctx context.Context, body []byte) ([]byte, error) {
	return applyResponsesPromptCachePayload(ctx, body, true)
}

func applyResponsesPromptCachePayload(ctx context.Context, body []byte, frame bool) ([]byte, error) {
	policy, ok := ctx.Value(responsesPromptCachePolicyContextKey{}).(responsesPromptCachePolicy)
	if !ok {
		return body, nil
	}
	if policy.readErr != nil {
		return nil, policy.readErr
	}
	if policy.invalidClientKey {
		return body, nil
	}
	root := parseRawJSONView(body)
	view := root
	path := "prompt_cache_key"
	if frame && root.Get("type").Str == "response.create" && root.Get("response").IsObject() {
		view = root.Get("response")
		path = "response.prompt_cache_key"
		if root.Get("prompt_cache_key").Exists() {
			var err error
			body, err = sjson.DeleteBytes(body, "prompt_cache_key")
			if err != nil {
				return nil, err
			}
		}
	}
	existing := view.Get("prompt_cache_key")
	if !policy.enabled {
		if !existing.Exists() {
			return body, nil
		}
		return sjson.DeleteBytes(body, path)
	}
	model := view.Get("model").Str
	if model == "" {
		model = root.Get("model").Str
	}
	key := policy.keyForModel(model)
	if existing.Type == gjson.String && existing.Str == key {
		return body, nil
	}
	return sjson.SetBytes(body, path, key)
}

func (p responsesPromptCachePolicy) keyForModel(model string) string {
	if p.clientKey != "" {
		return p.clientKey
	}
	// Length-prefix the model to keep the boundary with session unambiguous.
	seed := fmt.Sprintf("responses:v1:%d:%d:%d:%s%s", p.groupID, p.apiKeyID, len(model), model, p.session)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(seed)))
}

// The WebSocket pool serializes this map after the final policy pass.
func applyResponsesPromptCachePolicyToMap(ctx context.Context, body map[string]any) error {
	p, ok := ctx.Value(responsesPromptCachePolicyContextKey{}).(responsesPromptCachePolicy)
	if !ok {
		return nil
	}
	if p.readErr != nil {
		return p.readErr
	}
	if p.invalidClientKey {
		return nil
	}
	model, _ := body["model"].(string)
	if nested, ok := body["response"].(map[string]any); ok && body["type"] == "response.create" {
		delete(body, "prompt_cache_key")
		body = nested
		if m, _ := body["model"].(string); m != "" {
			model = m
		}
	}
	if p.enabled {
		body["prompt_cache_key"] = p.keyForModel(model)
	} else {
		delete(body, "prompt_cache_key")
	}
	return nil
}
