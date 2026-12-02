package kiro

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
)

const (
	toolNameMaxLen        = 63
	toolDescriptionMaxLen = 10000
	placeholderToolDesc   = "Tool used in conversation history"
)

func shortenToolName(name string) string {
	sum := sha256.Sum256([]byte(name))
	suffix := hex.EncodeToString(sum[:])[:8]
	prefixMax := toolNameMaxLen - 1 - 8
	prefix := name
	n := 0
	for i := range name {
		if n == prefixMax {
			prefix = name[:i]
			break
		}
		n++
	}
	return prefix + "_" + suffix
}

func mapToolName(name string, nameMap map[string]string) string {
	if name == "" || len(name) <= toolNameMaxLen {
		return name
	}
	if nameMap == nil {
		return shortenToolName(name)
	}
	short := shortenToolName(name)
	nameMap[short] = name
	return short
}

func applyToolNameMap(turns []turn, nameMap map[string]string) {
	if nameMap == nil {
		return
	}
	for i := range turns {
		for _, use := range turns[i].ToolUses {
			name, _ := use["name"].(string)
			if name == "" {
				continue
			}
			use["name"] = mapToolName(name, nameMap)
		}
	}
}

func restoreToolName(name string, nameMap map[string]string) string {
	if original, ok := nameMap[name]; ok && original != "" {
		return original
	}
	return name
}

func truncateRunesStrict(s string, max int) string {
	if max <= 0 || s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	n := 0
	for i := range s {
		if n == max {
			return s[:i]
		}
		n++
	}
	return s
}

func convertImage(source *apicompat.AnthropicImageSource) map[string]any {
	if source == nil || strings.TrimSpace(source.Data) == "" {
		return nil
	}
	format := imageFormat(source.MediaType)
	if format == "" {
		return nil
	}
	return map[string]any{
		"format": format,
		"source": map[string]any{"bytes": source.Data},
	}
}

func imageFormat(mediaType string) string {
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "image/jpeg", "image/jpg":
		return "jpeg"
	case "image/png":
		return "png"
	case "image/gif":
		return "gif"
	case "image/webp":
		return "webp"
	default:
		return ""
	}
}

func mapToolUseID(id string) string {
	if len(id) > 0 && len(id) <= 64 {
		valid := true
		for _, b := range []byte(id) {
			asciiLetter := b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
			digit := b >= '0' && b <= '9'
			if !asciiLetter && !digit && b != '_' && b != '-' {
				valid = false
				break
			}
		}
		if valid {
			return id
		}
	}
	sum := sha256.Sum256([]byte(id))
	return "toolu_" + hex.EncodeToString(sum[:])[:58]
}

func pairToolTurns(turns []turn) []turn {
	paired := make([]turn, 0, len(turns)+2)
	for i, item := range turns {
		if item.Role == "user" {
			uses := map[string]bool{}
			if len(paired) > 0 && paired[len(paired)-1].Role == "assistant" {
				for _, use := range paired[len(paired)-1].ToolUses {
					id, _ := use["toolUseId"].(string)
					uses[id] = true
				}
			}
			seen := map[string]bool{}
			filtered := item.ToolResults[:0]
			for _, result := range item.ToolResults {
				id, _ := result["toolUseId"].(string)
				if uses[id] && !seen[id] {
					filtered = append(filtered, result)
					seen[id] = true
				}
			}
			item.ToolResults = filtered
			var missing []string
			for id := range uses {
				if !seen[id] {
					missing = append(missing, id)
				}
			}
			sort.Strings(missing)
			item.ToolResults = append(makePlaceholderToolResults(missing), item.ToolResults...)
		} else if i > 0 && turns[i-1].Role == "assistant" && len(turns[i-1].ToolUses) > 0 && item.Role != "user" {
			paired = append(paired, turn{Role: "user", Text: placeholder, ToolResults: placeholderResults(turns[i-1].ToolUses)})
		}
		paired = append(paired, item)
	}
	if len(turns) > 0 {
		last := turns[len(turns)-1]
		if last.Role == "assistant" && len(last.ToolUses) > 0 {
			paired = append(paired, turn{Role: "user", Text: placeholder, ToolResults: placeholderResults(last.ToolUses)})
		}
	}
	return paired
}

