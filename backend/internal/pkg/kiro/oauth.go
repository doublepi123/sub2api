package kiro

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

const (
	BuilderIDIssuerURL  = "https://view.awsapps.com/start"
	BuilderIDClientName = "Kiro IDE"
	// RegisteredRedirectURI is stored on the AWS SSO OIDC client. A loopback URI
	// without a port lets the authorize request use CallbackRedirectURI.
	RegisteredRedirectURI = "http://127.0.0.1/oauth/callback"
	// CallbackRedirectURI is the address the browser lands on. Nothing listens
	// there; the operator copies the full URL from the address bar.
	CallbackRedirectURI         = "http://127.0.0.1:19876/oauth/callback"
	ListAvailableProfilesTarget = "AmazonCodeWhispererService.ListAvailableProfiles"
	// SocialRedirectURI is the loopback address the sign-in page redirects to.
	// Nothing has to listen there; the operator copies the address bar.
	SocialRedirectURI = "http://localhost:3128/oauth/callback"
	SocialIDPGoogle   = "Google"

	// PortalURL is the Kiro web portal used for organization/email login.
	PortalURL = "https://app.kiro.dev"
	// PortalRedirectURI is the loopback base the portal appends its callback
	// path to. Nothing listens there; the operator copies the callback URL.
	PortalRedirectURI = "http://localhost:3128"
	// ExternalIDPRedirectURI is used for the external IdP leg-2 authorize call.
	ExternalIDPRedirectURI = "http://localhost:3128/oauth/callback"
	// AWSIDCRedirectURI is used for the AWS IAM Identity Center leg-2 call.
	AWSIDCRedirectURI = "http://127.0.0.1:3128/oauth/callback"
)

var regionPattern = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// BuilderIDScopes are the CodeWhisperer scopes Kiro requests for AWS Builder ID.
func BuilderIDScopes() []string {
	return []string{
		"codewhisperer:completions",
		"codewhisperer:analysis",
		"codewhisperer:conversations",
		"codewhisperer:transformations",
		"codewhisperer:taskassist",
	}
}

// NormalizeRegion accepts an empty value as the default Kiro region and rejects
// anything that could change the OIDC host.
func NormalizeRegion(region string) (string, error) {
	region = strings.TrimSpace(region)
	if region == "" {
		return DefaultRegion, nil
	}
	if !regionPattern.MatchString(region) {
		return "", fmt.Errorf("invalid kiro region")
	}
	return region, nil
}

func OIDCBaseURL(region string) string {
	return "https://oidc." + normalizedRegion(region) + ".amazonaws.com"
}

func OIDCRegisterURL(region string) string {
	return OIDCBaseURL(region) + "/client/register"
}

func OIDCAuthorizeURL(region string) string {
	return OIDCBaseURL(region) + "/authorize"
}

// RegisterClientRequest is the AWS SSO OIDC RegisterClient body for Builder ID.
type RegisterClientRequest struct {
	ClientName   string   `json:"clientName"`
	ClientType   string   `json:"clientType"`
	Scopes       []string `json:"scopes"`
	GrantTypes   []string `json:"grantTypes"`
	RedirectUris []string `json:"redirectUris"`
	IssuerURL    string   `json:"issuerUrl"`
}

func NewRegisterClientRequest() RegisterClientRequest {
	return RegisterClientRequest{
		ClientName:   BuilderIDClientName,
		ClientType:   "public",
		Scopes:       BuilderIDScopes(),
		GrantTypes:   []string{"authorization_code", "refresh_token"},
		RedirectUris: []string{RegisteredRedirectURI, CallbackRedirectURI},
		IssuerURL:    BuilderIDIssuerURL,
	}
}

// NewRegisterClientRequestForIssuer builds the Builder ID/IAM Identity Center
// authorization-code client registration for a custom start URL.
func NewRegisterClientRequestForIssuer(startURL string) RegisterClientRequest {
	req := NewRegisterClientRequest()
	if issuer := strings.TrimSpace(startURL); issuer != "" {
		req.IssuerURL = issuer
	}
	return req
}

// NewIDCAuthorizationCodeRegisterClientRequest registers a public client for
// the Portal awsidc authorization-code + PKCE flow. Unlike the Builder ID
// flow, only the loopback redirect URI used for leg 2 is registered.
func NewIDCAuthorizationCodeRegisterClientRequest(startURL, redirectURI string) RegisterClientRequest {
	return RegisterClientRequest{
		ClientName:   BuilderIDClientName,
		ClientType:   "public",
		Scopes:       BuilderIDScopes(),
		GrantTypes:   []string{"authorization_code", "refresh_token"},
		RedirectUris: []string{strings.TrimSpace(redirectURI)},
		IssuerURL:    strings.TrimSpace(startURL),
	}
}

