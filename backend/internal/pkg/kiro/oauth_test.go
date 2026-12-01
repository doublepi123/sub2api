package kiro

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNormalizeRegion(t *testing.T) {
	region, err := NormalizeRegion("  ")
	require.NoError(t, err)
	require.Equal(t, DefaultRegion, region)

	region, err = NormalizeRegion("eu-central-1")
	require.NoError(t, err)
	require.Equal(t, "eu-central-1", region)

	_, err = NormalizeRegion("us-east-1/extra")
	require.Error(t, err)
	_, err = NormalizeRegion("US-EAST-1")
	require.Error(t, err)
}

func TestBuildAuthorizationURLUsesBuilderIDCallback(t *testing.T) {
	verifier, err := GenerateCodeVerifier()
	require.NoError(t, err)
	challenge := GenerateCodeChallenge(verifier)
	sum := sha256.Sum256([]byte(verifier))
	require.Equal(t, base64.RawURLEncoding.EncodeToString(sum[:]), challenge)

	authURL, err := BuildAuthorizationURL("us-east-1", "client-1", CallbackRedirectURI, "state-1", challenge)
	require.NoError(t, err)
	parsed, err := url.Parse(authURL)
	require.NoError(t, err)
	require.Equal(t, "https", parsed.Scheme)
	require.Equal(t, "oidc.us-east-1.amazonaws.com", parsed.Host)
	require.Equal(t, "/authorize", parsed.Path)
	query := parsed.Query()
	require.Equal(t, "code", query.Get("response_type"))
	require.Equal(t, "client-1", query.Get("client_id"))
	require.Equal(t, CallbackRedirectURI, query.Get("redirect_uri"))
	require.Equal(t, strings.Join(BuilderIDScopes(), ","), query.Get("scopes"))
	require.Equal(t, "state-1", query.Get("state"))
	require.Equal(t, challenge, query.Get("code_challenge"))
	require.Equal(t, "S256", query.Get("code_challenge_method"))
}

func TestNewRegisterClientRequestUsesLoopbackRedirect(t *testing.T) {
	req := NewRegisterClientRequest()
	require.Equal(t, BuilderIDClientName, req.ClientName)
	require.Equal(t, "public", req.ClientType)
	require.Equal(t, BuilderIDIssuerURL, req.IssuerURL)
	require.Equal(t, []string{"authorization_code", "refresh_token"}, req.GrantTypes)
	require.Equal(t, []string{RegisteredRedirectURI, CallbackRedirectURI}, req.RedirectUris)
	require.NotEmpty(t, req.Scopes)
}

func TestBuildSocialAuthorizationURL(t *testing.T) {
	authURL, err := BuildSocialAuthorizationURL("eu-central-1", "", "state-1", "challenge-1")
	require.NoError(t, err)
	parsed, err := url.Parse(authURL)
	require.NoError(t, err)
	require.Equal(t, "https", parsed.Scheme)
	require.Equal(t, "prod.eu-central-1.auth.desktop.kiro.dev", parsed.Host)
	require.Equal(t, "/login", parsed.Path)
	query := parsed.Query()
	require.Equal(t, SocialIDPGoogle, query.Get("idp"))
	require.Equal(t, "challenge-1", query.Get("code_challenge"))
	require.Equal(t, "S256", query.Get("code_challenge_method"))
	require.Equal(t, "state-1", query.Get("state"))
	require.Equal(t, "http://localhost:3128/oauth/callback", query.Get("redirect_uri"))
	require.Equal(t, "https://prod.us-east-1.auth.desktop.kiro.dev/oauth/token", SocialTokenURL(""))
}

func TestSocialTokenRequestUsesSnakeCase(t *testing.T) {
	body, err := json.Marshal(NewSocialTokenRequest("code-1", "verifier-1", ""))
	require.NoError(t, err)
	require.JSONEq(t, `{"code":"code-1","code_verifier":"verifier-1","redirect_uri":"http://localhost:3128/oauth/callback"}`, string(body))
}

func TestParseAuthorizationInput(t *testing.T) {
	code, state := ParseAuthorizationInput("http://127.0.0.1:19876/oauth/callback?code=abc&state=state-1")
	require.Equal(t, "abc", code)
	require.Equal(t, "state-1", state)

	code, state = ParseAuthorizationInput("?code=abc&state=state-2")
	require.Equal(t, "abc", code)
	require.Equal(t, "state-2", state)

	code, state = ParseAuthorizationInput("bare-code")
	require.Equal(t, "bare-code", code)
	require.Empty(t, state)
}

func TestNewListAvailableProfilesRequest(t *testing.T) {
	req, err := NewListAvailableProfilesRequest(context.Background(), "eu-west-1", "access-token", "abc")
	require.NoError(t, err)
	require.Equal(t, http.MethodPost, req.Method)
	require.Equal(t, "https://q.eu-west-1.amazonaws.com/", req.URL.String())
	require.Equal(t, "Bearer access-token", req.Header.Get("Authorization"))
	require.Equal(t, ListAvailableProfilesTarget, req.Header.Get("x-amz-target"))
	require.Equal(t, "application/x-amz-json-1.0", req.Header.Get("Content-Type"))
	body, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	require.JSONEq(t, `{}`, string(body))
	require.Contains(t, req.Header.Get("User-Agent"), "KiroIDE-")
}

func TestProfileARNFromListAvailableProfiles(t *testing.T) {
	require.Equal(t, "arn:one", ProfileARNFromListAvailableProfiles([]byte(`{"profiles":[{"arn":"arn:one"}]}`)))
	require.Equal(t, "arn:two", ProfileARNFromListAvailableProfiles([]byte(`{"profiles":[{"profileArn":"arn:two"}]}`)))
	require.Equal(t, "arn:top", ProfileARNFromListAvailableProfiles([]byte(`{"profileArn":"arn:top"}`)))
	require.Empty(t, ProfileARNFromListAvailableProfiles([]byte(`not-json`)))
}
