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
	// SocialSignInURL is the hosted page that starts Google sign-in.
	SocialSignInURL = "https://app.kiro.dev/signin"
	// SocialRedirectURI is the loopback address the sign-in page redirects to.
	// Nothing has to listen there; the operator copies the address bar.
	SocialRedirectURI  = "http://localhost:3128"
	SocialRedirectFrom = "KiroIDE"
	SocialIDPGoogle    = "Google"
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
func BuildSocialAuthorizationURL(redirectURI, state, codeChallenge string) (string, error) {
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
	query.Set("redirect_from", SocialRedirectFrom)
	return SocialSignInURL + "?" + query.Encode(), nil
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
