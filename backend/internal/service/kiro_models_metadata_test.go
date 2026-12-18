//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/kiro"
	"github.com/stretchr/testify/require"
)

type kiroDetailProbeStub struct {
	models []kiro.AvailableModel
	err    error
}

func (f kiroDetailProbeStub) FetchKiroAvailableModels(context.Context, *Account) ([]string, error) {
	return kiro.AvailableModelIDs(f.models), f.err
}

func (f kiroDetailProbeStub) FetchKiroAvailableModelDetails(context.Context, *Account) ([]kiro.AvailableModel, error) {
	return f.models, f.err
}

func kiroMetadataTestCatalogMap(t *testing.T, account *Account, catalog kiro.ModelCatalog) map[string]any {
	t.Helper()
	catalog.SchemaVersion = kiro.CatalogSchemaVersion
	catalog.Source = kiro.CatalogSource
	catalog.State = kiro.CatalogStateReady
	if catalog.ScopeFingerprint == "" {
		catalog.ScopeFingerprint = account.kiroCatalogScopeFingerprint()
	}
	if catalog.LastSuccessAt == "" {
		catalog.LastSuccessAt = time.Now().UTC().Format(time.RFC3339)
	}
	body, err := json.Marshal(catalog)
	require.NoError(t, err)
	var values map[string]any
	require.NoError(t, json.Unmarshal(body, &values))
	return values
}

func kiroMetadataTestAccount(id int64, mapping map[string]any, catalog kiro.ModelCatalog) Account {
	account := Account{
		ID: id, Platform: PlatformKiro, Type: AccountTypeOAuth,
		Status: StatusActive, Schedulable: true, Concurrency: 5,
		Credentials: map[string]any{"region": "us-east-1", "model_mapping": mapping},
		Extra:       map[string]any{},
	}
	return account
}

func TestRefreshKiroModelCatalog_StoresModelMetadataFromDetailFetcher(t *testing.T) {
	// Given
	s, a, r := catalogFixture(t)
	available := []kiro.AvailableModel{
		{ModelID: " Claude-Sonnet-5.5 ", RateMultiplier: 1.3, RateUnit: "Credit"},
		{ModelID: "auto", RateMultiplier: 1.0, RateUnit: "Credit"},
		{ModelID: "plain"},
	}
	schema := map[string]any{"properties": map[string]any{"output_config": map[string]any{"properties": map[string]any{
		"effort": map[string]any{"enum": []any{"low", "medium", "high", "xhigh", "max"}},
	}}}}
	available[0].AdditionalModelRequestFieldsSchema = schema
	s.SetKiroModelCatalogFetcher(kiroDetailProbeStub{models: available})

	// When
	catalog, err := s.RefreshKiroModelCatalog(context.Background(), a, time.Now())

	// Then
	require.NoError(t, err)
	require.Equal(t, []string{"auto", "claude-sonnet-5.5", "plain"}, catalog.ModelIDs)
	require.Len(t, catalog.Models, 3)
	require.Equal(t, []string{"low", "medium", "high", "xhigh", "max"}, catalog.SupportedEfforts("claude-sonnet-5.5"))
	require.Equal(t, []string{"low", "medium", "high", "xhigh", "max"}, catalog.SupportedEfforts(" Claude-Sonnet-5-5 "))
	metadata, ok := catalog.ModelMetadataFor("claude-sonnet-5.5")
	require.True(t, ok)
	require.NotNil(t, metadata.RateMultiplier)
	require.InDelta(t, 1.3, *metadata.RateMultiplier, 1e-9)
	require.NotNil(t, metadata.RateUnit)
	require.Equal(t, "Credit", *metadata.RateUnit)

	persisted, ok := kiro.ParseModelCatalog(r.updates["detected_model_catalog"])
	require.True(t, ok)
	require.Equal(t, catalog, persisted)
	require.Equal(t, []string{"low", "medium", "high", "xhigh", "max"}, persisted.SupportedEfforts("claude-sonnet-5.5"))
}

