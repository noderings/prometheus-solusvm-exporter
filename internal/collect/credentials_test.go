package collect_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/noderings/prometheus-solusvm-exporter/internal/collect"
)

const goodToken = "admin-token"

// fakeSVM: /account accepts goodToken; /users returns usersStatus for it.
func fakeSVM(t *testing.T, accountStatus, usersStatus int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+goodToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v1/account":
			w.WriteHeader(accountStatus)
		case "/api/v1/users":
			w.WriteHeader(usersStatus)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func results(t *testing.T, url, token string) map[string]collect.CredentialResult {
	t.Helper()
	out := map[string]collect.CredentialResult{}
	for _, r := range collect.NewCredentialChecker(url, token, false).Run(context.Background()) {
		out[r.Check] = r
	}
	return out
}

func want(t *testing.T, got collect.CredentialResult, value float64, reason string) {
	t.Helper()
	if got.Value != value || got.Reason != reason {
		t.Fatalf("%s = (%v, %q), want (%v, %q)", got.Check, got.Value, got.Reason, value, reason)
	}
}

func TestSVMCredentials_AdminToken(t *testing.T) {
	got := results(t, fakeSVM(t, 200, 200).URL, goodToken)
	want(t, got[collect.CredCheckAPIToken], collect.CredOK, collect.ReasonOK)
	want(t, got[collect.CredCheckAdminAccess], collect.CredOK, collect.ReasonOK)
}

func TestSVMCredentials_ClientRoleToken(t *testing.T) {
	got := results(t, fakeSVM(t, 200, 403).URL, goodToken)
	want(t, got[collect.CredCheckAPIToken], collect.CredOK, collect.ReasonOK)
	want(t, got[collect.CredCheckAdminAccess], collect.CredFail, collect.ReasonNotAdmin)
}

func TestSVMCredentials_RevokedToken(t *testing.T) {
	got := results(t, fakeSVM(t, 200, 200).URL, "revoked")
	want(t, got[collect.CredCheckAPIToken], collect.CredFail, collect.ReasonUnauthorized)
	want(t, got[collect.CredCheckAdminAccess], collect.CredUnknown, collect.ReasonTokenFailed)
}

func TestSVMCredentials_NotConfigured(t *testing.T) {
	got := results(t, fakeSVM(t, 200, 200).URL, "")
	want(t, got[collect.CredCheckAPIToken], collect.CredFail, collect.ReasonNotConfigured)
	want(t, got[collect.CredCheckAdminAccess], collect.CredUnknown, collect.ReasonTokenFailed)
}

func TestSVMCredentials_RateLimitedAndUnreachableAreUnknown(t *testing.T) {
	got := results(t, fakeSVM(t, 429, 200).URL, goodToken)
	want(t, got[collect.CredCheckAPIToken], collect.CredUnknown, collect.ReasonRateLimited)

	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	got = results(t, url, goodToken)
	want(t, got[collect.CredCheckAPIToken], collect.CredUnknown, collect.ReasonNetworkError)
}

func TestSVMCredentials_CollectSeries(t *testing.T) {
	fams := collect.NewCredentialChecker(fakeSVM(t, 200, 403).URL, goodToken, false).Collect(context.Background())
	seen := map[string]string{}
	for _, f := range fams {
		if f.GetName() != "svm_credential_check" {
			continue
		}
		for _, m := range f.Metric {
			l := map[string]string{}
			for _, lp := range m.Label {
				l[lp.GetName()] = lp.GetValue()
				if strings.Contains(lp.GetValue(), goodToken) {
					t.Fatalf("token leaked into label %v", lp)
				}
			}
			seen[l["check"]] = l["reason"]
		}
	}
	if seen["api_token"] != "ok" || seen["admin_access"] != "not_admin" {
		t.Fatalf("series = %v", seen)
	}
}
