package kiro

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const ListAvailableModelsOrigin = "AI_EDITOR"

func ListAvailableModelsHost(region string) string {
	return "q." + normalizedRegion(region) + ".amazonaws.com"
}

func ListAvailableModelsURL(region, profileARN, nextToken string) string {
	query := url.Values{"origin": []string{ListAvailableModelsOrigin}}
	if arn := strings.TrimSpace(profileARN); arn != "" {
		query.Set("profileArn", arn)
	}
	if nextToken != "" {
		query.Set("nextToken", nextToken)
	}
	return "https://" + ListAvailableModelsHost(region) + "/ListAvailableModels?" + query.Encode()
}

func NewListAvailableModelsRequest(ctx context.Context, region, profileARN, accessToken, nextToken string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ListAvailableModelsURL(region, profileARN, nextToken), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(accessToken))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("x-amzn-codewhisperer-optout", "true")
	req.Header.Set("x-amzn-kiro-agent-mode", "vibe")
	req.Header.Set("amz-sdk-invocation-id", uuid.NewString())
	req.Header.Set("amz-sdk-request", "attempt=1; max=1")
	return req, nil
}

type AvailableModel struct {
	ModelID                            string   `json:"modelId"`
	ModelName                          string   `json:"modelName"`
	Description                        string   `json:"description"`
	RateMultiplier                     float64  `json:"rateMultiplier"`
	RateUnit                           string   `json:"rateUnit"`
	AvailableOrigins                   []string `json:"availableOrigins"`
	AdditionalModelRequestFieldsSchema any      `json:"additionalModelRequestFieldsSchema"`

	rateMultiplierPresent bool
	rateUnitPresent       bool
}

// ModelMetadata is the per-model metadata persisted in the account's Kiro
// model catalog and exposed by the gateway/admin model listings.
type ModelMetadata struct {
	ModelID          string   `json:"model_id"`
	RateMultiplier   *float64 `json:"rate_multiplier,omitempty"`
	RateUnit         *string  `json:"rate_unit,omitempty"`
	SupportedEfforts []string `json:"supported_efforts,omitempty"`
}

