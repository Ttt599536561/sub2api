package qqreply

import (
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const ReplyTemplateMaxLength = 2000

type ReplyTemplateDefinition struct {
	Key               string         `json:"key"`
	Label             string         `json:"label"`
	Category          string         `json:"category"`
	DefaultText       string         `json:"default_text"`
	AllowedVariables  []string       `json:"allowed_variables"`
	RequiredVariables []string       `json:"required_variables"`
	VariableLimits    map[string]int `json:"variable_limits"`
}

var replyVariablePattern = regexp.MustCompile(`\{\{([a-z][a-z0-9_]*)\}\}`)

func replyDefinition(key, label, category, text string, limits map[string]int) ReplyTemplateDefinition {
	names := make([]string, 0, len(limits))
	for name := range limits {
		names = append(names, name)
	}
	sort.Strings(names)
	return ReplyTemplateDefinition{key, label, category, text, names, []string{}, limits}
}

func ReplyTemplateCatalog() []ReplyTemplateDefinition {
	return []ReplyTemplateDefinition{
		replyDefinition("common.menu", "统一帮助菜单", "common", "【智商查询】\n{{iq_commands}}\n\n可用分组：\n{{group_names}}\n\n请在群里先 @ 机器人，再发送查询指令。", map[string]int{"group_names": 680, "iq_commands": 128}),
		replyDefinition("iq.ack", "智商查询受理", "iq", "收到，正在查询并生成截图，请稍候。", map[string]int{"group_title": 160}),
		replyDefinition("iq.caption", "智商截图说明", "iq", "{{group_title}}\n截图时间：{{captured_at}}（{{timezone}}）\n{{query_rules}}{{schedule_rules}}", map[string]int{"group_title": 160, "captured_at": 64, "timezone": 64, "schedule_rules": 256, "query_rules": 256}),
		replyDefinition("iq.error.capture", "截图失败", "iq", "本次截图生成失败，请稍后重新查询。{{query_rules}}", map[string]int{"query_rules": 256}),
		replyDefinition("iq.error.station", "检测站异常", "iq", "暂时无法读取分组状态，请稍后重新查询。{{query_rules}}", map[string]int{"query_rules": 256}),
		replyDefinition("iq.error.delivery_unknown", "截图送达未知", "iq", "{{delivery_rules}}如果未收到，请稍后重试查询指令。{{query_rules}}", map[string]int{"delivery_rules": 256, "query_rules": 256}),
	}
}

func replyDefinitionFor(key string) (ReplyTemplateDefinition, bool) {
	for _, def := range ReplyTemplateCatalog() {
		if def.Key == key {
			return def, true
		}
	}
	return ReplyTemplateDefinition{}, false
}

func replyUTF16Length(text string) int {
	n := 0
	for _, r := range text {
		n++
		if r > 0xffff {
			n++
		}
	}
	return n
}
func replyUnsafeText(text string) bool {
	if !utf8.ValidString(text) {
		return true
	}
	for _, r := range text {
		if (unicode.IsControl(r) && r != '\n') || (unicode.Is(unicode.Cf, r) && r != '\u200c' && r != '\u200d') {
			return true
		}
	}
	return false
}

func replyBlankText(text string) bool {
	return strings.TrimSpace(strings.NewReplacer("\u200c", "", "\u200d", "").Replace(text)) == ""
}

// ValidateReplyTemplate returns controlled diagnostics, never interpolated input.
func ValidateReplyTemplate(key, text string) (string, int, []string) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	errs := []string{}
	def, ok := replyDefinitionFor(key)
	if !ok {
		return text, 0, []string{"unknown_template"}
	}
	if replyBlankText(text) {
		errs = append(errs, "empty_template")
	}
	if replyUnsafeText(text) {
		errs = append(errs, "invalid_control_character")
	}
	worst := replyUTF16Length(text)
	for _, match := range replyVariablePattern.FindAllStringSubmatch(text, -1) {
		name := match[1]
		limit, allowed := def.VariableLimits[name]
		if !allowed {
			errs = append(errs, "unknown_variable")
		} else {
			worst += limit - replyUTF16Length(match[0])
		}
	}
	remainder := replyVariablePattern.ReplaceAllString(text, "")
	if strings.ContainsAny(remainder, "{}") {
		errs = append(errs, "malformed_placeholder")
	}
	if worst > ReplyTemplateMaxLength {
		errs = append(errs, "expansion_limit_exceeded")
	}
	return text, worst, errs
}

