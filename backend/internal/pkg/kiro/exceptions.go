package kiro

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

var ErrEmptyStream = errors.New("kiro stream ended without response content")

type StreamErrorKind string

const (
	StreamErrorUpstream       StreamErrorKind = "upstream_error"
	StreamErrorRateLimited    StreamErrorKind = "rate_limit_error"
	StreamErrorOverloaded     StreamErrorKind = "overloaded_error"
	StreamErrorInvalidRequest StreamErrorKind = "invalid_request_error"
)

type StreamError struct {
	Kind          StreamErrorKind
	StatusCode    int
	ErrText       string
	ClientMessage string
}

func (e *StreamError) Error() string {
	if e == nil {
		return ""
	}
	return e.ErrText
}

func isContentLengthExceededException(msg *eventMessage) bool {
	if msg == nil {
		return false
	}
	for key, value := range msg.Headers {
		if strings.EqualFold(key, ":exception-type") || strings.EqualFold(key, ":event-type") {
			if strings.Contains(strings.ToUpper(value), "CONTENTLENGTHEXCEEDEDEXCEPTION") {
				return true
			}
		}
	}
	return false
}

func classifyStreamFailure(msg *eventMessage, isErrorFrame bool) *StreamError {
	errText := "kiro stream exception"
	if isErrorFrame {
		errText = "kiro stream error frame"
	}
	var headerCode string
	if msg != nil {
		for key, value := range msg.Headers {
			switch {
			case strings.EqualFold(key, ":exception-type"),
				strings.EqualFold(key, ":error-code"),
				strings.EqualFold(key, ":event-type"):
				if headerCode == "" {
					headerCode = value
				}
			}
		}
	}
	var payload struct {
		Message      string `json:"message"`
		ErrorMessage string `json:"errorMessage"`
		Reason       string `json:"reason"`
		Code         string `json:"code"`
	}
	if msg != nil && len(msg.Payload) > 0 {
		_ = json.Unmarshal(msg.Payload, &payload)
	}

	upperCode := strings.ToUpper(strings.TrimSpace(headerCode + " " + payload.Code + " " + payload.Reason))
	lowerMsg := strings.ToLower(strings.TrimSpace(payload.Message + " " + payload.ErrorMessage))

	switch {
	case isContentLengthExceededException(msg),
		strings.Contains(upperCode, "CONTENT_LENGTH_EXCEEDS_THRESHOLD"),
		strings.Contains(lowerMsg, "input is too long"),
		strings.Contains(lowerMsg, "context length"),
		strings.Contains(lowerMsg, "too many tokens"):
		return &StreamError{
			Kind:          StreamErrorInvalidRequest,
			StatusCode:    http.StatusBadRequest,
			ErrText:       errText,
			ClientMessage: "Input is too long. Reduce conversation history, system prompt, or tools.",
		}
	case strings.Contains(upperCode, "THROTTL"),
		strings.Contains(upperCode, "TOOMANYREQUESTS"),
		strings.Contains(upperCode, "QUOTAEXCEEDED"),
		strings.Contains(upperCode, "RATE_LIMIT"):
		return &StreamError{
			Kind:          StreamErrorRateLimited,
			StatusCode:    http.StatusTooManyRequests,
			ErrText:       errText,
			ClientMessage: "Upstream rate limit exceeded, please retry later.",
		}
	case strings.Contains(upperCode, "SERVICEUNAVAILABLE"),
		strings.Contains(upperCode, "MODELNOTREADY"),
		strings.Contains(upperCode, "OVERLOAD"):
		return &StreamError{
			Kind:          StreamErrorOverloaded,
			StatusCode:    http.StatusServiceUnavailable,
			ErrText:       errText,
			ClientMessage: "Upstream model is temporarily overloaded, please retry later.",
		}
	default:
		return &StreamError{
			Kind:          StreamErrorUpstream,
			StatusCode:    http.StatusBadGateway,
			ErrText:       errText,
			ClientMessage: "Upstream Kiro stream failed.",
		}
	}
}
