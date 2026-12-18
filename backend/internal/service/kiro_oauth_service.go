package service

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/kiro"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyutil"
)

const kiroOAuthSessionTTL = 30 * time.Minute

// KiroOAuthService runs the AWS Builder ID / social / Portal organization OAuth
// flows. The browser opens an authorize URL and the operator pastes the
// localhost callback URL; organization logins may need two callback legs.
type KiroOAuthService struct {
	proxyRepo            ProxyRepository
	sessions             *kiroOAuthSessions
	httpClient           *http.Client
	oidcBaseURL          string
	codewhispererBaseURL string
	socialAuthBaseURL    string
}

func NewKiroOAuthService(proxyRepo ProxyRepository) *KiroOAuthService {
	return &KiroOAuthService{
		proxyRepo: proxyRepo,
		sessions:  newKiroOAuthSessions(),
	}
}

func (s *KiroOAuthService) Stop() {
	if s != nil && s.sessions != nil {
		s.sessions.stop()
	}
}

// UseTestEndpoints redirects OIDC and profile calls. Tests use it to avoid the public AWS hosts.
func (s *KiroOAuthService) UseTestEndpoints(oidcBaseURL, codewhispererBaseURL string, client *http.Client) {
	if s == nil {
		return
	}
	s.oidcBaseURL = strings.TrimRight(strings.TrimSpace(oidcBaseURL), "/")
	s.codewhispererBaseURL = strings.TrimRight(strings.TrimSpace(codewhispererBaseURL), "/")
	s.socialAuthBaseURL = s.oidcBaseURL
	s.httpClient = client
}

type KiroOAuthAuthURLResult struct {
	AuthURL   string `json:"auth_url"`
	SessionID string `json:"session_id"`
	State     string `json:"state"`
}

type KiroOAuthStartOptions struct {
	ProxyID    *int64
	Region     string
	AuthMethod string
	Email      string
	StartURL   string
}

type KiroOAuthExchangeInput struct {
	SessionID   string
	Code        string
	State       string
	CallbackURL string
	ProxyID     *int64
}

type KiroOAuthTokenInfo struct {
	AccessToken           string `json:"access_token"`
	RefreshToken          string `json:"refresh_token"`
	ExpiresIn             int64  `json:"expires_in"`
	ExpiresAt             string `json:"expires_at"`
	ClientID              string `json:"client_id,omitempty"`
	ClientSecret          string `json:"client_secret,omitempty"`
	ClientSecretExpiresAt string `json:"client_secret_expires_at,omitempty"`
	Region                string `json:"region"`
	ProfileARN            string `json:"profile_arn,omitempty"`
	AuthMethod            string `json:"auth_method"`
	Provider              string `json:"provider,omitempty"`
	StartURL              string `json:"start_url,omitempty"`
	TokenEndpoint         string `json:"token_endpoint,omitempty"`
	IssuerURL             string `json:"issuer_url,omitempty"`
	Scopes                string `json:"scopes,omitempty"`
	Email                 string `json:"email,omitempty"`
}

// KiroOAuthExchangeResult is the complete endpoint response. Organization
// leg 1 returns only session_id + authorization_url; the final result preserves
// the existing flat KiroTokenInfo shape (plus metadata fields).
type KiroOAuthExchangeResult struct {
	*KiroOAuthTokenInfo
	SessionID        string `json:"session_id,omitempty"`
	AuthorizationURL string `json:"authorization_url,omitempty"`
}

func (r KiroOAuthExchangeResult) MarshalJSON() ([]byte, error) {
	if r.AuthorizationURL != "" {
		return json.Marshal(struct {
			SessionID        string `json:"session_id"`
			AuthorizationURL string `json:"authorization_url"`
		}{SessionID: r.SessionID, AuthorizationURL: r.AuthorizationURL})
	}
	if r.KiroOAuthTokenInfo == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(r.KiroOAuthTokenInfo)
}

func (s *KiroOAuthService) GenerateAuthURL(ctx context.Context, proxyID *int64, region, authMethod string) (*KiroOAuthAuthURLResult, error) {
	return s.GenerateAuthURLWithOptions(ctx, &KiroOAuthStartOptions{
		ProxyID:    proxyID,
		Region:     region,
		AuthMethod: authMethod,
	})
}

