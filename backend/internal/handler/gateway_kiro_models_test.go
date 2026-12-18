package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/kiro"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func kiroHandlerScopeFingerprint(region string) string {
	return kiro.ScopeFingerprint(kiro.ScopeInputs{Region: region, PrincipalGeneration: "0"})
}

func kiroHandlerCatalog(scope string, models []map[string]any) map[string]any {
	ids := make([]string, 0, len(models))
	for _, model := range models {
		id, ok := model["model_id"].(string)
		if !ok {
			panic("kiroHandlerCatalog: model_id must be a string")
		}
		ids = append(ids, id)
	}
	return map[string]any{
		"schema_version":    kiro.CatalogSchemaVersion,
		"source":            kiro.CatalogSource,
		"state":             string(kiro.CatalogStateReady),
		"model_ids":         ids,
		"models":            models,
		"scope_fingerprint": scope,
		"last_success_at":   time.Now().UTC().Format(time.RFC3339),
	}
}

func TestGatewayModelsKiroExposesMetadataAndMerges(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const groupID int64 = 901
	scope := kiroHandlerScopeFingerprint("us-east-1")
	mapping := map[string]any{
		"claude-sonnet-5.5": "claude-sonnet-5.5",
		"sonnet-alias":      "claude-sonnet-5.5",
		"auto":              "auto",
		"plain":             "plain",
	}
	account1 := service.Account{
		ID: 1, Platform: service.PlatformKiro,
		Credentials: map[string]any{"region": "us-east-1", "model_mapping": mapping},
		Extra: map[string]any{"detected_model_catalog": kiroHandlerCatalog(scope, []map[string]any{
			{"model_id": "claude-sonnet-5.5", "rate_multiplier": 1.0, "rate_unit": "", "supported_efforts": []string{"low", "high"}},
			{"model_id": "auto", "rate_multiplier": 1.0, "rate_unit": "Credit"},
		})},
	}
	account2 := service.Account{
		ID: 2, Platform: service.PlatformKiro,
		Credentials: map[string]any{"region": "us-east-1", "model_mapping": mapping},
		Extra: map[string]any{"detected_model_catalog": kiroHandlerCatalog(scope, []map[string]any{
			{"model_id": "claude-sonnet-5.5", "rate_multiplier": 1.5, "rate_unit": "Credit", "supported_efforts": []string{"max"}},
		})},
	}
	stale := service.Account{
		ID: 3, Platform: service.PlatformKiro,
		Credentials: map[string]any{"region": "us-east-1", "model_mapping": mapping},
		Extra: map[string]any{"detected_model_catalog": kiroHandlerCatalog("sha256:other", []map[string]any{
			{"model_id": "claude-sonnet-5.5", "rate_multiplier": 9, "rate_unit": "Bogus"},
		})},
	}
	expired := service.Account{
		ID: 4, Platform: service.PlatformKiro,
		Credentials: map[string]any{"region": "us-east-1", "model_mapping": mapping},
		Extra: map[string]any{"detected_model_catalog": kiroHandlerCatalog(scope, []map[string]any{
			{"model_id": "claude-sonnet-5.5", "rate_multiplier": 8, "rate_unit": "Expired"},
		})},
	}
	expiredCatalog, ok := expired.Extra["detected_model_catalog"].(map[string]any)
	require.True(t, ok)
	expiredCatalog["last_success_at"] = time.Now().Add(-25 * time.Hour).UTC().Format(time.RFC3339)
	h := newGatewayModelsHandlerForTest(&gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{
		groupID: {account1, account2, stale, expired},
	}})
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{Group: &service.Group{ID: groupID, Platform: service.PlatformKiro}})

	h.Models(c)

	require.Equal(t, http.StatusOK, rec.Code)
	var response struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	byID := make(map[string]map[string]any, len(response.Data))
	for _, item := range response.Data {
		id, ok := item["id"].(string)
		require.True(t, ok)
		byID[id] = item
	}
	sonnet := byID["claude-sonnet-5.5"]
	require.NotNil(t, sonnet)
	require.Equal(t, 1.5, sonnet["rate_multiplier"])
	require.Equal(t, "Credit", sonnet["rate_unit"])
	require.Equal(t, []any{"low", "high"}, sonnet["supported_efforts"])
	alias := byID["sonnet-alias"]
	require.NotNil(t, alias)
	for _, field := range []string{"rate_multiplier", "rate_unit", "supported_efforts"} {
		_, exists := alias[field]
		require.False(t, exists, "custom alias must omit %s", field)
	}
	auto := byID["auto"]
	require.Equal(t, 1.0, auto["rate_multiplier"])
	require.Equal(t, "Credit", auto["rate_unit"])
	_, hasEfforts := auto["supported_efforts"]
	require.False(t, hasEfforts)
	plain := byID["plain"]
	require.NotNil(t, plain)
	for _, field := range []string{"rate_multiplier", "rate_unit", "supported_efforts"} {
		_, exists := plain[field]
		require.False(t, exists, "plain model must omit %s", field)
	}
}

