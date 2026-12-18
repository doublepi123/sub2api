package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

type kiroAvailableModel struct {
	claude.Model
	service.KiroModelListMetadata
}

func kiroAccountAvailableModels(account *service.Account) []kiroAvailableModel {
	entries := service.KiroAccountAvailableModels(account)
	models := make([]kiroAvailableModel, 0, len(entries))
	for _, entry := range entries {
		models = append(models, kiroAvailableModel{
			Model: claude.Model{
				ID:          entry.ID,
				Type:        "model",
				DisplayName: entry.ID,
				CreatedAt:   "2024-01-01T00:00:00Z",
			},
			KiroModelListMetadata: entry.Metadata,
		})
	}
	return models
}
