package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type kiroRefreshRepo struct {
	AccountRepository
	saved map[string]any
}

func (r *kiroRefreshRepo) UpdateCredentials(_ context.Context, _ int64, credentials map[string]any) error {
	r.saved = shallowCopyMap(credentials)
	return nil
}

type kiroRefreshUpstream struct {
	requestURL  string
	requestBody map[string]any
	response    string
}

func (u *kiroRefreshUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return nil, nil
}

func (u *kiroRefreshUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	u.requestURL = req.URL.String()
	_ = json.NewDecoder(req.Body).Decode(&u.requestBody)
	body := u.response
	if body == "" {
		body = `{
          "accessToken":"new-access",
          "refreshToken":"rotated-refresh",
          "expiresIn":3600
        }`
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func TestKiroAccessTokenRefreshesAndPersistsRotatedCredentials(t *testing.T) {
	repo := &kiroRefreshRepo{}
	upstream := &kiroRefreshUpstream{}
	svc := &GatewayService{accountRepo: repo, httpUpstream: upstream}
	account := &Account{ID: 71, Platform: PlatformKiro, Type: AccountTypeOAuth, Credentials: map[string]any{
		"access_token": "expired-access", "refresh_token": "old-refresh",
		"client_id": "client-id", "client_secret": "client-secret",
		"expires_at": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
	}}

	token, err := svc.kiroAccessToken(context.Background(), account, false)
	require.NoError(t, err)
	require.Equal(t, "new-access", token)
	require.Contains(t, upstream.requestURL, "oidc.us-east-1.amazonaws.com/token")
	require.Equal(t, "refresh_token", upstream.requestBody["grantType"])
	require.Equal(t, "client-id", upstream.requestBody["clientId"])
	require.Equal(t, "client-secret", upstream.requestBody["clientSecret"])
	require.Equal(t, "old-refresh", upstream.requestBody["refreshToken"])
	require.Equal(t, "new-access", repo.saved["access_token"])
	require.Equal(t, "rotated-refresh", repo.saved["refresh_token"])
	require.NotEmpty(t, repo.saved["expires_at"])
}

func TestKiroAccessTokenRefreshesSocialGoogleCredentials(t *testing.T) {
	repo := &kiroRefreshRepo{}
	upstream := &kiroRefreshUpstream{response: `{
          "accessToken":"social-access",
          "refreshToken":"rotated-social",
          "expiresIn":1800,
          "profileArn":"arn:aws:codewhisperer:us-east-1:123:profile/google"
        }`}
	svc := &GatewayService{accountRepo: repo, httpUpstream: upstream}
	account := &Account{ID: 74, Platform: PlatformKiro, Type: AccountTypeOAuth, Credentials: map[string]any{
		"access_token": "expired-access", "refresh_token": "social-refresh",
		"auth_method": "social", "expires_at": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
	}}

	token, err := svc.kiroAccessToken(context.Background(), account, false)
	require.NoError(t, err)
	require.Equal(t, "social-access", token)
	require.Equal(t, "https://prod.us-east-1.auth.desktop.kiro.dev/refreshToken", upstream.requestURL)
	require.Equal(t, map[string]any{"refreshToken": "social-refresh"}, upstream.requestBody)
	require.NotContains(t, upstream.requestBody, "clientId")
	require.Equal(t, "social-access", repo.saved["access_token"])
	require.Equal(t, "rotated-social", repo.saved["refresh_token"])
	require.Equal(t, "arn:aws:codewhisperer:us-east-1:123:profile/google", repo.saved["profile_arn"])
	require.Equal(t, "social", repo.saved["auth_method"])
	require.NotEmpty(t, repo.saved["expires_at"])
}

func TestKiroUsesSocialRefreshInfersMissingClientPair(t *testing.T) {
	require.True(t, kiroUsesSocialRefresh(&Account{Credentials: map[string]any{
		"refresh_token": "rt", "auth_method": "google",
	}}))
	require.True(t, kiroUsesSocialRefresh(&Account{Credentials: map[string]any{
		"refresh_token": "rt",
	}}))
	require.False(t, kiroUsesSocialRefresh(&Account{Credentials: map[string]any{
		"refresh_token": "rt", "client_id": "id", "client_secret": "secret",
	}}))
	require.False(t, kiroUsesSocialRefresh(&Account{Credentials: map[string]any{
		"refresh_token": "rt", "client_id": "id", "client_secret": "secret", "auth_method": "idc",
	}}))
}

func TestKiroSecretsAreSensitiveCredentials(t *testing.T) {
	require.True(t, IsSensitiveCredentialKey("client_id"))
	require.True(t, IsSensitiveCredentialKey("client_secret"))
}

type kiroUsageUpstream struct {
	request *http.Request
}

func (u *kiroUsageUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return nil, nil
}

func (u *kiroUsageUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	u.request = req.Clone(req.Context())
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Body: io.NopCloser(strings.NewReader(`{
          "usageBreakdownList":[{
            "resourceType":"CREDIT",
            "currentUsageWithPrecision":22.97,
            "usageLimitWithPrecision":1000.0
          }],
          "nextDateReset":1788220800,
          "subscriptionInfo":{"subscriptionTitle":"KIRO PRO","type":"Q_DEVELOPER_STANDALONE_PRO"}
        }`)),
	}, nil
}

func TestFetchKiroUsageLimitsUsesOfficialReadOnlyEndpoint(t *testing.T) {
	upstream := &kiroUsageUpstream{}
	svc := &GatewayService{httpUpstream: upstream}
	account := &Account{ID: 73, Platform: PlatformKiro, Type: AccountTypeOAuth, Credentials: map[string]any{
		"access_token": "valid-access",
		"region":       "us-east-1",
		"profile_arn":  "arn:aws:codewhisperer:us-east-1:638616132270:profile/AAAACCCCXXXX",
	}}

	response, err := svc.FetchKiroUsageLimits(context.Background(), account)
	require.NoError(t, err)
	require.Len(t, response.UsageBreakdownList, 1)
	require.NotNil(t, upstream.request)
	require.Equal(t, http.MethodPost, upstream.request.Method)
	require.Equal(t, "codewhisperer.us-east-1.amazonaws.com", upstream.request.URL.Host)
	require.Equal(t, "false", upstream.request.URL.Query().Get("isEmailRequired"))
	require.Empty(t, upstream.request.URL.Query().Get("profileArn"))
	require.Equal(t, "AmazonCodeWhispererService.GetUsageLimits", upstream.request.Header.Get("x-amz-target"))
	require.Equal(t, "Bearer valid-access", upstream.request.Header.Get("Authorization"))
	require.Contains(t, upstream.request.Header.Get("User-Agent"), "KiroIDE-")
	require.Contains(t, upstream.request.Header.Get("x-amz-user-agent"), "KiroIDE-")
}

type kiroForwardUpstream struct {
	requests []*http.Request
	bodies   [][]byte
	response *http.Response
}

func (u *kiroForwardUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return nil, nil
}

func (u *kiroForwardUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	if req.Body != nil {
		body, _ := io.ReadAll(req.Body)
		u.bodies = append(u.bodies, body)
		cloned.Body = io.NopCloser(strings.NewReader(string(body)))
	}
	u.requests = append(u.requests, cloned)
	if u.response != nil {
		return u.response, nil
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"x-amzn-requestid": []string{"req-1"}},
		Body:       io.NopCloser(strings.NewReader("")),
	}, nil
}

