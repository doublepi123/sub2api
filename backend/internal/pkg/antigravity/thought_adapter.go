package antigravity

import (
	"bytes"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

func (p *StreamingProcessor) dispatchPart(part *GeminiPart) []byte {
	var result bytes.Buffer
	signature := part.ThoughtSignature

	if part.FunctionCall != nil {
		_, _ = result.Write(p.processExtractedSegments(p.thoughtExtractor.flushBeforeNonText()))
		if p.trailingSignature != "" {
			_, _ = result.Write(p.endBlock())
			_, _ = result.Write(p.emitEmptyThinkingWithSignature(p.trailingSignature))
			p.trailingSignature = ""
		}
		_, _ = result.Write(p.processFunctionCall(part.FunctionCall, signature))
		return result.Bytes()
	}

	if part.Thought {
		_, _ = result.Write(p.processExtractedSegments(p.thoughtExtractor.flushBeforeNonText()))
		_, _ = result.Write(p.processThinking(part.Text, signature))
	} else if part.Text != "" || p.thoughtExtractor.inBareSpanWithoutSignature(signature) {
		_, _ = result.Write(p.processExtractedSegments(p.thoughtExtractor.feedText(part.Text, signature)))
	}

	if part.InlineData != nil && part.InlineData.Data != "" {
		_, _ = result.Write(p.processExtractedSegments(p.thoughtExtractor.flushBeforeNonText()))
		markdownImg := fmt.Sprintf("![image](data:%s;base64,%s)", part.InlineData.MimeType, part.InlineData.Data)
		_, _ = result.Write(p.processText(markdownImg, ""))
	}

	return result.Bytes()
}

func (p *StreamingProcessor) processExtractedSegments(segs []thoughtSegment) []byte {
	var out bytes.Buffer
	for _, seg := range segs {
		if seg.thought {
			_, _ = out.Write(p.processThinking(seg.text, seg.signature))
			continue
		}
		sig := seg.signature
		if p.dropTextSignatures {
			sig = ""
		}
		_, _ = out.Write(p.processText(seg.text, sig))
	}
	return out.Bytes()
}

func (p *NonStreamingProcessor) applyExtractedSegments(segs []thoughtSegment) {
	for _, seg := range segs {
		if seg.thought {
			p.appendThinkingPart(seg.text, seg.signature)
			continue
		}
		sig := seg.signature
		if p.dropTextSignatures {
			sig = ""
		}
		p.appendTextPart(seg.text, sig)
	}
}

func (p *NonStreamingProcessor) appendThinkingPart(text, signature string) {
	p.flushText()
	if p.trailingSignature != "" {
		p.flushThinking()
		p.contentBlocks = append(p.contentBlocks, ClaudeContentItem{
			Type:      "thinking",
			Thinking:  "",
			Signature: p.trailingSignature,
		})
		p.trailingSignature = ""
	}
	p.thinkingBuilder += text
	if signature != "" {
		p.thinkingSignature = signature
	}
}

func (p *NonStreamingProcessor) appendTextPart(text, signature string) {
	if text == "" {
		if signature != "" {
			p.trailingSignature = signature
		}
		return
	}
	p.flushThinking()
	if p.trailingSignature != "" {
		p.flushText()
		p.contentBlocks = append(p.contentBlocks, ClaudeContentItem{
			Type:      "thinking",
			Thinking:  "",
			Signature: p.trailingSignature,
		})
		p.trailingSignature = ""
	}
	if signature != "" {
		p.contentBlocks = append(p.contentBlocks, ClaudeContentItem{Type: "text", Text: text})
		p.contentBlocks = append(p.contentBlocks, ClaudeContentItem{Type: "thinking", Thinking: "", Signature: signature})
		return
	}
	p.textBuilder += text
}

func sanitizeModelHistoryParts(parts []GeminiPart, allowDummyThought bool) ([]GeminiPart, bool) {
	var out []GeminiPart
	stripped := false
	for _, part := range parts {
		if !isPlainTextPart(part) {
			out = append(out, part)
			continue
		}
		var ext leakedThoughtExtractor
		segs := append(ext.feedText(part.Text, part.ThoughtSignature), ext.flushBeforeNonText()...)
		hasThought := false
		for _, seg := range segs {
			if seg.thought {
				hasThought = true
				break
			}
		}
		if !hasThought {
			out = append(out, part)
			continue
		}
		for _, seg := range segs {
			if seg.thought {
				if !allowDummyThought {
					stripped = true
					continue
				}
				if strings.TrimSpace(seg.text) == "" {
					continue
				}
				out = append(out, GeminiPart{
					Text:             seg.text,
					Thought:          true,
					ThoughtSignature: DummyThoughtSignature,
				})
				continue
			}
			if strings.TrimSpace(seg.text) != "" {
				out = append(out, GeminiPart{Text: seg.text, ThoughtSignature: seg.signature})
			}
		}
	}
	if len(out) == 0 && len(parts) > 0 {
		out = append(out, GeminiPart{Text: " "})
	}
	return out, stripped
}

func isSentencePunct(b byte) bool { return b == '.' || b == '!' || b == '?' }

func isASCIISentenceTailByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == ')' || b == '"' || b == '\'' || b == '`'
}

func findGluedVisibleSplit(s string) int {
	for i := 1; i < len(s)-1; i++ {
		if isSentencePunct(s[i]) && isASCIISentenceTailByte(s[i-1]) && (s[i] != '.' || i < 2 || s[i-1] != '.') && startsVisibleAnswerAfterPunct(s[i+1:]) {
			return i + 1
		}
	}
	return -1
}

func startsVisibleAnswerAfterPunct(s string) bool {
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