func (s *KiroOAuthService) GenerateAuthURLWithOptions(ctx context.Context, options *KiroOAuthStartOptions) (*KiroOAuthAuthURLResult, error) {
	if s == nil {
		return nil, infraerrors.New(http.StatusInternalServerError, "KIRO_OAUTH_NOT_CONFIGURED", "Kiro OAuth is not configured")
	}
	if options == nil {
		options = &KiroOAuthStartOptions{}
	}
	method, err := normalizeKiroOAuthMethod(options.AuthMethod)
	if err != nil {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_INVALID_AUTH_METHOD", "Kiro auth method is invalid")
	}
	region, err := kiro.NormalizeRegion(options.Region)
	if err != nil {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_INVALID_REGION", "Kiro region is invalid")
	}
	email := strings.TrimSpace(options.Email)
	startURL := strings.TrimSpace(options.StartURL)
	if method == "idc" {
		startURL, err = kiro.ValidateStartURL(startURL)
		if err != nil {
			return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_INVALID_START_URL", "Kiro start URL is invalid")
		}
	} else if method == "organization" && startURL != "" {
		startURL, err = kiro.ValidateStartURL(startURL)
		if err != nil {
			return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_INVALID_START_URL", "Kiro start URL is invalid")
		}
	}
	state, err := kiro.GenerateState()
	if err != nil {
		return nil, infraerrors.New(http.StatusInternalServerError, "KIRO_OAUTH_STATE_FAILED", "failed to generate OAuth state")
	}
	verifier, err := kiro.GenerateCodeVerifier()
	if err != nil {
		return nil, infraerrors.New(http.StatusInternalServerError, "KIRO_OAUTH_VERIFIER_FAILED", "failed to generate PKCE verifier")
	}
	sessionID, err := kiro.GenerateSessionID()
	if err != nil {
		return nil, infraerrors.New(http.StatusInternalServerError, "KIRO_OAUTH_SESSION_FAILED", "failed to generate OAuth session")
	}
	proxyURL, err := s.proxyURL(ctx, options.ProxyID)
	if err != nil {
		return nil, err
	}
	challenge := kiro.GenerateCodeChallenge(verifier)
	switch method {
	case "social":
		authURL, err := kiro.BuildSocialAuthorizationURL(region, kiro.SocialRedirectURI, state, challenge)
		if err != nil {
			return nil, infraerrors.New(http.StatusInternalServerError, "KIRO_OAUTH_AUTHORIZE_URL_FAILED", "failed to build the Kiro authorization URL")
		}
		s.sessions.set(sessionID, &kiroOAuthSession{
			state:       state,
			verifier:    verifier,
			redirectURI: kiro.SocialRedirectURI,
			region:      region,
			proxyURL:    proxyURL,
			authMethod:  "social",
			email:       email,
			startURL:    startURL,
			createdAt:   time.Now(),
		})
		return &KiroOAuthAuthURLResult{AuthURL: authURL, SessionID: sessionID, State: state}, nil

	case "organization":
		authURL, err := kiro.BuildPortalURL(state, challenge, kiro.PortalRedirectURI)
		if err != nil {
			return nil, infraerrors.New(http.StatusInternalServerError, "KIRO_OAUTH_AUTHORIZE_URL_FAILED", "failed to build the Kiro authorization URL")
		}
		s.sessions.set(sessionID, &kiroOAuthSession{
			state:       state,
			verifier:    verifier,
			redirectURI: kiro.PortalRedirectURI,
			region:      region,
			proxyURL:    proxyURL,
			authMethod:  "organization",
			email:       email,
			startURL:    startURL,
			createdAt:   time.Now(),
		})
		return &KiroOAuthAuthURLResult{AuthURL: authURL, SessionID: sessionID, State: state}, nil
	}

	if startURL == "" {
		startURL = kiro.BuilderIDIssuerURL
	}
	var registered struct {
		ClientID              string `json:"clientId"`
		ClientSecret          string `json:"clientSecret"`
		ClientSecretExpiresAt int64  `json:"clientSecretExpiresAt"`
	}
	status, err := s.postJSON(ctx, s.registerURL(region), proxyURL, kiro.NewRegisterClientRequestForIssuer(startURL), &registered)
	if err != nil {
		slog.Warn("kiro_oauth_register_failed", "error", err)
		return nil, infraerrors.New(http.StatusBadGateway, "KIRO_OAUTH_REGISTER_FAILED", "Kiro authorization client registration failed")
	}
	if status < http.StatusOK || status >= http.StatusMultipleChoices || strings.TrimSpace(registered.ClientID) == "" || strings.TrimSpace(registered.ClientSecret) == "" {
		slog.Warn("kiro_oauth_register_rejected", "status", status)
		return nil, infraerrors.Newf(http.StatusBadGateway, "KIRO_OAUTH_REGISTER_FAILED", "Kiro authorization client registration failed (HTTP %d)", status)
	}

	authURL, err := kiro.BuildAuthorizationURL(region, registered.ClientID, kiro.CallbackRedirectURI, state, challenge)
	if err != nil {
		return nil, infraerrors.New(http.StatusInternalServerError, "KIRO_OAUTH_AUTHORIZE_URL_FAILED", "failed to build the Kiro authorization URL")
	}
	session := &kiroOAuthSession{
		state:        state,
		verifier:     verifier,
		clientID:     registered.ClientID,
		clientSecret: registered.ClientSecret,
		redirectURI:  kiro.CallbackRedirectURI,
		region:       region,
		proxyURL:     proxyURL,
		authMethod:   "idc",
		email:        email,
		startURL:     startURL,
		createdAt:    time.Now(),
	}
	if registered.ClientSecretExpiresAt > 0 {
		session.clientSecretExpiresAt = time.Unix(registered.ClientSecretExpiresAt, 0).UTC()
	}
	s.sessions.set(sessionID, session)
	return &KiroOAuthAuthURLResult{AuthURL: authURL, SessionID: sessionID, State: state}, nil
}

type kiroCompletedCallback struct {
	kind                  string // social, idc, external_idp
	code                  string
	codeVerifier          string
	redirectURI           string
	clientID              string
	clientSecret          string
	clientSecretExpiresAt time.Time
	tokenEndpoint         string
	issuerURL             string
	scopes                string
	startURL              string
	region                string
	email                 string
}

type kiroTokenResponse struct {
	accessToken  string
	refreshToken string
	expiresIn    int64
	profileARN   string
}

func (s *KiroOAuthService) ExchangeCode(ctx context.Context, input *KiroOAuthExchangeInput) (*KiroOAuthExchangeResult, error) {
	if s == nil {
		return nil, infraerrors.New(http.StatusInternalServerError, "KIRO_OAUTH_NOT_CONFIGURED", "Kiro OAuth is not configured")
	}
	if input == nil || strings.TrimSpace(input.SessionID) == "" {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_SESSION_NOT_FOUND", "Kiro OAuth session was not found or has expired")
	}
	session, ok := s.sessions.get(input.SessionID)
	if !ok {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_SESSION_NOT_FOUND", "Kiro OAuth session was not found or has expired")
	}
	callbackURL := strings.TrimSpace(input.CallbackURL)
	if callbackURL == "" && looksLikeKiroCallbackURL(input.Code) {
		callbackURL = strings.TrimSpace(input.Code)
	}
	if callbackURL != "" {
		return s.exchangeCallbackURL(ctx, input, session, callbackURL)
	}
	return s.exchangeLegacyCode(ctx, input, session)
}

func looksLikeKiroCallbackURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if !strings.Contains(trimmed, "://") {
		return false
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	return parsed.Path == "/oauth/callback" || parsed.Path == "/signin/callback"
}

