package antigravity

import (
	"strings"
)

type leakedThoughtState uint8

const (
	thoughtStateDetect leakedThoughtState = iota
	thoughtStateTagged
	thoughtStateBare
	thoughtStatePassthrough
)

const (
	rawThoughtTag      = "<|thought|>"
	closeThoughtXMLTag = "</thought>"
)

type thoughtSegment struct {
	thought   bool
	text      string
	signature string
}

type leakedThoughtExtractor struct {
	state                  leakedThoughtState
	prefixBuf              string
	prefixSig              string
	tagTailBuf             string
	stripTaggedHeader      bool
	emittedThoughtInSpan   bool
	prevEndedSentencePunct bool
}

func (e *leakedThoughtExtractor) feedText(text, signature string) []thoughtSegment {
	switch e.state {
	case thoughtStateDetect:
		return e.feedDetect(text, signature)
	case thoughtStateTagged:
		return e.feedTagged(text, signature)
	case thoughtStateBare:
		return e.feedBare(text, signature)
	case thoughtStatePassthrough:
		return e.feedPassthrough(text, signature)
	default:
		return []thoughtSegment{{thought: false, text: text, signature: signature}}
	}
}

func (e *leakedThoughtExtractor) inBareSpanWithoutSignature(signature string) bool {
	return e.state == thoughtStateBare && e.emittedThoughtInSpan && signature == ""
}

func (e *leakedThoughtExtractor) flushBeforeNonText() []thoughtSegment {
	var out []thoughtSegment
	switch e.state {
	case thoughtStateDetect:
		if e.prefixBuf != "" {
			out = append(out, thoughtSegment{thought: false, text: e.prefixBuf, signature: e.prefixSig})
			e.prefixBuf, e.prefixSig, e.state = "", "", thoughtStatePassthrough
		}
	case thoughtStateTagged, thoughtStateBare:
		if e.tagTailBuf != "" {
			out = append(out, thoughtSegment{thought: true, text: e.tagTailBuf})
			e.tagTailBuf = ""
		}
		e.stripTaggedHeader = false
		e.state, e.emittedThoughtInSpan, e.prevEndedSentencePunct = thoughtStateDetect, false, false
	case thoughtStatePassthrough:
	}
	return out
}

func (e *leakedThoughtExtractor) feedDetect(text, signature string) []thoughtSegment {
	if text == "" && e.prefixBuf == "" {
		return []thoughtSegment{{thought: false, text: "", signature: signature}}
	}
	e.prefixBuf += text
	if signature != "" {
		e.prefixSig = signature
	}
	if rest, ok := strings.CutPrefix(e.prefixBuf, rawThoughtTag); ok {
		sig := e.prefixSig
		e.prefixBuf, e.prefixSig = "", ""
		e.state, e.stripTaggedHeader = thoughtStateTagged, true
		e.emittedThoughtInSpan, e.prevEndedSentencePunct = false, false
		return e.feedTagged(rest, sig)
	}
	if rest, ok := trimBareThoughtHeader(e.prefixBuf); ok {
		sig := e.prefixSig
		e.prefixBuf, e.prefixSig = "", ""
		e.state, e.emittedThoughtInSpan, e.prevEndedSentencePunct = thoughtStateBare, false, false
		if rest == "" && sig == "" {
			return nil
		}
		return e.feedBare(rest, sig)
	}
	if strings.HasPrefix(rawThoughtTag, e.prefixBuf) || strings.HasPrefix("thought\n", e.prefixBuf) || strings.HasPrefix("thought\r\n", e.prefixBuf) {
		return nil
	}
	flushed, sig := e.prefixBuf, e.prefixSig
	e.prefixBuf, e.prefixSig, e.state = "", "", thoughtStatePassthrough
	return e.feedPassthrough(flushed, sig)
}

func (e *leakedThoughtExtractor) feedTagged(text, signature string) []thoughtSegment {
	combined := e.tagTailBuf + text
	e.tagTailBuf = ""
	if e.stripTaggedHeader {
		if rest, ok := trimOptionalTaggedHeader(combined); ok {
			combined, e.stripTaggedHeader = rest, false
		} else if combined == "" || combined == "\r" || strings.HasPrefix("thought\n", combined) || strings.HasPrefix("thought\r\n", combined) {
			e.tagTailBuf = combined
			return nil
		} else {
			e.stripTaggedHeader = false
		}
	}
	if idx, tagLen := findClosingThoughtTag(combined); idx >= 0 {
		var out []thoughtSegment
		before, after := combined[:idx], combined[idx+tagLen:]
		if before != "" || (after == "" && signature != "") {
			out = append(out, thoughtSegment{thought: true, text: before, signature: signature})
			signature = ""
		}
		e.state, e.emittedThoughtInSpan, e.prevEndedSentencePunct = thoughtStatePassthrough, false, false
		if after != "" || signature != "" {
			out = append(out, e.feedPassthrough(after, signature)...)
		}
		return out
	}
	return e.emitBufferedThought(combined, signature, false)
}

