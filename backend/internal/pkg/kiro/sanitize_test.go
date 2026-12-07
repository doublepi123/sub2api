package kiro

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBuildRequestSanitizesLeakedCrossModelThoughtFromAssistantHistory(t *testing.T) {
	body := []byte(`{
      "model":"claude-opus-5-5",
      "thinking":{"type":"adaptive"},
      "output_config":{"effort":"high"},
      "tools":[{"name":"read","description":"read file","input_schema":{"type":"object","properties":{"path":{"type":"string"}}}}],
      "messages":[
        {"role":"user","content":"inspect lints"},
        {"role":"assistant","content":[
          {"type":"text","text":"thought\nAha! Let's read exceptions_test.go first."},
          {"type":"tool_use","id":"call_1","name":"read","input":{"path":"notes.md"}}
        ]},
        {"role":"user","content":[
          {"type":"tool_result","tool_use_id":"call_1","content":"doc mentioning <thinking>plan</thinking> and thought\nin tool output"}
        ]},
        {"role":"assistant","content":[
          {"type":"text","text":"thought\nEverything is verified in Chinese.Ask: release & deploy - wanted: ship v0.2.66."}
        ]},
        {"role":"user","content":"sync fork & release & deploy"}
      ]
    }`)

	built, err := BuildRequestResult(body, "claude-opus-5.5", "arn:test", "")
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.Unmarshal(built.Payload, &got))
	state := requireMap(t, got["conversationState"])
	history := requireSlice(t, state["history"])
	require.Len(t, history, 4)

	firstAssistant := requireMap(t, requireMap(t, history[1])["assistantResponseMessage"])
	require.Equal(t, " ", firstAssistant["content"])
	require.Len(t, firstAssistant["toolUses"], 1)

	toolTurn := requireMap(t, requireMap(t, history[2])["userInputMessage"])
	toolCtx := requireMap(t, toolTurn["userInputMessageContext"])
	toolResults := requireSlice(t, toolCtx["toolResults"])
	toolResultContent := requireSlice(t, requireMap(t, toolResults[0])["content"])
	require.Equal(t, "doc mentioning <thinking>plan</thinking> and thought\nin tool output", requireMap(t, toolResultContent[0])["text"])

	secondAssistant := requireMap(t, requireMap(t, history[3])["assistantResponseMessage"])
	require.Equal(t, "Ask: release & deploy - wanted: ship v0.2.66.", secondAssistant["content"])
	require.NotContains(t, secondAssistant["content"], "thought\n")
	require.NotContains(t, secondAssistant["content"], "Everything is verified")
}

func TestBuildRequestStripsInlineThoughtTagsAndKeepsOrdinaryThoughtWords(t *testing.T) {
	body := []byte(`{
      "model":"claude-opus-5-5",
      "messages":[
        {"role":"user","content":"first"},
        {"role":"assistant","content":"<|thought|>thought\nhidden plan<|thought|>thoughtful answer stays intact."},
        {"role":"user","content":"second"},
        {"role":"assistant","content":"<thinking>secret cot</thinking>visible conclusion"},
        {"role":"user","content":"third"}
      ]
    }`)

	built, err := BuildRequestResult(body, "claude-opus-5.5", "arn:test", "")
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.Unmarshal(built.Payload, &got))
	history := requireSlice(t, requireMap(t, got["conversationState"])["history"])
	require.Len(t, history, 4)

	a1 := requireMap(t, requireMap(t, history[1])["assistantResponseMessage"])
	require.Equal(t, "thoughtful answer stays intact.", a1["content"])

	a2 := requireMap(t, requireMap(t, history[3])["assistantResponseMessage"])
	require.Equal(t, "visible conclusion", a2["content"])
}
