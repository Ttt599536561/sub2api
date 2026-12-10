package service

import (
	"encoding/json"
	"strings"
	"unicode"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
)

// Vertex adapters can send deltas or growing snapshots. A shorter prefix alone
// is ambiguous: native delta streams may legitimately send "ab", then "a".
type vertexTextStream struct {
	delta     geminiTextDelta
	snapshots bool
}

func (s *vertexTextStream) next(text string, firstPart bool) string {
	text = strings.TrimSuffix(text, "\x00")
	if text == "" {
		return ""
	}
	seen := s.delta.seen.String()
	// Sibling parts in the same SSE frame are concatenated. Between frames,
	// whitespace/punctuation alone is not evidence of a cumulative snapshot.
	if firstPart && !s.snapshots && len(seen) > 0 && len(text) > len(seen) && strings.HasPrefix(text, seen) {
		s.snapshots = strings.IndexFunc(seen, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) >= 0
	}
	if firstPart && s.snapshots {
		return s.delta.next(text)
	}
	_, _ = s.delta.seen.WriteString(text)
	return text
}

type vertexPendingTool struct {
	call      antigravity.GeminiFunctionCall
	signature string
	args      geminiTextDelta
	boundary  geminiToolCallBoundary
}

type vertexStreamParts struct {
	text, thought vertexTextStream
	pending       []*vertexPendingTool
	byID          map[string]*vertexPendingTool
}

func (s *vertexStreamParts) normalize(parts []antigravity.GeminiPart, flush bool) (out []antigravity.GeminiPart, malformed bool) {
	var previous *vertexTextStream
	for _, part := range parts {
		if fc := part.FunctionCall; fc != nil {
			s.addTool(fc, part.ThoughtSignature)
			previous = nil
			s.text, s.thought = vertexTextStream{}, vertexTextStream{}
			continue
		}
		if part.Text != "" || part.Thought {
			out = s.flushTools(out, &malformed)
			if part.Thought {
				s.text = vertexTextStream{}
				part.Text = s.thought.next(part.Text, previous != &s.thought)
				previous = &s.thought
				if part.ThoughtSignature != "" {
					s.thought = vertexTextStream{}
				}
			} else {
				s.thought = vertexTextStream{}
				part.Text = s.text.next(part.Text, previous != &s.text)
				previous = &s.text
			}
		}
		out = append(out, part)
	}
	if flush {
		out = s.flushTools(out, &malformed)
	}
	return out, malformed
}

// A single logical call may end with an object snapshot and a signature. Hold
// adjacent tool parts until their identities/arguments are complete so the
// signature can be emitted on the original Claude tool_use start.
func (s *vertexStreamParts) addTool(fc *antigravity.GeminiFunctionCall, signature string) {
	var tool *vertexPendingTool
	if fc.ID != "" {
		var known bool
		tool, known = s.byID[fc.ID]
		if known && tool == nil {
			return // Already emitted before a later text block.
		}
	}
	fields := map[string]any{"id": fc.ID, "name": fc.Name, "args": fc.Args}
	args := geminiToolCallArgsJSON(fc.Args)
	if tool == nil && len(s.pending) > 0 {
		last := s.pending[len(s.pending)-1]
		if !last.boundary.startsNewBlock(last.call.Name, last.args.seen.String(), args, fields) {
			tool = last
		}
	}
	if tool == nil {
		tool = &vertexPendingTool{call: *fc}
		if tool.call.Name == "" {
			tool.call.Name = "tool"
		}
		s.pending = append(s.pending, tool)
	}
	if signature != "" {
		tool.signature = signature
	}
	if fc.ID != "" {
		if s.byID == nil {
			s.byID = make(map[string]*vertexPendingTool)
		}
		tool.call.ID = fc.ID
		s.byID[fc.ID] = tool
	}
	if _, fragment := fc.Args.(string); !fragment && fc.Args != nil {
		// An object is the authoritative snapshot. Its serialization can differ
		// from preceding fragments in whitespace or key order.
		tool.args.reset()
	}
	if fc.Args != nil {
		tool.args.next(args)
	}
	tool.boundary.observe(fields)
}

func (s *vertexStreamParts) flushTools(out []antigravity.GeminiPart, malformed *bool) []antigravity.GeminiPart {
	for _, tool := range s.pending {
		if tool.call.ID != "" {
			s.byID[tool.call.ID] = nil
		}
		if args := strings.TrimSpace(tool.args.seen.String()); args != "" {
			if args[0] != '{' || !json.Valid([]byte(args)) {
				*malformed = true
				continue
			}
			tool.call.Args = json.RawMessage(args)
		}
		out = append(out, antigravity.GeminiPart{FunctionCall: &tool.call, ThoughtSignature: tool.signature})
	}
	s.pending = nil
	return out
}
