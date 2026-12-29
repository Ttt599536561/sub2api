package antigravity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"strings"
)

// BlockType 内容块类型
type BlockType int

const (
	BlockTypeNone BlockType = iota
	BlockTypeText
	BlockTypeThinking
	BlockTypeFunction
)

// UsageMapHook is a callback that can modify usage data before it's emitted in SSE events.
type UsageMapHook func(usageMap map[string]any)

// StreamingProcessor 流式响应处理器
type StreamingProcessor struct {
	blockType         BlockType
	blockIndex        int
	messageStartSent  bool
	messageStopSent   bool
	finishReason      string
	usageMetadata     GeminiUsageMetadata
	usedTool          bool
	pendingSignature  string
	trailingSignature string
	originalModel     string
	webSearchQueries  []string
	groundingChunks   []GeminiGroundingChunk
	usageMapHook      UsageMapHook
	// thinkingSignaturePrefix 加在 thinking 块签名前；tool_use 的签名不加。
	thinkingSignaturePrefix string
	// dropTextSignatures 见 ResponseTransformOptions.DropTextSignatures。
	dropTextSignatures bool
	dropInlineData     bool

	// 累计 usage
	inputTokens       int
	outputTokens      int
	cacheReadTokens   int
	imageOutputTokens int
	overrideUsage     *ClaudeUsage
	hasContent        bool

	promptBlocked bool
	// visibleContent 表示已开始过 text 或 tool_use 块（思考块不算）。
	visibleContent bool
	// streamFailed 表示已发出 error 事件，之后不再输出任何事件。
	streamFailed   bool
	normalizeParts func([]GeminiPart, bool) ([]GeminiPart, bool)
	upstreamDone   bool
	malformedTool  bool
}

// NewStreamingProcessor 创建流式响应处理器
func NewStreamingProcessor(originalModel string) *StreamingProcessor {
	return &StreamingProcessor{
		blockType:     BlockTypeNone,
		originalModel: originalModel,
	}
}

// SetPartNormalizer prepares provider-specific stream fragments for the Claude renderer.
// A flush completes pending calls. The callback reports incomplete tool arguments.
func (p *StreamingProcessor) SetPartNormalizer(fn func([]GeminiPart, bool) ([]GeminiPart, bool)) {
	p.normalizeParts = fn
}

// UpstreamDone distinguishes the transport's [DONE] marker from a downstream stop.
func (p *StreamingProcessor) UpstreamDone() bool { return p.upstreamDone }

// SetThinkingSignaturePrefix sets a prefix for the signatures of thinking blocks.
// tool_use signatures are not changed. An empty prefix keeps the output unchanged.
func (p *StreamingProcessor) SetThinkingSignaturePrefix(prefix string) {
	p.thinkingSignaturePrefix = prefix
}

// SetDropTextSignatures drops the signatures of text parts, so no empty thinking
// block is emitted to carry them. Thinking and tool_use signatures are kept.
func (p *StreamingProcessor) SetDropTextSignatures(drop bool) {
	p.dropTextSignatures = drop
}

// SetDropInlineData omits inline attachments from downstream text blocks.
func (p *StreamingProcessor) SetDropInlineData(drop bool) {
	p.dropInlineData = drop
}

// SetUsageMapHook sets an optional hook that modifies usage maps before they are emitted.
func (p *StreamingProcessor) SetUsageMapHook(fn UsageMapHook) {
	p.usageMapHook = fn
}

func usageToMap(u ClaudeUsage) map[string]any {
	m := map[string]any{
		"input_tokens":  u.InputTokens,
		"output_tokens": u.OutputTokens,
	}
	if u.CacheCreationInputTokens > 0 {
		m["cache_creation_input_tokens"] = u.CacheCreationInputTokens
	}
	if u.CacheReadInputTokens > 0 {
		m["cache_read_input_tokens"] = u.CacheReadInputTokens
	}
	if u.ImageOutputTokens > 0 {
		m["image_output_tokens"] = u.ImageOutputTokens
	}
	return m
}

