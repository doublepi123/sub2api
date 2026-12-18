//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

type kiroExternalIDPRefreshUpstream struct {
	mu           sync.Mutex
	calls        int
	requestURL   string
	form         url.Values
	contentType  string
	redirectsOff bool
	publicOnly   bool
	status       int
	body         string
}

func (u *kiroExternalIDPRefreshUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return nil, nil
}

func (u *kiroExternalIDPRefreshUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls++
	u.requestURL = req.URL.String()
	u.contentType = req.Header.Get("Content-Type")
	u.redirectsOff = HTTPUpstreamRedirectsDisabled(req.Context())
	u.publicOnly = HTTPUpstreamPublicHostsOnly(req.Context())
	raw, _ := io.ReadAll(req.Body)
	u.form, _ = url.ParseQuery(string(raw))
	status := u.status
	if status == 0 {
		status = http.StatusOK
	}
	body := u.body
	if body == "" {
		body = `{"access_token":"ext-access","refresh_token":"rotated-ext","expires_in":1800}`
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func TestKiroTokenRefresher_RefreshExternalIDPUsesFormAndRejectsRedirects(t *testing.T) {
	upstream := &kiroExternalIDPRefreshUpstream{}
	refresher := NewKiroTokenRefresher(upstream, nil)
	account := &Account{
		ID:       91,
		Platform: PlatformKiro,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":   "old-access",
			"refresh_token":  "old-refresh",
			"auth_method":    "external_idp",
			"provider":       "AzureAD",
			"client_id":      "cid",
			"token_endpoint": "https://login.microsoftonline.com/tenant/oauth2/v2.0/token",
			"issuer_url":     "https://login.microsoftonline.com/tenant/v2.0",
			"scopes":         "offline_access openid",
			"region":         "eu-central-1",
			"profile_arn":    "arn:profile",
		},
	}

	creds, err := refresher.Refresh(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, 1, upstream.calls)
	require.True(t, upstream.redirectsOff)
	require.True(t, upstream.publicOnly)
	require.Equal(t, "https://login.microsoftonline.com/tenant/oauth2/v2.0/token", upstream.requestURL)
	require.Equal(t, "application/x-www-form-urlencoded", upstream.contentType)
	require.Equal(t, "cid", upstream.form.Get("client_id"))
	require.Equal(t, "refresh_token", upstream.form.Get("grant_type"))
	require.Equal(t, "old-refresh", upstream.form.Get("refresh_token"))
	require.Equal(t, "offline_access openid", upstream.form.Get("scope"))
	require.Equal(t, "ext-access", creds["access_token"])
	require.Equal(t, "rotated-ext", creds["refresh_token"])
	require.Equal(t, "external_idp", creds["auth_method"])
	require.Equal(t, "arn:profile", creds["profile_arn"])
	require.NotEmpty(t, creds["expires_at"])
}

func TestKiroTokenRefresher_RefreshExternalIDPPreservesRefreshTokenWhenOmitted(t *testing.T) {
	upstream := &kiroExternalIDPRefreshUpstream{body: `{"access_token":"ext-access","expires_in":900}`}
	refresher := NewKiroTokenRefresher(upstream, nil)
	creds, err := refresher.Refresh(context.Background(), &Account{
		Platform: PlatformKiro,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"refresh_token":  "keep-refresh",
			"auth_method":    "external_idp",
			"client_id":      "cid",
			"token_endpoint": "https://example.okta.com/oauth2/v1/token",
		},
	})
	require.NoError(t, err)
	require.Equal(t, "ext-access", creds["access_token"])
	require.Equal(t, "keep-refresh", creds["refresh_token"])
	require.Empty(t, upstream.form.Get("scope"))
}

