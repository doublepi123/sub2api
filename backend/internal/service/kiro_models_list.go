package service

import (
	"context"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/kiro"
)

// KiroModelListMetadata is the upstream-declared billing/reasoning metadata
// attached to a listed Kiro model. Empty fields are omitted from JSON.
type KiroModelListMetadata struct {
	RateMultiplier   *float64 `json:"rate_multiplier,omitempty"`
	RateUnit         *string  `json:"rate_unit,omitempty"`
	SupportedEfforts []string `json:"supported_efforts,omitempty"`
}

// KiroAccountModel is a single account-scoped Kiro model entry used by the
// admin available-models endpoint.
type KiroAccountModel struct {
	ID       string
	Metadata KiroModelListMetadata
}

func (m *KiroModelListMetadata) merge(metadata kiro.ModelMetadata) {
	if metadata.RateMultiplier != nil {
		if m.RateMultiplier == nil || *metadata.RateMultiplier > *m.RateMultiplier {
			value := *metadata.RateMultiplier
			m.RateMultiplier = &value
		}
	}
	if (m.RateUnit == nil || *m.RateUnit == "") && metadata.RateUnit != nil && *metadata.RateUnit != "" {
		value := *metadata.RateUnit
		m.RateUnit = &value
	}
	if len(m.SupportedEfforts) == 0 && len(metadata.SupportedEfforts) > 0 {
		m.SupportedEfforts = append([]string(nil), metadata.SupportedEfforts...)
	}
}

func (m KiroModelListMetadata) empty() bool {
	return m.RateMultiplier == nil && m.RateUnit == nil && len(m.SupportedEfforts) == 0
}

// KiroAccountModelCatalog returns the account's detected catalog only when it
// is authoritative and still matches the account's current credential scope.
func KiroAccountModelCatalog(account *Account) (kiro.ModelCatalog, bool) {
	if account == nil {
		return kiro.ModelCatalog{}, false
	}
	catalog, ok := account.kiroModelCatalog()
	if !ok || !catalog.Authoritative() {
		return kiro.ModelCatalog{}, false
	}
	if catalog.ScopeFingerprint != account.kiroCatalogScopeFingerprint() {
		return kiro.ModelCatalog{}, false
	}
	if catalog.EffectiveState(time.Now()) != kiro.CatalogStateReady {
		return kiro.ModelCatalog{}, false
	}
	return catalog, true
}

func kiroCatalogMetadataFor(catalog kiro.ModelCatalog, modelID string) (kiro.ModelMetadata, bool) {
	return catalog.ModelMetadataFor(modelID)
}

// KiroModelListMetadataForGroup aggregates upstream model metadata from every
// schedulable Kiro account in the group/platform listing scope. The same model
// reported by multiple credentials keeps the maximum multiplier and the first
// non-empty rate unit/effort declaration.
func (s *GatewayService) KiroModelListMetadataForGroup(ctx context.Context, groupID *int64, modelIDs []string) map[string]KiroModelListMetadata {
	if s == nil || s.accountRepo == nil || len(modelIDs) == 0 {
		return nil
	}
	accounts, err := s.listModelCatalogAccounts(ctx, groupID)
	if err != nil || len(accounts) == 0 {
		return nil
	}
	result := make(map[string]KiroModelListMetadata)
	for i := range accounts {
		account := &accounts[i]
		if account.Platform != PlatformKiro {
			continue
		}
		subject := s.kiroCatalogSubject(ctx, account)
		catalog, ok := KiroAccountModelCatalog(subject)
		if !ok || len(catalog.Models) == 0 {
			continue
		}
		for _, publicID := range modelIDs {
			upstreamID := kiroUpstreamModel(account, publicID)
			// Upstream metadata belongs to the upstream model ID only; custom
			// public aliases configured by an operator do not inherit it.
			if kiro.NormalizeCatalogModelID(publicID) != kiro.NormalizeCatalogModelID(upstreamID) {
				continue
			}
			metadata, ok := kiroCatalogMetadataFor(catalog, upstreamID)
			if !ok {
				continue
			}
			entry := result[publicID]
			entry.merge(metadata)
			if !entry.empty() {
				result[publicID] = entry
			}
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// KiroAccountAvailableModels returns the account-scoped model list for the
// admin dialog. When an authoritative catalog exists its model IDs are used;
// otherwise the static Kiro model catalog is returned. Metadata is attached
// whenever available.
func KiroAccountAvailableModels(account *Account) []KiroAccountModel {
	catalog, hasCatalog := KiroAccountModelCatalog(account)
	ids := make([]string, 0)
	if hasCatalog {
		seen := make(map[string]struct{})
		for _, id := range catalog.ModelIDs {
			normalized := kiro.NormalizeCatalogModelID(id)
			if normalized == "" {
				continue
			}
			if _, ok := seen[normalized]; ok {
				continue
			}
			seen[normalized] = struct{}{}
			ids = append(ids, id)
		}
		if len(ids) == 0 {
			for _, metadata := range catalog.Models {
				normalized := kiro.NormalizeCatalogModelID(metadata.ModelID)
				if normalized == "" {
					continue
				}
				if _, ok := seen[normalized]; ok {
					continue
				}
				seen[normalized] = struct{}{}
				ids = append(ids, metadata.ModelID)
			}
		}
	}
	if len(ids) == 0 {
		ids = append(ids, kiro.Models...)
	}
	out := make([]KiroAccountModel, 0, len(ids))
	for _, id := range ids {
		entry := KiroAccountModel{ID: id}
		if hasCatalog {
			if metadata, ok := kiroCatalogMetadataFor(catalog, id); ok {
				entry.Metadata.merge(metadata)
			}
		}
		out = append(out, entry)
	}
	return out
}