// ProcessLine 处理 SSE 行，返回 Claude SSE 事件
func (p *StreamingProcessor) ProcessLine(line string) []byte {
	line = strings.TrimSpace(line)
	if line == "" || !strings.HasPrefix(line, "data:") {
		return nil
	}

	data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
	if data == "" || p.upstreamDone {
		return nil
	}
	if data == "[DONE]" {
		p.upstreamDone = true
		final, _ := p.Finish()
		return final
	}

	// Inspect the response field explicitly: unmarshalling a direct response
	// into a wrapper succeeds but silently leaves its Response empty.
	type streamResponse struct {
		Response       json.RawMessage       `json:"response"`
		ResponseID     string                `json:"responseId"`
		ModelVersion   string                `json:"modelVersion"`
		PromptFeedback *GeminiPromptFeedback `json:"promptFeedback"`
		Candidates     []GeminiCandidate     `json:"candidates"`
		UsageMetadata  json.RawMessage       `json:"usageMetadata"`
	}
	decode := func(raw []byte, dst *streamResponse) bool {
		if p.normalizeParts == nil {
			return json.Unmarshal(raw, dst) == nil
		}
		// The Vertex normalizer compares object snapshots with streamed JSON.
		// Retain exact tool argument numbers, including integers larger than 2^53.
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		return dec.Decode(dst) == nil && len(bytes.TrimSpace(raw[dec.InputOffset():])) == 0
	}
	var envelope streamResponse
	if data == "null" || !decode([]byte(data), &envelope) {
		return nil
	}
	parsed := envelope
	if len(envelope.Response) > 0 {
		parsed = streamResponse{}
		if bytes.Equal(bytes.TrimSpace(envelope.Response), []byte("null")) || !decode(envelope.Response, &parsed) {
			return nil
		}
	}
	v1Resp := V1InternalResponse{
		Response: GeminiResponse{
			PromptFeedback: parsed.PromptFeedback, Candidates: parsed.Candidates, ResponseID: parsed.ResponseID, ModelVersion: parsed.ModelVersion,
		},
		ResponseID: envelope.ResponseID, ModelVersion: envelope.ModelVersion,
	}
	geminiResp := &v1Resp.Response

	// Unmarshal into the prior metadata so absent fields retain their latest
	// values, while explicit zero values still replace them.
	if len(parsed.UsageMetadata) > 0 {
		metadata := p.usageMetadata
		if json.Unmarshal(parsed.UsageMetadata, &metadata) == nil {
			p.usageMetadata = metadata
			// Blocked prompts can report cached tokens without the prompt total.
			p.inputTokens = max(metadata.PromptTokenCount-metadata.CachedContentTokenCount, 0)
			p.outputTokens = metadata.CandidatesTokenCount + metadata.ThoughtsTokenCount
			p.cacheReadTokens = metadata.CachedContentTokenCount
			p.imageOutputTokens = metadata.ImageOutputTokens()
		}
	}
	var result bytes.Buffer

	// 发送 message_start
	if !p.messageStartSent {
		_, _ = result.Write(p.emitMessageStart(&v1Resp))
	}

	if p.messageStopSent {
		return nil // Consume trailers for accounting, without reopening downstream output.
	}

	if len(geminiResp.Candidates) > 0 {
		candidate := &geminiResp.Candidates[0]
		var parts []GeminiPart
		if candidate.Content != nil {
			parts = candidate.Content.Parts
		}
		p.writeParts(&result, parts, candidate.FinishReason != "")
	}

	if len(geminiResp.Candidates) > 0 {
		p.captureGrounding(geminiResp.Candidates[0].GroundingMetadata)
	}

	// 检查是否结束
	if len(geminiResp.Candidates) > 0 {
		finishReason := geminiResp.Candidates[0].FinishReason
		if finishReason == "MALFORMED_FUNCTION_CALL" {
			log.Printf("[Antigravity] MALFORMED_FUNCTION_CALL detected in stream for model %s", p.originalModel)
			if geminiResp.Candidates[0].Content != nil {
				if b, err := json.Marshal(geminiResp.Candidates[0].Content); err == nil {
					log.Printf("[Antigravity] Malformed content: %s", string(b))
				}
			}
		}
		if finishReason != "" {
			// Refusals and empty invalid output terminate downstream immediately.
			// The caller continues collecting usage under its fixed drain deadline.
			p.finishReason = finishReason
			if !geminiResp.promptBlocked() && (refusalFinishReasons[finishReason] || (invalidOutputFinishReasons[finishReason] && !p.visibleContent)) {
				_, _ = result.Write(p.emitFinish(finishReason))
			}
		}
	}
	if geminiResp.promptBlocked() {
		p.promptBlocked = true
		_, _ = result.Write(p.emitFinish(geminiResp.PromptFeedback.BlockReason))
	}

	return result.Bytes()
}