func TestKiroRequestEffortUsesEffectiveThinkingSetting(t *testing.T) {
	require.Equal(t, "high", kiroRequestEffort([]byte(`{"thinking":{"type":"adaptive"}}`)))
	require.Equal(t, "max", kiroRequestEffort([]byte(`{"thinking":{"type":"adaptive"},"output_config":{"effort":"max"}}`)))
	require.Equal(t, "enabled:2048", kiroRequestEffort([]byte(`{"thinking":{"type":"enabled","budget_tokens":2048}}`)))
	require.Equal(t, "custom", kiroRequestEffort([]byte(`{"thinking":{"type":"adaptive"},"output_config":{"effort":"private diagnostic string"}}`)))
	require.Empty(t, kiroRequestEffort([]byte(`{"thinking":{"type":"disabled"}}`)))
}

func TestSendKiroRequestAppliesIDEFingerprintHeaders(t *testing.T) {
	upstream := &kiroForwardUpstream{}
	svc := &GatewayService{httpUpstream: upstream}
	account := &Account{ID: 81, Platform: PlatformKiro, Type: AccountTypeOAuth, Credentials: map[string]any{
		"refresh_token": "rt-kiro",
		"region":        "us-east-1",
	}}
	resp, err := svc.sendKiroRequest(context.Background(), account, []byte(`{}`), "access")
	require.NoError(t, err)
	require.NotNil(t, resp)
	_ = resp.Body.Close()
	require.Len(t, upstream.requests, 1)
	req := upstream.requests[0]
	require.Equal(t, "https://runtime.us-east-1.kiro.dev/generateAssistantResponse", req.URL.String())
	require.Contains(t, req.Header.Get("User-Agent"), "KiroIDE-1.4.178-")
	require.Contains(t, req.Header.Get("x-amz-user-agent"), "KiroIDE-1.4.178-")
	require.Equal(t, "vibe", req.Header.Get("x-amzn-kiro-agent-mode"))
}