func TestKiroTokenRefresher_RejectsUnsafeExternalIDPRefresh(t *testing.T) {
	t.Run("disallowed host", func(t *testing.T) {
		upstream := &kiroExternalIDPRefreshUpstream{}
		refresher := NewKiroTokenRefresher(upstream, nil)
		_, err := refresher.Refresh(context.Background(), &Account{
			Platform: PlatformKiro,
			Type:     AccountTypeOAuth,
			Credentials: map[string]any{
				"refresh_token":  "rt",
				"auth_method":    "external_idp",
				"client_id":      "cid",
				"token_endpoint": "https://evil.example.com/token",
			},
		})
		require.Error(t, err)
		require.Equal(t, 0, upstream.calls)
	})

	t.Run("issuer token family mismatch", func(t *testing.T) {
		upstream := &kiroExternalIDPRefreshUpstream{}
		refresher := NewKiroTokenRefresher(upstream, nil)
		_, err := refresher.Refresh(context.Background(), &Account{
			Platform: PlatformKiro,
			Type:     AccountTypeOAuth,
			Credentials: map[string]any{
				"refresh_token":  "rt",
				"auth_method":    "external_idp",
				"client_id":      "cid",
				"issuer_url":     "https://login.microsoftonline.com/tenant/v2.0",
				"token_endpoint": "https://example.okta.com/oauth2/v1/token",
			},
		})
		require.Error(t, err)
		require.Equal(t, 0, upstream.calls)
	})

	t.Run("redirect rejected", func(t *testing.T) {
		upstream := &kiroExternalIDPRefreshUpstream{status: http.StatusFound, body: `{"access_token":"leak"}`}
		refresher := NewKiroTokenRefresher(upstream, nil)
		_, err := refresher.Refresh(context.Background(), &Account{
			Platform: PlatformKiro,
			Type:     AccountTypeOAuth,
			Credentials: map[string]any{
				"refresh_token":  "rt",
				"auth_method":    "external_idp",
				"client_id":      "cid",
				"token_endpoint": "https://login.microsoftonline.com/tenant/oauth2/v2.0/token",
			},
		})
		require.Error(t, err)
		require.True(t, upstream.redirectsOff)
		require.Contains(t, err.Error(), "302")
	})

	t.Run("invalid_grant classified", func(t *testing.T) {
		upstream := &kiroExternalIDPRefreshUpstream{status: http.StatusBadRequest, body: `{"error":"invalid_grant","error_description":"secret"}`}
		refresher := NewKiroTokenRefresher(upstream, nil)
		_, err := refresher.Refresh(context.Background(), &Account{
			Platform: PlatformKiro,
			Type:     AccountTypeOAuth,
			Credentials: map[string]any{
				"refresh_token":  "rt",
				"auth_method":    "external_idp",
				"client_id":      "cid",
				"token_endpoint": "https://login.microsoftonline.com/tenant/oauth2/v2.0/token",
			},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid_grant")
		require.NotContains(t, err.Error(), "secret")
		require.True(t, isNonRetryableRefreshError(err))
	})
}

func TestKiroAccessTokenRefreshesExpiredExternalIDPWithoutClientSecret(t *testing.T) {
	repo := &kiroRefreshRepo{}
	upstream := &kiroExternalIDPRefreshUpstream{}
	svc := &GatewayService{accountRepo: repo, httpUpstream: upstream}
	account := &Account{
		ID:       95,
		Platform: PlatformKiro,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token":   "expired-access",
			"refresh_token":  "old-refresh",
			"auth_method":    "external_idp",
			"client_id":      "cid",
			"token_endpoint": "https://login.microsoftonline.com/tenant/oauth2/v2.0/token",
			"issuer_url":     "https://login.microsoftonline.com/tenant/v2.0",
			"expires_at":     time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
		},
	}
	token, err := svc.kiroAccessToken(context.Background(), account, false)
	require.NoError(t, err)
	require.Equal(t, "ext-access", token)
	require.Equal(t, "ext-access", repo.saved["access_token"])
	require.Equal(t, 1, upstream.calls)
	require.True(t, upstream.redirectsOff)
}
