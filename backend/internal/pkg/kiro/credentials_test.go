package kiro

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExternalIDPEndpointFamilyAllowlist(t *testing.T) {
	for _, raw := range []string{
		"https://login.microsoftonline.com/tenant/v2.0",
		"https://login.microsoftonline.us/tenant/v2.0",
		"https://login.microsoftonline.cn/tenant/v2.0",
		"https://example.okta.com/oauth2/default",
		"https://example.oktapreview.com/oauth2/default",
		"https://example.okta-emea.com/oauth2/default",
	} {
		t.Run(raw, func(t *testing.T) {
			family, err := ExternalIDPEndpointFamily(raw)
			require.NoError(t, err)
			if strings.Contains(raw, "microsoftonline") {
				require.Equal(t, "microsoft", family)
			} else {
				require.Equal(t, "okta", family)
			}
		})
	}
	for _, raw := range []string{
		"http://login.microsoftonline.com/tenant/v2.0",
		"https://127.0.0.1/token",
		"https://[::1]/token",
		"https://evil.example.com/token",
		"https://evil-microsoftonline.com/token",
		"https://microsoftonline.com/token",
		"https://user@login.microsoftonline.com/token",
		"not-a-url",
	} {
		t.Run("reject_"+raw, func(t *testing.T) {
			_, err := ExternalIDPEndpointFamily(raw)
			require.Error(t, err)
			require.Error(t, ValidateExternalIDPEndpoint(raw))
		})
	}
}

func TestNormalizeAuthMethodAndTokenTypeHeader(t *testing.T) {
	require.Equal(t, AuthMethodExternalIDP, NormalizeAuthMethod("external_idp", ""))
	require.Equal(t, AuthMethodExternalIDP, NormalizeAuthMethod("azuread", ""))
	require.Equal(t, AuthMethodExternalIDP, NormalizeAuthMethod("social", "https://login.microsoftonline.com/t/token"))
	require.Equal(t, AuthMethodIDC, NormalizeAuthMethod("builder-id", ""))
	require.Equal(t, AuthMethodIDC, NormalizeAuthMethod("iam", ""))
	require.Equal(t, AuthMethodSocial, NormalizeAuthMethod("google", ""))
	require.Equal(t, AuthMethodAPIKey, NormalizeAuthMethod("apikey", ""))

	require.Equal(t, "EXTERNAL_IDP", TokenTypeHeader("external_idp", ""))
	require.Equal(t, "EXTERNAL_IDP", TokenTypeHeader("", "https://example.okta.com/token"))
	require.Equal(t, "API_KEY", TokenTypeHeader("api_key", ""))
	require.Empty(t, TokenTypeHeader("idc", ""))
}

func TestProviderInferenceAndStartURLValidation(t *testing.T) {
	require.Equal(t, "Okta", ExternalIDPProvider("https://example.okta.com/oauth2/default"))
	require.Equal(t, "AzureAD", ExternalIDPProvider("https://login.microsoftonline.com/tenant/v2.0"))
	require.Equal(t, "BuilderId", IDCProvider(BuilderIDIssuerURL))
	require.Equal(t, "Enterprise", IDCProvider("https://example.awsapps.com/start"))

	start, err := ValidateStartURL("")
	require.NoError(t, err)
	require.Equal(t, BuilderIDIssuerURL, start)
	start, err = ValidateStartURL(" https://example.awsapps.com/start ")
	require.NoError(t, err)
	require.Equal(t, "https://example.awsapps.com/start", start)
	_, err = ValidateStartURL("http://example.awsapps.com/start")
	require.Error(t, err)
}