func TestForwardKiroWebSearchUsesMCPAndKeepsRuntimeURLUnchanged(t *testing.T) {
	upstream := &kiroForwardUpstream{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","result":{"content":[{"type":"text","text":"{\"results\":[{\"title\":\"Go\",\"url\":\"https://go.dev\",\"snippet\":\"lang\"}]}"}]}}`)),
		},
	}
	svc := &GatewayService{httpUpstream: upstream}
	account := &Account{ID: 82, Platform: PlatformKiro, Type: AccountTypeOAuth, Credentials: map[string]any{
		"access_token":  "valid-access",
		"refresh_token": "rt-kiro",
		"region":        "us-east-1",
	}}
	body := []byte(`{"model":"claude-haiku-4.5","messages":[{"role":"user","content":"Perform a web search for the query: golang"}],"tools":[{"name":"web_search","type":"web_search_20250305"}]}`)
	resp, err := svc.forwardKiroAnthropicResponse(context.Background(), account, body, "claude-haiku-4.5", true, "")
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Contains(t, string(out), `"type":"server_tool_use"`)
	require.Contains(t, string(out), `"type":"web_search_tool_result"`)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, "https://codewhisperer.us-east-1.amazonaws.com/mcp", upstream.requests[0].URL.String())
	require.Contains(t, upstream.requests[0].Header.Get("User-Agent"), "KiroIDE-")
	require.NotEqual(t, "https://runtime.us-east-1.kiro.dev/generateAssistantResponse", upstream.requests[0].URL.String())
}

func TestForwardKiroRequestBuildErrorReturnsClient400WithoutUpstreamCall(t *testing.T) {
	for _, tc := range []struct {
		name, block, want string
	}{
		{
			name:  "missing schema",
			block: `{"type":"tool_reference","tool_name":"missing_schema"}`,
			want:  "without a tool schema",
		},
		{
			name:  "missing tool name",
			block: `{"type":"tool_reference"}`,
			want:  "requires a non-empty tool_name",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &kiroForwardUpstream{}
			svc := &GatewayService{httpUpstream: upstream}
			account := &Account{ID: 89, Platform: PlatformKiro, Type: AccountTypeOAuth, Credentials: map[string]any{
				"access_token": "valid-access", "region": "us-east-1",
			}}
			body := []byte(`{"model":"claude-haiku-4.5","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"call_1","name":"search","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_1","content":[` + tc.block + `]}]}]}`)

			resp, err := svc.forwardKiroAnthropicResponse(context.Background(), account, body, "claude-haiku-4.5", false, "")
			require.NoError(t, err)
			require.Equal(t, http.StatusBadRequest, resp.StatusCode)
			require.Equal(t, "application/json", resp.Header.Get("Content-Type"))
			defer func() { _ = resp.Body.Close() }()
			var payload map[string]any
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&payload))
			errorBody, ok := payload["error"].(map[string]any)
			require.True(t, ok)
			require.Equal(t, "invalid_request_error", errorBody["type"])
			require.Contains(t, errorBody["message"], tc.want)
			require.Empty(t, upstream.requests, "client validation must stop before any upstream request or retry")
		})
	}
}

