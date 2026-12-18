package kiro

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

// Canonical auth method values stored in Kiro account credentials.
const (
	AuthMethodIDC         = "idc"
	AuthMethodSocial      = "social"
	AuthMethodExternalIDP = "external_idp"
	AuthMethodAPIKey      = "api_key"
)

// ExternalIDPAllowedSuffixes anchors enterprise IdP endpoints to known hosts.
// A leading dot prevents lookalikes such as evil-microsoftonline.com from matching.
var ExternalIDPAllowedSuffixes = []string{
	".microsoftonline.com",
	".microsoftonline.us",
	".microsoftonline.cn",
	".okta.com",
	".oktapreview.com",
	".okta-emea.com",
}

// CanonicalAuthMethod normalizes known auth method aliases. It is intentionally
// case-insensitive and returns unknown values trimmed as-is.
func CanonicalAuthMethod(raw string) string {
	trimmed := strings.TrimSpace(raw)
	lower := strings.ToLower(trimmed)
	switch lower {
	case "external_idp", "azuread", "azure", "entra", "entra-id", "microsoft", "m365", "office365", "external":
		return AuthMethodExternalIDP
	case "builder-id", "builder_id", "builderid", "iam", "awsidc", "aws_idc":
		return AuthMethodIDC
	case "google", "github", "social":
		return AuthMethodSocial
	case "api_key", "apikey":
		return AuthMethodAPIKey
	case "idc":
		return AuthMethodIDC
	default:
		return trimmed
	}
}

// NormalizeAuthMethod matches kiro.rs import normalization: an explicit
// external_idp alias wins, otherwise a non-empty tokenEndpoint implies an
// external IdP credential (social/idc credentials never carry one).
func NormalizeAuthMethod(raw, tokenEndpoint string) string {
	canonical := CanonicalAuthMethod(raw)
	if canonical == AuthMethodExternalIDP {
		return AuthMethodExternalIDP
	}
	if strings.TrimSpace(tokenEndpoint) != "" {
		return AuthMethodExternalIDP
	}
	return canonical
}

// ExternalIDPEndpointFamily validates an external IdP URL and returns the
// allowlisted provider family ("microsoft" or "okta"). It requires https, a
// non-IP host, and a host matched by a leading-dot allowlist suffix.
func ExternalIDPEndpointFamily(rawURL string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", fmt.Errorf("IdP endpoint URL cannot be parsed: %w", err)
	}
	if !strings.EqualFold(parsed.Scheme, "https") {
		return "", fmt.Errorf("IdP endpoint URL must use https")
	}
	if parsed.User != nil {
		return "", fmt.Errorf("IdP endpoint URL must not include user info")
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "" {
		return "", fmt.Errorf("IdP endpoint URL is missing a host")
	}
	if net.ParseIP(host) != nil {
		return "", fmt.Errorf("IdP endpoint host must not be an IP literal")
	}
	for _, suffix := range ExternalIDPAllowedSuffixes {
		if strings.HasSuffix(host, suffix) {
			if strings.Contains(suffix, "microsoftonline") {
				return "microsoft", nil
			}
			return "okta", nil
		}
	}
	return "", fmt.Errorf("IdP endpoint host %q is not in the allowlist", host)
}

// ValidateExternalIDPEndpoint checks that an enterprise IdP endpoint is safe
// to send OAuth tokens to.
func ValidateExternalIDPEndpoint(rawURL string) error {
	_, err := ExternalIDPEndpointFamily(rawURL)
	return err
}

// ExternalIDPProvider returns the display provider inferred from an issuer URL.
func ExternalIDPProvider(issuerURL string) string {
	if strings.Contains(strings.ToLower(issuerURL), "okta") {
		return "Okta"
	}
	return "AzureAD"
}

// IDCProvider returns the AWS Identity Center display provider.
func IDCProvider(startURL string) string {
	if strings.TrimSpace(startURL) == BuilderIDIssuerURL {
		return "BuilderId"
	}
	return "Enterprise"
}

// ValidateStartURL validates an AWS IAM Identity Center start URL used as the
// OIDC registration issuerUrl.
func ValidateStartURL(rawURL string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return BuilderIDIssuerURL, nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("start URL cannot be parsed: %w", err)
	}
	if !strings.EqualFold(parsed.Scheme, "https") {
		return "", fmt.Errorf("start URL must use https")
	}
	if parsed.User != nil {
		return "", fmt.Errorf("start URL must not include user info")
	}
	if strings.TrimSpace(parsed.Hostname()) == "" {
		return "", fmt.Errorf("start URL is missing a host")
	}
	return trimmed, nil
}

// TokenTypeHeader returns the tokentype header required by CodeWhisperer for
// API-key and enterprise IdP credentials. Other methods return an empty value.
func TokenTypeHeader(authMethod, tokenEndpoint string) string {
	switch NormalizeAuthMethod(authMethod, tokenEndpoint) {
	case AuthMethodAPIKey:
		return "API_KEY"
	case AuthMethodExternalIDP:
		return "EXTERNAL_IDP"
	default:
		return ""
	}
}
