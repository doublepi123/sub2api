package kiro

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
)

type turn struct {
	Role                string
	Text                string
	Images              []map[string]any
	ToolUses            []map[string]any
	ToolResults         []map[string]any
	ReasoningCandidates []reasoningBlockCandidate
	ReasoningContent    map[string]any
	DroppedReasoning    bool
	KeepThinking        bool
}

func convertTurns(messages []apicompat.AnthropicMessage, model string) ([]turn, error) {
	finishedTurns := 0
	if !modelKeepsPriorThinking(model) {
		finishedTurns = finishedAssistantTurns(messages)
	}
	assistantOrdinal := 0
	raw := make([]turn, 0, len(messages))
	for _, msg := range messages {
		role := strings.ToLower(strings.TrimSpace(msg.Role))
		if role == "system" {
			sysText := extractText(msg.Content)
			if strings.TrimSpace(sysText) == "" {
				continue
			}
			raw = append(raw, turn{
				Role: "user",
				Text: "<system-reminder>\n" + sysText + "\n</system-reminder>",
			})
			continue
		}
		if role != "assistant" {
			role = "user"
		}
		keepThinking := true
		if role == "assistant" {
			keepThinking = assistantOrdinal >= finishedTurns
			assistantOrdinal++
		}
		item := turn{Role: role, KeepThinking: keepThinking}
		var plain string
		if err := json.Unmarshal(msg.Content, &plain); err == nil {
			if role == "assistant" {
				var dropped bool
				plain, dropped = sanitizeAssistantHistoryText(plain)
				item.DroppedReasoning = item.DroppedReasoning || dropped
			}
			item.Text = plain
		} else {
			var blocks []apicompat.AnthropicContentBlock
			if err := json.Unmarshal(msg.Content, &blocks); err != nil {
				return nil, fmt.Errorf("decode %s message content: %w", role, err)
			}
			var texts []string
			for _, block := range blocks {
				switch block.Type {
				case "text":
					txt := block.Text
					if role == "assistant" {
						var dropped bool
						txt, dropped = sanitizeAssistantHistoryText(txt)
						item.DroppedReasoning = item.DroppedReasoning || dropped
					}
					if strings.TrimSpace(txt) != "" {
						texts = append(texts, txt)
					}
				case "thinking":
					item.DroppedReasoning = true
					item.ReasoningCandidates = append(item.ReasoningCandidates, reasoningBlockCandidate{
						kind:      "thinking",
						text:      block.Thinking,
						signature: block.Signature,
					})
				case "redacted_thinking":
					item.DroppedReasoning = true
					item.ReasoningCandidates = append(item.ReasoningCandidates, reasoningBlockCandidate{
						kind: "redacted_thinking",
						data: block.Data,
					})
				case "image":
					if img := convertImage(block.Source); img != nil {
						item.Images = append(item.Images, img)
					}
				case "tool_use":
					var input any = map[string]any{}
					if len(block.Input) > 0 {
						_ = json.Unmarshal(block.Input, &input)
					}
					item.ToolUses = append(item.ToolUses, map[string]any{"name": block.Name, "input": input, "toolUseId": mapToolUseID(block.ID)})
				case "tool_result":
					content, images, err := convertToolResultContent(block.Content)
					if err != nil {
						return nil, err
					}
					item.Images = append(item.Images, images...)
					item.ToolResults = append(item.ToolResults, map[string]any{
						"content":   content,
						"status":    map[bool]string{true: "error", false: "success"}[block.IsError],
						"toolUseId": mapToolUseID(block.ToolUseID),
					})
				}
			}
			sep := "\n"
			if role == "assistant" {
				sep = "\n\n"
			}
			item.Text = strings.Join(texts, sep)
		}
		raw = append(raw, item)
	}

	merged := make([]turn, 0, len(raw))
	for _, item := range raw {
		if len(merged) > 0 && merged[len(merged)-1].Role == item.Role {
			prev := &merged[len(merged)-1]
			if item.Role == "user" {
				if strings.TrimSpace(prev.Text) == "" {
					prev.Text = item.Text
				} else if strings.TrimSpace(item.Text) != "" {
					prev.Text = prev.Text + "\n" + item.Text
				}
				prev.Images = append(prev.Images, item.Images...)
				prev.ToolResults = append(prev.ToolResults, item.ToolResults...)
				continue
			}
			if len(prev.ToolUses) == 0 {
				if strings.TrimSpace(prev.Text) == "" {
					prev.Text = item.Text
				} else if strings.TrimSpace(item.Text) != "" {
					prev.Text = prev.Text + "\n\n" + item.Text
				}
				prev.ToolUses = append(prev.ToolUses, item.ToolUses...)
				prev.ReasoningCandidates = append(prev.ReasoningCandidates, item.ReasoningCandidates...)
				prev.DroppedReasoning = prev.DroppedReasoning || item.DroppedReasoning
				continue
			}
		}
		merged = append(merged, item)
	}
	for i := range merged {
		if merged[i].Role == "assistant" {
			merged[i].ReasoningContent = selectHistoryReasoningContent(merged[i].ReasoningCandidates, merged[i].KeepThinking)
		}
	}
	return merged, nil
}

func normalizeTurns(input []turn) []turn {
	merged := make([]turn, 0, len(input)+2)
	for _, item := range input {
		if len(merged) == 0 && item.Role != "user" {
			merged = append(merged, turn{Role: "user", Text: placeholder})
		}
		if len(merged) > 0 && merged[len(merged)-1].Role == item.Role {
			if item.Role == "user" {
				merged = append(merged, turn{Role: "assistant", Text: placeholder})
			} else {
				merged = append(merged, turn{Role: "user", Text: placeholder})
			}
		}
		if strings.TrimSpace(item.Text) == "" && len(item.ToolUses) == 0 && len(item.ToolResults) == 0 && len(item.Images) == 0 && !item.DroppedReasoning && item.ReasoningContent == nil {
			item.Text = placeholder
		}
		merged = append(merged, item)
	}
	return merged
}

func encodeHistoryTurn(item turn, model string) any {
	if item.Role == "assistant" {
		msg := map[string]any{"content": assistantContent(item)}
		if len(item.ToolUses) > 0 {
			msg["toolUses"] = item.ToolUses
		}
		if item.ReasoningContent != nil {
			msg["reasoningContent"] = item.ReasoningContent
		}
		return map[string]any{"assistantResponseMessage": msg}
	}
	msg := map[string]any{"content": nonEmpty(item.Text), "modelId": model, "origin": "AI_EDITOR"}
	if len(item.Images) > 0 {
		msg["images"] = item.Images
	}
	if len(item.ToolResults) > 0 {
		msg["userInputMessageContext"] = map[string]any{"toolResults": item.ToolResults}
	}
	return map[string]any{"userInputMessage": msg}
}

func assistantContent(item turn) string {
	if (len(item.ToolUses) > 0 || item.DroppedReasoning || item.ReasoningContent != nil) && strings.TrimSpace(item.Text) == "" {
		return " "
	}
	return nonEmpty(item.Text)
}