func TestForwardKiroRejectsContentlessUpstreamAtGatewayBoundary(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(map[bool]string{false: "non-streaming", true: "streaming"}[stream], func(t *testing.T) {
			upstream := &kiroForwardUpstream{response: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"x-amzn-requestid": []string{"kiro-req-empty"}},
				Body:       io.NopCloser(strings.NewReader("")),
			}}
			svc := &GatewayService{httpUpstream: upstream}
			account := &Account{ID: 88, Platform: PlatformKiro, Type: AccountTypeOAuth, Credentials: map[string]any{
				"access_token": "valid-access", "region": "us-east-1",
			}}
			body := []byte(`{"model":"claude-haiku-4.5","stream":true,"messages":[{"role":"user","content":"hello"}]}`)
			resp, err := svc.forwardKiroAnthropicResponse(context.Background(), account, body, "claude-haiku-4.5", stream, "")
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			require.Equal(t, http.StatusBadGateway, resp.StatusCode)
			require.Equal(t, "kiro-req-empty", resp.Header.Get("x-request-id"))
			out, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.Contains(t, string(out), "without response content")
		})
	}
}

type blockingUpstreamBody struct {
	first      bytes.Reader
	unblock    chan struct{}
	closedOnce sync.Once
	closedCh   chan struct{}
}

func newBlockingUpstreamBody(first []byte) *blockingUpstreamBody {
	b := &blockingUpstreamBody{
		unblock:  make(chan struct{}),
		closedCh: make(chan struct{}),
	}
	b.first.Reset(first)
	return b
}

func (b *blockingUpstreamBody) Read(p []byte) (int, error) {
	if b.first.Len() > 0 {
		return b.first.Read(p)
	}
	<-b.unblock
	return 0, io.ErrUnexpectedEOF
}

func (b *blockingUpstreamBody) Close() error {
	b.closedOnce.Do(func() {
		close(b.closedCh)
		close(b.unblock)
	})
	return nil
}

type failingKiroTransportUpstream struct {
	err error
}

func (u failingKiroTransportUpstream) Do(*http.Request, string, int64, int) (*http.Response, error) {
	return nil, u.err
}

func (u failingKiroTransportUpstream) DoWithTLS(*http.Request, string, int64, int, *tlsfingerprint.Profile) (*http.Response, error) {
	return nil, u.err
}

func encodeTestKiroEventStreamFrame(messageType, typeHeaderKey, typeHeaderVal string, payload []byte) []byte {
	var headers bytes.Buffer
	writeHdr := func(k, v string) {
		_ = headers.WriteByte(byte(len(k)))
		_, _ = headers.WriteString(k)
		_ = headers.WriteByte(7)
		_ = headers.WriteByte(byte(len(v) >> 8))
		_ = headers.WriteByte(byte(len(v)))
		_, _ = headers.WriteString(v)
	}
	writeHdr(":message-type", messageType)
	writeHdr(typeHeaderKey, typeHeaderVal)
	hdrBytes := headers.Bytes()
	totalLen := uint32(12 + len(hdrBytes) + len(payload) + 4)
	var frame bytes.Buffer
	var prelude [8]byte
	prelude[0], prelude[1], prelude[2], prelude[3] = byte(totalLen>>24), byte(totalLen>>16), byte(totalLen>>8), byte(totalLen)
	hdrLen := uint32(len(hdrBytes))
	prelude[4], prelude[5], prelude[6], prelude[7] = byte(hdrLen>>24), byte(hdrLen>>16), byte(hdrLen>>8), byte(hdrLen)
	_, _ = frame.Write(prelude[:])
	preludeCRC := crc32.ChecksumIEEE(prelude[:])
	_, _ = frame.Write([]byte{byte(preludeCRC >> 24), byte(preludeCRC >> 16), byte(preludeCRC >> 8), byte(preludeCRC)})
	_, _ = frame.Write(hdrBytes)
	_, _ = frame.Write(payload)
	msgCRC := crc32.ChecksumIEEE(frame.Bytes())
	_, _ = frame.Write([]byte{byte(msgCRC >> 24), byte(msgCRC >> 16), byte(msgCRC >> 8), byte(msgCRC)})
	return frame.Bytes()
}

type kiroRateLimitRepoStub struct {
	AccountRepository
	rateLimitedID int64
}

func (r *kiroRateLimitRepoStub) SetRateLimited(_ context.Context, id int64, _ time.Time) error {
	r.rateLimitedID = id
	return nil
}