func TestGatewayModelsKiroScopeIsolationAndAllowlist(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const groupID int64 = 902
	scope := kiroHandlerScopeFingerprint("us-east-1")
	account := service.Account{
		ID: 1, Platform: service.PlatformKiro,
		Credentials: map[string]any{
			"region": "us-east-1",
			"model_mapping": map[string]any{
				"claude-sonnet-5.5": "claude-sonnet-5.5",
				"claude-opus-5.5":   "claude-opus-5.5",
			},
		},
		Extra: map[string]any{"detected_model_catalog": kiroHandlerCatalog(scope, []map[string]any{
			{"model_id": "claude-sonnet-5.5", "rate_multiplier": 1.3, "rate_unit": "Credit", "supported_efforts": []string{"low", "high"}},
			{"model_id": "claude-opus-5.5", "rate_multiplier": 2.0, "rate_unit": "Credit"},
		})},
	}
	h := newGatewayModelsHandlerForTest(&gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{
		groupID: {account},
	}})
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{Group: &service.Group{
		ID: groupID, Platform: service.PlatformKiro,
		ModelAllowlist: service.GroupModelAllowlist{Enabled: true, Models: []string{"claude-sonnet-5.5"}},
	}})

	h.Models(c)

	require.Equal(t, http.StatusOK, rec.Code)
	var response struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	require.Len(t, response.Data, 1)
	require.Equal(t, "claude-sonnet-5.5", response.Data[0]["id"])
	require.Equal(t, 1.3, response.Data[0]["rate_multiplier"])
	require.Equal(t, []any{"low", "high"}, response.Data[0]["supported_efforts"])

	// A stale catalog scope must not contribute metadata.
	staleAccount := account
	staleAccount.ID = 2
	staleAccount.Extra = map[string]any{"detected_model_catalog": kiroHandlerCatalog("sha256:other", []map[string]any{
		{"model_id": "claude-sonnet-5.5", "rate_multiplier": 9, "rate_unit": "Bogus"},
	})}
	h2 := newGatewayModelsHandlerForTest(&gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{
		groupID: {staleAccount},
	}})
	rec2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(rec2)
	c2.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c2.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{Group: &service.Group{
		ID: groupID, Platform: service.PlatformKiro,
		ModelAllowlist: service.GroupModelAllowlist{Enabled: true, Models: []string{"claude-sonnet-5.5"}},
	}})
	h2.Models(c2)
	require.Equal(t, http.StatusOK, rec2.Code)
	var staleResponse struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec2.Body.Bytes(), &staleResponse))
	require.Len(t, staleResponse.Data, 1)
	for _, field := range []string{"rate_multiplier", "rate_unit", "supported_efforts"} {
		_, exists := staleResponse.Data[0][field]
		require.False(t, exists)
	}
}

func TestGatewayModelsKiroFallbackDefaultsAttachCatalogMetadata(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const groupID int64 = 903
	scope := kiroHandlerScopeFingerprint("us-east-1")
	account := service.Account{
		ID: 1, Platform: service.PlatformKiro,
		Credentials: map[string]any{"region": "us-east-1"},
		Extra: map[string]any{"detected_model_catalog": kiroHandlerCatalog(scope, []map[string]any{
			{"model_id": "claude-sonnet-5.5", "rate_multiplier": 1.3, "rate_unit": "Credit", "supported_efforts": []string{"low", "high"}},
		})},
	}
	h := newGatewayModelsHandlerForTest(&gatewayModelsAccountRepoStub{byGroup: map[int64][]service.Account{
		groupID: {account},
	}})
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{Group: &service.Group{ID: groupID, Platform: service.PlatformKiro}})

	h.Models(c)

	require.Equal(t, http.StatusOK, rec.Code)
	var response struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &response))
	var found bool
	for _, item := range response.Data {
		if item["id"] == "claude-sonnet-5.5" {
			found = true
			require.Equal(t, 1.3, item["rate_multiplier"])
			require.Equal(t, "Credit", item["rate_unit"])
			require.Equal(t, []any{"low", "high"}, item["supported_efforts"])
		}
	}
	require.True(t, found)
}
