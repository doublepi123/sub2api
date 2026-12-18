package service

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/kiro"
	"github.com/stretchr/testify/require"
)

func TestKiroForwardUsesCurrentCatalogEffortsOnly(t *testing.T) {
	account := &Account{ID: 51, Platform: PlatformKiro, Credentials: map[string]any{"access_token": "token"}}
	const model = "claude-sonnet-4.6"
	for _, tc := range []struct {
		name, scope string
		age         time.Duration
		want        string
	}{
		{"current", account.kiroCatalogScopeFingerprint(), 0, "xhigh"},
		{"expired", account.kiroCatalogScopeFingerprint(), 25 * time.Hour, "high"},
		{"other principal", "stale", 0, "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account.Extra = map[string]any{kiroDetectedModelCatalogKey: map[string]any{
				"schema_version": kiro.CatalogSchemaVersion, "source": kiro.CatalogSource, "state": "ready", "scope_fingerprint": tc.scope,
				"last_success_at": time.Now().Add(-tc.age).Format(time.RFC3339), "model_ids": []string{model},
				"models": []any{map[string]any{"model_id": model, "supported_efforts": []string{"high", "xhigh"}}},
			}}
			upstream := &kiroForwardUpstream{response: &http.Response{StatusCode: 400, Body: http.NoBody}}
			svc := GatewayService{httpUpstream: upstream}
			body := []byte(`{"output_config":{"effort":"xhigh"},"messages":[{"role":"user","content":"hi"}]}`)
			resp, err := svc.forwardKiroAnthropicResponse(context.Background(), account, body, model, false, "")
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			require.Len(t, upstream.bodies, 1)
			var payload map[string]any
			require.NoError(t, json.Unmarshal(upstream.bodies[0], &payload))
			require.Equal(t, map[string]any{"output_config": map[string]any{"effort": tc.want}}, payload["additionalModelRequestFields"])
		})
	}
}