func (e *leakedThoughtExtractor) feedBare(text, signature string) []thoughtSegment {
	if text == "" && e.tagTailBuf == "" {
		if e.emittedThoughtInSpan && signature == "" {
			e.state = thoughtStatePassthrough
			return nil
		}
		if signature != "" {
			return []thoughtSegment{{thought: true, text: "", signature: signature}}
		}
		return nil
	}
	combined := e.tagTailBuf + text
	e.tagTailBuf = ""
	if idx, tagLen := findClosingThoughtTag(combined); idx >= 0 {
		var out []thoughtSegment
		if combined[:idx] != "" {
			out = append(out, thoughtSegment{thought: true, text: combined[:idx]})
		}
		e.state = thoughtStatePassthrough
		if combined[idx+tagLen:] != "" || signature != "" {
			out = append(out, e.feedPassthrough(combined[idx+tagLen:], signature)...)
		}
		return out
	}
	if e.emittedThoughtInSpan && e.prevEndedSentencePunct && startsVisibleAnswerAfterPunct(combined) {
		e.state = thoughtStatePassthrough
		return e.feedPassthrough(combined, signature)
	}
	if splitIdx := findGluedVisibleSplit(combined); splitIdx >= 0 {
		var out []thoughtSegment
		if combined[:splitIdx] != "" {
			out = append(out, thoughtSegment{thought: true, text: combined[:splitIdx]})
		}
		e.state = thoughtStatePassthrough
		return append(out, e.feedPassthrough(combined[splitIdx:], signature)...)
	}
	return e.emitBufferedThought(combined, signature, true)
}

func (e *leakedThoughtExtractor) emitBufferedThought(combined, signature string, trackPunct bool) []thoughtSegment {
	keep := trailingTagPrefixLen(combined)
	emit := combined[:len(combined)-keep]
	e.tagTailBuf = combined[len(combined)-keep:]
	if emit == "" && signature == "" {
		return nil
	}
	if emit != "" {
		e.emittedThoughtInSpan = true
		if trackPunct {
			e.prevEndedSentencePunct = len(emit) >= 2 && isSentencePunct(emit[len(emit)-1]) && isASCIISentenceTailByte(emit[len(emit)-2])
		}
	}
	return []thoughtSegment{{thought: true, text: emit, signature: signature}}
}

func (e *leakedThoughtExtractor) feedPassthrough(text, signature string) []thoughtSegment {
	before, after, ok := strings.Cut(text, rawThoughtTag)
	if !ok {
		return []thoughtSegment{{thought: false, text: text, signature: signature}}
	}
	var out []thoughtSegment
	if before != "" {
		out = append(out, thoughtSegment{thought: false, text: before})
	}
	e.state, e.stripTaggedHeader = thoughtStateTagged, true
	e.emittedThoughtInSpan, e.prevEndedSentencePunct = false, false
	return append(out, e.feedTagged(after, signature)...)
}

func trimBareThoughtHeader(s string) (string, bool) {
	if after, ok := strings.CutPrefix(s, "thought\r\n"); ok {
		return after, true
	}
	return strings.CutPrefix(s, "thought\n")
}

func trimOptionalTaggedHeader(s string) (string, bool) {
	for _, pfx := range []string{"thought\r\n", "thought\n", "\r\n", "\n"} {
		if after, ok := strings.CutPrefix(s, pfx); ok {
			return after, true
		}
	}
	return "", false
}

func findClosingThoughtTag(s string) (int, int) {
	iRaw, iXML := strings.Index(s, rawThoughtTag), strings.Index(s, closeThoughtXMLTag)
	if iRaw >= 0 && (iXML < 0 || iRaw <= iXML) {
		return iRaw, len(rawThoughtTag)
	}
	if iXML >= 0 {
		return iXML, len(closeThoughtXMLTag)
	}
	return -1, 0
}

func trailingTagPrefixLen(s string) int {
	for k := min(len(s), len(rawThoughtTag)-1); k >= 1; k-- {
		tail := s[len(s)-k:]
		if strings.HasPrefix(rawThoughtTag, tail) || strings.HasPrefix(closeThoughtXMLTag, tail) {
			return k
		}
	}
	return 0
}
