package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/kiro"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAccountHandlerGetAvailableModels_KiroExposesCatalogMetadata(t *testing.T) {
	scope := kiro.ScopeFingerprint(kiro.ScopeInputs{Region: "us-east-1", PrincipalGeneration: "0"})
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID: 61, Name: "kiro-oauth", Platform: service.PlatformKiro, Type: service.AccountTypeOAuth,
			Status: service.StatusActive,
			Credentials: map[string]any{
				"region":        "us-east-1",
				"model_mapping": map[string]any{"custom-alias": "claude-sonnet-5.5"},
			},
			Extra: map[string]any{
				"detected_model_catalog": map[string]any{
					"schema_version":    kiro.CatalogSchemaVersion,
					"source":            kiro.CatalogSource,
					"state":             string(kiro.CatalogStateReady),
					"model_ids":         []string{"claude-sonnet-5.5", "plain"},
					"scope_fingerprint": scope,
					"last_success_at":   time.Now().UTC().Format(time.RFC3339),
					"models": []any{
						map[string]any{"model_id": "claude-sonnet-5.5", "rate_multiplier": 1.3, "rate_unit": "Credit", "supported_efforts": []string{"low", "high"}},
						map[string]any{"model_id": "plain"},
					},
				},
			},
		},
	}
	router := setupAvailableModelsRouter(svc)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/61/models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var resp struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	byID := make(map[string]map[string]any, len(resp.Data))
	for _, item := range resp.Data {
		id, ok := item["id"].(string)
		require.True(t, ok)
		byID[id] = item
	}
	sonnet := byID["claude-sonnet-5.5"]
	require.NotNil(t, sonnet)
	require.Equal(t, 1.3, sonnet["rate_multiplier"])
	require.Equal(t, "Credit", sonnet["rate_unit"])
	require.Equal(t, []any{"low", "high"}, sonnet["supported_efforts"])
	plain := byID["plain"]
	require.NotNil(t, plain)
	for _, field := range []string{"rate_multiplier", "rate_unit", "supported_efforts"} {
		_, exists := plain[field]
		require.False(t, exists)
	}
}

func TestAccountHandlerGetAvailableModels_KiroStaleCatalogFallsBackWithoutMetadata(t *testing.T) {
	scope := kiro.ScopeFingerprint(kiro.ScopeInputs{Region: "us-east-1", PrincipalGeneration: "0"})
	svc := &availableModelsAdminService{
		stubAdminService: newStubAdminService(),
		account: service.Account{
			ID: 62, Name: "kiro-oauth", Platform: service.PlatformKiro, Type: service.AccountTypeOAuth,
			Status:      service.StatusActive,
			Credentials: map[string]any{"region": "us-east-1"},
			Extra: map[string]any{
				"detected_model_catalog": map[string]any{
					"schema_version":    kiro.CatalogSchemaVersion,
					"source":            kiro.CatalogSource,
					"state":             string(kiro.CatalogStateReady),
					"model_ids":         []string{"claude-sonnet-5.5"},
					"scope_fingerprint": scope,
					"last_success_at":   time.Now().Add(-25 * time.Hour).UTC().Format(time.RFC3339),
					"models": []any{
						map[string]any{"model_id": "claude-sonnet-5.5", "rate_multiplier": 1.3, "rate_unit": "Credit"},
					},
				},
			},
		},
	}
	router := setupAvailableModelsRouter(svc)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/62/models", nil)
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var resp struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Len(t, resp.Data, len(kiro.Models))
	for _, item := range resp.Data {
		for _, field := range []string{"rate_multiplier", "rate_unit", "supported_efforts"} {
			_, exists := item[field]
			require.False(t, exists)
		}
	}
}