func TestRefreshKiroModelCatalog_FailurePreservesExistingMetadata(t *testing.T) {
	// Given
	s, a, r := catalogFixture(t)
	existing := kiro.ModelCatalog{
		ModelIDs: []string{"claude-sonnet-5.5"},
		Models: []kiro.ModelMetadata{{
			ModelID: "claude-sonnet-5.5", RateMultiplier: kiroMetaFloat(1.3),
			RateUnit: kiroMetaString("Credit"), SupportedEfforts: []string{"low", "high"},
		}},
	}
	existingMap := kiroMetadataTestCatalogMap(t, a, existing)
	a.Extra[kiroDetectedModelCatalogKey] = existingMap
	r.fresh.Extra[kiroDetectedModelCatalogKey] = shallowCopyMap(existingMap)
	s.SetKiroModelCatalogFetcher(kiroDetailProbeStub{err: errors.New("offline")})

	// When
	catalog, err := s.RefreshKiroModelCatalog(context.Background(), a, time.Now())

	// Then
	require.Error(t, err)
	require.Equal(t, []string{"claude-sonnet-5.5"}, catalog.ModelIDs)
	require.Equal(t, []string{"low", "high"}, catalog.SupportedEfforts("claude-sonnet-5.5"))
	persisted, ok := kiro.ParseModelCatalog(r.updates["detected_model_catalog"])
	require.True(t, ok)
	require.Equal(t, []string{"low", "high"}, persisted.SupportedEfforts("claude-sonnet-5.5"))
}

