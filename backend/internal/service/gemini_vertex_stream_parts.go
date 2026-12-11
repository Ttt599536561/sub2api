package service

import (
	"encoding/json"
	"io"
	"maps"
	"math/big"
	"slices"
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

// vertexToolFragments prefers literal deltas. Some adapters repeat a growing
// JSON prefix, so keep that interpretation only when such an overlap occurs.
type vertexToolFragments struct {
	raw        strings.Builder
	rawInvalid bool
	snapshot   *strings.Builder
}

func (a *vertexToolFragments) append(chunk string) {
	prefix := a.raw.String()
	if a.snapshot != nil {
		prefix = a.snapshot.String()
	}
	overlap := len(prefix) > 0 && strings.HasPrefix(chunk, prefix) && strings.HasPrefix(strings.TrimSpace(prefix), "{")
	if !a.rawInvalid {
		a.raw.WriteString(chunk)
	}
	if overlap {
		if a.snapshot == nil {
			a.snapshot = &strings.Builder{}
		}
		a.snapshot.Reset()
		a.snapshot.WriteString(chunk)
		if !a.rawInvalid {
			// A syntax error or a second top-level value can't be repaired by
			// appending later deltas. Release repeated snapshots as they arrive.
			dec := json.NewDecoder(strings.NewReader(a.raw.String()))
			var value json.RawMessage
			err := dec.Decode(&value)
			if err != io.ErrUnexpectedEOF && (err != nil || strings.TrimSpace(a.raw.String()[dec.InputOffset():]) != "") {
				a.raw.Reset()
				a.rawInvalid = true
			}
		}
	} else if a.snapshot != nil {
		a.snapshot.WriteString(chunk)
	}
}

func (a *vertexToolFragments) object() string {
	for _, candidate := range []*strings.Builder{&a.raw, a.snapshot} {
		if candidate == nil {
			continue
		}
		s := strings.TrimSpace(candidate.String())
		if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") && json.Valid([]byte(s)) {
			return s
		}
	}
	return ""
}

type vertexPendingTool struct {
	call      antigravity.GeminiFunctionCall
	signature string
	fragments *vertexToolFragments
	following []antigravity.GeminiPart
}

// Without IDs, consecutive native objects (including omitted args) are
// independent calls. A string stream can end with an equivalent object whose
// key order and whitespace differ from the earlier representation.
func (t *vertexPendingTool) continues(fc *antigravity.GeminiFunctionCall) bool {
	if t.fragments == nil || (fc.Name != "" && fc.Name != t.call.Name) ||
		(fc.ID != "" && t.call.ID != "" && fc.ID != t.call.ID) {
		return false
	}
	switch args := fc.Args.(type) {
	case string:
		if !strings.HasPrefix(strings.TrimSpace(args), "{") {
			return true
		}
		prev := t.fragments.object()
		return prev == "" || strings.TrimSpace(args) == prev
	case map[string]any:
		prev := t.fragments.object()
		if prev == "" {
			return true
		}
		var parsed map[string]any
		dec := json.NewDecoder(strings.NewReader(prev))
		dec.UseNumber()
		return dec.Decode(&parsed) == nil && equalVertexToolValue(parsed, args)
	default:
		return false
	}
}

// Compare JSON numbers exactly, including equivalent decimal spellings and
// exponents. Expanding a large exponent into its coefficient is unnecessary.
func vertexDecimalKey(n json.Number) string {
	mantissa, exponent, _ := strings.Cut(strings.ToLower(n.String()), "e")
	integer, fraction, _ := strings.Cut(strings.TrimPrefix(mantissa, "-"), ".")
	digits := strings.TrimLeft(integer+fraction, "0")
	if digits == "" {
		return "0"
	}
	coefficient := strings.TrimRight(digits, "0")
	var power big.Int
	if exponent != "" {
		power.SetString(exponent, 10) // n is a validated JSON number.
	}
	power.Add(&power, big.NewInt(int64(len(digits)-len(coefficient)-len(fraction))))
	if strings.HasPrefix(mantissa, "-") {
		coefficient = "-" + coefficient
	}
	return coefficient + "e" + power.String()
}

