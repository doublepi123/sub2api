package service

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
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

// KiroOAuthService runs the AWS Builder ID authorization-code flow.
// The browser opens the authorize URL and the operator pastes the localhost callback.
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

type KiroOAuthExchangeInput struct {
	SessionID string
	Code      string
	State     string
	ProxyID   *int64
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
}

func (s *KiroOAuthService) GenerateAuthURL(ctx context.Context, proxyID *int64, region, authMethod string) (*KiroOAuthAuthURLResult, error) {
	if s == nil {
		return nil, infraerrors.New(http.StatusInternalServerError, "KIRO_OAUTH_NOT_CONFIGURED", "Kiro OAuth is not configured")
	}
	method, err := normalizeKiroOAuthMethod(authMethod)
	if err != nil {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_INVALID_AUTH_METHOD", "Kiro auth method is invalid")
	}
	region, err = kiro.NormalizeRegion(region)
	if err != nil {
		return nil, infraerrors.New(http.StatusBadRequest, "KIRO_OAUTH_INVALID_REGION", "Kiro region is invalid")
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
	proxyURL, err := s.proxyURL(ctx, proxyID)
	if err != nil {
		return nil, err
	}
	if method == "social" {
		authURL, err := kiro.BuildSocialAuthorizationURL(region, kiro.SocialRedirectURI, state, kiro.GenerateCodeChallenge(verifier))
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
			createdAt:   time.Now(),
		})
		return &KiroOAuthAuthURLResult{AuthURL: authURL, SessionID: sessionID, State: state}, nil
	}

	var registered struct {
		ClientID              string `json:"clientId"`
		ClientSecret          string `json:"clientSecret"`
		ClientSecretExpiresAt int64  `json:"clientSecretExpiresAt"`
	}
	status, err := s.postJSON(ctx, s.registerURL(region), proxyURL, kiro.NewRegisterClientRequest(), &registered)
	if err != nil {
		slog.Warn("kiro_oauth_register_failed", "error", err)
		return nil, infraerrors.New(http.StatusBadGateway, "KIRO_OAUTH_REGISTER_FAILED", "Kiro authorization client registration failed")
	}
	if status >= http.StatusBadRequest || strings.TrimSpace(registered.ClientID) == "" || strings.TrimSpace(registered.ClientSecret) == "" {
		slog.Warn("kiro_oauth_register_rejected", "status", status)
		return nil, infraerrors.Newf(http.StatusBadGateway, "KIRO_OAUTH_REGISTER_FAILED", "Kiro authorization client registration failed (HTTP %d)", status)
	}

	authURL, err := kiro.BuildAuthorizationURL(region, registered.ClientID, kiro.CallbackRedirectURI, state, kiro.GenerateCodeChallenge(verifier))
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
		createdAt:    time.Now(),
	}
	if registered.ClientSecretExpiresAt > 0 {
		session.clientSecretExpiresAt = time.Unix(registered.ClientSecretExpiresAt, 0).UTC()
	}
	s.sessions.set(sessionID, session)
	return &KiroOAuthAuthURLResult{AuthURL: authURL, SessionID: sessionID, State: state}, nil
}