// AuthorizationCodeTokenRequest exchanges a Builder ID callback code.
type AuthorizationCodeTokenRequest struct {
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
	GrantType    string `json:"grantType"`
	Code         string `json:"code"`
	RedirectURI  string `json:"redirectUri"`
	CodeVerifier string `json:"codeVerifier"`
}

func NewAuthorizationCodeTokenRequest(clientID, clientSecret, code, redirectURI, codeVerifier string) AuthorizationCodeTokenRequest {
	return AuthorizationCodeTokenRequest{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		GrantType:    "authorization_code",
		Code:         code,
		RedirectURI:  redirectURI,
		CodeVerifier: codeVerifier,
	}
}

// AuthCodeTokenRequest is the AWS SSO OIDC token body used by the Portal
// awsidc leg-2 exchange (camelCase, like the Builder ID token request).
type AuthCodeTokenRequest struct {
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
	GrantType    string `json:"grantType"`
	Code         string `json:"code"`
	RedirectURI  string `json:"redirectUri"`
	CodeVerifier string `json:"codeVerifier"`
}

func NewIDCAuthorizationCodeTokenRequest(clientID, clientSecret, code, redirectURI, codeVerifier string) AuthCodeTokenRequest {
	return AuthCodeTokenRequest{
		ClientID:     strings.TrimSpace(clientID),
		ClientSecret: clientSecret,
		GrantType:    "authorization_code",
		Code:         strings.TrimSpace(code),
		RedirectURI:  strings.TrimSpace(redirectURI),
		CodeVerifier: codeVerifier,
	}
}

// ExternalIDPTokenResponse is the standard OAuth2 (snake_case) token response
// returned by enterprise IdPs such as Microsoft Entra ID and Okta.
type ExternalIDPTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

// BuildIDCAuthorizationURL returns the AWS SSO OIDC authorization-code + PKCE
// authorize URL for the Portal awsidc leg 2.
func BuildIDCAuthorizationURL(region, authorizationEndpoint, clientID, redirectURI, state, codeChallenge string) (string, error) {
	region, err := NormalizeRegion(region)
	if err != nil {
		return "", err
	}
	base := strings.TrimSpace(authorizationEndpoint)
	if base == "" {
		base = OIDCAuthorizeURL(region)
	}
	clientID = strings.TrimSpace(clientID)
	redirectURI = strings.TrimSpace(redirectURI)
	state = strings.TrimSpace(state)
	codeChallenge = strings.TrimSpace(codeChallenge)
	if clientID == "" || redirectURI == "" || state == "" || codeChallenge == "" {
		return "", fmt.Errorf("kiro IdC authorization URL is incomplete")
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("kiro IdC authorization endpoint is invalid")
	}
	query := parsed.Query()
	query.Set("response_type", "code")
	query.Set("client_id", clientID)
	query.Set("redirect_uri", redirectURI)
	query.Set("scopes", strings.Join(BuilderIDScopes(), ","))
	query.Set("state", state)
	query.Set("code_challenge", codeChallenge)
	query.Set("code_challenge_method", "S256")
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

// BuildPortalURL returns a Kiro web portal sign-in URL. The portal redirects
// back to redirectURI (plus its callback path) with the OAuth code or an
// organization descriptor.
func BuildPortalURL(state, codeChallenge, redirectURI string) (string, error) {
	state = strings.TrimSpace(state)
	codeChallenge = strings.TrimSpace(codeChallenge)
	redirectURI = strings.TrimSpace(redirectURI)
	if redirectURI == "" {
		redirectURI = PortalRedirectURI
	}
	if state == "" || codeChallenge == "" {
		return "", fmt.Errorf("kiro portal authorization URL is incomplete")
	}
	query := url.Values{}
	query.Set("state", state)
	query.Set("code_challenge", codeChallenge)
	query.Set("code_challenge_method", "S256")
	query.Set("redirect_uri", redirectURI)
	query.Set("redirect_from", "KiroIDE")
	return PortalURL + "/signin?" + query.Encode(), nil
}

// BuildExternalIDPAuthorizeURL builds the OAuth2 authorization-code + PKCE URL
// for an external IdP discovered from the portal callback.
func BuildExternalIDPAuthorizeURL(authEndpoint, clientID, redirectURI, scopes, codeChallenge, state, loginHint string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(authEndpoint))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("external IdP authorization endpoint is invalid")
	}
	clientID = strings.TrimSpace(clientID)
	redirectURI = strings.TrimSpace(redirectURI)
	state = strings.TrimSpace(state)
	codeChallenge = strings.TrimSpace(codeChallenge)
	if clientID == "" || redirectURI == "" || state == "" || codeChallenge == "" {
		return "", fmt.Errorf("external IdP authorization URL is incomplete")
	}
	query := parsed.Query()
	query.Set("client_id", clientID)
	query.Set("response_type", "code")
	query.Set("redirect_uri", redirectURI)
	query.Set("scope", strings.TrimSpace(scopes))
	query.Set("code_challenge", codeChallenge)
	query.Set("code_challenge_method", "S256")
	query.Set("response_mode", "query")
	query.Set("state", state)
	if hint := strings.TrimSpace(loginHint); hint != "" {
		query.Set("login_hint", hint)
	}
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

