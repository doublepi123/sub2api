//go:build unit

package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/kiro"
	"github.com/stretchr/testify/require"
)

type kiroOAuthProxyRepo struct {
	ProxyRepository
	err error
}

func (r kiroOAuthProxyRepo) GetByID(context.Context, int64) (*Proxy, error) {
	return nil, r.err
}

func TestKiroOAuth_GenerateAndExchangeBuilderID(t *testing.T) {
	var (
		mu           sync.Mutex
		registerBody map[string]any
		tokenBody    map[string]any
		profileHits  int
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/client/register":
			require.NoError(t, json.Unmarshal(body, &registerBody))
			_, _ = w.Write([]byte(`{"clientId":"cid","clientSecret":"csecret","clientSecretExpiresAt":1893456000}`))
		case "/token":
			require.NoError(t, json.Unmarshal(body, &tokenBody))
			_, _ = w.Write([]byte(`{"accessToken":"access","refreshToken":"refresh","expiresIn":3600}`))
		default:
			profileHits++
			require.Equal(t, "Bearer access", r.Header.Get("Authorization"))
			require.Equal(t, kiro.ListAvailableProfilesTarget, r.Header.Get("x-amz-target"))
			_, _ = w.Write([]byte(`{"profiles":[{"arn":"arn:aws:codewhisperer:us-east-1:1:profile/abc"}]}`))
		}
	}))
	t.Cleanup(server.Close)

	svc := NewKiroOAuthService(nil)
	t.Cleanup(svc.Stop)
	svc.UseTestEndpoints(server.URL, server.URL, server.Client())

	auth, err := svc.GenerateAuthURL(context.Background(), nil, " ", "")
	require.NoError(t, err)
	mu.Lock()
	gotRegister := registerBody
	mu.Unlock()
	parsed, err := url.Parse(auth.AuthURL)
	require.NoError(t, err)
	require.Equal(t, "oidc.us-east-1.amazonaws.com", parsed.Host)
	require.Equal(t, "cid", parsed.Query().Get("client_id"))
	require.Equal(t, kiro.CallbackRedirectURI, parsed.Query().Get("redirect_uri"))
	require.Equal(t, auth.State, parsed.Query().Get("state"))
	require.Equal(t, kiro.BuilderIDIssuerURL, gotRegister["issuerUrl"])
	require.Contains(t, gotRegister["redirectUris"], kiro.CallbackRedirectURI)

	info, err := svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID: auth.SessionID,
		Code:      kiro.CallbackRedirectURI + "?code=abc&state=" + auth.State,
		State:     auth.State,
	})
	require.NoError(t, err)
	require.Equal(t, "access", info.AccessToken)
	require.Equal(t, "refresh", info.RefreshToken)
	require.Equal(t, "cid", info.ClientID)
	require.Equal(t, "csecret", info.ClientSecret)
	require.Equal(t, "idc", info.AuthMethod)
	require.Equal(t, "us-east-1", info.Region)
	require.Equal(t, "arn:aws:codewhisperer:us-east-1:1:profile/abc", info.ProfileARN)
	require.Equal(t, time.Unix(1893456000, 0).UTC().Format(time.RFC3339), info.ClientSecretExpiresAt)
	require.NotEmpty(t, info.ExpiresAt)
	mu.Lock()
	gotToken := tokenBody
	gotProfileHits := profileHits
	mu.Unlock()
	require.Equal(t, "authorization_code", gotToken["grantType"])
	require.Equal(t, "abc", gotToken["code"])
	require.Equal(t, kiro.CallbackRedirectURI, gotToken["redirectUri"])
	require.Equal(t, kiro.GenerateCodeChallenge(gotToken["codeVerifier"].(string)), parsed.Query().Get("code_challenge"))
	require.Equal(t, 1, gotProfileHits)

	_, err = svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID: auth.SessionID,
		Code:      "abc",
		State:     auth.State,
	})
	require.Error(t, err)
}

