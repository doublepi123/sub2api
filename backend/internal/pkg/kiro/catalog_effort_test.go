package kiro

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCatalogEffortOverridesLegacyModelRules(t *testing.T) {
	for _, tc := range []struct {
		model   string
		efforts []string
		want    string
	}{
		{"future-model", []string{"medium", "xhigh"}, "xhigh"},
		{"claude-sonnet-4.6", []string{"high", "xhigh"}, "xhigh"},
		{"claude-opus-4.8", []string{"low", "high"}, "high"},
		{"future-model", []string{"medium"}, "medium"},
		{"claude-sonnet-4.6", nil, "high"},
	} {
		body := []byte(`{"output_config":{"effort":"xhigh"},"messages":[{"role":"user","content":"hi"}]}`)
		built, err := BuildRequestWithEfforts(body, tc.model, "arn:test", "", tc.efforts)
		require.NoError(t, err)
		var payload map[string]any
		require.NoError(t, json.Unmarshal(built.Payload, &payload))
		require.Equal(t, map[string]any{"output_config": map[string]any{"effort": tc.want}}, payload["additionalModelRequestFields"], tc.model)
	}
}
