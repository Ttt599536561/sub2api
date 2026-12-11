//go:build unit

package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Each entry is the comma-separated content parts of one Vertex SSE frame.
func vertexToolEvents(t *testing.T, parts ...string) []gjson.Result {
	t.Helper()
	var frames []string
	for _, p := range parts {
		frames = append(frames, `{"candidates":[{"content":{"parts":[`+p+`]}}]}`)
	}
	frames = append(frames, `{"candidates":[{"finishReason":"STOP"}]}`, "[DONE]")
	svc, _, c, rec := newGeminiVertexMessagesTestForward(t, geminiTestSSE(frames...))
	_, err := svc.Forward(t.Context(), c, geminiVertexAPIKeyTestAccount(""), []byte(vertexStreamTestRequest))
	require.NoError(t, err)
	return claudeTestSSEEvents(t, rec.Body.String())
}

func TestVertexToolStreamPreservesFragments(t *testing.T) {
	for _, tc := range []struct {
		name   string
		chunks []string
		want   string
	}{
		{"spaces and repeated braces in string", []string{`{"s":"a`, " ", "{", "{", "x", "x", `"}`}, `{"s":"a {{xx"}`},
		{"nested object starts with earlier prefix", []string{`{"v":`, `{"v":`, "7", "}", "}"}, `{"v":{"v":7}}`},
		{"growing snapshots followed by a delta", []string{`{"v":`, `{"v":"start`, ` end"}`}, `{"v":"start end"}`},
		{"shorter snapshot replay followed by a full snapshot", []string{`{"v`, `{"value":`, `{"v`, `{"value":1}`}, `{"value":1}`},
		{"shorter snapshot replay followed by a delta", []string{`{"v`, `{"value":`, `{"v`, `1}`}, `{"value":1}`},
		{"first snapshot replayed before the next growth", []string{`{"value":`, `{"v`, `{"value":1}`}, `{"value":1}`},
		{"replay of leading whitespace in a snapshot", []string{` {"s`, ` {"s":"a`, " ", ` {"s":"abc"}`}, `{"s":"abc"}`},
		{"literal after a replay and another full snapshot", []string{`{"s`, `{"s":`, `{"s`, `{"s":"start`, "{", `end"}`}, `{"s":"start{end"}`},
		{"literal brace after a cumulative string prefix", []string{`{"s`, `{"s":"start`, "{", `end"}`}, `{"s":"start{end"}`},
		{"NUL terminated chunks with an escaped NUL in the value", []string{`{"s":` + "\x00", `"a\u0000b"}` + "\x00"}, `{"s":"a\u0000b"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var parts []string
			for _, chunk := range tc.chunks {
				args, err := json.Marshal(chunk)
				require.NoError(t, err)
				parts = append(parts, `{"functionCall":{"id":"a","name":"write","args":`+string(args)+`}}`)
			}
			events := vertexToolEvents(t, parts...)
			require.Len(t, claudeTestEventsOfType(events, "content_block_start"), 1)
			require.Equal(t, "message_stop", events[len(events)-1].Get("type").String())
			deltas := claudeTestDeltas(events, "input_json_delta")
			require.Len(t, deltas, 1)
			require.JSONEq(t, tc.want, deltas[0].Get("partial_json").String())
		})
	}
}

func TestVertexToolStreamAnonymousCalls(t *testing.T) {
	const noArgs = `{"functionCall":{"name":"check"}}`
	const native = `{"functionCall":{"name":"check","args":{"a":2,"z":1}}}`
	events := vertexToolEvents(t,
		noArgs+","+noArgs,
		`{"functionCall":{"name":"check","args":"{ \"z\" : 1, \"a\" : 2 }"}}`,
		`{"functionCall":{"name":"check","args":{"a":2,"z":1}},"thoughtSignature":"signed"}`,
		native+","+native,
	)
	starts := claudeTestEventsOfType(events, "content_block_start")
	require.Len(t, starts, 5)
	require.Equal(t, "signed", starts[2].Get("content_block.signature").String())
	ids := map[string]bool{}
	for _, ev := range starts {
		id := ev.Get("content_block.id").String()
		require.NotEmpty(t, id)
		require.False(t, ids[id])
		ids[id] = true
	}
	require.Len(t, claudeTestDeltas(events, "input_json_delta"), 3)
}

func TestVertexToolStreamAnonymousNULTerminatedSnapshot(t *testing.T) {
	const part = `{"functionCall":{"name":"read","args":"{\"value\":1}\u0000"}}`
	events := vertexToolEvents(t, part, part)
	require.Len(t, claudeTestEventsOfType(events, "content_block_start"), 1)
	args := claudeTestDeltas(events, "input_json_delta")
	require.Len(t, args, 1)
	require.JSONEq(t, `{"value":1}`, args[0].Get("partial_json").String())
}

func TestVertexToolStreamCompletesAcrossProse(t *testing.T) {
	events := vertexToolEvents(t,
		`{"functionCall":{"id":"a","name":"check","args":"{\"path\":"}}`,
		`{"text":"between tools"}`,
		`{"functionCall":{"id":"b","name":"check","args":{"path":"b"}}}`,
		`{"text":"after tools"}`,
		`{"functionCall":{"id":"a","args":{"path":"a"}},"thoughtSignature":"signed-a"}`,
	)
	starts := claudeTestEventsOfType(events, "content_block_start")
	require.Len(t, starts, 4)
	require.Equal(t, "a", starts[0].Get("content_block.id").String())
	require.Equal(t, "signed-a", starts[0].Get("content_block.signature").String())
	require.Equal(t, "text", starts[1].Get("content_block.type").String())
	require.Equal(t, "b", starts[2].Get("content_block.id").String())
	require.Equal(t, "text", starts[3].Get("content_block.type").String())
	args := claudeTestDeltas(events, "input_json_delta")
	require.Len(t, args, 2)
	require.JSONEq(t, `{"path":"a"}`, args[0].Get("partial_json").String())
	require.JSONEq(t, `{"path":"b"}`, args[1].Get("partial_json").String())
}

func TestVertexToolStreamRejectsNonObjectFragments(t *testing.T) {
	for _, chunk := range []string{" ", "[]", `{"a":1} trailing`, `{"a":1}` + "\x00\x00"} {
		args, err := json.Marshal(chunk)
		require.NoError(t, err)
		events := vertexToolEvents(t, `{"functionCall":{"id":"a","name":"write","args":`+string(args)+`}}`)
		require.Empty(t, claudeTestEventsOfType(events, "content_block_start"))
		require.Equal(t, "error", events[len(events)-1].Get("type").String())
	}
}
func TestVertexToolStreamKeepsAuthoritativeObjectAndLateSignature(t *testing.T) {
	events := vertexToolEvents(t,
		`{"functionCall":{"id":"a","name":"check","args":"{\"path\":"}}`,
		`{"functionCall":{"id":"a","args":{"path":"complete"}}}`,
		`{"text":"after the call"}`,
		`{"functionCall":{"id":"a","args":"{\"path\":"},"thoughtSignature":"signed-a"}`,
	)
	starts := claudeTestEventsOfType(events, "content_block_start")
	require.Len(t, starts, 2)
	require.Equal(t, "signed-a", starts[0].Get("content_block.signature").String())
	require.Equal(t, "text", starts[1].Get("content_block.type").String())
	args := claudeTestDeltas(events, "input_json_delta")
	require.Len(t, args, 1)
	require.JSONEq(t, `{"path":"complete"}`, args[0].Get("partial_json").String())
}

func TestVertexToolStreamDistinctLargeIntegerArguments(t *testing.T) {
	const n = "9007199254740993"
	const next = "9007199254740992"
	for _, tc := range []struct {
		name, final string
		want        []string
	}{
		{"reordered equal snapshot", n, []string{n}},
		{"adjacent independent call", next, []string{n, next}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := vertexToolEvents(t,
				`{"functionCall":{"name":"lookup","args":"{\"z\":1.00,\"id\":`+n+`}"}}`,
				`{"functionCall":{"name":"lookup","args":{"id":`+tc.final+`,"z":1}}}`,
			)
			var ids []string
			for _, d := range claudeTestDeltas(events, "input_json_delta") {
				ids = append(ids, gjson.Get(d.Get("partial_json").String(), "id").Raw)
			}
			require.Equal(t, tc.want, ids)
		})
	}
}

func TestVertexToolStreamRejectsTrailingJSON(t *testing.T) {
	for _, frame := range []string{
		`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"unexpected","args":{}}}]}}]} {}`,
		`{"response":{"candidates":[]}} garbage`,
	} {
		svc, _, c, rec := newGeminiVertexMessagesTestForward(t, geminiTestSSE(frame, "[DONE]"))
		_, err := svc.Forward(t.Context(), c, geminiVertexAPIKeyTestAccount(""), []byte(vertexStreamTestRequest))
		require.Error(t, err)
		require.Empty(t, rec.Body.String())
	}
}