func (r *kiroRateLimitRepoStub) SetTempUnschedulable(_ context.Context, _ int64, _ time.Time, _ string) error {
	return nil
}

func TestForwardKiroFailsOverWithoutWritingResponseOnTransportAndPreOutputErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("transport error returns UpstreamFailoverError without writing 502", func(t *testing.T) {
		repo := &kiroRateLimitRepoStub{}
		svc := &GatewayService{
			accountRepo:      repo,
			httpUpstream:     failingKiroTransportUpstream{err: errors.New("connection reset by peer")},
			rateLimitService: &RateLimitService{accountRepo: repo},
		}
		account := &Account{ID: 91, Platform: PlatformKiro, Type: AccountTypeOAuth, Credentials: map[string]any{
			"access_token": "valid-access", "region": "us-east-1",
		}}
		parsed := mustParseKiroSeedRequest(t, `{"model":"claude-opus-5-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

		res, err := svc.forwardKiro(context.Background(), c, account, parsed)
		require.Nil(t, res)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.False(t, c.Writer.Written(), "forwardKiro must leave c.Writer unwritten so account/channel failover can proceed")
	})

	t.Run("pre-output ThrottlingException returns 429 UpstreamFailoverError without writing", func(t *testing.T) {
		frame := encodeTestKiroEventStreamFrame("exception", ":exception-type", "ThrottlingException", []byte(`{"message":"Rate exceeded"}`))
		repo := &kiroRateLimitRepoStub{}
		svc := &GatewayService{
			accountRepo: repo,
			httpUpstream: &kiroForwardUpstream{response: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"x-amzn-requestid": []string{"req-throttle"}},
				Body:       io.NopCloser(bytes.NewReader(frame)),
			}},
			rateLimitService: &RateLimitService{accountRepo: repo},
		}
		account := &Account{ID: 92, Platform: PlatformKiro, Type: AccountTypeOAuth, Credentials: map[string]any{
			"access_token": "valid-access", "region": "us-east-1",
		}}
		parsed := mustParseKiroSeedRequest(t, `{"model":"claude-opus-5-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

		res, err := svc.forwardKiro(context.Background(), c, account, parsed)
		require.Nil(t, res)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
		require.Equal(t, int64(92), repo.rateLimitedID)
		require.False(t, c.Writer.Written())
	})

	t.Run("pre-output context length exceeded writes 400 invalid_request_error without failover", func(t *testing.T) {
		frame := encodeTestKiroEventStreamFrame("exception", ":exception-type", "ContentLengthExceededException", []byte(`{"message":"Input is too long"}`))
		repo := &kiroRateLimitRepoStub{}
		svc := &GatewayService{
			accountRepo: repo,
			httpUpstream: &kiroForwardUpstream{response: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"x-amzn-requestid": []string{"req-ctx"}},
				Body:       io.NopCloser(bytes.NewReader(frame)),
			}},
			rateLimitService: &RateLimitService{accountRepo: repo},
		}
		account := &Account{ID: 93, Platform: PlatformKiro, Type: AccountTypeOAuth, Credentials: map[string]any{
			"access_token": "valid-access", "region": "us-east-1",
		}}
		parsed := mustParseKiroSeedRequest(t, `{"model":"claude-opus-5-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

		res, err := svc.forwardKiro(context.Background(), c, account, parsed)
		require.Nil(t, res)
		require.Error(t, err)
		var failoverErr *UpstreamFailoverError
		require.False(t, errors.As(err, &failoverErr), "client input-too-long 400 must not trigger account failover")
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Contains(t, rec.Body.String(), "Input is too long")
	})

	t.Run("closing downstream stream body closes blocked upstream body immediately", func(t *testing.T) {
		firstFrame := encodeTestKiroEventStreamFrame("event", ":event-type", "assistantResponseEvent", []byte(`{"content":"hello from opus"}`))
		upstreamBody := newBlockingUpstreamBody(firstFrame)
		svc := &GatewayService{
			httpUpstream: &kiroForwardUpstream{response: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"x-amzn-requestid": []string{"req-close"}},
				Body:       upstreamBody,
			}},
		}
		account := &Account{ID: 94, Platform: PlatformKiro, Type: AccountTypeOAuth, Credentials: map[string]any{
			"access_token": "valid-access", "region": "us-east-1",
		}}
		body := []byte(`{"model":"claude-opus-5-5","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		resp, err := svc.forwardKiroAnthropicResponse(context.Background(), account, body, "claude-opus-5.5", true, "")
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode)

		require.NoError(t, resp.Body.Close())
		select {
		case <-upstreamBody.closedCh:
		case <-time.After(2 * time.Second):
			t.Fatal("closing downstream body did not close upstream Kiro response body")
		}
	})
}

