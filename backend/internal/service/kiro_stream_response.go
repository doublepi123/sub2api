package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/Wei-Shaw/sub2api/internal/pkg/kiro"
	"github.com/gin-gonic/gin"
)

type kiroPrefixedPipeBody struct {
	first   bytes.Reader
	pipe    *io.PipeReader
	closeFn func() error
}

func (b *kiroPrefixedPipeBody) Read(p []byte) (int, error) {
	if b.first.Len() > 0 {
		return b.first.Read(p)
	}
	return b.pipe.Read(p)
}

func (b *kiroPrefixedPipeBody) Close() error {
	return b.closeFn()
}

func firstHeaderValue(h http.Header, names ...string) string {
	for _, name := range names {
		if v := h.Get(name); v != "" {
			return v
		}
		for k, vv := range h {
			if strings.EqualFold(k, name) && len(vv) > 0 && vv[0] != "" {
				return vv[0]
			}
		}
	}
	return ""
}

func (s *GatewayService) handleKiroUpstreamHTTPError(
	ctx context.Context,
	resp *http.Response,
	c *gin.Context,
	account *Account,
	originalModel string,
) (*ForwardResult, error) {
	if s.shouldFailoverUpstreamError(resp.StatusCode) {
		respBody, _ := s.readUpstreamErrorBody(resp)
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(respBody))
		if s.rateLimitService != nil {
			s.handleFailoverSideEffects(ctx, resp, account, originalModel)
		}
		upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(respBody)))
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyID:            opsUpstreamProxyID(account),
			ProxyName:          opsUpstreamProxyName(account),
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  resp.Header.Get("x-request-id"),
			Kind:               "failover",
			Message:            upstreamMsg,
		})
		return nil, &UpstreamFailoverError{
			StatusCode:             resp.StatusCode,
			ResponseBody:           respBody,
			RetryableOnSameAccount: account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode),
		}
	}
	return s.handleErrorResponse(ctx, resp, c, account, originalModel)
}

func openKiroTransformedResponse(
	ctx context.Context,
	rawResp *http.Response,
	header http.Header,
	opts kiro.TransformOptions,
) (*http.Response, error) {
	pipeReader, pipeWriter := io.Pipe()
	closeBoth := sync.OnceValue(func() error {
		_ = pipeReader.Close()
		return rawResp.Body.Close()
	})
	stopCancel := context.AfterFunc(ctx, func() {
		_ = closeBoth()
	})

	opts.OnDiagnostics = func(d kiro.TransformDiagnostics) {
		slog.Info("kiro_response",
			"request_effort", d.RequestEffort,
			"thinking_bytes", d.ThinkingBytes,
			"thinking_block_count", d.ThinkingBlockCount,
			"content_bytes", d.ContentBytes,
			"frame_count", d.FrameCount,
			"stop_reason", d.OriginalStopReason,
			"upstream_request_id", d.UpstreamRequestID,
			"completed", d.Completed,
		)
	}

	go func() {
		defer stopCancel()
		defer func() { _ = rawResp.Body.Close() }()
		err := kiro.TransformResponseWithOptions(rawResp.Body, pipeWriter, opts)
		_ = pipeWriter.CloseWithError(err)
	}()

	firstBuf := make([]byte, 4096)
	n, readErr := pipeReader.Read(firstBuf)
	if n > 0 {
		body := &kiroPrefixedPipeBody{
			pipe:    pipeReader,
			closeFn: closeBoth,
		}
		body.first.Reset(firstBuf[:n])
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     header,
			Body:       body,
			Request:    rawResp.Request,
		}, nil
	}

	_ = closeBoth()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}

	var streamErr *kiro.StreamError
	if errors.As(readErr, &streamErr) {
		return syntheticKiroErrorResponse(rawResp, header, streamErr.StatusCode, string(streamErr.Kind), streamErr.ClientMessage), nil
	}
	if readErr == nil || errors.Is(readErr, io.EOF) || errors.Is(readErr, kiro.ErrEmptyStream) {
		return syntheticKiroErrorResponse(rawResp, header, http.StatusBadGateway, string(kiro.StreamErrorUpstream), "Kiro upstream stream ended without response content."), nil
	}
	return nil, readErr
}

func syntheticKiroErrorResponse(rawResp *http.Response, baseHeader http.Header, statusCode int, errType, message string) *http.Response {
	errHeader := make(http.Header)
	if baseHeader != nil {
		for k, vv := range baseHeader {
			errHeader[k] = append([]string(nil), vv...)
		}
	}
	errHeader.Set("Content-Type", "application/json")
	payload, _ := json.Marshal(map[string]any{
		"type": "error",
		"error": map[string]string{
			"type":    errType,
			"message": message,
		},
	})
	statusText := http.StatusText(statusCode)
	if statusText == "" {
		statusText = "Error"
	}
	var req *http.Request
	if rawResp != nil {
		req = rawResp.Request
	}
	return &http.Response{
		StatusCode: statusCode,
		Status:     strconv.Itoa(statusCode) + " " + statusText,
		Header:     errHeader,
		Body:       io.NopCloser(bytes.NewReader(payload)),
		Request:    req,
	}
}