func TestBuildPortalURLAndExternalIDPAuthorizeURL(t *testing.T) {
	portal, err := BuildPortalURL("state-1", "challenge-1", "")
	require.NoError(t, err)
	parsed, err := url.Parse(portal)
	require.NoError(t, err)
	require.Equal(t, "https", parsed.Scheme)
	require.Equal(t, "app.kiro.dev", parsed.Host)
	require.Equal(t, "/signin", parsed.Path)
	query := parsed.Query()
	require.Equal(t, "state-1", query.Get("state"))
	require.Equal(t, "challenge-1", query.Get("code_challenge"))
	require.Equal(t, "S256", query.Get("code_challenge_method"))
	require.Equal(t, PortalRedirectURI, query.Get("redirect_uri"))
	require.Equal(t, "KiroIDE", query.Get("redirect_from"))

	authURL, err := BuildExternalIDPAuthorizeURL(
		"https://login.microsoftonline.com/tenant/oauth2/v2.0/authorize",
		"cid",
		ExternalIDPRedirectURI,
		"offline_access openid",
		"chal",
		"st",
		"alice@corp.example",
	)
	require.NoError(t, err)
	parsed, err = url.Parse(authURL)
	require.NoError(t, err)
	query = parsed.Query()
	require.Equal(t, "cid", query.Get("client_id"))
	require.Equal(t, "code", query.Get("response_type"))
	require.Equal(t, ExternalIDPRedirectURI, query.Get("redirect_uri"))
	require.Equal(t, "offline_access openid", query.Get("scope"))
	require.Equal(t, "chal", query.Get("code_challenge"))
	require.Equal(t, "S256", query.Get("code_challenge_method"))
	require.Equal(t, "query", query.Get("response_mode"))
	require.Equal(t, "st", query.Get("state"))
	require.Equal(t, "alice@corp.example", query.Get("login_hint"))
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestDiscoverExternalIDPEndpointsValidatesFamilyAndRedirects(t *testing.T) {
	var gotRedirectCheck bool
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		require.Equal(t, "login.microsoftonline.com", req.URL.Host)
		require.Equal(t, "/tenant/v2.0/.well-known/openid-configuration", req.URL.Path)
		body := `{"authorization_endpoint":"https://login.microsoftonline.com/tenant/oauth2/v2.0/authorize","token_endpoint":"https://login.microsoftonline.com/tenant/oauth2/v2.0/token"}`
		if gotRedirectCheck {
			body = `{"authorization_endpoint":"https://example.okta.com/oauth2/authorize","token_endpoint":"https://example.okta.com/oauth2/token"}`
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
		}, nil
	})}
	auth, token, err := DiscoverExternalIDPEndpoints(context.Background(), client, "https://login.microsoftonline.com/tenant/v2.0/")
	require.NoError(t, err)
	require.Equal(t, "https://login.microsoftonline.com/tenant/oauth2/v2.0/authorize", auth)
	require.Equal(t, "https://login.microsoftonline.com/tenant/oauth2/v2.0/token", token)

	gotRedirectCheck = true
	_, _, err = DiscoverExternalIDPEndpoints(context.Background(), client, "https://login.microsoftonline.com/tenant/v2.0")
	require.Error(t, err)

	_, _, err = DiscoverExternalIDPEndpoints(context.Background(), client, "https://evil.example.com/tenant")
	require.Error(t, err)
}

func TestExtractEmailFromJWT(t *testing.T) {
	encode := func(claims map[string]string) string {
		payload, err := json.Marshal(claims)
		require.NoError(t, err)
		return "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
	}
	require.Equal(t, "alice@corp.example", ExtractEmailFromJWT(encode(map[string]string{"preferred_username": "alice@corp.example"})))
	require.Equal(t, "bob@corp.example", ExtractEmailFromJWT(encode(map[string]string{"email": " bob@corp.example "})))
	require.Equal(t, "carol@corp.example", ExtractEmailFromJWT(encode(map[string]string{"upn": "carol@corp.example"})))
	require.Equal(t, "dave@corp.example", ExtractEmailFromJWT(encode(map[string]string{"unique_name": "dave@corp.example"})))
	require.Empty(t, ExtractEmailFromJWT("not-a-jwt"))
}

func TestIDCAuthorizationCodeRequestAndURL(t *testing.T) {
	req := NewIDCAuthorizationCodeRegisterClientRequest("https://example.awsapps.com/start", AWSIDCRedirectURI)
	require.Equal(t, BuilderIDClientName, req.ClientName)
	require.Equal(t, "public", req.ClientType)
	require.Equal(t, "https://example.awsapps.com/start", req.IssuerURL)
	require.Equal(t, []string{AWSIDCRedirectURI}, req.RedirectUris)
	require.Equal(t, []string{"authorization_code", "refresh_token"}, req.GrantTypes)

	authURL, err := BuildIDCAuthorizationURL("eu-central-1", "", "cid", AWSIDCRedirectURI, "state-2", "chal")
	require.NoError(t, err)
	parsed, err := url.Parse(authURL)
	require.NoError(t, err)
	require.Equal(t, "oidc.eu-central-1.amazonaws.com", parsed.Host)
	require.Equal(t, "/authorize", parsed.Path)
	query := parsed.Query()
	require.Equal(t, "code", query.Get("response_type"))
	require.Equal(t, "cid", query.Get("client_id"))
	require.Equal(t, AWSIDCRedirectURI, query.Get("redirect_uri"))
	require.Equal(t, strings.Join(BuilderIDScopes(), ","), query.Get("scopes"))
	require.Equal(t, "state-2", query.Get("state"))
	require.Equal(t, "chal", query.Get("code_challenge"))
	require.Equal(t, "S256", query.Get("code_challenge_method"))

	tokenReq := NewIDCAuthorizationCodeTokenRequest("cid", "secret", "code-1", AWSIDCRedirectURI, "verifier")
	body, err := json.Marshal(tokenReq)
	require.NoError(t, err)
	require.JSONEq(t, `{"clientId":"cid","clientSecret":"secret","grantType":"authorization_code","code":"code-1","redirectUri":"http://127.0.0.1:3128/oauth/callback","codeVerifier":"verifier"}`, string(body))
}

func TestListAvailableProfilesRequestTokenType(t *testing.T) {
	req, err := NewListAvailableProfilesRequestWithTokenType(context.Background(), "us-east-1", "at", "machine", "EXTERNAL_IDP")
	require.NoError(t, err)
	require.Equal(t, "EXTERNAL_IDP", req.Header.Get("tokentype"))
}