// ExternalIDPDiscoveryDoc is the subset of the OIDC discovery document needed
// for the external IdP code flow.
type ExternalIDPDiscoveryDoc struct {
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
}

// DiscoverExternalIDPEndpoints fetches and validates the external IdP OIDC
// discovery document. Redirects are disabled by the supplied client and both
// discovered endpoints must belong to the same allowlisted IdP family as the
// issuer URL.
func DiscoverExternalIDPEndpoints(ctx context.Context, client *http.Client, issuerURL string) (string, string, error) {
	issuerFamily, err := ExternalIDPEndpointFamily(issuerURL)
	if err != nil {
		return "", "", fmt.Errorf("issuer_url rejected: %w", err)
	}
	if client == nil {
		return "", "", fmt.Errorf("oidc discovery client is not configured")
	}
	docURL := strings.TrimRight(strings.TrimSpace(issuerURL), "/") + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, docURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Drain a bounded amount so keep-alive connections can be reused.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return "", "", fmt.Errorf("OIDC discovery request failed (HTTP %d)", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", "", err
	}
	var doc ExternalIDPDiscoveryDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", "", fmt.Errorf("decode OIDC discovery document: %w", err)
	}
	authEndpoint := strings.TrimSpace(doc.AuthorizationEndpoint)
	tokenEndpoint := strings.TrimSpace(doc.TokenEndpoint)
	if authEndpoint == "" || tokenEndpoint == "" {
		return "", "", fmt.Errorf("OIDC discovery document is missing authorization_endpoint or token_endpoint")
	}
	authFamily, err := ExternalIDPEndpointFamily(authEndpoint)
	if err != nil {
		return "", "", fmt.Errorf("authorization_endpoint rejected: %w", err)
	}
	tokenFamily, err := ExternalIDPEndpointFamily(tokenEndpoint)
	if err != nil {
		return "", "", fmt.Errorf("token_endpoint rejected: %w", err)
	}
	if authFamily != issuerFamily || tokenFamily != issuerFamily {
		return "", "", fmt.Errorf("OIDC discovery endpoints do not belong to the issuer's IdP family")
	}
	return authEndpoint, tokenEndpoint, nil
}

