package kiro

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseListAvailableModelsPage_ExposesRateAndEfforts(t *testing.T) {
	body := []byte(`{
		"models": [
			{
				"modelId": "claude-sonnet-5.5",
				"rateMultiplier": 1.3,
				"rateUnit": "Credit",
				"additionalModelRequestFieldsSchema": {
					"type": "object",
					"properties": {
						"output_config": {
							"type": "object",
							"properties": {
								"effort": {"type": "string", "enum": ["low", "medium", "high", "xhigh", "max"]}
							}
						}
					}
				}
			},
			{
				"modelId": "auto",
				"rateMultiplier": 1.0,
				"rateUnit": "Credit",
				"additionalModelRequestFieldsSchema": null
			},
			{"modelId": "plain"},
			{"modelId": "no-effort-enum", "additionalModelRequestFieldsSchema": {"type": "object", "properties": {"thinking": {}}}}
		]
	}`)
	page, err := ParseListAvailableModelsPage(body)
	require.NoError(t, err)
	require.Len(t, *page.Models, 4)

	sonnet := (*page.Models)[0]
	require.Equal(t, 1.3, sonnet.RateMultiplier)
	require.True(t, sonnet.hasRateMultiplier())
	require.Equal(t, "Credit", sonnet.RateUnit)
	require.True(t, sonnet.hasRateUnit())
	require.Equal(t, []string{"low", "medium", "high", "xhigh", "max"}, sonnet.SupportedEfforts())
	metadata := sonnet.Metadata()
	require.NotNil(t, metadata.RateMultiplier)
	require.InDelta(t, 1.3, *metadata.RateMultiplier, 1e-9)
	require.NotNil(t, metadata.RateUnit)
	require.Equal(t, "Credit", *metadata.RateUnit)
	require.Equal(t, []string{"low", "medium", "high", "xhigh", "max"}, metadata.SupportedEfforts)

	auto := (*page.Models)[1]
	require.True(t, auto.hasRateMultiplier())
	require.Equal(t, 1.0, auto.RateMultiplier)
	require.Empty(t, auto.SupportedEfforts())

	plain := (*page.Models)[2]
	require.False(t, plain.hasRateMultiplier())
	require.False(t, plain.hasRateUnit())
	require.Nil(t, plain.Metadata().RateMultiplier)
	require.Nil(t, plain.Metadata().RateUnit)
	require.Empty(t, plain.SupportedEfforts())

	noEnum := (*page.Models)[3]
	require.Empty(t, noEnum.SupportedEfforts())
}

func TestCollectAvailableModelDetails_PaginationMergesMetadata(t *testing.T) {
	page1 := []byte(`{"models":[
		{"modelId":" B ","rateMultiplier":1.0,"rateUnit":"","additionalModelRequestFieldsSchema":{"properties":{"output_config":{"properties":{"effort":{"enum":["low","high"]}}}}}},
		{"modelId":"plain"}
	],"nextToken":"page2"}`)
	page2 := []byte(`{"models":[
		{"modelId":"b","rateMultiplier":1.5,"rateUnit":"Credit","additionalModelRequestFieldsSchema":{"properties":{"output_config":{"properties":{"effort":{"enum":["max"]}}}}}},
		{"modelId":"a"}
	]}`)
	calls := 0
	models, err := CollectAvailableModelDetails(context.Background(), func(_ context.Context, token string) ([]byte, int, http.Header, error) {
		calls++
		if calls == 1 {
			require.Empty(t, token)
			return page1, http.StatusOK, nil, nil
		}
		require.Equal(t, "page2", token)
		return page2, http.StatusOK, nil, nil
	})
	require.NoError(t, err)
	require.Equal(t, 2, calls)
	require.Len(t, models, 3)
	require.Equal(t, []string{"a", "b", "plain"}, AvailableModelIDs(models))

	merged := models[1]
	require.Equal(t, "b", merged.ModelID)
	require.Equal(t, 1.5, merged.RateMultiplier)
	require.Equal(t, "Credit", merged.RateUnit)
	require.Equal(t, []string{"low", "high"}, merged.SupportedEfforts(), "first non-nil schema wins")

	ids, err := CollectAvailableModels(context.Background(), func(_ context.Context, token string) ([]byte, int, http.Header, error) {
		if token == "" {
			return page1, http.StatusOK, nil, nil
		}
		return page2, http.StatusOK, nil, nil
	})
	require.NoError(t, err)
	require.Equal(t, []string{"a", "b", "plain"}, ids)
}

func TestModelCatalogSupportedEfforts_NormalizedLookupAndJSONShape(t *testing.T) {
	catalog := ModelCatalog{
		Models: []ModelMetadata{
			{ModelID: "claude-sonnet-5.5", SupportedEfforts: []string{"low", "high"}},
			{ModelID: "auto"},
		},
	}
	require.Equal(t, []string{"low", "high"}, catalog.SupportedEfforts(" Claude-Sonnet-5-5 "))
	require.Equal(t, []string{"low", "high"}, catalog.SupportedEfforts("claude-sonnet-5.5"))
	require.Empty(t, catalog.SupportedEfforts("auto"))
	require.Empty(t, catalog.SupportedEfforts("missing"))

	raw, err := json.Marshal(catalog)
	require.NoError(t, err)
	var wire map[string]any
	require.NoError(t, json.Unmarshal(raw, &wire))
	models, ok := wire["models"].([]any)
	require.True(t, ok)
	require.Len(t, models, 2)
	first, ok := models[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "claude-sonnet-5.5", first["model_id"])
	require.Equal(t, []any{"low", "high"}, first["supported_efforts"])
	_, hasRate := first["rate_multiplier"]
	require.False(t, hasRate)
	second, ok := models[1].(map[string]any)
	require.True(t, ok)
	_, hasEfforts := second["supported_efforts"]
	require.False(t, hasEfforts)
}
