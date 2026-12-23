package collect

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"strings"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/rs/zerolog/log"

	"github.com/noderings/prometheus-solusvm-exporter/internal/metrics"
)

// Credential check names (the "check" label of svm_credential_check).
const (
	CredCheckAPIToken    = "api_token"
	CredCheckAdminAccess = "admin_access"
)

// Credential check values.
const (
	CredFail    = 0.0
	CredOK      = 1.0
	CredUnknown = -1.0
)

// Credential check reasons (the "reason" label). A small fixed set.
const (
	ReasonOK            = "ok"
	ReasonNotConfigured = "not_configured"
	ReasonUnauthorized  = "unauthorized" // HTTP 401
	ReasonForbidden     = "forbidden"    // HTTP 403
	ReasonNotAdmin      = "not_admin"    // token works but cannot list users
	ReasonRateLimited   = "rate_limited"
	ReasonHTTPError     = "http_error"
	ReasonNetworkError  = "network_error"
	ReasonTokenFailed   = "token_failed" // admin check skipped: token check failed
)

// CredentialResult is the outcome of one credential check.
type CredentialResult struct {
	Check      string
	Value      float64
	Reason     string
	StatusCode int
}

// CredentialChecker verifies the agent's SolusVM 2 API token: that it is
// accepted, and that it belongs to an Admin (the operator creates users,
// projects and servers, which a client-role token cannot).
type CredentialChecker struct {
	baseURL    string
	token      string
	httpClient *http.Client
}

func NewCredentialChecker(baseURL, token string, insecureSkipTLS bool) *CredentialChecker {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if insecureSkipTLS {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // G402: opt-in --insecure-skip-tls flag for panels with self-signed certificates
	}
	return &CredentialChecker{
		baseURL:    strings.TrimRight(baseURL, "/"),
		token:      strings.TrimSpace(token),
		httpClient: &http.Client{Transport: transport, Timeout: 20 * time.Second},
	}
}

// Run performs all checks. Every failure is a result, never an error.
func (c *CredentialChecker) Run(ctx context.Context) []CredentialResult {
	tok := c.checkAPIToken(ctx)
	return []CredentialResult{tok, c.checkAdminAccess(ctx, tok)}
}

// Collect runs the checks and returns them as metric families.
func (c *CredentialChecker) Collect(ctx context.Context) []*dto.MetricFamily {
	results := c.Run(ctx)
	families := make([]*dto.MetricFamily, 0, len(results))
	for _, r := range results {
		families = append(families, gaugeFamily(metrics.CredentialCheck, r.Value, r.Check, r.Reason))
		ev := log.Info()
		if r.Value != CredOK {
			ev = log.Warn()
		}
		ev.Str("check", r.Check).Str("reason", r.Reason).Int("status", r.StatusCode).
			Msg("solusvm credential check")
	}
	metrics.ExporterLastSuccess.WithLabelValues("credentials").Set(float64(time.Now().Unix()))
	return families
}

// checkAPIToken: GET /api/v1/account.
func (c *CredentialChecker) checkAPIToken(ctx context.Context) CredentialResult {
	r := CredentialResult{Check: CredCheckAPIToken}
	if c.token == "" {
		r.Value, r.Reason = CredFail, ReasonNotConfigured
		return r
	}
	status, err := c.get(ctx, "/api/v1/account")
	r.StatusCode = status
	r.Value, r.Reason = classifyAuthCall(status, err)
	return r
}

// checkAdminAccess: GET /api/v1/users (admin only). A token that works but
// gets 403 here belongs to a client-role user.
func (c *CredentialChecker) checkAdminAccess(ctx context.Context, tok CredentialResult) CredentialResult {
	r := CredentialResult{Check: CredCheckAdminAccess}
	if tok.Value != CredOK {
		r.Value, r.Reason = CredUnknown, ReasonTokenFailed
		return r
	}
	status, err := c.get(ctx, "/api/v1/users?per_page=1")
	r.StatusCode = status
	if err == nil && status == http.StatusForbidden {
		r.Value, r.Reason = CredFail, ReasonNotAdmin
		return r
	}
	r.Value, r.Reason = classifyAuthCall(status, err)
	if r.Reason == ReasonUnauthorized {
		// The same token was just accepted; treat a 401 here as unknown.
		r.Value = CredUnknown
	}
	return r
}

func classifyAuthCall(status int, err error) (float64, string) {
	if err != nil {
		return CredUnknown, ReasonNetworkError
	}
	switch {
	case status >= 200 && status < 300:
		return CredOK, ReasonOK
	case status == http.StatusUnauthorized:
		return CredFail, ReasonUnauthorized
	case status == http.StatusForbidden:
		return CredFail, ReasonForbidden
	case status == http.StatusTooManyRequests:
		return CredUnknown, ReasonRateLimited
	default:
		return CredUnknown, ReasonHTTPError
	}
}

func (c *CredentialChecker) get(ctx context.Context, path string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	return resp.StatusCode, nil
}