// Finish 结束处理，返回最终事件和用量。
// 若整个流未收到任何可解析的上游数据（messageStartSent == false），
// 则不补发任何结束事件，防止客户端收到没有 message_start 的残缺流。
func (p *StreamingProcessor) Finish() ([]byte, *ClaudeUsage) {
	usage := &ClaudeUsage{
		InputTokens:                  p.inputTokens,
		OutputTokens:                 p.outputTokens,
		CacheReadInputTokens:         p.cacheReadTokens,
		AccountStatsImageInputTokens: p.usageMetadata.UncachedImageInputTokens(),
		ImageOutputTokens:            p.imageOutputTokens,
	}
	if p.overrideUsage != nil {
		copyUsage := *p.overrideUsage
		usage = &copyUsage
	}

	if !p.messageStartSent {
		return nil, usage
	}

	var result bytes.Buffer
	if !p.messageStopSent {
		p.writeParts(&result, nil, true)
		_, _ = result.Write(p.emitFinish(p.finishReason))
	}

	return result.Bytes(), usage
}

// MessageStartSent 报告流中是否已发出过 message_start 事件（即是否收到过有效的上游数据）
func (p *StreamingProcessor) MessageStartSent() bool {
	return p.messageStartSent
}

// MessageStopSent reports whether the final message_stop event has been emitted.
func (p *StreamingProcessor) MessageStopSent() bool {
	return p.messageStopSent
}

// HasContent reports whether any substantive text, thinking, or tool calls were emitted.
func (p *StreamingProcessor) HasContent() bool {
	return p.hasContent
}

// emitMessageStart 发送 message_start 事件
func (p *StreamingProcessor) emitMessageStart(v1Resp *V1InternalResponse) []byte {
	if p.messageStartSent {
		return nil
	}

	usage := ClaudeUsage{
		InputTokens:          p.inputTokens,
		OutputTokens:         p.outputTokens,
		CacheReadInputTokens: p.cacheReadTokens,
		ImageOutputTokens:    p.imageOutputTokens,
	}
	responseID := v1Resp.ResponseID
	if responseID == "" {
		responseID = v1Resp.Response.ResponseID
	}
	if responseID == "" {
		responseID = generateAnthropicMsgID()
	}

	var usageValue any = usage
	if p.usageMapHook != nil {
		usageMap := usageToMap(usage)
		p.usageMapHook(usageMap)
		usageValue = usageMap
	}

	message := map[string]any{
		"id":            responseID,
		"type":          "message",
		"role":          "assistant",
		"content":       []any{},
		"model":         p.originalModel,
		"stop_reason":   nil,
		"stop_sequence": nil,
		"usage":         usageValue,
	}

	event := map[string]any{
		"type":    "message_start",
		"message": message,
	}

	p.messageStartSent = true
	return p.formatSSE("message_start", event)
}

func (p *StreamingProcessor) writeParts(result *bytes.Buffer, parts []GeminiPart, flush bool) {
	if p.normalizeParts != nil {
		var malformed bool
		parts, malformed = p.normalizeParts(parts, flush)
		p.malformedTool = p.malformedTool || malformed
	}
	for i := range parts {
		_, _ = result.Write(p.processPart(&parts[i]))
	}
}

