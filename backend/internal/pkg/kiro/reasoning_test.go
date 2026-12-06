package kiro

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBuildRequestNativeReasoningControlsAndLegacyFallback(t *testing.T) {
	cases := []struct {
		name           string
		model          string
		body           string
		wantFields     map[string]any
		wantPrefixPart string
	}{
		{
			name:       "opus 5.5 adaptive high uses output_config without prompt tags",
			model:      "claude-opus-5.5",
			body:       `{"model":"claude-opus-5-5","thinking":{"type":"adaptive"},"output_config":{"effort":"high"},"messages":[{"role":"user","content":"hi"}]}`,
			wantFields: map[string]any{"output_config": map[string]any{"effort": "high"}},
		},
		{
			name:       "opus 5.5 enabled budget derives medium effort",
			model:      "claude-opus-5.5",
			body:       `{"model":"claude-opus-5-5","thinking":{"type":"enabled","budget_tokens":12000},"messages":[{"role":"user","content":"hi"}]}`,
			wantFields: map[string]any{"output_config": map[string]any{"effort": "medium"}},
		},
		{
			name:       "sonnet 4.6 xhigh downgrades to high",
			model:      "claude-sonnet-4.6",
			body:       `{"model":"claude-sonnet-4-6","thinking":{"type":"adaptive"},"output_config":{"effort":"xhigh"},"messages":[{"role":"user","content":"hi"}]}`,
			wantFields: map[string]any{"output_config": map[string]any{"effort": "high"}},
		},
		{
			name:           "opus 4.6 enabled keeps legacy prompt prefix without wire fields",
			model:          "claude-opus-4.6",
			body:           `{"model":"claude-opus-4-6","thinking":{"type":"enabled","budget_tokens":8000},"messages":[{"role":"user","content":"hi"}]}`,
			wantPrefixPart: "<thinking_mode>adaptive</thinking_mode><thinking_effort>medium</thinking_effort>",
		},
		{
			name:       "gpt 5.6 uses reasoning wire field",
			model:      "gpt-5.6-luna",
			body:       `{"model":"gpt-5.6-luna","output_config":{"effort":"max"},"messages":[{"role":"user","content":"hi"}]}`,
			wantFields: map[string]any{"reasoning": map[string]any{"effort": "max"}},
		},
		{
			name:       "grok 4.7 clamps max to xhigh on reasoning wire field",
			model:      "grok-4.7",
			body:       `{"model":"grok-4.7","output_config":{"effort":"max"},"messages":[{"role":"user","content":"hi"}]}`,
			wantFields: map[string]any{"reasoning": map[string]any{"effort": "xhigh"}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			built, err := BuildRequestResult([]byte(tc.body), tc.model, "arn:test", "")
			require.NoError(t, err)
			require.True(t, built.Thinking)

			var got map[string]any
			require.NoError(t, json.Unmarshal(built.Payload, &got))
			raw := string(built.Payload)

			if tc.wantFields != nil {
				require.Equal(t, tc.wantFields, got["additionalModelRequestFields"])
				require.NotContains(t, raw, "thinking_mode")
			} else {
				require.NotContains(t, got, "additionalModelRequestFields")
				history := requireSlice(t, requireMap(t, got["conversationState"])["history"])
				firstUser := requireMap(t, requireMap(t, history[0])["userInputMessage"])
				require.Contains(t, firstUser["content"], tc.wantPrefixPart)
			}
		})
	}
}