func (s *KiroOAuthService) exchangeLegacyCode(ctx context.Context, input *KiroOAuthExchangeInput, session *kiroOAuthSession) (*KiroOAuthExchangeResult, error) {
	code, parsedState := kiro.ParseAuthorizationInput(input.Code)
	if code == "" {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_CODE_REQUIRED", "Kiro authorization code is required")
	}
	state := strings.TrimSpace(input.State)
	if state == "" {
		state = parsedState
	} else if parsedState != "" && !sameOAuthState(state, parsedState) {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_INVALID_STATE", "Kiro OAuth state does not match this session")
	}
	if state == "" {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_STATE_REQUIRED", "Kiro callback URL is missing the OAuth state")
	}
	if !sameOAuthState(state, session.state) {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_INVALID_STATE", "Kiro OAuth state does not match this session")
	}
	if session.authMethod == "organization" {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_CALLBACK_URL_REQUIRED", "Kiro organization login requires a complete callback URL")
	}
	proxyURL, err := s.resolveExchangeProxy(ctx, input, session)
	if err != nil {
		return nil, err
	}
	callback := &kiroCompletedCallback{
		kind:                  session.authMethod,
		code:                  code,
		codeVerifier:          session.verifier,
		redirectURI:           session.redirectURI,
		clientID:              session.clientID,
		clientSecret:          session.clientSecret,
		clientSecretExpiresAt: session.clientSecretExpiresAt,
		region:                session.region,
		startURL:              session.startURL,
	}
	return s.exchangeSessionToken(ctx, input.SessionID, session, proxyURL, callback)
}

func (s *KiroOAuthService) resolveExchangeProxy(ctx context.Context, input *KiroOAuthExchangeInput, session *kiroOAuthSession) (string, error) {
	if input.ProxyID == nil {
		return session.proxyURL, nil
	}
	return s.proxyURL(ctx, input.ProxyID)
}

func (s *KiroOAuthService) exchangeCallbackURL(ctx context.Context, input *KiroOAuthExchangeInput, session *kiroOAuthSession, rawURL string) (*KiroOAuthExchangeResult, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || !isLoopbackCallbackHost(parsed.Hostname()) {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_CALLBACK_URL_INVALID", "Kiro callback URL is invalid")
	}
	path := parsed.Path
	if path != "/oauth/callback" && path != "/signin/callback" {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_CALLBACK_URL_INVALID", "Kiro callback URL is not recognized")
	}
	proxyURL, err := s.resolveExchangeProxy(ctx, input, session)
	if err != nil {
		return nil, err
	}
	query := parsed.Query()
	if session.authMethod == "organization" {
		return s.exchangeOrganizationCallback(ctx, input.SessionID, session, path, query, proxyURL)
	}
	return s.exchangePortalLegacyCallback(ctx, input, session, query, proxyURL)
}

func isLoopbackCallbackHost(host string) bool {
	host = strings.TrimSpace(host)
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *KiroOAuthService) exchangePortalLegacyCallback(ctx context.Context, input *KiroOAuthExchangeInput, session *kiroOAuthSession, query url.Values, proxyURL string) (*KiroOAuthExchangeResult, error) {
	get := func(key string) string { return strings.TrimSpace(query.Get(key)) }
	if errParam := get("error"); errParam != "" {
		s.sessions.delete(input.SessionID)
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_CALLBACK_ERROR", "Kiro authorization failed: "+errParam)
	}
	code := get("code")
	if code == "" {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_CODE_REQUIRED", "Kiro authorization code is required")
	}
	state := get("state")
	if state == "" {
		state = strings.TrimSpace(input.State)
	} else if input.State != "" && !sameOAuthState(strings.TrimSpace(input.State), state) {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_INVALID_STATE", "Kiro OAuth state does not match this session")
	}
	if state == "" {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_STATE_REQUIRED", "Kiro callback URL is missing the OAuth state")
	}
	if !sameOAuthState(state, session.state) {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_INVALID_STATE", "Kiro OAuth state does not match this session")
	}
	callback := &kiroCompletedCallback{
		kind:                  session.authMethod,
		code:                  code,
		codeVerifier:          session.verifier,
		redirectURI:           session.redirectURI,
		clientID:              session.clientID,
		clientSecret:          session.clientSecret,
		clientSecretExpiresAt: session.clientSecretExpiresAt,
		region:                session.region,
		startURL:              session.startURL,
	}
	return s.exchangeSessionToken(ctx, input.SessionID, session, proxyURL, callback)
}

