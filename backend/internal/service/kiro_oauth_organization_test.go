//go:build unit

package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/kiro"
	"github.com/stretchr/testify/require"
)

type kiroOrgRoundTripFunc func(*http.Request) (*http.Response, error)

func (f kiroOrgRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestKiroOAuthOrganizationExternalIDPFlow(t *testing.T) {
	var (
		mu               sync.Mutex
		discoveryHits    int
		tokenForm        url.Values
		tokenContentType string
		profileTokenType string
	)
	client := &http.Client{Transport: kiroOrgRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		switch req.URL.Host {
		case "login.microsoftonline.com":
			if req.Method == http.MethodGet && req.URL.Path == "/tenant/v2.0/.well-known/openid-configuration" {
				discoveryHits++
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"authorization_endpoint":"https://login.microsoftonline.com/tenant/oauth2/v2.0/authorize","token_endpoint":"https://login.microsoftonline.com/tenant/oauth2/v2.0/token"}`)),
				}, nil
			}
			if req.Method == http.MethodPost && req.URL.Path == "/tenant/oauth2/v2.0/token" {
				body, _ := io.ReadAll(req.Body)
				tokenForm, _ = url.ParseQuery(string(body))
				tokenContentType = req.Header.Get("Content-Type")
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"access_token":"ext-access","refresh_token":"ext-refresh","expires_in":1800}`)),
				}, nil
			}
		case "profile.test":
			profileTokenType = req.Header.Get("tokentype")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"profiles":[{"arn":"arn:aws:codewhisperer:eu-central-1:1:profile/ext"}]}`)),
			}, nil
		}
		return nil, &url.Error{Op: req.Method, URL: req.URL.String(), Err: io.EOF}
	})}
	svc := NewKiroOAuthService(nil)
	t.Cleanup(svc.Stop)
	svc.UseTestEndpoints("", "https://profile.test", client)

	start, err := svc.GenerateAuthURLWithOptions(context.Background(), &KiroOAuthStartOptions{
		Region:     "us-east-1",
		AuthMethod: "organization",
		Email:      "work@corp.example",
		StartURL:   "https://example.awsapps.com/start",
	})
	require.NoError(t, err)
	portal, err := url.Parse(start.AuthURL)
	require.NoError(t, err)
	require.Equal(t, "app.kiro.dev", portal.Host)
	require.Equal(t, "/signin", portal.Path)
	require.Equal(t, start.State, portal.Query().Get("state"))
	require.Equal(t, kiro.PortalRedirectURI, portal.Query().Get("redirect_uri"))
	require.NotEmpty(t, portal.Query().Get("code_challenge"))

	callback := "http://localhost:3128/signin/callback?login_option=external_idp" +
		"&issuer_url=" + url.QueryEscape("https://login.microsoftonline.com/tenant/v2.0") +
		"&client_id=ext-client&scopes=" + url.QueryEscape("offline_access openid") +
		"&login_hint=" + url.QueryEscape("work@corp.example") +
		"&idc_region=eu-central-1&state=" + url.QueryEscape(start.State)
	interim, err := svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{SessionID: start.SessionID, CallbackURL: callback})
	require.NoError(t, err)
	require.Equal(t, start.SessionID, interim.SessionID)
	require.NotEmpty(t, interim.AuthorizationURL)
	require.Nil(t, interim.KiroOAuthTokenInfo)
	mu.Lock()
	require.Equal(t, 1, discoveryHits)
	mu.Unlock()

	authorize, err := url.Parse(interim.AuthorizationURL)
	require.NoError(t, err)
	require.Equal(t, "login.microsoftonline.com", authorize.Host)
	require.Equal(t, "/tenant/oauth2/v2.0/authorize", authorize.Path)
	query := authorize.Query()
	require.Equal(t, "ext-client", query.Get("client_id"))
	require.Equal(t, "offline_access openid", query.Get("scope"))
	require.Equal(t, kiro.ExternalIDPRedirectURI, query.Get("redirect_uri"))
	require.Equal(t, "work@corp.example", query.Get("login_hint"))
	require.Equal(t, "S256", query.Get("code_challenge_method"))
	require.NotEmpty(t, query.Get("code_challenge"))
	require.NotEmpty(t, query.Get("state"))

	leg2State := query.Get("state")
	_, err = svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID:   start.SessionID,
		CallbackURL: "http://localhost:3128/oauth/callback?code=bad-state&state=wrong",
	})
	require.Error(t, err)

	final, err := svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID:   start.SessionID,
		CallbackURL: "http://localhost:3128/oauth/callback?code=ext-code&state=" + url.QueryEscape(leg2State),
	})
	require.NoError(t, err)
	require.Equal(t, "ext-access", final.AccessToken)
	require.Equal(t, "ext-refresh", final.RefreshToken)
	require.Equal(t, "external_idp", final.AuthMethod)
	require.Equal(t, "AzureAD", final.Provider)
	require.Equal(t, "ext-client", final.ClientID)
	require.Empty(t, final.ClientSecret)
	require.Equal(t, "https://login.microsoftonline.com/tenant/oauth2/v2.0/token", final.TokenEndpoint)
	require.Equal(t, "https://login.microsoftonline.com/tenant/v2.0", final.IssuerURL)
	require.Equal(t, "offline_access openid", final.Scopes)
	require.Equal(t, "eu-central-1", final.Region)
	require.Equal(t, "work@corp.example", final.Email)
	require.Equal(t, "https://example.awsapps.com/start", final.StartURL)
	require.Equal(t, "arn:aws:codewhisperer:eu-central-1:1:profile/ext", final.ProfileARN)
	require.Equal(t, int64(1800), final.ExpiresIn)

	mu.Lock()
	require.Equal(t, "application/x-www-form-urlencoded", tokenContentType)
	require.Equal(t, "ext-client", tokenForm.Get("client_id"))
	require.Equal(t, "authorization_code", tokenForm.Get("grant_type"))
	require.Equal(t, "ext-code", tokenForm.Get("code"))
	require.Equal(t, kiro.ExternalIDPRedirectURI, tokenForm.Get("redirect_uri"))
	require.Equal(t, kiro.GenerateCodeChallenge(tokenForm.Get("code_verifier")), query.Get("code_challenge"))
	require.Equal(t, "offline_access openid", tokenForm.Get("scope"))
	require.Equal(t, "EXTERNAL_IDP", profileTokenType)
	mu.Unlock()

	// Authorization code exchange is single-use once completed.
	_, err = svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID:   start.SessionID,
		CallbackURL: "http://localhost:3128/oauth/callback?code=ext-code&state=" + url.QueryEscape(leg2State),
	})
	require.Error(t, err)
}

func TestKiroOAuthOrganizationExternalIDPRejectsUnsafeIssuerAndCrossFamily(t *testing.T) {
	t.Run("unsafe issuer", func(t *testing.T) {
		svc := NewKiroOAuthService(nil)
		t.Cleanup(svc.Stop)
		start, err := svc.GenerateAuthURLWithOptions(context.Background(), &KiroOAuthStartOptions{AuthMethod: "organization"})
		require.NoError(t, err)
		_, err = svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
			SessionID: start.SessionID,
			CallbackURL: "http://localhost:3128/signin/callback?login_option=external_idp&issuer_url=" +
				url.QueryEscape("https://evil.example.com") + "&client_id=cid",
		})
		require.Error(t, err)
		// Terminal leg-1 error consumes the session.
		_, err = svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{SessionID: start.SessionID, CallbackURL: "http://localhost:3128/oauth/callback?code=c&state=s"})
		require.Error(t, err)
	})

	t.Run("cross family discovery", func(t *testing.T) {
		client := &http.Client{Transport: kiroOrgRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"authorization_endpoint":"https://example.okta.com/oauth2/authorize","token_endpoint":"https://example.okta.com/oauth2/token"}`)),
			}, nil
		})}
		svc := NewKiroOAuthService(nil)
		t.Cleanup(svc.Stop)
		svc.UseTestEndpoints("", "", client)
		start, err := svc.GenerateAuthURLWithOptions(context.Background(), &KiroOAuthStartOptions{AuthMethod: "organization"})
		require.NoError(t, err)
		_, err = svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
			SessionID: start.SessionID,
			CallbackURL: "http://localhost:3128/signin/callback?login_option=external_idp&issuer_url=" +
				url.QueryEscape("https://login.microsoftonline.com/tenant/v2.0") + "&client_id=cid",
		})
		require.Error(t, err)
	})

	t.Run("redirected discovery rejected", func(t *testing.T) {
		client := &http.Client{Transport: kiroOrgRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"https://login.microsoftonline.com/evil"}},
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		})}
		svc := NewKiroOAuthService(nil)
		t.Cleanup(svc.Stop)
		svc.UseTestEndpoints("", "", client)
		start, err := svc.GenerateAuthURLWithOptions(context.Background(), &KiroOAuthStartOptions{AuthMethod: "organization"})
		require.NoError(t, err)
		_, err = svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
			SessionID: start.SessionID,
			CallbackURL: "http://localhost:3128/signin/callback?login_option=external_idp&issuer_url=" +
				url.QueryEscape("https://login.microsoftonline.com/tenant/v2.0") + "&client_id=cid",
		})
		require.Error(t, err)
	})
}

