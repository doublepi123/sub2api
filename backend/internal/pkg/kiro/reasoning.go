package kiro

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
)

const thinkingSignaturePlaceholder = "kiro-rs-thinking-signature"

type reasoningBlockCandidate struct {
	kind      string
	text      string
	signature string
	data      string
}

func modelUsesGPTReasoningEffort(modelID string) bool {
	switch strings.ToLower(strings.TrimSpace(modelID)) {
	case "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna":
		return true
	default:
		return false
	}
}

func modelUsesReasoningWireField(modelID string) bool {
	return modelUsesGPTReasoningEffort(modelID) || strings.EqualFold(strings.TrimSpace(modelID), "grok-4.7")
}

func modelSupportsNativeReasoning(modelID string) bool {
	if modelUsesReasoningWireField(modelID) {
		return true
	}
	m := strings.ToLower(strings.TrimSpace(modelID))
	switch m {
	case "claude-opus-4.6", "claude-opus-4.7", "claude-opus-4.8", "claude-sonnet-4.6":
		return true
	}
	return strings.Contains(m, "fable-5") ||
		strings.Contains(m, "mythos-5") ||
		strings.Contains(m, "sonnet-5") ||
		strings.Contains(m, "opus-5") ||
		strings.Contains(m, "haiku-5") ||
		strings.Contains(m, "claude-5")
}

func nativeReasoningRequested(req apicompat.AnthropicRequest, modelID string) bool {
	m := strings.ToLower(strings.TrimSpace(modelID))
	thinkingType := ""
	if req.Thinking != nil {
		thinkingType = strings.ToLower(strings.TrimSpace(req.Thinking.Type))
	}
	if thinkingType == "disabled" {
		return false
	}
	if m == "claude-opus-4.6" {
		return thinkingType == "adaptive"
	}
	thinkingEnabled := thinkingType == "enabled" || thinkingType == "adaptive"
	hasExplicitEffort := req.OutputConfig != nil && strings.TrimSpace(req.OutputConfig.Effort) != ""
	return thinkingEnabled || hasExplicitEffort
}

func effortFromBudgetTokens(tokens int) string {
	switch {
	case tokens <= 4000:
		return "low"
	case tokens <= 16000:
		return "medium"
	case tokens <= 64000:
		return "high"
	default:
		return "xhigh"
	}
}

func modelSupportsXHighEffort(modelID string) bool {
	m := strings.ToLower(strings.TrimSpace(modelID))
	if strings.Contains(m, "opus-4.7") ||
		strings.Contains(m, "opus-4.8") ||
		strings.Contains(m, "fable-5") ||
		strings.Contains(m, "mythos-5") ||
		strings.Contains(m, "claude-5") ||
		strings.Contains(m, "opus-5") ||
		strings.Contains(m, "sonnet-5") {
		return true
	}
	switch m {
	case "claude-opus-4.6", "claude-sonnet-4.6", "claude-opus-4.5", "claude-sonnet-4.5", "claude-haiku-4.5":
		return false
	default:
		return true
	}
}

func normalizeEffortForModel(modelID, raw string) string {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	switch trimmed {
	case "none", "low", "medium", "high", "xhigh", "max":
	default:
		trimmed = "high"
	}
	if trimmed == "none" && !modelUsesGPTReasoningEffort(modelID) {
		return "high"
	}
	if trimmed == "xhigh" && !modelSupportsXHighEffort(modelID) {
		return "high"
	}
	if trimmed == "max" && strings.EqualFold(strings.TrimSpace(modelID), "grok-4.7") {
		return "xhigh"
	}
	return trimmed
}

func requestedEffort(req apicompat.AnthropicRequest) string {
	if req.OutputConfig != nil && strings.TrimSpace(req.OutputConfig.Effort) != "" {
		return strings.ToLower(strings.TrimSpace(req.OutputConfig.Effort))
	}
	if req.Thinking != nil && strings.EqualFold(strings.TrimSpace(req.Thinking.Type), "enabled") && req.Thinking.BudgetTokens > 0 {
		return effortFromBudgetTokens(req.Thinking.BudgetTokens)
	}
	return "high"
}