func (s *KiroOAuthService) exchangeOrganizationCallback(ctx context.Context, sessionID string, session *kiroOAuthSession, path string, query url.Values, proxyURL string) (*KiroOAuthExchangeResult, error) {
	get := func(key string) string { return strings.TrimSpace(query.Get(key)) }

	// Leg 2: browser returned from the external IdP or AWS SSO authorize page.
	if path == "/oauth/callback" {
		if leg2, ok := s.sessions.getLeg2(sessionID); ok {
			state := get("state")
			if state == "" || !sameOAuthState(state, leg2.state) {
				return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_INVALID_STATE", "Kiro OAuth state does not match this session")
			}
			if errParam := get("error"); errParam != "" {
				s.sessions.delete(sessionID)
				return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_CALLBACK_ERROR", "Organization SSO authorization failed: "+errParam)
			}
			code := get("code")
			if code == "" {
				return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_CODE_REQUIRED", "Kiro authorization code is required")
			}
			callback := &kiroCompletedCallback{
				code:                  code,
				codeVerifier:          leg2.verifier,
				redirectURI:           leg2.redirectURI,
				clientID:              leg2.clientID,
				clientSecret:          leg2.clientSecret,
				clientSecretExpiresAt: leg2.clientSecretExpiresAt,
				tokenEndpoint:         leg2.tokenEndpoint,
				issuerURL:             leg2.issuerURL,
				scopes:                leg2.scopes,
				startURL:              leg2.startURL,
				region:                leg2.region,
			}
			if leg2.kind == kiroOAuthLeg2ExternalIDP {
				callback.kind = "external_idp"
			} else {
				callback.kind = "idc"
			}
			return s.exchangeSessionToken(ctx, sessionID, session, proxyURL, callback)
		}
	}

	if errParam := get("error"); errParam != "" && get("code") == "" {
		s.sessions.delete(sessionID)
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_CALLBACK_ERROR", "Organization SSO authorization failed: "+errParam)
	}

	loginOption := get("login_option")
	issuerURL := get("issuer_url")
	code := get("code")

	// Leg 1: AWS IAM Identity Center organization descriptor.
	if path != "/oauth/callback" && code == "" && strings.EqualFold(loginOption, "awsidc") {
		if _, exists := s.sessions.getLeg2(sessionID); exists {
			return nil, infraerrors.New(http.StatusConflict, "KIRO_OAUTH_LEG_IN_PROGRESS", "Organization login already has a pending authorization leg")
		}
		if issuerURL == "" {
			s.sessions.delete(sessionID)
			return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_IDC_ISSUER_REQUIRED", "AWS IAM Identity Center callback is missing a valid issuer_url")
		}
		validatedIssuer, err := kiro.ValidateStartURL(issuerURL)
		if err != nil || validatedIssuer != issuerURL {
			s.sessions.delete(sessionID)
			return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_IDC_ISSUER_INVALID", "AWS IAM Identity Center callback is missing a valid issuer_url")
		}
		regionRaw := get("idc_region")
		if regionRaw == "" {
			regionRaw = get("region")
		}
		if regionRaw == "" {
			regionRaw = kiro.DefaultRegion
		}
		region, err := kiro.NormalizeRegion(regionRaw)
		if err != nil {
			s.sessions.delete(sessionID)
			return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_INVALID_REGION", "Kiro region is invalid")
		}
		redirectURI := kiro.AWSIDCRedirectURI
		var registered struct {
			ClientID              string `json:"clientId"`
			ClientSecret          string `json:"clientSecret"`
			ClientSecretExpiresAt int64  `json:"clientSecretExpiresAt"`
			AuthorizationEndpoint string `json:"authorizationEndpoint"`
			TokenEndpoint         string `json:"tokenEndpoint"`
		}
		status, err := s.postJSON(ctx, s.registerURL(region), proxyURL, kiro.NewIDCAuthorizationCodeRegisterClientRequest(issuerURL, redirectURI), &registered)
		if err != nil || status < http.StatusOK || status >= http.StatusMultipleChoices || strings.TrimSpace(registered.ClientID) == "" || strings.TrimSpace(registered.ClientSecret) == "" {
			if err != nil {
				slog.Warn("kiro_oauth_idc_register_failed", "error", err)
			} else {
				slog.Warn("kiro_oauth_idc_register_rejected", "status", status)
			}
			s.sessions.delete(sessionID)
			return nil, infraerrors.New(http.StatusBadGateway, "KIRO_OAUTH_IDC_REGISTER_FAILED", "AWS IAM Identity Center client registration failed")
		}
		verifier, err := kiro.GenerateCodeVerifier()
		if err != nil {
			s.sessions.delete(sessionID)
			return nil, infraerrors.New(http.StatusInternalServerError, "KIRO_OAUTH_VERIFIER_FAILED", "failed to generate PKCE verifier")
		}
		state2, err := kiro.GenerateState()
		if err != nil {
			s.sessions.delete(sessionID)
			return nil, infraerrors.New(http.StatusInternalServerError, "KIRO_OAUTH_STATE_FAILED", "failed to generate OAuth state")
		}
		authorizeURL, err := kiro.BuildIDCAuthorizationURL(region, registered.AuthorizationEndpoint, registered.ClientID, redirectURI, state2, kiro.GenerateCodeChallenge(verifier))
		if err != nil {
			s.sessions.delete(sessionID)
			return nil, infraerrors.New(http.StatusInternalServerError, "KIRO_OAUTH_AUTHORIZE_URL_FAILED", "failed to build the Kiro authorization URL")
		}
		effectiveStartURL := session.startURL
		if effectiveStartURL == "" {
			effectiveStartURL = issuerURL
		}
		leg2 := &kiroOAuthLeg2State{
			kind:                  kiroOAuthLeg2AWSIDC,
			state:                 state2,
			verifier:              verifier,
			tokenEndpoint:         strings.TrimSpace(registered.TokenEndpoint),
			clientID:              registered.ClientID,
			clientSecret:          registered.ClientSecret,
			redirectURI:           redirectURI,
			startURL:              effectiveStartURL,
			issuerURL:             issuerURL,
			region:                region,
			clientSecretExpiresAt: int64ToTime(registered.ClientSecretExpiresAt),
		}
		if !s.sessions.setLeg2IfEmpty(sessionID, leg2) {
			return nil, infraerrors.New(http.StatusConflict, "KIRO_OAUTH_LEG_IN_PROGRESS", "Organization login already has a pending authorization leg")
		}
		return &KiroOAuthExchangeResult{SessionID: sessionID, AuthorizationURL: authorizeURL}, nil
	}

	// Leg 1: external IdP (Microsoft Entra ID / Okta) organization descriptor.
	if path != "/oauth/callback" && code == "" && (strings.EqualFold(loginOption, "external_idp") || issuerURL != "") {
		if _, exists := s.sessions.getLeg2(sessionID); exists {
			return nil, infraerrors.New(http.StatusConflict, "KIRO_OAUTH_LEG_IN_PROGRESS", "Organization login already has a pending authorization leg")
		}
		clientID := get("client_id")
		scopes := get("scopes")
		loginHint := get("login_hint")
		if issuerURL == "" || clientID == "" {
			s.sessions.delete(sessionID)
			return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_EXTERNAL_IDP_DESCRIPTOR_INVALID", "Enterprise SSO callback is missing issuer_url or client_id")
		}
		if _, err := kiro.ExternalIDPEndpointFamily(issuerURL); err != nil {
			s.sessions.delete(sessionID)
			return nil, infraerrors.Newf(http.StatusBadRequest, "KIRO_OAUTH_EXTERNAL_IDP_ISSUER_REJECTED", "Enterprise SSO issuer_url rejected: %s", err.Error())
		}
		region := ""
		regionRaw := get("idc_region")
		if regionRaw == "" {
			regionRaw = get("region")
		}
		if regionRaw != "" {
			normalized, err := kiro.NormalizeRegion(regionRaw)
			if err != nil {
				s.sessions.delete(sessionID)
				return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_INVALID_REGION", "Kiro region is invalid")
			}
			region = normalized
		}
		discoveryClient, err := s.discoveryClient(proxyURL)
		if err != nil {
			s.sessions.delete(sessionID)
			return nil, err
		}
		authEndpoint, tokenEndpoint, err := kiro.DiscoverExternalIDPEndpoints(ctx, discoveryClient, issuerURL)
		if err != nil {
			slog.Warn("kiro_oauth_external_idp_discovery_failed", "error", err)
			s.sessions.delete(sessionID)
			return nil, infraerrors.Newf(http.StatusBadGateway, "KIRO_OAUTH_EXTERNAL_IDP_DISCOVERY_FAILED", "Enterprise SSO OIDC discovery failed: %s", err.Error())
		}
		verifier, err := kiro.GenerateCodeVerifier()
		if err != nil {
			s.sessions.delete(sessionID)
			return nil, infraerrors.New(http.StatusInternalServerError, "KIRO_OAUTH_VERIFIER_FAILED", "failed to generate PKCE verifier")
		}
		state2, err := kiro.GenerateState()
		if err != nil {
			s.sessions.delete(sessionID)
			return nil, infraerrors.New(http.StatusInternalServerError, "KIRO_OAUTH_STATE_FAILED", "failed to generate OAuth state")
		}
		redirectURI := kiro.ExternalIDPRedirectURI
		authorizeURL, err := kiro.BuildExternalIDPAuthorizeURL(authEndpoint, clientID, redirectURI, scopes, kiro.GenerateCodeChallenge(verifier), state2, loginHint)
		if err != nil {
			s.sessions.delete(sessionID)
			return nil, infraerrors.New(http.StatusInternalServerError, "KIRO_OAUTH_AUTHORIZE_URL_FAILED", "failed to build the Kiro authorization URL")
		}
		leg2 := &kiroOAuthLeg2State{
			kind:          kiroOAuthLeg2ExternalIDP,
			state:         state2,
			verifier:      verifier,
			tokenEndpoint: tokenEndpoint,
			issuerURL:     issuerURL,
			clientID:      clientID,
			scopes:        scopes,
			redirectURI:   redirectURI,
			region:        region,
		}
		if !s.sessions.setLeg2IfEmpty(sessionID, leg2) {
			return nil, infraerrors.New(http.StatusConflict, "KIRO_OAUTH_LEG_IN_PROGRESS", "Organization login already has a pending authorization leg")
		}
		return &KiroOAuthExchangeResult{SessionID: sessionID, AuthorizationURL: authorizeURL}, nil
	}

	// Organization portal account that signed in with a social provider instead.
	errParam := get("error")
	if code == "" && errParam == "" {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_CALLBACK_URL_INVALID", "Kiro callback URL is not recognized or state does not match")
	}
	state := get("state")
	if state == "" || !sameOAuthState(state, session.state) {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_INVALID_STATE", "Kiro OAuth state does not match this session")
	}
	if errParam != "" {
		s.sessions.delete(sessionID)
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_CALLBACK_ERROR", "Kiro authorization failed: "+errParam)
	}
	redirectURI := strings.TrimRight(session.redirectURI, "/") + path
	if loginOption != "" {
		redirectURI += "?login_option=" + url.QueryEscape(loginOption)
	}
	callback := &kiroCompletedCallback{
		kind:         "social",
		code:         code,
		codeVerifier: session.verifier,
		redirectURI:  redirectURI,
		region:       session.region,
	}
	return s.exchangeSessionToken(ctx, sessionID, session, proxyURL, callback)
}

