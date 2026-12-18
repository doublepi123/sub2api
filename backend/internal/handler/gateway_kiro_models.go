package handler

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// kiroGatewayModel keeps the existing Anthropic-style model list shape while
// optionally exposing Kiro's upstream billing/reasoning metadata.
type kiroGatewayModel struct {
	claude.Model
	service.KiroModelListMetadata
}

func (h *GatewayHandler) writeKiroModelsList(c *gin.Context, groupID *int64, modelIDs []string) {
	var metadata map[string]service.KiroModelListMetadata
	if h != nil && h.gatewayService != nil {
		metadata = h.gatewayService.KiroModelListMetadataForGroup(c.Request.Context(), groupID, modelIDs)
	}
	models := make([]kiroGatewayModel, 0, len(modelIDs))
	for _, modelID := range modelIDs {
		models = append(models, kiroGatewayModel{
			Model: claude.Model{
				ID:          modelID,
				Type:        "model",
				DisplayName: modelID,
				CreatedAt:   "2024-01-01T00:00:00Z",
			},
			KiroModelListMetadata: metadata[modelID],
		})
	}
	writeModelsListResponse(c, models)
}