func (s *KiroOAuthService) ExchangeCode(ctx context.Context, input *KiroOAuthExchangeInput) (*KiroOAuthTokenInfo, error) {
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

	proxyURL := session.proxyURL
	if input.ProxyID != nil {
		var err error
		proxyURL, err = s.proxyURL(ctx, input.ProxyID)
		if err != nil {
			return nil, err
		}
	}
	if !s.sessions.beginExchange(input.SessionID) {
		return nil, infraerrors.New(http.StatusConflict, "KIRO_OAUTH_EXCHANGE_IN_PROGRESS", "Another exchange is in progress or the session has ended")
	}
	retryable := false
	defer func() { s.sessions.finishExchange(input.SessionID, retryable) }()

	var token struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		ExpiresIn    int64  `json:"expiresIn"`
		ProfileArn   string `json:"profileArn"`
	}
	endpoint := s.tokenURL(session.region)
	var payload any = kiro.NewAuthorizationCodeTokenRequest(
		session.clientID, session.clientSecret, code, session.redirectURI, session.verifier,
	)
	if session.authMethod == "social" {
		endpoint = s.socialTokenURL(session.region)
		payload = kiro.NewSocialTokenRequest(code, session.verifier, session.redirectURI)
	}
	status, err := s.postJSON(ctx, endpoint, proxyURL, payload, &token)
	if err != nil {
		retryable = status == 0 || status == http.StatusTooManyRequests || status >= 500
		slog.Warn("kiro_oauth_exchange_failed", "error", err)
		if retryable {
			return nil, infraerrors.New(http.StatusBadGateway, "KIRO_OAUTH_EXCHANGE_TEMPORARY", "Kiro token exchange temporarily unavailable. Retry with this callback.")
		}
		return nil, infraerrors.New(http.StatusBadGateway, "KIRO_OAUTH_EXCHANGE_FAILED", "Kiro authorization code exchange failed")
	}
	if status >= http.StatusBadRequest {
		retryable = status == http.StatusTooManyRequests || status >= 500
		slog.Warn("kiro_oauth_exchange_rejected", "status", status)
		if retryable {
			return nil, infraerrors.Newf(http.StatusBadGateway, "KIRO_OAUTH_EXCHANGE_TEMPORARY", "Kiro temporarily rejected the exchange (HTTP %d). Retry with this callback.", status)
		}
		return nil, infraerrors.Newf(http.StatusBadGateway, "KIRO_OAUTH_EXCHANGE_FAILED", "Kiro authorization code exchange failed (HTTP %d)", status)
	}
	if strings.TrimSpace(token.AccessToken) == "" {
		return nil, infraerrors.New(http.StatusBadGateway, "KIRO_OAUTH_NO_ACCESS_TOKEN", "Kiro token response did not include an access token")
	}
	if strings.TrimSpace(token.RefreshToken) == "" {
		return nil, infraerrors.New(http.StatusBadGateway, "KIRO_OAUTH_NO_REFRESH_TOKEN", "Kiro token response did not include a refresh token")
	}
	if token.ExpiresIn <= 0 {
		token.ExpiresIn = 3600
	}
	info := &KiroOAuthTokenInfo{
		AccessToken:  token.AccessToken,
		RefreshToken: token.RefreshToken,
		ExpiresIn:    token.ExpiresIn,
		ExpiresAt:    time.Now().Add(time.Duration(token.ExpiresIn) * time.Second).UTC().Format(time.RFC3339),
		ClientID:     session.clientID,
		ClientSecret: session.clientSecret,
		Region:       session.region,
		ProfileARN:   strings.TrimSpace(token.ProfileArn),
		AuthMethod:   session.authMethod,
	}
	if !session.clientSecretExpiresAt.IsZero() {
		info.ClientSecretExpiresAt = session.clientSecretExpiresAt.Format(time.RFC3339)
	}
	if info.ProfileARN == "" {
		info.ProfileARN = s.lookupProfileARN(ctx, session.region, proxyURL, token.AccessToken, token.RefreshToken)
	}
	return info, nil
}

func (s *KiroOAuthService) lookupProfileARN(ctx context.Context, region, proxyURL, accessToken, refreshToken string) string {
	req, err := kiro.NewListAvailableProfilesRequest(ctx, region, accessToken, kiro.MachineID(kiro.MachineIDInput{RefreshToken: refreshToken}))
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
	case "", "idc", "builder_id", "builder-id", "builderid":
		return "idc", nil
	case "social", "google":
		return "social", nil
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
	if out != nil && len(bytes.TrimSpace(raw)) > 0 && resp.StatusCode < http.StatusBadRequest {
		if err := json.Unmarshal(raw, out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

func (s *KiroOAuthService) client(proxyURL string) (*http.Client, error) {
	if s != nil && s.httpClient != nil {
		return s.httpClient, nil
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
	clientSecretExpiresAt time.Time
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
