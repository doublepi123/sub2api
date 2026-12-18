package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestKiroReauthorizationReplacesOrganizationCredentials(t *testing.T) {
	old := map[string]any{"auth_method": "awsidc", "client_secret": "old", "start_url": "old-url", "model_mapping": "kept", "profile_arn": "old-profile"}
	fresh := map[string]any{"auth_method": "external_idp", "client_id": "new", "token_endpoint": "new-url", "refresh_token": "new-token"}
	merged := MergePreservingSensitiveCreds(old, KiroReauthorizationCredentials(old, fresh))
	require.Equal(t, "new-url", merged["token_endpoint"])
	require.Equal(t, "kept", merged["model_mapping"])
	require.Empty(t, merged["client_secret"])
	require.Empty(t, merged["profile_arn"])
	require.Empty(t, merged["start_url"])
	require.Equal(t, "old", old["client_secret"])
	social := KiroReauthorizationCredentials(merged, map[string]any{"auth_method": "social", "refresh_token": "social-token"})
	require.Empty(t, social["token_endpoint"])
	require.Empty(t, social["client_id"])
}