type ReplyTemplateValidationError struct{ Errors []string }

func (e *ReplyTemplateValidationError) Error() string { return "invalid_reply_templates" }
func (e *ReplyTemplateValidationError) Unwrap() error { return ErrInvalid }
func ValidateReplyTemplateOverrides(overrides map[string]string) (map[string]string, error) {
	clean := map[string]string{}
	errs := []string{}
	keys := make([]string, 0, len(overrides))
	for key := range overrides {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		text, _, issues := ValidateReplyTemplate(key, overrides[key])
		if len(issues) > 0 {
			if _, ok := replyDefinitionFor(key); !ok {
				errs = append(errs, "unknown_template")
			} else {
				for _, issue := range issues {
					errs = append(errs, key+":"+issue)
				}
			}
		} else {
			clean[key] = text
		}
	}
	if len(errs) > 0 {
		return nil, &ReplyTemplateValidationError{Errors: errs}
	}
	return clean, nil
}

type ReplyTemplatePreview struct {
	Valid       bool     `json:"valid"`
	Text        string   `json:"text"`
	Length      int      `json:"length"`
	WorstLength int      `json:"worst_length"`
	MaxLength   int      `json:"max_length"`
	Errors      []string `json:"errors"`
}

func PreviewReplyTemplate(key, text string) ReplyTemplatePreview {
	normalized, worst, errs := ValidateReplyTemplate(key, text)
	p := ReplyTemplatePreview{Valid: len(errs) == 0, Text: "", WorstLength: worst, MaxLength: ReplyTemplateMaxLength, Errors: errs}
	if !p.Valid {
		return p
	}
	def, _ := replyDefinitionFor(key)
	vars := map[string]string{}
	for _, name := range def.AllowedVariables {
		vars[name] = "示例"
	}
	for name, value := range replyExampleVariables(key) {
		vars[name] = value
	}
	rendered, valid := renderReplyText(def, normalized, vars)
	if !valid {
		p.Valid = false
		if replyBlankText(rendered) {
			p.Errors = []string{"empty_rendered_text"}
		} else {
			p.Errors = []string{"invalid_rendered_text"}
		}
		return p
	}
	p.Text = rendered
	p.Length = replyUTF16Length(p.Text)
	return p
}

func replyExampleVariables(key string) map[string]string {
	v := map[string]string{
		"group_names": "• 月卡分组\n• 按次分组", "iq_commands": "/智商 分组名称\n示例：/智商 月卡分组",
		"group_title": "月卡分组", "captured_at": "2026-01-01 12:00:00", "timezone": "北京时间",
		"schedule_rules": "自动检测每30分钟一次，北京时间02:00–07:00暂停。", "query_rules": "不会额外发起模型检测。",
		"delivery_rules": "暂未能确认截图或查询结果是否送达。",
	}
	if key == "iq.caption" {
		v["query_rules"] = "查询已有结果，"
	}
	return v
}

func renderReplyText(def ReplyTemplateDefinition, text string, variables map[string]string) (string, bool) {
	ok := true
	out := replyVariablePattern.ReplaceAllStringFunc(text, func(match string) string {
		name := match[2 : len(match)-2]
		value, exists := variables[name]
		if !exists || replyUnsafeText(value) || replyUTF16Length(value) > def.VariableLimits[name] {
			ok = false
			return ""
		}
		return value
	})
	return out, ok && !replyBlankText(out) && replyUTF16Length(out) <= ReplyTemplateMaxLength
}