func (m *AvailableModel) UnmarshalJSON(data []byte) error {
	var wire struct {
		ModelID                            string   `json:"modelId"`
		ModelName                          string   `json:"modelName"`
		Description                        string   `json:"description"`
		RateMultiplier                     *float64 `json:"rateMultiplier"`
		RateUnit                           *string  `json:"rateUnit"`
		AvailableOrigins                   []string `json:"availableOrigins"`
		AdditionalModelRequestFieldsSchema any      `json:"additionalModelRequestFieldsSchema"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*m = AvailableModel{
		ModelID: wire.ModelID, ModelName: wire.ModelName, Description: wire.Description,
		AvailableOrigins:                   wire.AvailableOrigins,
		AdditionalModelRequestFieldsSchema: wire.AdditionalModelRequestFieldsSchema,
	}
	if wire.RateMultiplier != nil {
		m.RateMultiplier = *wire.RateMultiplier
		m.rateMultiplierPresent = true
	}
	if wire.RateUnit != nil {
		m.RateUnit = *wire.RateUnit
		m.rateUnitPresent = true
	}
	return nil
}

func (m AvailableModel) MarshalJSON() ([]byte, error) {
	wire := map[string]any{
		"modelId":     m.ModelID,
		"modelName":   m.ModelName,
		"description": m.Description,
	}
	if len(m.AvailableOrigins) > 0 {
		wire["availableOrigins"] = m.AvailableOrigins
	}
	if m.rateMultiplierPresent || m.RateMultiplier != 0 {
		wire["rateMultiplier"] = m.RateMultiplier
	}
	if m.rateUnitPresent || m.RateUnit != "" {
		wire["rateUnit"] = m.RateUnit
	}
	if m.AdditionalModelRequestFieldsSchema != nil {
		wire["additionalModelRequestFieldsSchema"] = m.AdditionalModelRequestFieldsSchema
	}
	return json.Marshal(wire)
}

func (m AvailableModel) hasRateMultiplier() bool {
	return m.rateMultiplierPresent || m.RateMultiplier != 0
}

func (m AvailableModel) hasRateUnit() bool {
	return m.rateUnitPresent || m.RateUnit != ""
}

// SupportedEfforts returns the output_config.effort values declared by the
// upstream additionalModelRequestFieldsSchema, preserving upstream order.
func (m AvailableModel) SupportedEfforts() []string {
	return supportedEffortsFromSchema(m.AdditionalModelRequestFieldsSchema)
}

func supportedEffortsFromSchema(schema any) []string {
	object, ok := schema.(map[string]any)
	if !ok {
		return nil
	}
	properties, ok := object["properties"].(map[string]any)
	if !ok {
		return nil
	}
	outputConfig, ok := properties["output_config"].(map[string]any)
	if !ok {
		return nil
	}
	outputProperties, ok := outputConfig["properties"].(map[string]any)
	if !ok {
		return nil
	}
	effort, ok := outputProperties["effort"].(map[string]any)
	if !ok {
		return nil
	}
	switch items := effort["enum"].(type) {
	case []any:
		efforts := make([]string, 0, len(items))
		for _, item := range items {
			if value, ok := item.(string); ok {
				efforts = append(efforts, value)
			}
		}
		return efforts
	case []string:
		return append([]string(nil), items...)
	default:
		return nil
	}
}

// NormalizeCatalogModelID is the canonical key used for catalog comparisons.
func NormalizeCatalogModelID(modelID string) string {
	return strings.ToLower(strings.TrimSpace(modelID))
}

// Metadata converts an upstream model into the persisted catalog metadata.
func (m AvailableModel) Metadata() ModelMetadata {
	metadata := ModelMetadata{ModelID: NormalizeCatalogModelID(m.ModelID), SupportedEfforts: cloneStrings(m.SupportedEfforts())}
	if m.hasRateMultiplier() {
		value := m.RateMultiplier
		metadata.RateMultiplier = &value
	}
	if m.hasRateUnit() {
		value := m.RateUnit
		metadata.RateUnit = &value
	}
	return metadata
}

func cloneStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	return append([]string(nil), values...)
}

// MergeModelMetadata merges metadata for the same model from multiple
// credentials: the maximum rate multiplier wins, the first non-empty rate unit
// wins, and supported efforts come from the first entry that declares them.
func MergeModelMetadata(target *ModelMetadata, incoming ModelMetadata) {
	if incoming.RateMultiplier != nil {
		if target.RateMultiplier == nil || *incoming.RateMultiplier > *target.RateMultiplier {
			value := *incoming.RateMultiplier
			target.RateMultiplier = &value
		}
	}
	if (target.RateUnit == nil || *target.RateUnit == "") && incoming.RateUnit != nil && *incoming.RateUnit != "" {
		value := *incoming.RateUnit
		target.RateUnit = &value
	}
	if len(target.SupportedEfforts) == 0 && len(incoming.SupportedEfforts) > 0 {
		target.SupportedEfforts = cloneStrings(incoming.SupportedEfforts)
	}
}

func mergeAvailableModels(target *AvailableModel, incoming AvailableModel) {
	if incoming.hasRateMultiplier() {
		if !target.hasRateMultiplier() || incoming.RateMultiplier > target.RateMultiplier {
			target.RateMultiplier = incoming.RateMultiplier
			target.rateMultiplierPresent = true
		}
	}
	if strings.TrimSpace(target.RateUnit) == "" && incoming.hasRateUnit() && strings.TrimSpace(incoming.RateUnit) != "" {
		target.RateUnit = incoming.RateUnit
		target.rateUnitPresent = true
	}
	if target.AdditionalModelRequestFieldsSchema == nil && incoming.AdditionalModelRequestFieldsSchema != nil {
		target.AdditionalModelRequestFieldsSchema = incoming.AdditionalModelRequestFieldsSchema
	}
	if target.ModelName == "" {
		target.ModelName = incoming.ModelName
	}
	if target.Description == "" {
		target.Description = incoming.Description
	}
}

func ModelMetadataFromAvailableModels(models []AvailableModel) []ModelMetadata {
	if len(models) == 0 {
		return nil
	}
	metadata := make([]ModelMetadata, 0, len(models))
	for _, model := range models {
		metadata = append(metadata, model.Metadata())
	}
	return metadata
}

func AvailableModelIDs(models []AvailableModel) []string {
	if len(models) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(models))
	ids := make([]string, 0, len(models))
	for _, model := range models {
		id := NormalizeCatalogModelID(model.ModelID)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

type ListAvailableModelsResponse struct {
	DefaultModel *AvailableModel   `json:"defaultModel"`
	Models       *[]AvailableModel `json:"models"`
	NextToken    *string           `json:"nextToken"`
}

type CatalogFetchError struct{ Code string }

func (e *CatalogFetchError) Error() string {
	return "kiro model catalog: " + e.Code
}

type CatalogHTTPError struct {
	StatusCode int
	RetryAfter time.Duration
}

func (e *CatalogHTTPError) Error() string {
	return fmt.Sprintf("kiro model catalog returned HTTP %d", e.StatusCode)
}

var catalogNow = time.Now

// ParseRetryAfter parses RFC 9110 §10.2.3: Retry-After = HTTP-date / delay-seconds.
func ParseRetryAfter(headerValue string, now time.Time) (time.Duration, bool) {
	raw := strings.TrimSpace(headerValue)
	if raw == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseUint(raw, 10, 64); err == nil {
		if seconds > uint64((1<<63-1)/time.Second) {
			return 0, false
		}
		return time.Duration(seconds) * time.Second, true
	}
	if t, err := http.ParseTime(raw); err == nil {
		if d := t.Sub(now); d > 0 {
			return d, true
		}
		return 0, true
	}
	return 0, false
}

func ParseListAvailableModelsPage(body []byte) (ListAvailableModelsResponse, error) {
	var page ListAvailableModelsResponse
	if err := json.Unmarshal(body, &page); err != nil {
		return ListAvailableModelsResponse{}, &CatalogFetchError{Code: "decode"}
	}
	if page.Models == nil {
		return ListAvailableModelsResponse{}, &CatalogFetchError{Code: "missing_models_field"}
	}
	for _, model := range *page.Models {
		if strings.TrimSpace(model.ModelID) == "" {
			return ListAvailableModelsResponse{}, &CatalogFetchError{Code: "malformed_model"}
		}
	}
	return page, nil
}

func CollectAvailableModels(ctx context.Context, doPage func(ctx context.Context, nextToken string) ([]byte, int, http.Header, error)) ([]string, error) {
	models, err := CollectAvailableModelDetails(ctx, doPage)
	if err != nil {
		return nil, err
	}
	return AvailableModelIDs(models), nil
}

func CollectAvailableModelDetails(ctx context.Context, doPage func(ctx context.Context, nextToken string) ([]byte, int, http.Header, error)) (models []AvailableModel, err error) {
	completedPages := 0
	defer func() {
		if err == nil || completedPages == 0 {
			return
		}
		var fetchErr *CatalogFetchError
		if errors.As(err, &fetchErr) && fetchErr.Code == "pagination_limit" {
			return
		}
		err = errors.Join(&CatalogFetchError{Code: "pagination_incomplete"}, err)
	}()
	seenTokens := make(map[string]struct{})
	seenModels := make(map[string]AvailableModel)
	nextToken := ""
	for completedPages < 10 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		body, status, headers, err := doPage(ctx, nextToken)
		if err != nil {
			return nil, err
		}
		if status < 200 || status >= 300 {
			httpErr := &CatalogHTTPError{StatusCode: status}
			if status == http.StatusTooManyRequests {
				if retryAfter, ok := ParseRetryAfter(headers.Get("Retry-After"), catalogNow()); ok {
					httpErr.RetryAfter = retryAfter
				}
			}
			return nil, httpErr
		}
		page, err := ParseListAvailableModelsPage(body)
		if err != nil {
			return nil, err
		}
		for _, model := range *page.Models {
			id := NormalizeCatalogModelID(model.ModelID)
			model.ModelID = id
			if existing, ok := seenModels[id]; ok {
				mergeAvailableModels(&existing, model)
				seenModels[id] = existing
			} else {
				seenModels[id] = model
			}
			if len(seenModels) > 500 {
				return nil, &CatalogFetchError{Code: "pagination_limit"}
			}
		}
		completedPages++
		if page.NextToken == nil || *page.NextToken == "" {
			ids := make([]string, 0, len(seenModels))
			for id := range seenModels {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			models := make([]AvailableModel, 0, len(ids))
			for _, id := range ids {
				models = append(models, seenModels[id])
			}
			return models, nil
		}
		nextToken = *page.NextToken
		if _, exists := seenTokens[nextToken]; exists {
			return nil, &CatalogFetchError{Code: "pagination_limit"}
		}
		seenTokens[nextToken] = struct{}{}
	}
	return nil, &CatalogFetchError{Code: "pagination_limit"}
}