// processPart 处理单个 part
func (p *StreamingProcessor) processPart(part *GeminiPart) []byte {
	var result bytes.Buffer
	signature := part.ThoughtSignature

	// 1. FunctionCall 处理
	if part.FunctionCall != nil {
		// 先处理 trailingSignature
		if p.trailingSignature != "" {
			_, _ = result.Write(p.endBlock())
			_, _ = result.Write(p.emitEmptyThinkingWithSignature(p.trailingSignature))
			p.trailingSignature = ""
		}

		_, _ = result.Write(p.processFunctionCall(part.FunctionCall, signature))
		return result.Bytes()
	}

	// 2. Text 处理
	if part.Text != "" || part.Thought || (signature != "" && part.InlineData == nil) {
		if part.Thought {
			_, _ = result.Write(p.processThinking(part.Text, signature))
		} else {
			if p.dropTextSignatures {
				signature = ""
			}
			_, _ = result.Write(p.processText(part.Text, signature))
		}
	}

	// 3. InlineData (Image) 处理
	if !p.dropInlineData && part.InlineData != nil && part.InlineData.Data != "" {
		markdownImg := fmt.Sprintf("![image](data:%s;base64,%s)",
			part.InlineData.MimeType, part.InlineData.Data)
		_, _ = result.Write(p.processText(markdownImg, ""))
	}

	return result.Bytes()
}

func (p *StreamingProcessor) captureGrounding(grounding *GeminiGroundingMetadata) {
	if grounding == nil {
		return
	}

	if len(grounding.WebSearchQueries) > 0 && len(p.webSearchQueries) == 0 {
		p.webSearchQueries = append([]string(nil), grounding.WebSearchQueries...)
	}

	if len(grounding.GroundingChunks) > 0 && len(p.groundingChunks) == 0 {
		p.groundingChunks = append([]GeminiGroundingChunk(nil), grounding.GroundingChunks...)
	}
}

// processThinking 处理 thinking
func (p *StreamingProcessor) processThinking(text, signature string) []byte {
	var result bytes.Buffer

	// 处理之前的 trailingSignature
	if p.trailingSignature != "" {
		_, _ = result.Write(p.endBlock())
		_, _ = result.Write(p.emitEmptyThinkingWithSignature(p.trailingSignature))
		p.trailingSignature = ""
	}

	// 开始或继续 thinking 块
	if p.blockType != BlockTypeThinking || signature != "" {
		_, _ = result.Write(p.startBlock(BlockTypeThinking, map[string]any{
			"type":      "thinking",
			"thinking":  "",
			"signature": "",
		}))
	}

	if text != "" {
		p.hasContent = true
		_, _ = result.Write(p.emitDelta("thinking_delta", map[string]any{
			"thinking": text,
		}))
	}

	// A signed thinking part has its own boundary; later thinking text must
	// not reuse this signature or replace it with another part's signature.
	if signature != "" {
		p.pendingSignature = signature
		_, _ = result.Write(p.endBlock())
	}

	return result.Bytes()
}

// processText 处理普通 text
func (p *StreamingProcessor) processText(text, signature string) []byte {
	var result bytes.Buffer

	// Keep each signature-only part in order, including consecutive empty parts.
	if text == "" {
		if signature != "" {
			_, _ = result.Write(p.endBlock())
			_, _ = result.Write(p.emitEmptyThinkingWithSignature(signature))
		}
		return result.Bytes()
	}

	p.hasContent = true

	// 处理之前的 trailingSignature
	if p.trailingSignature != "" {
		_, _ = result.Write(p.endBlock())
		_, _ = result.Write(p.emitEmptyThinkingWithSignature(p.trailingSignature))
		p.trailingSignature = ""
	}

	// 非空 text 带签名 - 特殊处理
	if signature != "" {
		_, _ = result.Write(p.startBlock(BlockTypeText, map[string]any{
			"type": "text",
			"text": "",
		}))
		_, _ = result.Write(p.emitDelta("text_delta", map[string]any{
			"text": text,
		}))
		_, _ = result.Write(p.endBlock())
		_, _ = result.Write(p.emitEmptyThinkingWithSignature(signature))
		return result.Bytes()
	}

	// 普通 text (无签名)
	if p.blockType != BlockTypeText {
		_, _ = result.Write(p.startBlock(BlockTypeText, map[string]any{
			"type": "text",
			"text": "",
		}))
	}

	_, _ = result.Write(p.emitDelta("text_delta", map[string]any{
		"text": text,
	}))

	return result.Bytes()
}