func TestKiroOAuthOrganizationAWSIDCRequiresRefreshTokenAndUsesPKCE(t *testing.T) {
	var (
		mu           sync.Mutex
		registerBody map[string]any
		tokenBody    map[string]any
		tokenReply   = `{"accessToken":"idc-access","refreshToken":"idc-refresh","expiresIn":3600,"profileArn":"arn:profile"}`
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/client/register":
			require.NoError(t, json.Unmarshal(body, &registerBody))
			_, _ = w.Write([]byte(`{"clientId":"idc-client","clientSecret":"idc-secret","authorizationEndpoint":"https://oidc.us-west-2.amazonaws.com/authorize","clientSecretExpiresAt":1893456000}`))
		case "/token":
			require.NoError(t, json.Unmarshal(body, &tokenBody))
			_, _ = w.Write([]byte(tokenReply))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	svc := NewKiroOAuthService(nil)
	t.Cleanup(svc.Stop)
	svc.UseTestEndpoints(server.URL, server.URL, server.Client())

	const startURL = "https://example.awsapps.com/start"
	start, err := svc.GenerateAuthURLWithOptions(context.Background(), &KiroOAuthStartOptions{
		Region:     "us-west-2",
		AuthMethod: "organization",
		Email:      "idc@corp.example",
		StartURL:   startURL,
	})
	require.NoError(t, err)
	interim, err := svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID: start.SessionID,
		CallbackURL: "http://localhost:3128/signin/callback?login_option=awsidc&issuer_url=" +
			url.QueryEscape(startURL) + "&idc_region=us-west-2&state=" + url.QueryEscape(start.State),
	})
	require.NoError(t, err)
	require.Equal(t, start.SessionID, interim.SessionID)
	authorize, err := url.Parse(interim.AuthorizationURL)
	require.NoError(t, err)
	require.Equal(t, "oidc.us-west-2.amazonaws.com", authorize.Host)
	query := authorize.Query()
	require.Equal(t, kiro.AWSIDCRedirectURI, query.Get("redirect_uri"))
	require.Equal(t, "idc-client", query.Get("client_id"))
	require.NotEmpty(t, query.Get("state"))
	require.NotEmpty(t, query.Get("code_challenge"))

	mu.Lock()
	require.Equal(t, startURL, registerBody["issuerUrl"])
	require.Equal(t, []any{kiro.AWSIDCRedirectURI}, registerBody["redirectUris"])
	require.Equal(t, []any{"authorization_code", "refresh_token"}, registerBody["grantTypes"])
	mu.Unlock()

	// Missing refresh_token must fail and consume the session.
	tokenReply = `{"accessToken":"idc-access","expiresIn":3600}`
	_, err = svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID:   start.SessionID,
		CallbackURL: kiro.AWSIDCRedirectURI + "?code=idc-code&state=" + url.QueryEscape(query.Get("state")),
	})
	require.Error(t, err)
	_, err = svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID:   start.SessionID,
		CallbackURL: kiro.AWSIDCRedirectURI + "?code=idc-code&state=" + url.QueryEscape(query.Get("state")),
	})
	require.Error(t, err)

	mu.Lock()
	tokenReply = `{"accessToken":"idc-access","refreshToken":"idc-refresh","expiresIn":3600,"profileArn":"arn:profile"}`
	mu.Unlock()
	start2, err := svc.GenerateAuthURLWithOptions(context.Background(), &KiroOAuthStartOptions{
		Region:     "us-west-2",
		AuthMethod: "organization",
		Email:      "idc@corp.example",
		StartURL:   startURL,
	})
	require.NoError(t, err)
	interim2, err := svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID: start2.SessionID,
		CallbackURL: "http://localhost:3128/signin/callback?login_option=awsidc&issuer_url=" +
			url.QueryEscape(startURL) + "&idc_region=us-west-2&state=" + url.QueryEscape(start2.State),
	})
	require.NoError(t, err)
	authorize2, err := url.Parse(interim2.AuthorizationURL)
	require.NoError(t, err)
	final, err := svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID:   start2.SessionID,
		CallbackURL: kiro.AWSIDCRedirectURI + "?code=idc-code-2&state=" + url.QueryEscape(authorize2.Query().Get("state")),
	})
	require.NoError(t, err)
	require.Equal(t, "idc-access", final.AccessToken)
	require.Equal(t, "idc-refresh", final.RefreshToken)
	require.Equal(t, "idc", final.AuthMethod)
	require.Equal(t, "Enterprise", final.Provider)
	require.Equal(t, startURL, final.StartURL)
	require.Equal(t, "idc@corp.example", final.Email)
	require.Equal(t, "us-west-2", final.Region)
	require.Equal(t, "idc-client", final.ClientID)
	require.Equal(t, "idc-secret", final.ClientSecret)
	require.NotEmpty(t, final.ClientSecretExpiresAt)
	mu.Lock()
	require.Equal(t, "authorization_code", tokenBody["grantType"])
	require.Equal(t, "idc-client", tokenBody["clientId"])
	require.Equal(t, "idc-code-2", tokenBody["code"])
	require.Equal(t, kiro.AWSIDCRedirectURI, tokenBody["redirectUri"])
	require.Equal(t, kiro.GenerateCodeChallenge(tokenBody["codeVerifier"].(string)), authorize2.Query().Get("code_challenge"))
	mu.Unlock()
}

