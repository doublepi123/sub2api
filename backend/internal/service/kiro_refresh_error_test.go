package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

type kiroFailedRefreshRepo struct {
	AccountRepository
	current *Account
	message string
}

func (r *kiroFailedRefreshRepo) GetByID(context.Context, int64) (*Account, error) {
	return r.current, nil
}
func (r *kiroFailedRefreshRepo) SetError(_ context.Context, _ int64, message string) error {
	r.message = message
	return nil
}

type kiroFailedRefreshUpstream struct {
	HTTPUpstream
	status int
	body   string
}

func (u kiroFailedRefreshUpstream) DoWithTLS(*http.Request, string, int64, int, *tlsfingerprint.Profile) (*http.Response, error) {
	return &http.Response{StatusCode: u.status, Body: io.NopCloser(strings.NewReader(u.body))}, nil
}

func TestKiroRefreshFailureRequiresRelogin(t *testing.T) {
	for _, tc := range []struct {
		name               string
		status             int
		body               string
		rotated, permanent bool
	}{
		{"revoked", 400, `{"error":"invalid_grant","error_description":"secret"}`, false, true},
		{"AWS", 400, `{"__type":"aws#InvalidGrantException"}`, false, true},
		{"rotated", 400, `{"error":"invalid_grant"}`, true, true},
		{"limited", 429, `{"error":"invalid_grant"}`, false, false},
		{"transient", 503, `{"error":"invalid_client"}`, false, false},
		{"unknown", 401, `{"error":"secret invalid_grant"}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{ID: 71, Platform: PlatformKiro, Credentials: map[string]any{"refresh_token": "old", "client_id": "id", "client_secret": "secret"}}
			repo := &kiroFailedRefreshRepo{current: account}
			if tc.rotated {
				repo.current = &Account{Credentials: map[string]any{"refresh_token": "new"}}
			}
			svc := GatewayService{accountRepo: repo, httpUpstream: kiroFailedRefreshUpstream{status: tc.status, body: tc.body}}
			_, err := svc.kiroAccessToken(context.Background(), account, true)
			require.Error(t, err)
			require.NotContains(t, err.Error(), "secret")
			require.Equal(t, tc.permanent, isNonRetryableRefreshError(err))
			if tc.permanent && !tc.rotated {
				require.Contains(t, repo.message, "invalid_grant")
			} else {
				require.Empty(t, repo.message)
			}
		})
	}
}