// processFunctionCall 处理 function call
func (p *StreamingProcessor) processFunctionCall(fc *GeminiFunctionCall, signature string) []byte {
	var result bytes.Buffer

	p.usedTool = true
	p.hasContent = true

	toolID := fc.ID
	if toolID == "" {
		toolID = fmt.Sprintf("%s-%s", fc.Name, generateRandomID())
	}

	toolUse := map[string]any{
		"type":  "tool_use",
		"id":    toolID,
		"name":  fc.Name,
		"input": map[string]any{},
	}

	if signature != "" {
		toolUse["signature"] = signature
	}

	_, _ = result.Write(p.startBlock(BlockTypeFunction, toolUse))

	// 发送 input_json_delta
	if fc.Args != nil {
		argsJSON, _ := json.Marshal(fc.Args)
		_, _ = result.Write(p.emitDelta("input_json_delta", map[string]any{
			"partial_json": string(argsJSON),
		}))
	}

	_, _ = result.Write(p.endBlock())

	return result.Bytes()
}

// startBlock 开始新的内容块
func (p *StreamingProcessor) startBlock(blockType BlockType, contentBlock map[string]any) []byte {
	var result bytes.Buffer

	if p.blockType != BlockTypeNone {
		_, _ = result.Write(p.endBlock())
	}

	event := map[string]any{
		"type":          "content_block_start",
		"index":         p.blockIndex,
		"content_block": contentBlock,
	}

	_, _ = result.Write(p.formatSSE("content_block_start", event))
	p.blockType = blockType
	if blockType == BlockTypeText || blockType == BlockTypeFunction {
		p.visibleContent = true
	}

	return result.Bytes()
}

// endBlock 结束当前内容块
func (p *StreamingProcessor) endBlock() []byte {
	if p.blockType == BlockTypeNone {
		return nil
	}

	var result bytes.Buffer

	// Thinking 块结束时发送暂存的签名
	if p.blockType == BlockTypeThinking && p.pendingSignature != "" {
		_, _ = result.Write(p.emitDelta("signature_delta", map[string]any{
			"signature": p.thinkingSignaturePrefix + p.pendingSignature,
		}))
		p.pendingSignature = ""
	}

	event := map[string]any{
		"type":  "content_block_stop",
		"index": p.blockIndex,
	}

	_, _ = result.Write(p.formatSSE("content_block_stop", event))

	p.blockIndex++
	p.blockType = BlockTypeNone

	return result.Bytes()
}

// emitDelta 发送 delta 事件
func (p *StreamingProcessor) emitDelta(deltaType string, deltaContent map[string]any) []byte {
	delta := map[string]any{
		"type": deltaType,
	}
	for k, v := range deltaContent {
		delta[k] = v
	}

	event := map[string]any{
		"type":  "content_block_delta",
		"index": p.blockIndex,
		"delta": delta,
	}

	return p.formatSSE("content_block_delta", event)
}

// emitEmptyThinkingWithSignature 发送空 thinking 块承载签名
func (p *StreamingProcessor) emitEmptyThinkingWithSignature(signature string) []byte {
	var result bytes.Buffer

	_, _ = result.Write(p.startBlock(BlockTypeThinking, map[string]any{
		"type":      "thinking",
		"thinking":  "",
		"signature": "",
	}))
	_, _ = result.Write(p.emitDelta("thinking_delta", map[string]any{
		"thinking": "",
	}))
	_, _ = result.Write(p.emitDelta("signature_delta", map[string]any{
		"signature": p.thinkingSignaturePrefix + signature,
	}))
	_, _ = result.Write(p.endBlock())

	return result.Bytes()
}