func TestBuildRequestHistoryReasoningContentNeverLeaksThinkingTags(t *testing.T) {
	t.Run("signed reasoning is preserved verbatim in reasoningContent and excluded from content", func(t *testing.T) {
		body := []byte(`{
			"model":"claude-opus-5-5",
			"thinking":{"type":"adaptive"},
			"output_config":{"effort":"high"},
			"messages":[
				{"role":"user","content":"inspect repo"},
				{"role":"assistant","content":[
					{"type":"thinking","thinking":"  private plan\n","signature":" sig_exact \n"},
					{"type":"text","text":"calling read"},
					{"type":"tool_use","id":"toolu_1","name":"read_file","input":{"path":"a.go"}}
				]},
				{"role":"user","content":[
					{"type":"tool_result","tool_use_id":"toolu_1","content":"package main"}
				]},
				{"role":"user","content":"<system-reminder>git clean</system-reminder>"}
			],
			"tools":[{"name":"read_file","input_schema":{"type":"object"}}]
		}`)

		built, err := BuildRequestResult(body, "claude-opus-5.5", "arn:test", "")
		require.NoError(t, err)
		raw := string(built.Payload)
		require.NotContains(t, raw, "thinking>")
		require.NotContains(t, raw, "thinking_mode")

		var got map[string]any
		require.NoError(t, json.Unmarshal(built.Payload, &got))
		state := requireMap(t, got["conversationState"])
		history := requireSlice(t, state["history"])
		require.Len(t, history, 2, "trailing reminder user message must merge with tool_result instead of inserting fake assistant")

		assistant := requireMap(t, requireMap(t, history[1])["assistantResponseMessage"])
		require.Equal(t, "calling read", assistant["content"])
		require.Equal(t, map[string]any{
			"reasoningText": map[string]any{
				"text":      "  private plan\n",
				"signature": " sig_exact \n",
			},
		}, assistant["reasoningContent"])

		current := requireMap(t, requireMap(t, state["currentMessage"])["userInputMessage"])
		require.Contains(t, current["content"], "<system-reminder>git clean</system-reminder>")
		ctx := requireMap(t, current["userInputMessageContext"])
		require.Len(t, ctx["toolResults"], 1)
	})

	t.Run("redacted thinking roundtrips and placeholder or interleaved blocks are dropped safely", func(t *testing.T) {
		body := []byte(`{
			"model":"claude-opus-5-5",
			"thinking":{"type":"adaptive"},
			"messages":[
				{"role":"user","content":"u1"},
				{"role":"assistant","content":[{"type":"redacted_thinking","data":"c2VjcmV0"}]},
				{"role":"user","content":"u2"},
				{"role":"assistant","content":[{"type":"thinking","thinking":"tag_plan","signature":"kiro-rs-thinking-signature"}]},
				{"role":"user","content":"u3"},
				{"role":"assistant","content":[
					{"type":"thinking","thinking":"t1","signature":"sig1"},
					{"type":"text","text":"part1"},
					{"type":"thinking","thinking":"t2"},
					{"type":"text","text":"part2"}
				]},
				{"role":"user","content":"u4"}
			]
		}`)

		built, err := BuildRequestResult(body, "claude-opus-5.5", "arn:test", "")
		require.NoError(t, err)
		require.NotContains(t, string(built.Payload), "thinking>")

		var got map[string]any
		require.NoError(t, json.Unmarshal(built.Payload, &got))
		history := requireSlice(t, requireMap(t, got["conversationState"])["history"])

		a1 := requireMap(t, requireMap(t, history[1])["assistantResponseMessage"])
		require.Equal(t, " ", a1["content"])
		require.Equal(t, map[string]any{"redactedContent": "c2VjcmV0"}, a1["reasoningContent"])

		a2 := requireMap(t, requireMap(t, history[3])["assistantResponseMessage"])
		require.Equal(t, " ", a2["content"])
		require.NotContains(t, a2, "reasoningContent")

		a3 := requireMap(t, requireMap(t, history[5])["assistantResponseMessage"])
		require.Equal(t, "part1\n\npart2", a3["content"])
		require.NotContains(t, a3, "reasoningContent")
	})

	t.Run("legacy sonnet 4.5 drops finished turn reasoning but keeps active tool loop reasoning", func(t *testing.T) {
		body := []byte(`{
			"model":"claude-sonnet-4-5",
			"messages":[
				{"role":"user","content":"turn1"},
				{"role":"assistant","content":[
					{"type":"thinking","thinking":"old_plan","signature":"sig_old"},
					{"type":"text","text":"done1"}
				]},
				{"role":"user","content":"turn2"},
				{"role":"assistant","content":[
					{"type":"thinking","thinking":"active_plan","signature":"sig_active"},
					{"type":"tool_use","id":"call_1","name":"lookup","input":{}}
				]},
				{"role":"system","content":"tool env note"},
				{"role":"user","content":[
					{"type":"tool_result","tool_use_id":"call_1","content":"ok"}
				]}
			],
			"tools":[{"name":"lookup","input_schema":{"type":"object"}}]
		}`)

		built, err := BuildRequestResult(body, "claude-sonnet-4.5", "arn:test", "")
		require.NoError(t, err)
		var got map[string]any
		require.NoError(t, json.Unmarshal(built.Payload, &got))
		state := requireMap(t, got["conversationState"])
		history := requireSlice(t, state["history"])

		oldAssistant := requireMap(t, requireMap(t, history[1])["assistantResponseMessage"])
		require.Equal(t, "done1", oldAssistant["content"])
		require.NotContains(t, oldAssistant, "reasoningContent")

		activeAssistant := requireMap(t, requireMap(t, history[3])["assistantResponseMessage"])
		require.Equal(t, " ", activeAssistant["content"])
		require.Equal(t, map[string]any{
			"reasoningText": map[string]any{"text": "active_plan", "signature": "sig_active"},
		}, activeAssistant["reasoningContent"])

		current := requireMap(t, requireMap(t, state["currentMessage"])["userInputMessage"])
		require.Contains(t, current["content"], "<system-reminder>\ntool env note\n</system-reminder>")
	})
}