type kiroAccountTestRepo struct {
	AccountRepository
	account *Account
}

func (r *kiroAccountTestRepo) GetByID(_ context.Context, _ int64) (*Account, error) {
	return r.account, nil
}

type kiroAccountTestGatewayStub struct {
	body   []byte
	model  string
	stream bool
}

func (g *kiroAccountTestGatewayStub) forwardKiroAnthropicResponse(_ context.Context, _ *Account, body []byte, model string, stream bool, _ string) (*http.Response, error) {
	g.body = append([]byte(nil), body...)
	g.model = model
	g.stream = stream
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body: io.NopCloser(strings.NewReader(
			"data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"KIRO_TEST_OK\"}}\n\n" +
				"data: {\"type\":\"message_stop\"}\n\n",
		)),
	}, nil
}

func TestAccountTestServiceRoutesKiroThroughKiroGateway(t *testing.T) {
	gin.SetMode(gin.TestMode)
	account := &Account{ID: 72, Platform: PlatformKiro, Type: AccountTypeOAuth}
	gateway := &kiroAccountTestGatewayStub{}
	svc := &AccountTestService{
		accountRepo: &kiroAccountTestRepo{account: account},
		kiroGateway: gateway,
	}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/72/test", nil)

	err := svc.TestAccountConnection(c, account.ID, "claude-sonnet-4.5", "say test ok", AccountTestModeDefault)
	require.NoError(t, err)
	require.Equal(t, "claude-sonnet-4.5", gateway.model)
	require.True(t, gateway.stream)

	var payload map[string]any
	require.NoError(t, json.Unmarshal(gateway.body, &payload))
	require.Equal(t, "claude-sonnet-4.5", payload["model"])
	messages, ok := payload["messages"].([]any)
	require.True(t, ok)
	message, ok := messages[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "say test ok", message["content"])
	require.Contains(t, recorder.Body.String(), "KIRO_TEST_OK")
	require.Contains(t, recorder.Body.String(), `"success":true`)
}

func TestKiroConversationSeedUsesIsolatedClientSession(t *testing.T) {
	parsed := &ParsedRequest{
		MetadataUserID: "user_a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2_account__session_123e4567-e89b-12d3-a456-426614174000",
		SessionContext: &SessionContext{APIKeyID: 7, ClientSessionID: "conv-explicit"},
	}
	require.Equal(t, isolateClientSessionStickySeed(7, "conv-explicit"), kiroConversationSeed(parsed))
	require.Equal(t, isolateClientSessionStickySeed(7, "conv-explicit"), kiroConversationSeed(parsed))
}

func TestKiroConversationSeedIsolatesAPIKeys(t *testing.T) {
	a := &ParsedRequest{SessionContext: &SessionContext{APIKeyID: 1, ClientSessionID: "shared-sid"}}
	b := &ParsedRequest{SessionContext: &SessionContext{APIKeyID: 2, ClientSessionID: "shared-sid"}}
	require.NotEqual(t, kiroConversationSeed(a), kiroConversationSeed(b))
}

func TestKiroConversationSeedFallsBackToMetadataSession(t *testing.T) {
	parsed := &ParsedRequest{
		MetadataUserID: "user_a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2_account__session_123e4567-e89b-12d3-a456-426614174000",
	}
	require.Equal(t, "123e4567-e89b-12d3-a456-426614174000", kiroConversationSeed(parsed))
}

func TestKiroConversationSeedEmptyWhenNoExplicitSession(t *testing.T) {
	require.Empty(t, kiroConversationSeed(nil))
	require.Empty(t, kiroConversationSeed(&ParsedRequest{}))
	require.Empty(t, kiroConversationSeed(&ParsedRequest{
		SessionContext: &SessionContext{APIKeyID: 1, ClientSessionID: "   "},
		MetadataUserID: "not-a-valid-user-id",
	}))
}