func TestKiroOAuth_InvalidStateDoesNotConsumeSession(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/client/register":
			_, _ = w.Write([]byte(`{"clientId":"cid","clientSecret":"csecret"}`))
		case "/token":
			_, _ = w.Write([]byte(`{"accessToken":"access","refreshToken":"refresh","expiresIn":120,"profileArn":"arn:from-token"}`))
		default:
			t.Errorf("profile lookup should be skipped when the token response includes profileArn")
		}
	}))
	t.Cleanup(server.Close)

	svc := NewKiroOAuthService(nil)
	t.Cleanup(svc.Stop)
	svc.UseTestEndpoints(server.URL, server.URL, server.Client())
	auth, err := svc.GenerateAuthURL(context.Background(), nil, "eu-central-1", "")
	require.NoError(t, err)
	parsed, err := url.Parse(auth.AuthURL)
	require.NoError(t, err)
	require.Equal(t, "oidc.eu-central-1.amazonaws.com", parsed.Host)

	_, err = svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID: auth.SessionID,
		Code:      "code-1",
		State:     "wrong-state",
	})
	require.Error(t, err)

	info, err := svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID: auth.SessionID,
		Code:      "code-1",
		State:     auth.State,
	})
	require.NoError(t, err)
	require.Equal(t, "arn:from-token", info.ProfileARN)
	require.Equal(t, "eu-central-1", info.Region)
}

func TestKiroOAuth_ProfileLookupFailureStillReturnsTokens(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/client/register":
			_, _ = w.Write([]byte(`{"clientId":"cid","clientSecret":"csecret"}`))
		case "/token":
			_, _ = w.Write([]byte(`{"accessToken":"access","refreshToken":"refresh","expiresIn":60}`))
		default:
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	t.Cleanup(server.Close)

	svc := NewKiroOAuthService(nil)
	t.Cleanup(svc.Stop)
	svc.UseTestEndpoints(server.URL, server.URL, server.Client())
	auth, err := svc.GenerateAuthURL(context.Background(), nil, "", "")
	require.NoError(t, err)
	info, err := svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID: auth.SessionID,
		Code:      "http://127.0.0.1:19876/oauth/callback?code=only-code&state=" + auth.State,
	})
	require.NoError(t, err)
	require.Empty(t, info.ProfileARN)
	require.Equal(t, "refresh", info.RefreshToken)
}

func TestKiroOAuth_RejectsInvalidRegionAndMissingProxy(t *testing.T) {
	svc := NewKiroOAuthService(nil)
	t.Cleanup(svc.Stop)
	_, err := svc.GenerateAuthURL(context.Background(), nil, "not a region", "")
	require.Error(t, err)

	proxyID := int64(4)
	_, err = svc.GenerateAuthURL(context.Background(), &proxyID, "", "")
	require.Error(t, err)

	svc = NewKiroOAuthService(kiroOAuthProxyRepo{err: ErrProxyNotFound})
	t.Cleanup(svc.Stop)
	_, err = svc.GenerateAuthURL(context.Background(), &proxyID, "", "")
	require.Error(t, err)
}

func TestKiroOAuth_RegisterFailureDoesNotCreateSession(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	svc := NewKiroOAuthService(nil)
	t.Cleanup(svc.Stop)
	svc.UseTestEndpoints(server.URL, server.URL, server.Client())
	_, err := svc.GenerateAuthURL(context.Background(), nil, "us-east-1", "")
	require.Error(t, err)
}

func TestKiroOAuth_RejectedCodeRequiresNewSession(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	svc := NewKiroOAuthService(nil)
	t.Cleanup(svc.Stop)
	svc.UseTestEndpoints(server.URL, server.URL, server.Client())
	auth, err := svc.GenerateAuthURL(context.Background(), nil, "", "google")
	require.NoError(t, err)
	input := &KiroOAuthExchangeInput{SessionID: auth.SessionID, Code: "rejected", State: auth.State}
	_, err = svc.ExchangeCode(context.Background(), input)
	require.Error(t, err)
	_, err = svc.ExchangeCode(context.Background(), input)
	require.Error(t, err)
	require.EqualValues(t, 1, calls.Load())
}