func int64ToTime(seconds int64) time.Time {
	if seconds <= 0 {
		return time.Time{}
	}
	return time.Unix(seconds, 0).UTC()
}

func (s *KiroOAuthService) exchangeSessionToken(ctx context.Context, sessionID string, session *kiroOAuthSession, proxyURL string, callback *kiroCompletedCallback) (*KiroOAuthExchangeResult, error) {
	if !s.sessions.beginExchange(sessionID) {
		return nil, infraerrors.New(http.StatusConflict, "KIRO_OAUTH_EXCHANGE_IN_PROGRESS", "Another exchange is in progress or the session has ended")
	}
	retryable := false
	defer func() { s.sessions.finishExchange(sessionID, retryable) }()

	token, retry, err := s.performTokenExchange(ctx, session, proxyURL, callback)
	retryable = retry
	if err != nil {
		return nil, err
	}
	info, err := s.buildTokenInfo(ctx, session, proxyURL, callback, token)
	if err != nil {
		return nil, err
	}
	return &KiroOAuthExchangeResult{KiroOAuthTokenInfo: info}, nil
}

func (s *KiroOAuthService) performTokenExchange(ctx context.Context, session *kiroOAuthSession, proxyURL string, callback *kiroCompletedCallback) (*kiroTokenResponse, bool, error) {
	switch callback.kind {
	case "social":
		var token struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			ExpiresIn    int64  `json:"expiresIn"`
			ProfileArn   string `json:"profileArn"`
		}
		status, err := s.postJSON(ctx, s.socialTokenURL(session.region), proxyURL, kiro.NewSocialTokenRequest(callback.code, callback.codeVerifier, callback.redirectURI), &token)
		if err != nil {
			retry := status == 0 || status == http.StatusTooManyRequests || status >= 500
			slog.Warn("kiro_oauth_exchange_failed", "error", err)
			return nil, retry, kiroExchangeHTTPError(status, retry)
		}
		if status < http.StatusOK || status >= http.StatusMultipleChoices {
			retry := status == http.StatusTooManyRequests || status >= 500
			slog.Warn("kiro_oauth_exchange_rejected", "status", status)
			return nil, retry, kiroExchangeRejectedError(status, retry)
		}
		if strings.TrimSpace(token.AccessToken) == "" {
			return nil, false, infraerrors.New(http.StatusBadGateway, "KIRO_OAUTH_NO_ACCESS_TOKEN", "Kiro token response did not include an access token")
		}
		if strings.TrimSpace(token.RefreshToken) == "" {
			return nil, false, infraerrors.New(http.StatusBadGateway, "KIRO_OAUTH_NO_REFRESH_TOKEN", "Kiro token response did not include a refresh token")
		}
		return &kiroTokenResponse{accessToken: token.AccessToken, refreshToken: token.RefreshToken, expiresIn: token.ExpiresIn, profileARN: token.ProfileArn}, false, nil

	case "external_idp":
		if err := kiro.ValidateExternalIDPEndpoint(callback.tokenEndpoint); err != nil {
			slog.Warn("kiro_oauth_external_idp_token_endpoint_rejected", "error", err)
			return nil, false, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_EXTERNAL_IDP_ENDPOINT_REJECTED", "External IdP token_endpoint was rejected")
		}
		if issuer := strings.TrimSpace(callback.issuerURL); issuer != "" {
			issuerFamily, err := kiro.ExternalIDPEndpointFamily(issuer)
			if err != nil {
				return nil, false, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_EXTERNAL_IDP_ENDPOINT_REJECTED", "External IdP issuer_url was rejected")
			}
			tokenFamily, err := kiro.ExternalIDPEndpointFamily(callback.tokenEndpoint)
			if err != nil || tokenFamily != issuerFamily {
				return nil, false, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_EXTERNAL_IDP_ENDPOINT_REJECTED", "External IdP issuer and token endpoints do not belong to the same IdP family")
			}
		}
		values := url.Values{}
		values.Set("client_id", callback.clientID)
		values.Set("grant_type", "authorization_code")
		values.Set("code", strings.TrimSpace(callback.code))
		values.Set("redirect_uri", callback.redirectURI)
		values.Set("code_verifier", callback.codeVerifier)
		if scope := strings.TrimSpace(callback.scopes); scope != "" {
			values.Set("scope", scope)
		}
		var token kiro.ExternalIDPTokenResponse
		status, err := s.postForm(ctx, callback.tokenEndpoint, proxyURL, values, &token)
		if err != nil {
			retry := status == 0 || status == http.StatusTooManyRequests || status >= 500
			slog.Warn("kiro_oauth_external_idp_exchange_failed", "error", err)
			return nil, retry, kiroExchangeHTTPError(status, retry)
		}
		if status < http.StatusOK || status >= http.StatusMultipleChoices {
			retry := status == http.StatusTooManyRequests || status >= 500
			slog.Warn("kiro_oauth_external_idp_exchange_rejected", "status", status)
			return nil, retry, kiroExchangeRejectedError(status, retry)
		}
		if strings.TrimSpace(token.AccessToken) == "" {
			return nil, false, infraerrors.New(http.StatusBadGateway, "KIRO_OAUTH_NO_ACCESS_TOKEN", "Kiro token response did not include an access token")
		}
		if strings.TrimSpace(token.RefreshToken) == "" {
			return nil, false, infraerrors.New(http.StatusBadGateway, "KIRO_OAUTH_NO_REFRESH_TOKEN", "Kiro token response did not include a refresh token")
		}
		return &kiroTokenResponse{accessToken: token.AccessToken, refreshToken: token.RefreshToken, expiresIn: token.ExpiresIn}, false, nil

	default: // Builder ID / IdC authorization-code + PKCE (including awsidc)
		endpoint := strings.TrimSpace(callback.tokenEndpoint)
		if endpoint == "" {
			endpoint = s.tokenURL(callback.region)
		}
		var token struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			ExpiresIn    int64  `json:"expiresIn"`
			ProfileArn   string `json:"profileArn"`
		}
		payload := kiro.NewAuthorizationCodeTokenRequest(callback.clientID, callback.clientSecret, callback.code, callback.redirectURI, callback.codeVerifier)
		status, err := s.postJSON(ctx, endpoint, proxyURL, payload, &token)
		if err != nil {
			retry := status == 0 || status == http.StatusTooManyRequests || status >= 500
			slog.Warn("kiro_oauth_exchange_failed", "error", err)
			return nil, retry, kiroExchangeHTTPError(status, retry)
		}
		if status < http.StatusOK || status >= http.StatusMultipleChoices {
			retry := status == http.StatusTooManyRequests || status >= 500
			slog.Warn("kiro_oauth_exchange_rejected", "status", status)
			return nil, retry, kiroExchangeRejectedError(status, retry)
		}
		if strings.TrimSpace(token.AccessToken) == "" {
			return nil, false, infraerrors.New(http.StatusBadGateway, "KIRO_OAUTH_NO_ACCESS_TOKEN", "Kiro token response did not include an access token")
		}
		if strings.TrimSpace(token.RefreshToken) == "" {
			return nil, false, infraerrors.New(http.StatusBadGateway, "KIRO_OAUTH_NO_REFRESH_TOKEN", "Kiro token response did not include a refresh token")
		}
		return &kiroTokenResponse{accessToken: token.AccessToken, refreshToken: token.RefreshToken, expiresIn: token.ExpiresIn, profileARN: token.ProfileArn}, false, nil
	}
}