// ExtractEmailFromJWT extracts a display email from an unsigned JWT
// access_token. It is for display/metadata only and never used for auth.
func ExtractEmailFromJWT(accessToken string) string {
	parts := strings.Split(strings.TrimSpace(accessToken), ".")
	if len(parts) < 2 {
		return ""
	}
	payload := parts[1]
	decoded, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		decoded, err = base64.StdEncoding.DecodeString(payload)
	}
	if err != nil {
		return ""
	}
	var claims struct {
		Email             string `json:"email"`
		PreferredUsername string `json:"preferred_username"`
		UPN               string `json:"upn"`
		UniqueName        string `json:"unique_name"`
	}
	if err := json.Unmarshal(decoded, &claims); err != nil {
		return ""
	}
	for _, candidate := range []string{claims.Email, claims.PreferredUsername, claims.UPN, claims.UniqueName} {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// BuildAuthorizationURL returns the AWS SSO OIDC authorize URL for a registered client.
func BuildAuthorizationURL(region, clientID, redirectURI, state, codeChallenge string) (string, error) {
	region, err := NormalizeRegion(region)
	if err != nil {
		return "", err
	}
	clientID = strings.TrimSpace(clientID)
	redirectURI = strings.TrimSpace(redirectURI)
	state = strings.TrimSpace(state)
	codeChallenge = strings.TrimSpace(codeChallenge)
	if clientID == "" || redirectURI == "" || state == "" || codeChallenge == "" {
		return "", fmt.Errorf("kiro authorization URL is incomplete")
	}
	query := url.Values{}
	query.Set("response_type", "code")
	query.Set("client_id", clientID)
	query.Set("redirect_uri", redirectURI)
	query.Set("scopes", strings.Join(BuilderIDScopes(), ","))
	query.Set("state", state)
	query.Set("code_challenge", codeChallenge)
	query.Set("code_challenge_method", "S256")
	return OIDCAuthorizeURL(region) + "?" + query.Encode(), nil
}

// SocialTokenRequest exchanges a Google authorization code at the desktop auth host.
type SocialTokenRequest struct {
	Code         string `json:"code"`
	CodeVerifier string `json:"code_verifier"`
	RedirectURI  string `json:"redirect_uri"`
}

func NewSocialTokenRequest(code, verifier, redirectURI string) SocialTokenRequest {
	if strings.TrimSpace(redirectURI) == "" {
		redirectURI = SocialRedirectURI
	}
	return SocialTokenRequest{
		Code:         strings.TrimSpace(code),
		CodeVerifier: verifier,
		RedirectURI:  redirectURI,
	}
}

// BuildSocialAuthorizationURL returns the Kiro Google sign-in URL.
func BuildSocialAuthorizationURL(region, redirectURI, state, codeChallenge string) (string, error) {
	region, err := NormalizeRegion(region)
	if err != nil {
		return "", err
	}
	redirectURI = strings.TrimSpace(redirectURI)
	state = strings.TrimSpace(state)
	codeChallenge = strings.TrimSpace(codeChallenge)
	if redirectURI == "" {
		redirectURI = SocialRedirectURI
	}
	if state == "" || codeChallenge == "" {
		return "", fmt.Errorf("kiro social authorization URL is incomplete")
	}
	query := url.Values{}
	query.Set("idp", SocialIDPGoogle)
	query.Set("redirect_uri", redirectURI)
	query.Set("code_challenge", codeChallenge)
	query.Set("code_challenge_method", "S256")
	query.Set("state", state)
	return "https://prod." + region + ".auth.desktop.kiro.dev/login?" + query.Encode(), nil
}

// ParseAuthorizationInput accepts a callback URL, a query string, or a bare code.
func ParseAuthorizationInput(raw string) (code, state string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ""
	}
	if strings.Contains(raw, "code=") || strings.Contains(raw, "://") {
		candidate := raw
		switch {
		case strings.Contains(candidate, "://"):
		case strings.HasPrefix(candidate, "?"):
			candidate = "http://127.0.0.1/oauth/callback" + candidate
		default:
			candidate = "http://127.0.0.1/oauth/callback?" + strings.TrimPrefix(candidate, "?")
		}
		if parsed, err := url.Parse(candidate); err == nil {
			if code = strings.TrimSpace(parsed.Query().Get("code")); code != "" {
				return code, strings.TrimSpace(parsed.Query().Get("state"))
			}
		}
	}
	return raw, ""
}

func GenerateState() (string, error) {
	return randomToken(32)
}

func GenerateSessionID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func GenerateCodeVerifier() (string, error) {
	return randomToken(32)
}

func GenerateCodeChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func randomToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func ListAvailableProfilesURL(region string) string {
	return "https://" + UsageLimitsHost(region) + "/"
}

// NewListAvailableProfilesRequest asks CodeWhisperer for the Builder ID profile ARN.
func NewListAvailableProfilesRequest(ctx context.Context, region, accessToken, machineID string) (*http.Request, error) {
	return NewListAvailableProfilesRequestWithTokenType(ctx, region, accessToken, machineID, "")
}

// NewListAvailableProfilesRequestWithTokenType adds the tokentype header used
// by enterprise IdP credentials (EXTERNAL_IDP).
func NewListAvailableProfilesRequestWithTokenType(ctx context.Context, region, accessToken, machineID, tokenType string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ListAvailableProfilesURL(region), bytes.NewReader([]byte("{}")))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(accessToken))
	req.Header.Set("Content-Type", "application/x-amz-json-1.0")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("x-amz-target", ListAvailableProfilesTarget)
	req.Header.Set("x-amzn-codewhisperer-optout", "true")
	req.Header.Set("x-amzn-kiro-agent-mode", "vibe")
	req.Header.Set("amz-sdk-invocation-id", uuid.NewString())
	req.Header.Set("amz-sdk-request", "attempt=1; max=1")
	if trimmed := strings.TrimSpace(tokenType); trimmed != "" {
		req.Header.Set("tokentype", trimmed)
	}
	ApplyIDEHeaders(req.Header.Set, machineID)
	return req, nil
}

// ProfileARNFromListAvailableProfiles reads the first profile ARN from a list response.
func ProfileARNFromListAvailableProfiles(body []byte) string {
	var payload struct {
		ProfileArn string `json:"profileArn"`
		Profiles   []struct {
			Arn        string `json:"arn"`
			ProfileArn string `json:"profileArn"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return ""
	}
	if arn := strings.TrimSpace(payload.ProfileArn); arn != "" {
		return arn
	}
	for _, profile := range payload.Profiles {
		if arn := strings.TrimSpace(profile.Arn); arn != "" {
			return arn
		}
		if arn := strings.TrimSpace(profile.ProfileArn); arn != "" {
			return arn
		}
	}
	return ""
}