func selectNativeReasoningEffort(req apicompat.AnthropicRequest, modelID string) string {
	return normalizeEffortForModel(modelID, requestedEffort(req))
}

func buildAdditionalModelRequestFields(req apicompat.AnthropicRequest, modelID string, efforts []string) map[string]any {
	if !nativeReasoningRequested(req, modelID) {
		return nil
	}
	if len(efforts) > 0 {
		effort := requestedEffort(req)
		if !slices.Contains(efforts, effort) {
			effort = "high"
			if !slices.Contains(efforts, effort) {
				effort = efforts[0]
			}
		}
		return map[string]any{"output_config": map[string]any{"effort": effort}}
	}
	if !modelSupportsNativeReasoning(modelID) {
		return nil
	}
	effort := selectNativeReasoningEffort(req, modelID)
	if modelUsesReasoningWireField(modelID) {
		return map[string]any{"reasoning": map[string]any{"effort": effort}}
	}
	return map[string]any{"output_config": map[string]any{"effort": effort}}
}

func modelKeepsPriorThinking(modelID string) bool {
	id := strings.ToLower(strings.TrimSpace(modelID))
	rest, ok := strings.CutPrefix(id, "claude-")
	if !ok {
		return false
	}
	family, version, _ := strings.Cut(rest, "-")
	if gen, err := strconv.Atoi(family); err == nil {
		return gen >= 5
	}
	parts := strings.FieldsFunc(version, func(r rune) bool { return r == '.' || r == '-' })
	if len(parts) == 0 {
		return false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return false
	}
	minor := 0
	if len(parts) > 1 {
		if v, err := strconv.Atoi(parts[1]); err == nil {
			minor = v
		}
	}
	switch family {
	case "opus":
		return major > 4 || (major == 4 && minor >= 5)
	case "sonnet":
		return major > 4 || (major == 4 && minor >= 6)
	case "haiku":
		return major >= 5
	default:
		return major >= 5
	}
}

func finishedAssistantTurns(messages []apicompat.AnthropicMessage) int {
	boundary := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if messageStartsFreshUserTurn(messages[i]) {
			boundary = i
			break
		}
	}
	if boundary <= 0 {
		return 0
	}
	count := 0
	for i := 0; i < boundary; i++ {
		if strings.EqualFold(strings.TrimSpace(messages[i].Role), "assistant") {
			count++
		}
	}
	return count
}

func messageStartsFreshUserTurn(msg apicompat.AnthropicMessage) bool {
	if !strings.EqualFold(strings.TrimSpace(msg.Role), "user") {
		return false
	}
	var plain string
	if json.Unmarshal(msg.Content, &plain) == nil {
		return strings.TrimSpace(plain) != ""
	}
	var blocks []apicompat.AnthropicContentBlock
	if json.Unmarshal(msg.Content, &blocks) != nil {
		return false
	}
	for _, b := range blocks {
		switch b.Type {
		case "tool_result":
			continue
		case "text":
			if strings.TrimSpace(b.Text) != "" {
				return true
			}
		default:
			return true
		}
	}
	return false
}

func selectHistoryReasoningContent(candidates []reasoningBlockCandidate, keepThinking bool) map[string]any {
	if !keepThinking || len(candidates) != 1 {
		return nil
	}
	c := candidates[0]
	switch c.kind {
	case "thinking":
		sigTrimmed := strings.TrimSpace(c.signature)
		if c.text == "" || sigTrimmed == "" || sigTrimmed == thinkingSignaturePlaceholder {
			return nil
		}
		return map[string]any{
			"reasoningText": map[string]any{
				"text":      c.text,
				"signature": c.signature,
			},
		}
	case "redacted_thinking":
		decoded, err := base64.StdEncoding.DecodeString(c.data)
		if err != nil || len(decoded) == 0 {
			return nil
		}
		return map[string]any{"redactedContent": c.data}
	default:
		return nil
	}
}