func kiroExchangeHTTPError(status int, retry bool) error {
	if retry {
		if status > 0 {
			return infraerrors.Newf(http.StatusBadGateway, "KIRO_OAUTH_EXCHANGE_TEMPORARY", "Kiro token exchange temporarily unavailable (HTTP %d). Retry with this callback.", status)
		}
		return infraerrors.New(http.StatusBadGateway, "KIRO_OAUTH_EXCHANGE_TEMPORARY", "Kiro token exchange temporarily unavailable. Retry with this callback.")
	}
	return infraerrors.New(http.StatusBadGateway, "KIRO_OAUTH_EXCHANGE_FAILED", "Kiro authorization code exchange failed")
}

func kiroExchangeRejectedError(status int, retry bool) error {
	if retry {
		return infraerrors.Newf(http.StatusBadGateway, "KIRO_OAUTH_EXCHANGE_TEMPORARY", "Kiro temporarily rejected the exchange (HTTP %d). Retry with this callback.", status)
	}
	return infraerrors.Newf(http.StatusBadGateway, "KIRO_OAUTH_EXCHANGE_FAILED", "Kiro authorization code exchange failed (HTTP %d)", status)
}

func (s *KiroOAuthService) buildTokenInfo(ctx context.Context, session *kiroOAuthSession, proxyURL string, callback *kiroCompletedCallback, token *kiroTokenResponse) (*KiroOAuthTokenInfo, error) {
	if token.expiresIn <= 0 {
		token.expiresIn = 3600
	}
	expiresAt := time.Now().Add(time.Duration(token.expiresIn) * time.Second).UTC()
	info := &KiroOAuthTokenInfo{
		AccessToken:  token.accessToken,
		RefreshToken: token.refreshToken,
		ExpiresIn:    token.expiresIn,
		ExpiresAt:    expiresAt.Format(time.RFC3339),
		Region:       session.region,
		ProfileARN:   strings.TrimSpace(token.profileARN),
		Email:        strings.TrimSpace(session.email),
	}
	switch callback.kind {
	case "social":
		info.AuthMethod = "social"
		info.Provider = ""
	case "external_idp":
		info.AuthMethod = "external_idp"
		info.Provider = kiro.ExternalIDPProvider(callback.issuerURL)
		info.ClientID = callback.clientID
		info.TokenEndpoint = callback.tokenEndpoint
		info.IssuerURL = callback.issuerURL
		if strings.TrimSpace(callback.scopes) != "" {
			info.Scopes = callback.scopes
		}
		if callback.region != "" {
			info.Region = callback.region
		}
		if strings.TrimSpace(info.Email) == "" {
			info.Email = kiro.ExtractEmailFromJWT(token.accessToken)
		}
		if session.startURL != "" {
			info.StartURL = session.startURL
		}
	case "idc":
		info.AuthMethod = "idc"
		startURL := strings.TrimSpace(callback.startURL)
		if startURL == "" {
			startURL = strings.TrimSpace(session.startURL)
		}
		if startURL == "" {
			startURL = kiro.BuilderIDIssuerURL
		}
		info.Provider = kiro.IDCProvider(startURL)
		info.StartURL = startURL
		info.ClientID = callback.clientID
		info.ClientSecret = callback.clientSecret
		if callback.region != "" {
			info.Region = callback.region
		}
		if !callback.clientSecretExpiresAt.IsZero() {
			info.ClientSecretExpiresAt = callback.clientSecretExpiresAt.Format(time.RFC3339)
		}
		info.TokenEndpoint = ""
		info.IssuerURL = ""
	}
	if info.Region == "" {
		info.Region = kiro.DefaultRegion
	}
	if info.ProfileARN == "" {
		tokenType := ""
		if info.AuthMethod == "external_idp" {
			tokenType = "EXTERNAL_IDP"
		}
		info.ProfileARN = s.lookupProfileARN(ctx, info.Region, proxyURL, token.accessToken, token.refreshToken, tokenType)
	}
	return info, nil
}

