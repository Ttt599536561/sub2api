package handler

import (
	"context"
	"math"
	"strings"
	"unsafe"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// inflightReservationEstimator 估算单请求在途预留金额（USD）；false 表示无法定价。
type inflightReservationEstimator interface {
	EstimateInflightReservation(ctx context.Context, apiKey *service.APIKey, req service.InflightEstimateRequest) (float64, bool)
}

// Pool forwarding binds the Messages policy to each selected account. Only
// the OpenAI candidate needs that policy during the earlier price estimate.
// Keep it off the shared request so other providers use their own rules.
type poolMessagesEstimator struct {
	estimator inflightReservationEstimator
	body      []byte
}

func (e poolMessagesEstimator) EstimateInflightReservation(ctx context.Context, key *service.APIKey, req service.InflightEstimateRequest) (float64, bool) {
	group := key.Group
	ctx = service.WithOpenAIReasoningEffortPolicyForMessages(ctx, e.body, group.MaxReasoningEffort, group.ReasoningEffortMappings, group.MaxReasoningEffortOverLimit)
	return e.estimator.EstimateInflightReservation(ctx, key, req)
}

func reserveMessagesInflightBalance(c *gin.Context, billing *service.BillingCacheService, estimator inflightReservationEstimator, key *service.APIKey, sub *service.UserSubscription, model string, body []byte) (func(), error) {
	if estimator != nil && compositePoolAttemptPolicyApplies(c, key) {
		estimator = poolMessagesEstimator{estimator: estimator, body: body}
	}
	return reserveInflightBalance(c, billing, estimator, key, sub, tokenInflightEstimate(model, body))
}

// requestMaxOutputTokens 从请求体中提取输出 token 上限（兼容 Anthropic / OpenAI Chat / Responses / Gemini），
// 单遍零拷贝遍历顶层键，保持 max_tokens → max_completion_tokens → max_output_tokens → generationConfig.maxOutputTokens → generation_config.max_output_tokens 优先级。
func requestMaxOutputTokens(body []byte) int {
	return readInflightTokenFields(body, nil)
}

// Read the post-policy effort and token limit in one pass. Don't retain the body
// behind gjson's zero-copy view after the synchronous estimate.
func readInflightTokenFields(body []byte, req *service.InflightEstimateRequest) int {
	text := func(field gjson.Result) string {
		if field.Type != gjson.String || len(strings.TrimSpace(field.Str)) > 64 {
			return ""
		}
		return strings.Clone(strings.TrimSpace(field.Str))
	}
	if len(body) == 0 {
		return 0
	}
	const (
		maxTokensBit uint8 = 1 << iota
		maxCompletionTokensBit
		maxOutputTokensBit
		genConfigCamelBit
		genConfigSnakeBit
		allMaxTokenBits = maxTokensBit | maxCompletionTokensBit | maxOutputTokensBit | genConfigCamelBit | genConfigSnakeBit
	)
	var seen uint8
	var vals [5]int
	root := gjson.Parse(unsafe.String(unsafe.SliceData(body), len(body)))
	if !root.IsObject() {
		return 0
	}
	root.ForEach(func(key, value gjson.Result) bool {
		if req != nil {
			switch key.Str {
			case "reasoning":
				if v := text(value.Get("effort")); v != "" {
					req.ReasoningEffort = v
					req.NestedReasoning = true
				}
				req.ReasoningMode = text(value.Get("mode"))
				req.PersistentReasoning = value.Get("experimental.persistent").IsObject()
			case "reasoning_effort":
				if req.ReasoningEffort == "" {
					req.ReasoningEffort = text(value)
				}
			case "output_config":
				req.OutputEffort = text(value.Get("effort"))
			case "thinking":
				req.ThinkingType = text(value.Get("type"))
			}
		}
		switch key.Str {
		case "max_tokens":
			if seen&maxTokensBit == 0 {
				seen |= maxTokensBit
				if value.Type == gjson.Number && value.Int() > 0 {
					vals[0] = int(value.Int())
					return req != nil
				}
			}
		case "max_completion_tokens":
			if seen&maxCompletionTokensBit == 0 {
				seen |= maxCompletionTokensBit
				if value.Type == gjson.Number && value.Int() > 0 {
					vals[1] = int(value.Int())
				}
			}
		case "max_output_tokens":
			if seen&maxOutputTokensBit == 0 {
				seen |= maxOutputTokensBit
				if value.Type == gjson.Number && value.Int() > 0 {
					vals[2] = int(value.Int())
				}
			}
		case "generationConfig":
			if seen&genConfigCamelBit == 0 {
				if v := value.Get("maxOutputTokens"); v.Exists() {
					seen |= genConfigCamelBit
					if v.Type == gjson.Number && v.Int() > 0 {
						vals[3] = int(v.Int())
					}
				}
			}
		case "generation_config":
			if seen&genConfigSnakeBit == 0 {
				if v := value.Get("max_output_tokens"); v.Exists() {
					seen |= genConfigSnakeBit
					if v.Type == gjson.Number && v.Int() > 0 {
						vals[4] = int(v.Int())
					}
				}
			}
		}
		return req != nil || seen != allMaxTokenBits
	})
	if req != nil {
		req.CaptureResponsesEffortUpdate(body)
	}
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

// tokenInflightEstimate 文本类请求的估算输入。
func tokenInflightEstimate(model string, body []byte) service.InflightEstimateRequest {
	req := service.InflightEstimateRequest{
		Model:                    model,
		BodyBytes:                len(body),
		Kind:                     service.InflightEstimateToken,
		OpenAICompactionFallback: service.HasCompactionTriggerInInput(body),
	}
	req.MaxTokens = readInflightTokenFields(body, &req)
	return req
}

// Only HTTP Responses uses the image-only model bridge inspected by the estimator.
func responsesInflightEstimate(model string, body []byte) service.InflightEstimateRequest {
	req := tokenInflightEstimate(model, body)
	req.OpenAIHTTPResponses = true
	req.ImageOnlyRequest, req.ImageToolModel = service.OpenAIResponsesImageOnlyEstimate(model, body)
	return req
}

// videoReadInflightEstimate 为服务端多轮 video_read 循环估算在途预留输入（最多 5 轮 + 16 MiB 抽帧预算）。
// 为防止小额 max_output_tokens 绕过多轮在途预留且兼容回退剥离上限的上游，统一按配置的默认输出估算。
func videoReadInflightEstimate(model string, body []byte) service.InflightEstimateRequest {
	req := tokenInflightEstimate(model, body)
	req.OpenAIHTTPResponses = true
	req.MaxTokens = 0
	req.Turns = openaivideo.MaxInferenceTurns
	req.ExtraTurnBodyBytes = openaivideo.DefaultMaxTurnFrameBytes
	req.ServiceTier = gjson.GetBytes(body, "service_tier").String()
	if req.ReasoningEffort == "" {
		if effort := service.CanonicalRequestedReasoningEffort(body, model); effort != nil {
			req.ReasoningEffort = *effort
		}
	}
	return req
}

func inflightNoop() {}

// Failed attempts with no forward result use a separate asynchronous usage
// writer. Keep the same hold until that writer has settled this request.
func retainCyberUsageReservation(ctx context.Context, writesUsage bool) (string, func()) {
	if !writesUsage {
		return "", inflightNoop
	}
	return service.SubscriptionSupplementHoldIDFromContext(ctx), service.InflightReservationFromContext(ctx).Acquire()
}

// reserveInflightBalance 在 CheckBillingEligibility 之后为现金或补充额度请求登记在途预留。
//
// 成功时把预留句柄挂到 c.Request 的 context 上：之后通过 submit*UsageRecordTask 提交的
// 计费任务会接管一个引用，直到余额缓存实际扣减后才释放。返回的 done 必须 defer 调用
// （停止续期并归还 handler 引用；没有提交计费任务时即刻释放）。
// 现金模式沿用原开关和无法定价策略；补充额度强制检查计费依赖和价格，
// 仅明确免费时不预占，无补额订阅保持原有行为。
func reserveInflightBalance(
	c *gin.Context,
	billing *service.BillingCacheService,
	estimator inflightReservationEstimator,
	apiKey *service.APIKey,
	subscription *service.UserSubscription,
	req service.InflightEstimateRequest,
) (func(), error) {
	if c == nil || c.Request == nil {
		if subscription != nil && subscription.HasSubscriptionSupplement() {
			return inflightNoop, service.ErrBillingServiceUnavailable
		}
		return inflightNoop, nil
	}
	req.OpenAICompactPath = service.IsOpenAIResponsesCompactPath(c)
	ctx, done, err := reserveInflightBalanceCtx(c.Request.Context(), billing, estimator, apiKey, subscription, req)
	if err != nil {
		return inflightNoop, err
	}
	c.Request = c.Request.WithContext(ctx)
	return done, nil
}

// reserveInflightBalanceCtx 同 reserveInflightBalance，但返回携带预留句柄的新 context
// （供 WebSocket 等自管 context 的路径）。
func reserveInflightBalanceCtx(
	ctx context.Context,
	billing *service.BillingCacheService,
	estimator inflightReservationEstimator,
	apiKey *service.APIKey,
	subscription *service.UserSubscription,
	req service.InflightEstimateRequest,
) (context.Context, func(), error) {
	supplement := subscription != nil && subscription.HasSubscriptionSupplement()
	if billing == nil || estimator == nil || apiKey == nil || apiKey.User == nil {
		if supplement {
			return ctx, inflightNoop, service.ErrBillingServiceUnavailable
		}
		return ctx, inflightNoop, nil
	}
	if supplement && apiKey.Group == nil {
		return ctx, inflightNoop, service.ErrBillingServiceUnavailable
	}
	if !billing.InflightReservationEnabled() && !supplement {
		return ctx, inflightNoop, nil
	}
	if apiKey.Group != nil && apiKey.Group.IsSubscriptionType() && subscription != nil && !supplement {
		return ctx, inflightNoop, nil
	}
	estimate, priced := estimator.EstimateInflightReservation(ctx, apiKey, req)
	if supplement && (!priced || estimate < 0 || math.IsNaN(estimate) || math.IsInf(estimate, 0)) {
		return ctx, inflightNoop, service.ErrBillingServiceUnavailable
	}
	if !priced && billing.InflightReservationFailClosedOnUnpriced() {
		return ctx, inflightNoop, service.ErrInsufficientBalance
	}
	if estimate <= 0 {
		return ctx, inflightNoop, nil
	}
	res, err := billing.ReserveInflight(ctx, apiKey.User, apiKey.Group, subscription, estimate)
	if err != nil {
		return ctx, inflightNoop, err
	}
	if res == nil {
		return ctx, inflightNoop, nil
	}
	return service.WithInflightReservation(ctx, res), res.HandlerDone, nil
}

// grokMediaInflightEstimate 媒体生成请求的估算输入；状态/内容查询返回空模型（不预留：
// 查询会为已生成的媒体计费，不能因余额预留而拦截用户取回已付费结果）。
func grokMediaInflightEstimate(endpoint service.GrokMediaEndpoint, model string, info service.GrokMediaRequestInfo, body []byte) service.InflightEstimateRequest {
	if !endpoint.IsGenerationRequest() {
		return service.InflightEstimateRequest{}
	}
	switch endpoint {
	case service.GrokMediaEndpointImagesGenerations, service.GrokMediaEndpointImagesEdits:
		return service.InflightEstimateRequest{Model: model, BodyBytes: len(body), Kind: service.InflightEstimateImage, Units: info.N}
	default:
		return service.InflightEstimateRequest{
			Model:                model,
			BodyBytes:            len(body),
			Kind:                 service.InflightEstimateVideo,
			Units:                1,
			VideoResolution:      info.Resolution,
			VideoDurationSeconds: info.DurationSeconds,
		}
	}
}

// grokVoiceSTTBytesPerSecond STT 时长粗估（~128kbps 压缩音频）。
const grokVoiceSTTBytesPerSecond = 16000

// grokVoiceInflightEstimate 语音 HTTP 接口估算：TTS 按输入字符数（百万字符），STT 按音频字节粗估时长（小时）。
// 其他接口（custom-voices）无音频计量，返回的估算为 0（不预留）。
func grokVoiceInflightEstimate(endpoint string, body []byte) service.InflightEstimateRequest {
	req := service.InflightEstimateRequest{Model: endpoint, Kind: service.InflightEstimateAudio, AudioMode: endpoint}
	switch endpoint {
	case "tts":
		req.AudioUnits = float64(len([]rune(extractGrokTTSInputText(body)))) / 1e6
	case "stt":
		req.AudioUnits = float64(len(body)) / grokVoiceSTTBytesPerSecond / 3600
	}
	return req
}
