package qqreply

import (
	"strings"
	"testing"
)

func TestReplyTemplateCatalogDefaultsRemainValid(t *testing.T) {
	catalog := ReplyTemplateCatalog()
	if len(catalog) != 6 {
		t.Fatalf("catalog=%d", len(catalog))
	}
	for _, def := range catalog {
		t.Run(def.Key, func(t *testing.T) {
			_, worst, errs := ValidateReplyTemplate(def.Key, def.DefaultText)
			if len(errs) != 0 || worst > ReplyTemplateMaxLength {
				t.Fatalf("default invalid: %v %d", errs, worst)
			}
			if preview := PreviewReplyTemplate(def.Key, def.DefaultText); !preview.Valid || preview.Text == "" {
				t.Fatalf("default preview invalid: %+v", preview)
			}
		})
	}
}

func TestReplyTemplateGrammarUTF16AndBudget(t *testing.T) {
	for _, text := range []string{"", "  \n", "\u200c\u200d \n", "{{unknown}}", "{{group_title}", "{group_title}", "{{ group_title }}", "{{group_title}}{{", "{{group_title}}\x00", "{{group_title}}\x7f", "{{group_title}}\u202e"} {
		if _, _, errs := ValidateReplyTemplate("iq.ack", text); len(errs) == 0 {
			t.Errorf("accepted %q", text)
		}
	}
	normalized, _, errs := ValidateReplyTemplate("iq.ack", "\r\n{{group_title}}\r\n")
	if len(errs) != 0 || strings.Contains(normalized, "\r") {
		t.Fatalf("normalization: %q %v", normalized, errs)
	}
	if _, _, errs := ValidateReplyTemplate("iq.ack", strings.Repeat("😀", 940)+"{{group_title}}"); len(errs) == 0 {
		t.Fatal("UTF16 expansion budget not enforced")
	}
	p := PreviewReplyTemplate("iq.ack", "😀{{group_title}}")
	if !p.Valid || p.Length != replyUTF16Length(p.Text) || p.MaxLength != 2000 {
		t.Fatalf("preview=%+v", p)
	}
	if _, _, errs := ValidateReplyTemplate("iq.ack", "👨‍👩‍👧‍👦👩‍💻{{group_title}}"); len(errs) != 0 {
		t.Fatalf("joined emoji rejected: %v", errs)
	}
	if got := replyUTF16Length("👨‍👩‍👧‍👦👩‍💻"); got != 16 {
		t.Fatalf("joined emoji length=%d", got)
	}
}

func TestReplyTemplateAllDisplayFieldsOptional(t *testing.T) {
	for _, def := range ReplyTemplateCatalog() {
		t.Run(def.Key, func(t *testing.T) {
			if def.RequiredVariables == nil || len(def.RequiredVariables) != 0 {
				t.Errorf("display fields must all be optional: %v", def.RequiredVariables)
			}
			const custom = "欢迎来到糖果小站 👋\n请按需使用机器人。"
			if _, _, errs := ValidateReplyTemplate(def.Key, custom); len(errs) != 0 {
				t.Fatalf("plain administrator text rejected: %v", errs)
			}
			preview := PreviewReplyTemplate(def.Key, custom)
			if !preview.Valid || preview.Text != custom {
				t.Fatalf("plain text preview: %+v", preview)
			}
		})
	}
}

func TestReplyTemplateCaptionCanOmitTimezoneOrAllAutomaticFields(t *testing.T) {
	def, _ := replyDefinitionFor("iq.caption")
	withoutTimezone := strings.Replace(def.DefaultText, "（{{timezone}}）", "", 1)
	for _, text := range []string{withoutTimezone, "{{group_title}}", "本次查询结果如下。", "{{timezone}} · {{timezone}}"} {
		preview := PreviewReplyTemplate(def.Key, text)
		if !preview.Valid {
			t.Fatalf("optional caption fields rejected: %q %+v", text, preview)
		}
		if text == withoutTimezone && strings.Contains(preview.Text, "（北京时间）") {
			t.Fatalf("removed timezone returned: %q", preview.Text)
		}
	}
	if got := PreviewReplyTemplate(def.Key, "{{timezone}} · {{timezone}}").Text; got != "北京时间 · 北京时间" {
		t.Fatalf("repeated field rendered incorrectly: %q", got)
	}
	if _, _, errs := ValidateReplyTemplate("common.menu", strings.Repeat("{{group_names}}", 3)); len(errs) == 0 {
		t.Fatal("repeated variable bypassed expansion budget")
	}
}