func (s *KiroOAuthService) lookupProfileARN(ctx context.Context, region, proxyURL, accessToken, refreshToken, tokenType string) string {
	req, err := kiro.NewListAvailableProfilesRequestWithTokenType(ctx, region, accessToken, kiro.MachineID(kiro.MachineIDInput{RefreshToken: refreshToken}), tokenType)
	if err != nil {
		slog.Warn("kiro_oauth_profile_lookup_failed", "error", err)
		return ""
	}
	if base := strings.TrimSpace(s.codewhispererBaseURL); base != "" {
		rewritten, parseErr := url.Parse(strings.TrimRight(base, "/") + "/")
		if parseErr != nil {
			slog.Warn("kiro_oauth_profile_lookup_failed", "error", parseErr)
			return ""
		}
		req.URL = rewritten
	}
	client, err := s.client(proxyURL)
	if err != nil {
		slog.Warn("kiro_oauth_profile_lookup_failed", "error", err)
		return ""
	}
	resp, err := client.Do(req)
	if err != nil {
		slog.Warn("kiro_oauth_profile_lookup_failed", "error", err)
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || resp.StatusCode >= http.StatusBadRequest {
		slog.Warn("kiro_oauth_profile_lookup_rejected", "status", resp.StatusCode)
		return ""
	}
	return kiro.ProfileARNFromListAvailableProfiles(body)
}

func (s *KiroOAuthService) registerURL(region string) string {
	if s != nil && s.oidcBaseURL != "" {
		return s.oidcBaseURL + "/client/register"
	}
	return kiro.OIDCRegisterURL(region)
}

func (s *KiroOAuthService) tokenURL(region string) string {
	if s != nil && s.oidcBaseURL != "" {
		return s.oidcBaseURL + "/token"
	}
	return kiro.OIDCTokenURL(region)
}

func (s *KiroOAuthService) socialTokenURL(region string) string {
	if s != nil && s.socialAuthBaseURL != "" {
		return s.socialAuthBaseURL + "/oauth/token"
	}
	return kiro.SocialTokenURL(region)
}

func normalizeKiroOAuthMethod(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "idc", "builder_id", "builder-id", "builderid", "iam":
		return "idc", nil
	case "social", "google", "github":
		return "social", nil
	case "organization", "org", "external_idp", "awsidc", "portal":
		return "organization", nil
	default:
		return "", errors.New("invalid kiro auth method")
	}
}

func (s *KiroOAuthService) postJSON(ctx context.Context, endpoint, proxyURL string, payload, out any) (int, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	return s.doJSONRequest(req, proxyURL, out)
}