func TestKiroOAuth_RetryDoesNotExtendSessionLifetime(t *testing.T) {
	sessions := newKiroOAuthSessions()
	t.Cleanup(sessions.stop)
	session := &kiroOAuthSession{createdAt: time.Now()}
	sessions.set("pending", session)
	require.True(t, sessions.beginExchange("pending"))
	session.createdAt = time.Now().Add(-kiroOAuthSessionTTL)
	sessions.finishExchange("pending", true)
	_, found := sessions.get("pending")
	require.False(t, found)
}

func TestKiroOAuth_GoogleRetryAfterUpstreamFailure(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			close(started)
			<-release
			w.WriteHeader(http.StatusInternalServerError)
		case 2:
			_, _ = io.WriteString(w, `{"accessToken":"access","refreshToken":"refresh","profileArn":"arn:profile"}`)
		default:
			t.Error("unexpected additional token exchange")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	var unblock sync.Once
	done := func() { unblock.Do(func() { close(release) }) }
	t.Cleanup(done)
	svc := NewKiroOAuthService(nil)
	t.Cleanup(svc.Stop)
	svc.UseTestEndpoints(server.URL, server.URL, server.Client())
	auth, err := svc.GenerateAuthURL(context.Background(), nil, "us-east-1", "google")
	require.NoError(t, err)
	input := &KiroOAuthExchangeInput{SessionID: auth.SessionID, Code: "http://localhost:3128/oauth/callback?login_option=google&code=test&state=" + auth.State}
	first := make(chan error, 1)
	go func() { _, err := svc.ExchangeCode(context.Background(), input); first <- err }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first exchange did not reach upstream")
	}
	_, err = svc.ExchangeCode(context.Background(), input)
	require.Error(t, err)
	require.EqualValues(t, 1, calls.Load())
	done()
	require.Error(t, <-first)
	info, err := svc.ExchangeCode(context.Background(), input)
	require.NoError(t, err)
	require.Equal(t, "refresh", info.RefreshToken)
	_, err = svc.ExchangeCode(context.Background(), input)
	require.Error(t, err)
	require.EqualValues(t, 2, calls.Load())
}

func TestKiroOAuth_GoogleLoginExchangesCallbackWithoutClientCredentials(t *testing.T) {
	var (
		mu           sync.Mutex
		tokenBody    map[string]any
		registerHits int
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/client/register":
			registerHits++
			w.WriteHeader(http.StatusInternalServerError)
		case "/oauth/token":
			require.NoError(t, json.Unmarshal(body, &tokenBody))
			_, _ = w.Write([]byte(`{"accessToken":"access","refreshToken":"social-refresh","expiresIn":3600,"profileArn":"arn:google"}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	t.Cleanup(server.Close)

	svc := NewKiroOAuthService(nil)
	t.Cleanup(svc.Stop)
	svc.UseTestEndpoints(server.URL, server.URL, server.Client())
	auth, err := svc.GenerateAuthURL(context.Background(), nil, "us-east-1", "google")
	require.NoError(t, err)
	parsed, err := url.Parse(auth.AuthURL)
	require.NoError(t, err)
	require.Equal(t, "prod.us-east-1.auth.desktop.kiro.dev", parsed.Host)
	require.Equal(t, "/login", parsed.Path)
	require.Equal(t, "Google", parsed.Query().Get("idp"))
	require.Equal(t, kiro.SocialRedirectURI, parsed.Query().Get("redirect_uri"))
	mu.Lock()
	require.Equal(t, 0, registerHits)
	mu.Unlock()

	info, err := svc.ExchangeCode(context.Background(), &KiroOAuthExchangeInput{
		SessionID: auth.SessionID,
		Code:      "http://localhost:3128/oauth/callback?login_option=google&code=social-code&state=" + auth.State,
	})
	require.NoError(t, err)
	require.Equal(t, "social", info.AuthMethod)
	require.Equal(t, "social-refresh", info.RefreshToken)
	require.Equal(t, "arn:google", info.ProfileARN)
	require.Empty(t, info.ClientID)
	require.Empty(t, info.ClientSecret)
	mu.Lock()
	gotToken := tokenBody
	mu.Unlock()
	require.Equal(t, "social-code", gotToken["code"])
	require.Equal(t, kiro.SocialRedirectURI, gotToken["redirect_uri"])
	require.NotEmpty(t, gotToken["code_verifier"])
	require.NotContains(t, gotToken, "clientId")
}
