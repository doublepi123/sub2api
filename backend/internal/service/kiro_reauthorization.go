package service

// KiroReauthorizationCredentials preserves account settings but never borrows
// another organization's token endpoint or client credentials during re-login.
func KiroReauthorizationCredentials(existing, incoming map[string]any) map[string]any {
	isOrganization := func(creds map[string]any) bool {
		return creds["auth_method"] == "external_idp" || creds["auth_method"] == "awsidc" ||
			creds["start_url"] != nil || creds["token_endpoint"] != nil
	}
	method, _ := incoming["auth_method"].(string)
	if method == "" || (!isOrganization(existing) && !isOrganization(incoming)) {
		return MergeCredentials(existing, incoming)
	}
	// Explicit empty values survive the later sensitive-credential merge.
	for _, key := range []string{
		"client_id", "client_secret", "client_secret_expires_at", "token_endpoint", "issuer_url",
		"scopes", "start_url", "profile_arn", "email", "provider", "access_token", "id_token",
	} {
		_, provided := incoming[key]
		if _, stale := existing[key]; stale && !provided {
			incoming[key] = ""
		}
	}
	return MergeCredentials(existing, incoming)
}