func (s *KiroOAuthService) postForm(ctx context.Context, endpoint, proxyURL string, values url.Values, out any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(values.Encode()))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	return s.doJSONRequest(req, proxyURL, out)
}

func (s *KiroOAuthService) doJSONRequest(req *http.Request, proxyURL string, out any) (int, error) {
	client, err := s.client(proxyURL)
	if err != nil {
		return 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 && resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

func (s *KiroOAuthService) client(proxyURL string) (*http.Client, error) {
	if s != nil && s.httpClient != nil {
		clone := *s.httpClient
		clone.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		return &clone, nil
	}
	transport := &http.Transport{}
	if strings.TrimSpace(proxyURL) != "" {
		parsed, err := url.Parse(proxyURL)
		if err != nil {
			return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_PROXY_INVALID", "proxy URL is invalid")
		}
		if err := proxyutil.ConfigureTransportProxy(transport, parsed); err != nil {
			return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_PROXY_INVALID", "proxy URL is invalid")
		}
	}
	return &http.Client{
		Timeout:   25 * time.Second,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

func (s *KiroOAuthService) discoveryClient(proxyURL string) (*http.Client, error) {
	return s.client(proxyURL)
}

func (s *KiroOAuthService) proxyURL(ctx context.Context, proxyID *int64) (string, error) {
	if proxyID == nil {
		return "", nil
	}
	if s == nil || s.proxyRepo == nil {
		return "", infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_PROXY_NOT_AVAILABLE", "proxy lookup is unavailable")
	}
	proxy, err := s.proxyRepo.GetByID(ctx, *proxyID)
	if err != nil {
		if errors.Is(err, ErrProxyNotFound) {
			return "", infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_PROXY_NOT_FOUND", "configured proxy was not found")
		}
		return "", infraerrors.New(http.StatusServiceUnavailable, "KIRO_OAUTH_PROXY_LOOKUP_FAILED", "proxy lookup is temporarily unavailable")
	}
	if proxy == nil {
		return "", infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_PROXY_NOT_FOUND", "configured proxy was not found")
	}
	return proxy.URL(), nil
}

func sameOAuthState(left, right string) bool {
	if len(left) != len(right) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(left), []byte(right)) == 1
}

type kiroOAuthLeg2Kind string

const (
	kiroOAuthLeg2ExternalIDP kiroOAuthLeg2Kind = "external_idp"
	kiroOAuthLeg2AWSIDC      kiroOAuthLeg2Kind = "awsidc"
)

type kiroOAuthLeg2State struct {
	kind                  kiroOAuthLeg2Kind
	state                 string
	verifier              string
	tokenEndpoint         string
	issuerURL             string
	clientID              string
	clientSecret          string
	clientSecretExpiresAt time.Time
	scopes                string
	redirectURI           string
	startURL              string
	region                string
}

func (l *kiroOAuthLeg2State) clone() *kiroOAuthLeg2State {
	if l == nil {
		return nil
	}
	copied := *l
	return &copied
}

type kiroOAuthSession struct {
	exchanging            bool // guarded by kiroOAuthSessions.mu
	state                 string
	verifier              string
	clientID              string
	clientSecret          string
	redirectURI           string
	region                string
	proxyURL              string
	authMethod            string
	email                 string
	startURL              string
	clientSecretExpiresAt time.Time
	leg2                  *kiroOAuthLeg2State // guarded by kiroOAuthSessions.mu
	createdAt             time.Time
}

type kiroOAuthSessions struct {
	mu       sync.Mutex
	items    map[string]*kiroOAuthSession
	stopOnce sync.Once
	stopCh   chan struct{}
}

func newKiroOAuthSessions() *kiroOAuthSessions {
	sessions := &kiroOAuthSessions{
		items:  map[string]*kiroOAuthSession{},
		stopCh: make(chan struct{}),
	}
	go sessions.cleanup()
	return sessions
}

func (s *kiroOAuthSessions) stop() {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() { close(s.stopCh) })
}

func (s *kiroOAuthSessions) set(id string, session *kiroOAuthSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items[id] = session
}

func (s *kiroOAuthSessions) get(id string) (*kiroOAuthSession, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.items[id]
	if !ok || time.Since(session.createdAt) > kiroOAuthSessionTTL {
		delete(s.items, id)
		return nil, false
	}
	return session, true
}

func (s *kiroOAuthSessions) delete(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.items, id)
}

func (s *kiroOAuthSessions) getLeg2(id string) (*kiroOAuthLeg2State, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.items[id]
	if !ok || session.leg2 == nil || time.Since(session.createdAt) > kiroOAuthSessionTTL {
		if ok && time.Since(session.createdAt) > kiroOAuthSessionTTL {
			delete(s.items, id)
		}
		return nil, false
	}
	return session.leg2.clone(), true
}

func (s *kiroOAuthSessions) setLeg2IfEmpty(id string, leg2 *kiroOAuthLeg2State) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.items[id]
	if !ok || session.leg2 != nil || time.Since(session.createdAt) > kiroOAuthSessionTTL {
		if ok && time.Since(session.createdAt) > kiroOAuthSessionTTL {
			delete(s.items, id)
		}
		return false
	}
	session.leg2 = leg2.clone()
	return true
}

func (s *kiroOAuthSessions) beginExchange(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.items[id]
	if !ok || time.Since(session.createdAt) > kiroOAuthSessionTTL {
		delete(s.items, id)
		return false
	}
	if session.exchanging {
		return false
	}
	session.exchanging = true
	return true
}

func (s *kiroOAuthSessions) finishExchange(id string, retryable bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session := s.items[id]
	if retryable && session != nil && time.Since(session.createdAt) <= kiroOAuthSessionTTL {
		session.exchanging = false
		return
	}
	delete(s.items, id)
}

func (s *kiroOAuthSessions) cleanup() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.mu.Lock()
			for id, session := range s.items {
				if time.Since(session.createdAt) > kiroOAuthSessionTTL {
					delete(s.items, id)
				}
			}
			s.mu.Unlock()
		}
	}
}