func TestKiroOAuthRejectsNonLoopbackCallbackAndHidesIdPErrorDescription(t *testing.T) {
	svc := NewKiroOAuthService(nil)
	t.Cleanup(svc.Stop)
	start, err := svc.GenerateAuthURLWithOptions(context.Background(), &KiroOAuthStartOptions{AuthMethod: "organization"})
	require.NoError(t, err)
	_, err = svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID:   start.SessionID,
		CallbackURL: "https://evil.example.com/signin/callback?login_option=external_idp&issuer_url=" + url.QueryEscape("https://login.microsoftonline.com/t/v2.0") + "&client_id=cid",
	})
	require.Error(t, err)

	_, err = svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID:   start.SessionID,
		CallbackURL: "http://localhost:3128/signin/callback?login_option=external_idp&error=access_denied&error_description=do-not-leak&issuer_url=" + url.QueryEscape("https://login.microsoftonline.com/t/v2.0") + "&client_id=cid",
	})
	require.Error(t, err)
	require.NotContains(t, err.Error(), "do-not-leak")

	start2, err := svc.GenerateAuthURLWithOptions(context.Background(), &KiroOAuthStartOptions{AuthMethod: "organization"})
	require.NoError(t, err)
	_, err = svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID:   start2.SessionID,
		CallbackURL: "http://localhost:3128/oauth/callback?state=" + url.QueryEscape(start2.State) + "&error=access_denied&error_description=secret-detail",
	})
	require.Error(t, err)
	require.NotContains(t, err.Error(), "secret-detail")

	// Error description on the legacy social callback must not be exposed either.
	start3, err := svc.GenerateAuthURLWithOptions(context.Background(), &KiroOAuthStartOptions{AuthMethod: "social"})
	require.NoError(t, err)
	_, err = svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID:   start3.SessionID,
		CallbackURL: "http://localhost:3128/oauth/callback?state=" + url.QueryEscape(start3.State) + "&error=access_denied&error_description=legacy-secret",
	})
	require.Error(t, err)
	require.NotContains(t, err.Error(), "legacy-secret")
}

func TestKiroOAuthCallbackURLRejectsNonCallbackPath(t *testing.T) {
	svc := NewKiroOAuthService(nil)
	t.Cleanup(svc.Stop)
	start, err := svc.GenerateAuthURLWithOptions(context.Background(), &KiroOAuthStartOptions{AuthMethod: "organization"})
	require.NoError(t, err)
	_, err = svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID:   start.SessionID,
		CallbackURL: "http://localhost:3128/evil?code=c&state=" + url.QueryEscape(start.State),
	})
	require.Error(t, err)
}
