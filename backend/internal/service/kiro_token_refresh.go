package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/kiro"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
)

func refreshKiroCredentials(ctx context.Context, account *Account, upstream HTTPUpstream, tlsFP *TLSFingerprintProfileService) (map[string]any, error) {
	if account == nil {
		return nil, errors.New("account is nil")
	}
	refreshToken := strings.TrimSpace(account.GetCredential("refresh_token"))
	if refreshToken == "" {
		return nil, errors.New("kiro refresh token is required")
	}
	method := kiroRefreshMethod(account)
	if method == kiro.AuthMethodExternalIDP {
		return refreshKiroExternalIDPCredentials(ctx, account, upstream, tlsFP, refreshToken)
	}
	social := method == kiro.AuthMethodSocial
	clientID := strings.TrimSpace(account.GetCredential("client_id"))
	clientSecret := strings.TrimSpace(account.GetCredential("client_secret"))
	if !social && (clientID == "" || clientSecret == "") {
		return nil, errors.New("kiro Builder ID refresh credentials are incomplete")
	}
	if upstream == nil {
		return nil, errors.New("kiro http upstream is not configured")
	}

	var (
		body     []byte
		tokenURL string
	)
	if social {
		body, _ = json.Marshal(map[string]string{"refreshToken": refreshToken})
		tokenURL = kiro.SocialRefreshURL(account.GetCredential("region"))
	} else {
		body, _ = json.Marshal(map[string]string{
			"grantType":    "refresh_token",
			"clientId":     clientID,
			"clientSecret": clientSecret,
			"refreshToken": refreshToken,
		})
		tokenURL = kiro.OIDCTokenURL(account.GetCredential("region"))
	}
	req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(ctx), http.MethodPost, tokenURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	applyKiroIDEHeaders(req, account)
	resp, err := upstream.DoWithTLS(req, accountProxyURL(account), account.ID, account.Concurrency, resolveKiroTLSProfile(tlsFP, account))
	if err != nil {
		return nil, fmt.Errorf("refresh kiro token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusMultipleChoices {
		return nil, kiroRefreshHTTPError(resp)
	}
	var result struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		ExpiresIn    int64  `json:"expiresIn"`
		ProfileArn   string `json:"profileArn"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode kiro refresh response: %w", err)
	}
	if strings.TrimSpace(result.AccessToken) == "" {
		return nil, errors.New("refresh kiro token: response omitted accessToken")
	}

	credentials := shallowCopyMap(account.Credentials)
	credentials["access_token"] = result.AccessToken
	if result.RefreshToken != "" {
		credentials["refresh_token"] = result.RefreshToken
	}
	if profileARN := strings.TrimSpace(result.ProfileArn); profileARN != "" {
		credentials["profile_arn"] = profileARN
	}
	if social {
		credentials["auth_method"] = "social"
	}
	if result.ExpiresIn <= 0 {
		result.ExpiresIn = 3600
	}
	credentials["expires_at"] = time.Now().Add(time.Duration(result.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
	return credentials, nil
}

func refreshKiroExternalIDPCredentials(ctx context.Context, account *Account, upstream HTTPUpstream, tlsFP *TLSFingerprintProfileService, refreshToken string) (map[string]any, error) {
	clientID := strings.TrimSpace(account.GetCredential("client_id"))
	tokenEndpoint := strings.TrimSpace(account.GetCredential("token_endpoint"))
	if clientID == "" || tokenEndpoint == "" {
		return nil, errors.New("kiro external IdP refresh credentials are incomplete")
	}
	if issuer := strings.TrimSpace(account.GetCredential("issuer_url")); issuer != "" {
		issuerFamily, err := kiro.ExternalIDPEndpointFamily(issuer)
		if err != nil {
			return nil, fmt.Errorf("kiro external IdP issuer_url rejected: %w", err)
		}
		tokenFamily, err := kiro.ExternalIDPEndpointFamily(tokenEndpoint)
		if err != nil {
			return nil, fmt.Errorf("kiro external IdP token endpoint rejected: %w", err)
		}
		if tokenFamily != issuerFamily {
			return nil, errors.New("kiro external IdP issuer_url and token_endpoint do not belong to the same IdP family")
		}
	} else if err := kiro.ValidateExternalIDPEndpoint(tokenEndpoint); err != nil {
		return nil, fmt.Errorf("kiro external IdP token endpoint rejected: %w", err)
	}
	if upstream == nil {
		return nil, errors.New("kiro http upstream is not configured")
	}
	form := url.Values{}
	form.Set("client_id", clientID)
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", refreshToken)
	if scopes := strings.TrimSpace(account.GetCredential("scopes")); scopes != "" {
		form.Set("scope", scopes)
	}
	requestCtx := WithHTTPUpstreamPublicHostsOnly(WithHTTPUpstreamRedirectsDisabled(ctx))
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, tokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := upstream.DoWithTLS(req, accountProxyURL(account), account.ID, account.Concurrency, resolveKiroTLSProfile(tlsFP, account))
	if err != nil {
		return nil, fmt.Errorf("refresh kiro token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusMultipleChoices {
		return nil, kiroRefreshHTTPError(resp)
	}
	var result struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result); err != nil {
		return nil, fmt.Errorf("decode kiro external IdP refresh response: %w", err)
	}
	if strings.TrimSpace(result.AccessToken) == "" {
		return nil, errors.New("refresh kiro token: response omitted access_token")
	}
	credentials := shallowCopyMap(account.Credentials)
	credentials["access_token"] = result.AccessToken
	if trimmed := strings.TrimSpace(result.RefreshToken); trimmed != "" {
		credentials["refresh_token"] = trimmed
	}
	credentials["auth_method"] = kiro.AuthMethodExternalIDP
	if result.ExpiresIn <= 0 {
		result.ExpiresIn = 3600
	}
	credentials["expires_at"] = time.Now().Add(time.Duration(result.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
	return credentials, nil
}

func applyKiroIDEHeaders(req *http.Request, account *Account) {
	if req == nil || account == nil {
		return
	}
	machineID := kiro.MachineID(kiro.MachineIDInput{
		Configured:   account.GetCredential("machine_id"),
		APIKey:       firstNonEmpty(account.GetCredential("kiro_api_key"), account.GetCredential("api_key")),
		RefreshToken: account.GetCredential("refresh_token"),
		AccountID:    account.ID,
	})
	kiro.ApplyIDEHeaders(req.Header.Set, machineID)
	if tokenType := kiro.TokenTypeHeader(account.GetCredential("auth_method"), account.GetCredential("token_endpoint")); tokenType != "" {
		req.Header.Set("tokentype", tokenType)
	} else if strings.TrimSpace(firstNonEmpty(account.GetCredential("kiro_api_key"), account.GetCredential("api_key"))) != "" {
		req.Header.Set("tokentype", "API_KEY")
	}
}

func resolveKiroTLSProfile(tlsFP *TLSFingerprintProfileService, account *Account) *tlsfingerprint.Profile {
	if tlsFP == nil {
		return nil
	}
	return tlsFP.ResolveTLSProfile(account)
}

func kiroRefreshMethod(account *Account) string {
	if account == nil {
		return kiro.AuthMethodSocial
	}
	method := kiro.NormalizeAuthMethod(account.GetCredential("auth_method"), account.GetCredential("token_endpoint"))
	switch method {
	case kiro.AuthMethodExternalIDP, kiro.AuthMethodIDC, kiro.AuthMethodSocial, kiro.AuthMethodAPIKey:
		return method
	}
	if strings.TrimSpace(account.GetCredential("client_id")) != "" &&
		strings.TrimSpace(account.GetCredential("client_secret")) != "" {
		return kiro.AuthMethodIDC
	}
	return kiro.AuthMethodSocial
}

func kiroUsesSocialRefresh(account *Account) bool {
	if account == nil {
		return false
	}
	return kiroRefreshMethod(account) == kiro.AuthMethodSocial
}

func kiroUsesExternalIDPRefresh(account *Account) bool {
	if account == nil {
		return false
	}
	return kiroRefreshMethod(account) == kiro.AuthMethodExternalIDP
}

func kiroTokenNeedsRefresh(raw string, now time.Time) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	if expiresAt, err := time.Parse(time.RFC3339, raw); err == nil {
		return !expiresAt.After(now.Add(2 * time.Minute))
	}
	if unix, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return !time.Unix(unix, 0).After(now.Add(2 * time.Minute))
	}
	return true
}
