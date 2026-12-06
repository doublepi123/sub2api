package kiro

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTransformResponseContentLengthExceededAfterOutputCompletesAsMaxTokens(t *testing.T) {
	for _, stream := range []bool{true, false} {
		t.Run(map[bool]string{true: "stream", false: "non-stream"}[stream], func(t *testing.T) {
			var source bytes.Buffer
			_, err := source.Write(encodeEvent(t, []byte(`{"content":"long answer prefix that hit generation limit"}`)))
			require.NoError(t, err)
			_, err = source.Write(encodeException(t, "ContentLengthExceededException", []byte(`{"message":"Output length exceeded"}`)))
			require.NoError(t, err)

			var out bytes.Buffer
			require.NoError(t, TransformResponse(&source, &out, "claude-opus-5.5", 10, stream))

			if stream {
				text := out.String()
				var assembled strings.Builder
				for _, line := range strings.Split(text, "\n") {
					raw, ok := strings.CutPrefix(line, "data: ")
					if !ok {
						continue
					}
					var ev struct {
						Delta struct {
							Text string `json:"text"`
						} `json:"delta"`
					}
					if json.Unmarshal([]byte(raw), &ev) == nil {
						_, _ = assembled.WriteString(ev.Delta.Text)
					}
				}
				require.Equal(t, "long answer prefix that hit generation limit", assembled.String())
				require.Contains(t, text, `"stop_reason":"max_tokens"`)
				require.Contains(t, text, "event: message_stop")
				require.NotContains(t, text, "event: error")
				return
			}
			var resp map[string]any
			require.NoError(t, json.Unmarshal(out.Bytes(), &resp))
			require.Equal(t, "max_tokens", resp["stop_reason"])
		})
	}
}

func TestTransformResponseClassifiesPreOutputStreamExceptions(t *testing.T) {
	cases := []struct {
		name       string
		frame      []byte
		wantKind   StreamErrorKind
		wantStatus int
	}{
		{
			name:       "zero-output ContentLengthExceededException is 400 invalid_request_error",
			frame:      encodeException(t, "ContentLengthExceededException", []byte(`{"message":"Prompt exceeded context window"}`)),
			wantKind:   StreamErrorInvalidRequest,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "ValidationException Input is too long is 400 invalid_request_error",
			frame:      encodeError(t, []byte(`{"code":"ValidationException","message":"Input is too long for requested model."}`)),
			wantKind:   StreamErrorInvalidRequest,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "ThrottlingException is 429 rate_limit_error",
			frame:      encodeException(t, "ThrottlingException", []byte(`{"message":"Rate exceeded"}`)),
			wantKind:   StreamErrorRateLimited,
			wantStatus: http.StatusTooManyRequests,
		},
		{
			name:       "ServiceUnavailableException is 503 overloaded_error",
			frame:      encodeException(t, "com.amazon.aws.codewhisperer#ServiceUnavailableException", []byte(`{"message":"High load"}`)),
			wantKind:   StreamErrorOverloaded,
			wantStatus: http.StatusServiceUnavailable,
		},
		{
			name:       "InternalServerException is 502 upstream_error",
			frame:      encodeException(t, "InternalServerException", []byte(`{"message":"Internal fault"}`)),
			wantKind:   StreamErrorUpstream,
			wantStatus: http.StatusBadGateway,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := TransformResponse(bytes.NewReader(tc.frame), &out, "claude-opus-5.5", 10, true)
			require.Error(t, err)
			require.Empty(t, out.String())

			var streamErr *StreamError
			require.ErrorAs(t, err, &streamErr)
			require.Equal(t, tc.wantKind, streamErr.Kind)
			require.Equal(t, tc.wantStatus, streamErr.StatusCode)
		})
	}
}
