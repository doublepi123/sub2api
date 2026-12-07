package antigravity

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func collectStreamBlocks(t *testing.T, model string, lines []string) []ClaudeContentItem {
	t.Helper()
	p := NewStreamingProcessor(model)
	var raw strings.Builder
	for _, ln := range lines {
		_, _ = raw.Write(p.ProcessLine(ln))
	}
	fin, _ := p.Finish()
	_, _ = raw.Write(fin)

	var blocks []ClaudeContentItem
	var cur *ClaudeContentItem
	for _, line := range strings.Split(raw.String(), "\n") {
		payload, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var ev struct {
			Type         string            `json:"type"`
			ContentBlock ClaudeContentItem `json:"content_block"`
			Delta        struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				Signature   string `json:"signature"`
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
		}
		require.NoError(t, json.Unmarshal([]byte(payload), &ev))
		switch ev.Type {
		case "content_block_start":
			item := ev.ContentBlock
			blocks = append(blocks, item)
			cur = &blocks[len(blocks)-1]
		case "content_block_delta":
			if cur == nil {
				continue
			}
			switch ev.Delta.Type {
			case "text_delta":
				cur.Text += ev.Delta.Text
			case "thinking_delta":
				cur.Thinking += ev.Delta.Thinking
			case "signature_delta":
				cur.Signature += ev.Delta.Signature
			case "input_json_delta":
				if ev.Delta.PartialJSON != "" {
					var m map[string]any
					require.NoError(t, json.Unmarshal([]byte(ev.Delta.PartialJSON), &m))
					cur.Input = m
				}
			}
		case "content_block_stop":
			cur = nil
		}
	}
	return blocks
}

func TestLeakedThoughtIsolationAcrossStreamingAndNonStreaming(t *testing.T) {
	for _, tc := range []struct {
		name       string
		chunks     []string
		wantBlocks []ClaudeContentItem
	}{
		{
			name: "split thought header across chunks before tool call",
			chunks: []string{
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"thought"}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"\nLet's inspect the CI run first."}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"call_1","name":"eval","args":{"cmd":"ls"}},"thoughtSignature":"SIG_TOOL"}]},"finishReason":"STOP"}]}`,
			},
			wantBlocks: []ClaudeContentItem{
				{Type: "thinking", Thinking: "Let's inspect the CI run first."},
				{Type: "tool_use", ID: "call_1", Name: "eval", Signature: "SIG_TOOL", Input: map[string]any{"cmd": "ls"}},
			},
		},
		{
			name: "bare thought header glued to Chinese answer across chunk boundary",
			chunks: []string{
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"thought"}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"\nLet's summarize concisely with zero tools."}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"当前 v0.2.65 已完成滚动升级。"}]},"finishReason":"STOP"}]}`,
			},
			wantBlocks: []ClaudeContentItem{
				{Type: "thinking", Thinking: "Let's summarize concisely with zero tools."},
				{Type: "text", Text: "当前 v0.2.65 已完成滚动升级。"},
			},
		},
		{
			name: "bare thought header glued inline to handoff block",
			chunks: []string{
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"thought\nEverything is verified in Chinese.Ask: release & deploy - wanted: ship v0.2.66."}]},"finishReason":"STOP"}]}`,
			},
			wantBlocks: []ClaudeContentItem{
				{Type: "thinking", Thinking: "Everything is verified in Chinese."},
				{Type: "text", Text: "Ask: release & deploy - wanted: ship v0.2.66."},
			},
		},
		{
			name: "explicit raw thought control delimiters split across chunks",
			chunks: []string{
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"<|tho"}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"ught|>thought\nPlan step 1.<|th"}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"ought|>Final answer ready."}]},"finishReason":"STOP"}]}`,
			},
			wantBlocks: []ClaudeContentItem{
				{Type: "thinking", Thinking: "Plan step 1."},
				{Type: "text", Text: "Final answer ready."},
			},
		},
		{
			name: "ordinary English word starting with thought stays plain text",
			chunks: []string{
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"thought"}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"ful analysis confirms everything is healthy."}]},"finishReason":"STOP"}]}`,
			},
			wantBlocks: []ClaudeContentItem{
				{Type: "text", Text: "thoughtful analysis confirms everything is healthy."},
			},
		},
		{
			name: "single word thought without newline at EOF stays plain text",
			chunks: []string{
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"thought"}]},"finishReason":"STOP"}]}`,
			},
			wantBlocks: []ClaudeContentItem{
				{Type: "text", Text: "thought"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := make([]string, len(tc.chunks))
			var mergedParts []GeminiPart
			for i, c := range tc.chunks {
				lines[i] = "data: " + c
				var gr GeminiResponse
				require.NoError(t, json.Unmarshal([]byte(c), &gr))
				if len(gr.Candidates) > 0 && gr.Candidates[0].Content != nil {
					mergedParts = append(mergedParts, gr.Candidates[0].Content.Parts...)
				}
			}
			gotStream := collectStreamBlocks(t, "gemini-4-carbon", lines)
			require.Equal(t, tc.wantBlocks, gotStream)

			nonStreamIn, err := json.Marshal(GeminiResponse{
				ResponseID: "resp_1",
				Candidates: []GeminiCandidate{{
					Content:      &GeminiContent{Role: "model", Parts: mergedParts},
					FinishReason: "STOP",
				}},
			})
			require.NoError(t, err)
			outBytes, _, err := TransformGeminiToClaude(nonStreamIn, "gemini-4-carbon")
			require.NoError(t, err)
			var claudeResp ClaudeResponse
			require.NoError(t, json.Unmarshal(outBytes, &claudeResp))
			require.Equal(t, tc.wantBlocks, claudeResp.Content)
		})
	}
}

func TestTransformClaudeToGeminiSanitizesLeakedAssistantThoughtHistory(t *testing.T) {
	req := &ClaudeRequest{
		Model:     "gemini-4-carbon",
		MaxTokens: 256,
		Thinking:  &ThinkingConfig{Type: "enabled", BudgetTokens: 4096},
		Messages: []ClaudeMessage{
			{Role: "user", Content: json.RawMessage(`"check status"`)},
			{
				Role: "assistant",
				Content: json.RawMessage(`[
					{"type":"text","text":"thought\nLet's check status in Chinese.状态全部正常。"}
				]`),
			},
			{Role: "user", Content: json.RawMessage(`"next"`)},
		},
	}
	wire, err := TransformClaudeToGeminiWithOptions(req, "proj", "gemini-4-carbon", DefaultTransformOptions())
	require.NoError(t, err)

	var v1 struct {
		Request GeminiRequest `json:"request"`
	}
	require.NoError(t, json.Unmarshal(wire, &v1))
	require.Len(t, v1.Request.Contents, 3)
	modelParts := v1.Request.Contents[1].Parts
	require.Len(t, modelParts, 2)
	require.True(t, modelParts[0].Thought)
	require.Equal(t, "Let's check status in Chinese.", modelParts[0].Text)
	require.Equal(t, DummyThoughtSignature, modelParts[0].ThoughtSignature)
	require.False(t, modelParts[1].Thought)
	require.Equal(t, "状态全部正常。", modelParts[1].Text)
}