func TestFetchKiroAvailableModelDetails_ExposesRateAndEfforts(t *testing.T) {
	s, a, _ := catalogHTTPFixture(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"models":[{"modelId":"claude-sonnet-5.5","rateMultiplier":1.3,"rateUnit":"Credit","additionalModelRequestFieldsSchema":{"properties":{"output_config":{"properties":{"effort":{"enum":["low","high"]}}}}}}]}`)
	})
	models, err := s.FetchKiroAvailableModelDetails(context.Background(), a)
	require.NoError(t, err)
	require.Len(t, models, 1)
	require.Equal(t, 1.3, models[0].RateMultiplier)
	require.Equal(t, "Credit", models[0].RateUnit)
	require.Equal(t, []string{"low", "high"}, models[0].SupportedEfforts())
	ids, err := s.FetchKiroAvailableModels(context.Background(), a)
	require.NoError(t, err)
	require.Equal(t, []string{"claude-sonnet-5.5"}, ids)
}

type kiroListRepoStub struct {
	AccountRepository
	byGroup map[int64][]Account
	byID    map[int64]*Account
	err     error
}

func (r *kiroListRepoStub) ListSchedulableByGroupID(_ context.Context, groupID int64) ([]Account, error) {
	if r.err != nil {
		return nil, r.err
	}
	accounts := r.byGroup[groupID]
	out := make([]Account, len(accounts))
	copy(out, accounts)
	return out, nil
}

func (r *kiroListRepoStub) GetByID(_ context.Context, id int64) (*Account, error) {
	if account, ok := r.byID[id]; ok {
		return account, nil
	}
	return nil, errors.New("account not found")
}

func kiroMetaFloat(v float64) *float64 { return &v }
func kiroMetaString(v string) *string  { return &v }

func TestKiroModelListMetadataForGroup_MergesAndScopes(t *testing.T) {
	// Given: two Kiro credentials report the same model with different metadata,
	// one account has a stale catalog scope, and a non-Kiro account is ignored.
	groupID := int64(77)
	account1 := kiroMetadataTestAccount(1, map[string]any{"claude-sonnet-5.5": "claude-sonnet-5.5", "alias": "claude-sonnet-5.5"}, kiro.ModelCatalog{
		ModelIDs: []string{"claude-sonnet-5.5"},
		Models: []kiro.ModelMetadata{{
			ModelID: "claude-sonnet-5.5", RateMultiplier: kiroMetaFloat(1.0), RateUnit: kiroMetaString(""),
			SupportedEfforts: []string{"low", "high"},
		}},
	})
	account1.Extra[kiroDetectedModelCatalogKey] = kiroMetadataTestCatalogMap(t, &account1, kiro.ModelCatalog{
		ModelIDs: []string{"claude-sonnet-5.5"},
		Models: []kiro.ModelMetadata{{
			ModelID: "claude-sonnet-5.5", RateMultiplier: kiroMetaFloat(1.0), RateUnit: kiroMetaString(""),
			SupportedEfforts: []string{"low", "high"},
		}},
	})
	account2 := kiroMetadataTestAccount(2, map[string]any{"claude-sonnet-5.5": "claude-sonnet-5.5"}, kiro.ModelCatalog{
		ModelIDs: []string{"claude-sonnet-5.5"},
		Models: []kiro.ModelMetadata{{
			ModelID: "claude-sonnet-5.5", RateMultiplier: kiroMetaFloat(1.5), RateUnit: kiroMetaString("Credit"),
			SupportedEfforts: []string{"max"},
		}},
	})
	account2.Extra[kiroDetectedModelCatalogKey] = kiroMetadataTestCatalogMap(t, &account2, kiro.ModelCatalog{
		ModelIDs: []string{"claude-sonnet-5.5"},
		Models: []kiro.ModelMetadata{{
			ModelID: "claude-sonnet-5.5", RateMultiplier: kiroMetaFloat(1.5), RateUnit: kiroMetaString("Credit"),
			SupportedEfforts: []string{"max"},
		}},
	})
	account3 := kiroMetadataTestAccount(3, map[string]any{"claude-sonnet-5.5": "claude-sonnet-5.5"}, kiro.ModelCatalog{
		ModelIDs: []string{"claude-sonnet-5.5"},
		Models: []kiro.ModelMetadata{{
			ModelID: "claude-sonnet-5.5", RateMultiplier: kiroMetaFloat(9), RateUnit: kiroMetaString("Bogus"),
		}},
	})
	stale := kiroMetadataTestCatalogMap(t, &account3, kiro.ModelCatalog{
		ModelIDs: []string{"claude-sonnet-5.5"},
		Models: []kiro.ModelMetadata{{
			ModelID: "claude-sonnet-5.5", RateMultiplier: kiroMetaFloat(9), RateUnit: kiroMetaString("Bogus"),
		}},
	})
	stale["scope_fingerprint"] = "sha256:other"
	account3.Extra[kiroDetectedModelCatalogKey] = stale
	expired := kiroMetadataTestAccount(5, map[string]any{"claude-sonnet-5.5": "claude-sonnet-5.5"}, kiro.ModelCatalog{
		ModelIDs: []string{"claude-sonnet-5.5"},
		Models: []kiro.ModelMetadata{{
			ModelID: "claude-sonnet-5.5", RateMultiplier: kiroMetaFloat(8), RateUnit: kiroMetaString("Expired"),
		}},
	})
	expiredMap := kiroMetadataTestCatalogMap(t, &expired, kiro.ModelCatalog{
		ModelIDs: []string{"claude-sonnet-5.5"},
		Models: []kiro.ModelMetadata{{
			ModelID: "claude-sonnet-5.5", RateMultiplier: kiroMetaFloat(8), RateUnit: kiroMetaString("Expired"),
		}},
	})
	expiredMap["last_success_at"] = time.Now().Add(-25 * time.Hour).UTC().Format(time.RFC3339)
	expired.Extra[kiroDetectedModelCatalogKey] = expiredMap
	otherPlatform := Account{ID: 4, Platform: PlatformOpenAI, Credentials: map[string]any{"model_mapping": map[string]any{"claude-sonnet-5.5": "claude-sonnet-5.5"}}}

	repo := &kiroListRepoStub{
		byGroup: map[int64][]Account{groupID: {account1, account2, account3, expired, otherPlatform}},
		byID:    map[int64]*Account{1: &account1, 2: &account2, 3: &account3, 4: &otherPlatform, 5: &expired},
	}
	svc := &GatewayService{accountRepo: repo}

	// When
	metadata := svc.KiroModelListMetadataForGroup(context.Background(), &groupID, []string{"claude-sonnet-5.5", "alias", "plain"})

	// Then
	entry, ok := metadata["claude-sonnet-5.5"]
	require.True(t, ok)
	require.NotNil(t, entry.RateMultiplier)
	require.InDelta(t, 1.5, *entry.RateMultiplier, 1e-9)
	require.NotNil(t, entry.RateUnit)
	require.Equal(t, "Credit", *entry.RateUnit)
	require.Equal(t, []string{"low", "high"}, entry.SupportedEfforts)
	_, hasAlias := metadata["alias"]
	require.False(t, hasAlias, "custom aliases must not inherit upstream metadata")
	_, hasPlain := metadata["plain"]
	require.False(t, hasPlain)
}

func TestKiroModelListMetadataForGroup_ShadowUsesParentCatalog(t *testing.T) {
	groupID := int64(78)
	parent := kiroMetadataTestAccount(10, map[string]any{"claude-sonnet-5.5": "claude-sonnet-5.5"}, kiro.ModelCatalog{
		ModelIDs: []string{"claude-sonnet-5.5"},
		Models: []kiro.ModelMetadata{{
			ModelID: "claude-sonnet-5.5", RateMultiplier: kiroMetaFloat(1.3), RateUnit: kiroMetaString("Credit"),
		}},
	})
	parent.Extra[kiroDetectedModelCatalogKey] = kiroMetadataTestCatalogMap(t, &parent, kiro.ModelCatalog{
		ModelIDs: []string{"claude-sonnet-5.5"},
		Models: []kiro.ModelMetadata{{
			ModelID: "claude-sonnet-5.5", RateMultiplier: kiroMetaFloat(1.3), RateUnit: kiroMetaString("Credit"),
		}},
	})
	child := kiroMetadataTestAccount(11, map[string]any{"claude-sonnet-5.5": "claude-sonnet-5.5"}, kiro.ModelCatalog{})
	child.ParentAccountID = &parent.ID
	repo := &kiroListRepoStub{
		byGroup: map[int64][]Account{groupID: {child}},
		byID:    map[int64]*Account{parent.ID: &parent},
	}
	svc := &GatewayService{accountRepo: repo}

	metadata := svc.KiroModelListMetadataForGroup(context.Background(), &groupID, []string{"claude-sonnet-5.5"})
	require.Contains(t, metadata, "claude-sonnet-5.5")
	require.Equal(t, 1.3, *metadata["claude-sonnet-5.5"].RateMultiplier)
}

func TestKiroAccountAvailableModels_UsesCatalogAndFallback(t *testing.T) {
	account := kiroMetadataTestAccount(21, nil, kiro.ModelCatalog{
		ModelIDs: []string{"claude-sonnet-5.5", "plain"},
		Models: []kiro.ModelMetadata{{
			ModelID: "claude-sonnet-5.5", RateMultiplier: kiroMetaFloat(1.3), RateUnit: kiroMetaString("Credit"),
			SupportedEfforts: []string{"low", "high"},
		}},
	})
	account.Extra[kiroDetectedModelCatalogKey] = kiroMetadataTestCatalogMap(t, &account, kiro.ModelCatalog{
		ModelIDs: []string{"claude-sonnet-5.5", "plain"},
		Models: []kiro.ModelMetadata{{
			ModelID: "claude-sonnet-5.5", RateMultiplier: kiroMetaFloat(1.3), RateUnit: kiroMetaString("Credit"),
			SupportedEfforts: []string{"low", "high"},
		}},
	})
	entries := KiroAccountAvailableModels(&account)
	require.Equal(t, []string{"claude-sonnet-5.5", "plain"}, []string{entries[0].ID, entries[1].ID})
	require.Equal(t, 1.3, *entries[0].Metadata.RateMultiplier)
	require.Equal(t, "Credit", *entries[0].Metadata.RateUnit)
	require.Equal(t, []string{"low", "high"}, entries[0].Metadata.SupportedEfforts)
	require.Nil(t, entries[1].Metadata.RateMultiplier)

	noCatalog := kiroMetadataTestAccount(22, nil, kiro.ModelCatalog{})
	fallback := KiroAccountAvailableModels(&noCatalog)
	require.Len(t, fallback, len(kiro.Models))
	require.Equal(t, kiro.Models[0], fallback[0].ID)
	require.Nil(t, fallback[0].Metadata.RateMultiplier)
}
