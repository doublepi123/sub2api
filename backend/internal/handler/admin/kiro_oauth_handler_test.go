//go:build unit

package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestKiroOAuthHandler_GenerateAndExchange(t *testing.T) {
	gin.SetMode(gin.TestMode)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/client/register":
			_, _ = w.Write([]byte(`{"clientId":"cid","clientSecret":"csecret"}`))
		case "/token":
			_, _ = w.Write([]byte(`{"accessToken":"access","refreshToken":"refresh","expiresIn":60,"profileArn":"arn:profile"}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	t.Cleanup(upstream.Close)

	svc := service.NewKiroOAuthService(nil)
	t.Cleanup(svc.Stop)
	svc.UseTestEndpoints(upstream.URL, upstream.URL, upstream.Client())
	handler := NewKiroOAuthHandler(svc)
	router := gin.New()
	router.POST("/auth-url", handler.GenerateAuthURL)
	router.POST("/exchange-code", handler.ExchangeCode)

	authReq := httptest.NewRequest(http.MethodPost, "/auth-url", strings.NewReader(`{"region":"us-east-1"}`))
	authReq.Header.Set("Content-Type", "application/json")
	authResp := httptest.NewRecorder()
	router.ServeHTTP(authResp, authReq)
	require.Equal(t, http.StatusOK, authResp.Code)
	var authEnvelope struct {
		Code int `json:"code"`
		Data struct {
			AuthURL   string `json:"auth_url"`
			SessionID string `json:"session_id"`
			State     string `json:"state"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(authResp.Body.Bytes(), &authEnvelope))
	require.Equal(t, 0, authEnvelope.Code)
	require.NotEmpty(t, authEnvelope.Data.AuthURL)
	require.NotEmpty(t, authEnvelope.Data.SessionID)

	body, err := json.Marshal(map[string]string{
		"session_id": authEnvelope.Data.SessionID,
		"code":       "http://127.0.0.1:19876/oauth/callback?code=abc&state=" + authEnvelope.Data.State,
		"state":      authEnvelope.Data.State,
	})
	require.NoError(t, err)
	exchangeReq := httptest.NewRequest(http.MethodPost, "/exchange-code", strings.NewReader(string(body)))
	exchangeReq.Header.Set("Content-Type", "application/json")
	exchangeResp := httptest.NewRecorder()
	router.ServeHTTP(exchangeResp, exchangeReq)
	require.Equal(t, http.StatusOK, exchangeResp.Code)
	var exchangeEnvelope struct {
		Code int `json:"code"`
		Data struct {
			RefreshToken string `json:"refresh_token"`
			ClientID     string `json:"client_id"`
			AuthMethod   string `json:"auth_method"`
			ProfileARN   string `json:"profile_arn"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(exchangeResp.Body.Bytes(), &exchangeEnvelope))
	require.Equal(t, 0, exchangeEnvelope.Code)
	require.Equal(t, "refresh", exchangeEnvelope.Data.RefreshToken)
	require.Equal(t, "cid", exchangeEnvelope.Data.ClientID)
	require.Equal(t, "idc", exchangeEnvelope.Data.AuthMethod)
	require.Equal(t, "arn:profile", exchangeEnvelope.Data.ProfileARN)
}
