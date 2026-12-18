//go:build unit

package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestKiroOrganizationWireFlow(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/client/register":
			_, _ = w.Write([]byte(`{"clientId":"cid","clientSecret":"secret"}`))
		case "/token":
			_, _ = w.Write([]byte(`{"accessToken":"access","refreshToken":"refresh","profileArn":"arn:profile","expiresIn":3600}`))
		default:
			t.Errorf("unexpected upstream path %s", r.URL.Path)
			w.WriteHeader(404)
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
	post := func(path string, payload map[string]string) map[string]any {
		t.Helper()
		body, err := json.Marshal(payload)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var envelope struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope))
		return envelope.Data
	}
	const start = "https://example.awsapps.com/start"
	auth := post("/auth-url", map[string]string{"auth_method": "organization", "start_url": start})
	require.NotEmpty(t, auth["auth_url"])
	session := auth["session_id"].(string)
	interim := post("/exchange-code", map[string]string{"session_id": session, "callback_url": "http://localhost:3128/signin/callback?login_option=awsidc&idc_region=us-west-2&issuer_url=" + url.QueryEscape(start) + "&state=" + auth["state"].(string)})
	require.Equal(t, session, interim["session_id"])
	require.NotContains(t, interim, "access_token")
	authorize, err := url.Parse(interim["authorization_url"].(string))
	require.NoError(t, err)
	query := authorize.Query()
	require.NotEmpty(t, query.Get("state"))
	require.NotEmpty(t, query.Get("code_challenge"))
	token := post("/exchange-code", map[string]string{"session_id": session, "callback_url": query.Get("redirect_uri") + "?code=abc&state=" + url.QueryEscape(query.Get("state"))})
	require.Equal(t, "refresh", token["refresh_token"])
	require.Equal(t, start, token["start_url"])
	require.Equal(t, "us-west-2", token["region"])
	require.NotContains(t, token, "authorization_url")
}