func placeholderResults(uses []map[string]any) []map[string]any {
	ids := make([]string, 0, len(uses))
	seen := map[string]bool{}
	for _, use := range uses {
		id, _ := use["toolUseId"].(string)
		if !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	sort.Strings(ids)
	return makePlaceholderToolResults(ids)
}

func mapAndValidateToolReferences(turns []turn, currentIndex int, tools []any, nameMap map[string]string) error {
	available := map[string]bool{}
	for _, raw := range tools {
		outer, _ := raw.(map[string]any)
		spec, _ := outer["toolSpecification"].(map[string]any)
		name, _ := spec["name"].(string)
		available[name] = true
	}
	for i := range turns {
		for _, result := range turns[i].ToolResults {
			content, _ := result["content"].([]map[string]any)
			for _, block := range content {
				if block["type"] != "tool_reference" {
					continue
				}
				name, _ := block["tool_name"].(string)
				if strings.TrimSpace(name) == "" {
					if i == currentIndex {
						return fmt.Errorf("tool_reference requires a non-empty tool_name")
					}
					continue
				}
				mapped := mapToolName(name, nameMap)
				if i == currentIndex && !available[mapped] {
					return fmt.Errorf("tool_reference references %q without a tool schema in the current request", name)
				}
				block["tool_name"] = mapped
			}
		}
	}
	return nil
}

func convertToolResultContent(raw json.RawMessage) ([]map[string]any, []map[string]any, error) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return []map[string]any{{"text": nonEmpty(text)}}, nil, nil
	}
	var blocks []map[string]any
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return []map[string]any{{"text": nonEmpty(extractText(raw))}}, nil, nil
	}
	var content []map[string]any
	var images []map[string]any
	for _, block := range blocks {
		switch block["type"] {
		case "text":
			if value, ok := block["text"].(string); ok {
				content = append(content, map[string]any{"text": value})
			}
		case "image":
			encoded, err := json.Marshal(block["source"])
			if err != nil {
				continue
			}
			var source apicompat.AnthropicImageSource
			if json.Unmarshal(encoded, &source) == nil {
				if image := convertImage(&source); image != nil {
					images = append(images, image)
				}
			}
		case "tool_reference":
			content = append(content, block)
		}
	}
	if len(content) == 0 {
		content = []map[string]any{{"text": placeholder}}
	}
	return content, images, nil
}

func makePlaceholderToolResults(ids []string) []map[string]any {
	results := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		results = append(results, map[string]any{
			"content":   []map[string]string{{"text": placeholder}},
			"status":    "success",
			"toolUseId": id,
		})
	}
	return results
}

func collectHistoryToolNames(turns []turn) []string {
	seen := map[string]struct{}{}
	var names []string
	for _, item := range turns {
		for _, use := range item.ToolUses {
			name, _ := use["name"].(string)
			name = strings.TrimSpace(name)
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			names = append(names, name)
		}
	}
	return names
}

func ensurePlaceholderTools(tools []any, historyNames []string) []any {
	defined := map[string]struct{}{}
	for _, raw := range tools {
		spec, _ := raw.(map[string]any)["toolSpecification"].(map[string]any)
		if spec == nil {
			continue
		}
		name, _ := spec["name"].(string)
		if name = strings.TrimSpace(name); name != "" {
			defined[strings.ToLower(name)] = struct{}{}
		}
	}
	for _, name := range historyNames {
		if _, ok := defined[strings.ToLower(name)]; ok {
			continue
		}
		defined[strings.ToLower(name)] = struct{}{}
		tools = append(tools, map[string]any{"toolSpecification": map[string]any{
			"name":        name,
			"description": placeholderToolDesc,
			"inputSchema": map[string]any{"json": map[string]any{
				"$schema":              "http://json-schema.org/draft-07/schema#",
				"type":                 "object",
				"properties":           map[string]any{},
				"required":             []any{},
				"additionalProperties": true,
			}},
		}})
	}
	return tools
}
