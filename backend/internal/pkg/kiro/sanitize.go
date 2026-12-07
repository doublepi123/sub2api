package kiro

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	kiroRawThoughtTag = "<|thought|>"
)

func sanitizeAssistantHistoryText(s string) (string, bool) {
	cleaned, dropped := stripTaggedReasoningSpans(s)
	if after, ok := trimAssistantThoughtHeader(cleaned); ok {
		dropped = true
		if splitIdx := findAssistantVisibleSplit(after); splitIdx >= 0 {
			return strings.TrimSpace(after[splitIdx:]), true
		}
		return "", true
	}
	if dropped {
		return strings.TrimSpace(cleaned), true
	}
	return s, false
}

func stripTaggedReasoningSpans(s string) (string, bool) {
	dropped := false
	cur := s
	for {
		changed := false
		if next, ok := stripDelimitedSpan(cur, kiroRawThoughtTag, kiroRawThoughtTag, true); ok {
			cur, dropped, changed = next, true, true
		}
		if next, ok := stripDelimitedSpanCI(cur, "<thinking>", "</thinking>"); ok {
			cur, dropped, changed = next, true, true
		}
		if next, ok := stripDelimitedSpanCI(cur, "<thought>", "</thought>"); ok {
			cur, dropped, changed = next, true, true
		}
		if !changed {
			break
		}
	}
	return cur, dropped
}

func stripDelimitedSpan(s, openTag, closeTag string, stripToEndIfUnclosed bool) (string, bool) {
	idx := strings.Index(s, openTag)
	if idx < 0 {
		return s, false
	}
	rest := s[idx+len(openTag):]
	endIdx := strings.Index(rest, closeTag)
	if endIdx < 0 {
		if !stripToEndIfUnclosed {
			return s, false
		}
		return s[:idx], true
	}
	return s[:idx] + rest[endIdx+len(closeTag):], true
}

func stripDelimitedSpanCI(s, openTag, closeTag string) (string, bool) {
	lower := strings.ToLower(s)
	idx := strings.Index(lower, openTag)
	if idx < 0 {
		return s, false
	}
	restLower := lower[idx+len(openTag):]
	endIdx := strings.Index(restLower, closeTag)
	if endIdx < 0 {
		return s[:idx], true
	}
	return s[:idx] + s[idx+len(openTag)+endIdx+len(closeTag):], true
}

func trimAssistantThoughtHeader(s string) (string, bool) {
	trimmed := strings.TrimLeft(s, " \t")
	if after, ok := strings.CutPrefix(trimmed, "thought\r\n"); ok {
		return after, true
	}
	return strings.CutPrefix(trimmed, "thought\n")
}

func findAssistantVisibleSplit(s string) int {
	if endIdx := strings.Index(s, "</thought>"); endIdx >= 0 {
		return endIdx + len("</thought>")
	}
	for i := 1; i < len(s)-1; i++ {
		b := s[i]
		if (b == '.' || b == '!' || b == '?') && isKiroSentenceTailByte(s[i-1]) && !(b == '.' && i >= 2 && s[i-1] == '.') && startsVisibleReplyTail(s[i+1:]) {
			return i + 1
		}
	}
	return -1
}

func isKiroSentenceTailByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == ')' || b == '"' || b == '\'' || b == '`'
}

func startsVisibleReplyTail(s string) bool {
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "Ask: ") || strings.HasPrefix(s, "ULTRAWORK MODE ENABLED!") {
		return true
	}
	r, _ := utf8.DecodeRuneInString(s)
	if unicode.Is(unicode.Han, r) || r == '【' || r == '「' || r == '《' || r == '（' {
		return true
	}
	if s[0] == '`' {
		line, _, _ := strings.Cut(s, "\n")
		return strings.ContainsFunc(line, func(cr rune) bool { return unicode.Is(unicode.Han, cr) })
	}
	return false
}
