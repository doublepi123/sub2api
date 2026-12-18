package service

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Only propagate recognized OAuth codes. Provider descriptions may echo credentials.
func kiroRefreshHTTPError(resp *http.Response) error {
	status := fmt.Errorf("refresh kiro token: upstream status %d", resp.StatusCode)
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
	default:
		return status
	}
	var result struct {
		Error string `json:"error"`
		Type  string `json:"__type"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&result) != nil {
		return status
	}
	code := firstNonEmpty(result.Error, result.Type, resp.Header.Get("x-amzn-errortype"))
	if _, suffix, ok := strings.Cut(code, "#"); ok {
		code = suffix
	}
	code, _, _ = strings.Cut(code, ":")
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "invalidgrantexception":
		code = "invalid_grant"
	case "invalidclientexception":
		code = "invalid_client"
	case "unauthorizedclientexception":
		code = "unauthorized_client"
	case "invalid_grant", "invalid_refresh_token", "invalid_client", "unauthorized_client", "access_denied", "invalid_scope", "refresh_token_reused", "refresh_token_invalidated":
		code = strings.ToLower(strings.TrimSpace(code))
	default:
		return status
	}
	return fmt.Errorf("%w: %s", status, code)
}