func mustParseKiroSeedRequest(t *testing.T, body string, ctx *SessionContext) *ParsedRequest {
	t.Helper()
	parsed, err := ParseGatewayRequest(NewRequestBodyRef([]byte(body)), domain.PlatformAnthropic)
	require.NoError(t, err)
	parsed.SessionContext = ctx
	return parsed
}

func kiroSeedBody(system string, messages []any) string {
	body := map[string]any{
		"model":    "claude-sonnet-4.5",
		"messages": messages,
	}
	if system != "" {
		body["system"] = system
	}
	data, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return string(data)
}

func TestKiroConversationSeedFallsBackToStableContentHash(t *testing.T) {
	ctx := &SessionContext{APIKeyID: 7, ClientIP: "1.2.3.4", UserAgent: "new-api/1.0"}
	parsed := mustParseKiroSeedRequest(t, kiroSeedBody("You are helpful.", []any{
		map[string]any{"role": "user", "content": "hello"},
	}), ctx)

	seed := kiroConversationSeed(parsed)
	require.True(t, strings.HasPrefix(seed, "sess:7:"), "fallback seed must be sess:<apiKeyID>:<hash>, got %q", seed)
	require.NotContains(t, seed, "sk-")
	require.Equal(t, seed, kiroConversationSeed(parsed), "fallback seed must be deterministic")
}

func TestKiroConversationSeedFallbackStableAcrossTurns(t *testing.T) {
	ctx := &SessionContext{APIKeyID: 7, ClientIP: "1.2.3.4", UserAgent: "new-api/1.0"}
	round1 := mustParseKiroSeedRequest(t, kiroSeedBody("You are helpful.", []any{
		map[string]any{"role": "user", "content": "hello"},
	}), ctx)
	round2 := mustParseKiroSeedRequest(t, kiroSeedBody("You are helpful.", []any{
		map[string]any{"role": "user", "content": "hello"},
		map[string]any{"role": "assistant", "content": "Hi"},
		map[string]any{"role": "user", "content": "next"},
	}), ctx)

	require.Equal(t, kiroConversationSeed(round1), kiroConversationSeed(round2))
}

func TestKiroConversationSeedFallbackIsolatesAPIKeysAndFirstUser(t *testing.T) {
	body := kiroSeedBody("You are helpful.", []any{map[string]any{"role": "user", "content": "hello"}})
	a := mustParseKiroSeedRequest(t, body, &SessionContext{APIKeyID: 1, ClientIP: "1.2.3.4", UserAgent: "new-api/1.0"})
	b := mustParseKiroSeedRequest(t, body, &SessionContext{APIKeyID: 2, ClientIP: "1.2.3.4", UserAgent: "new-api/1.0"})
	other := mustParseKiroSeedRequest(t, kiroSeedBody("You are helpful.", []any{
		map[string]any{"role": "user", "content": "different"},
	}), &SessionContext{APIKeyID: 1, ClientIP: "1.2.3.4", UserAgent: "new-api/1.0"})

	require.NotEqual(t, kiroConversationSeed(a), kiroConversationSeed(b))
	require.NotEqual(t, kiroConversationSeed(a), kiroConversationSeed(other))
	require.True(t, strings.HasPrefix(kiroConversationSeed(a), "sess:1:"))
	require.True(t, strings.HasPrefix(kiroConversationSeed(b), "sess:2:"))
}

func TestKiroConversationSeedExplicitSourcesBeatFallback(t *testing.T) {
	metadata := "user_a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2_account__session_123e4567-e89b-12d3-a456-426614174000"
	body := kiroSeedBody("You are helpful.", []any{map[string]any{"role": "user", "content": "hello"}})

	withHeader := mustParseKiroSeedRequest(t, body, &SessionContext{APIKeyID: 7, ClientSessionID: "conv-explicit"})
	require.Equal(t, isolateClientSessionStickySeed(7, "conv-explicit"), kiroConversationSeed(withHeader))

	withMetadata := mustParseKiroSeedRequest(t, body, &SessionContext{APIKeyID: 7})
	withMetadata.MetadataUserID = metadata
	require.Equal(t, "123e4567-e89b-12d3-a456-426614174000", kiroConversationSeed(withMetadata))
}