// emitFinish 发送结束事件
func (p *StreamingProcessor) emitFinish(finishReason string) []byte {
	if p.streamFailed {
		return nil
	}
	// 模型产出无效且没有输出 text 或 tool_use：发可重试的 error 事件，Claude 客户端会重发请求。
	// 思考块不算：开启思考时，无效调用之前几乎总有思考摘要。
	if p.malformedTool && !p.visibleContent && !p.promptBlocked && !refusalFinishReasons[finishReason] {
		finishReason = "MALFORMED_FUNCTION_CALL"
	}
	if invalidOutputFinishReasons[finishReason] && !p.visibleContent {
		p.streamFailed = true
		p.messageStopSent = true
		return p.formatSSE("error", map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    "api_error",
				"message": "upstream finished with " + finishReason + " and no content",
			},
		})
	}

	var result bytes.Buffer

	// 关闭最后一个块
	_, _ = result.Write(p.endBlock())

	// 处理 trailingSignature
	if p.trailingSignature != "" {
		_, _ = result.Write(p.emitEmptyThinkingWithSignature(p.trailingSignature))
		p.trailingSignature = ""
	}

	if len(p.webSearchQueries) > 0 || len(p.groundingChunks) > 0 {
		groundingText := buildGroundingText(&GeminiGroundingMetadata{
			WebSearchQueries: p.webSearchQueries,
			GroundingChunks:  p.groundingChunks,
		})
		if groundingText != "" {
			p.hasContent = true
			_, _ = result.Write(p.startBlock(BlockTypeText, map[string]any{
				"type": "text",
				"text": "",
			}))
			_, _ = result.Write(p.emitDelta("text_delta", map[string]any{
				"text": groundingText,
			}))
			_, _ = result.Write(p.endBlock())
		}
	}

	// 确定 stop_reason
	stopReason := claudeStopReason(finishReason, p.usedTool)
	if p.promptBlocked {
		stopReason = "refusal"
	}

	usage := ClaudeUsage{
		InputTokens:          p.inputTokens,
		OutputTokens:         p.outputTokens,
		CacheReadInputTokens: p.cacheReadTokens,
		ImageOutputTokens:    p.imageOutputTokens,
	}
	if p.overrideUsage != nil {
		usage = *p.overrideUsage
	}

	var usageValue any = usage
	if p.usageMapHook != nil {
		usageMap := usageToMap(usage)
		p.usageMapHook(usageMap)
		usageValue = usageMap
	}

	deltaEvent := map[string]any{
		"type": "message_delta",
		"delta": map[string]any{
			"stop_reason":   stopReason,
			"stop_sequence": nil,
		},
		"usage": usageValue,
	}

	_, _ = result.Write(p.formatSSE("message_delta", deltaEvent))

	if !p.messageStopSent {
		stopEvent := map[string]any{
			"type": "message_stop",
		}
		_, _ = result.Write(p.formatSSE("message_stop", stopEvent))
		p.messageStopSent = true
	}

	return result.Bytes()
}

// OverrideUsage sets authoritative cumulative usage counters before Finish()
// serializes the terminal message_delta event.
func (p *StreamingProcessor) OverrideUsage(u ClaudeUsage) {
	copyUsage := u
	p.overrideUsage = &copyUsage
	p.inputTokens = u.InputTokens
	p.outputTokens = u.OutputTokens
	p.cacheReadTokens = u.CacheReadInputTokens
	p.imageOutputTokens = u.ImageOutputTokens
}

// formatSSE 格式化 SSE 事件
func (p *StreamingProcessor) formatSSE(eventType string, data any) []byte {
	jsonData, err := json.Marshal(data)
	if err != nil {
		return nil
	}

	return []byte(fmt.Sprintf("event: %s\ndata: %s\n\n", eventType, string(jsonData)))
}