func equalVertexToolValue(a, b any) bool {
	switch v := a.(type) {
	case map[string]any:
		w, ok := b.(map[string]any)
		return ok && maps.EqualFunc(v, w, equalVertexToolValue)
	case []any:
		w, ok := b.([]any)
		return ok && slices.EqualFunc(v, w, equalVertexToolValue)
	case json.Number:
		w, ok := b.(json.Number)
		return ok && (v == w || vertexDecimalKey(v) == vertexDecimalKey(w))
	default:
		return a == b // Remaining JSON scalars are nil, bool and string.
	}
}

type vertexStreamParts struct {
	text, thought   vertexTextStream
	pending         []*vertexPendingTool
	deferredThrough *vertexPendingTool
	byID            map[string]*vertexPendingTool
}

func (s *vertexStreamParts) normalize(parts []antigravity.GeminiPart, flush bool) (out []antigravity.GeminiPart, malformed bool) {
	var previous *vertexTextStream
	for _, part := range parts {
		if fc := part.FunctionCall; fc != nil {
			if s.addTool(fc, part.ThoughtSignature) {
				previous = nil
				s.text, s.thought = vertexTextStream{}, vertexTextStream{}
			}
			continue
		}
		if part.Text != "" || part.Thought {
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
		if len(s.pending) > 0 {
			// A Claude tool_use cannot span a text block. Preserve everything
			// following the unfinished call at its original position.
			last := s.pending[len(s.pending)-1]
			last.following = append(last.following, part)
			s.deferredThrough = last
		} else {
			out = append(out, part)
		}
	}
	if flush || s.deferredThrough != nil {
		out = s.flushTools(out, flush, &malformed)
	}
	return out, malformed
}

// addTool reports whether the part started a new logical block.
func (s *vertexStreamParts) addTool(fc *antigravity.GeminiFunctionCall, signature string) bool {
	var tool *vertexPendingTool
	if fc.ID != "" {
		var known bool
		tool, known = s.byID[fc.ID]
		if known && tool == nil {
			return false // Already emitted before a later text block.
		}
	}
	if tool == nil && len(s.pending) > 0 {
		last := s.pending[len(s.pending)-1]
		if last.continues(fc) {
			tool = last
		}
	}
	started := tool == nil
	if started {
		tool = &vertexPendingTool{}
		s.pending = append(s.pending, tool)
	}
	if fc.Name != "" {
		tool.call.Name = fc.Name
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
	switch args := fc.Args.(type) {
	case string:
		if tool.call.Args != nil {
			break // A late fragment cannot replace an authoritative native object.
		}
		if tool.fragments == nil {
			tool.fragments = &vertexToolFragments{}
		}
		tool.fragments.append(args)
	case nil:
	default:
		tool.call.Args = args
		tool.fragments = nil // A native object is the authoritative snapshot.
	}
	return started
}

func (s *vertexStreamParts) flushTools(out []antigravity.GeminiPart, final bool, malformed *bool) []antigravity.GeminiPart {
	for len(s.pending) > 0 {
		tool := s.pending[0]
		if !final && tool.signature == "" && (tool.fragments != nil || tool.call.ID != "") {
			break // Identifiable or fragmented calls can still receive a signature.
		}
		valid := true
		if tool.fragments != nil {
			args := tool.fragments.object()
			valid = args != ""
			if valid {
				tool.call.Args = json.RawMessage(args)
			}
		} else if tool.call.Args != nil {
			_, valid = tool.call.Args.(map[string]any)
		}
		if !valid && !final {
			break // Keep unfinished arguments and their position until a later frame.
		}
		if valid {
			if tool.call.Name == "" {
				tool.call.Name = "tool"
			}
			out = append(out, antigravity.GeminiPart{FunctionCall: &tool.call, ThoughtSignature: tool.signature})
		} else {
			*malformed = true
		}
		out = append(out, tool.following...)
		if tool.call.ID != "" {
			s.byID[tool.call.ID] = nil
		}
		s.pending[0] = nil
		s.pending = s.pending[1:]
		if tool == s.deferredThrough {
			s.deferredThrough = nil
			if !final {
				break
			}
		}
	}
	return out
}
