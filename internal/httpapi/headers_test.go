package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestServerSendsHSTSAndAPolicyToLearnFrom(t *testing.T) {
	cfg := testCfg(t)
	cfg.PublicOrigin = "https://juntos.lol"
	cfg.ExtensionBase, cfg.ExtensionScheme = "santamagia.com", "https"
	server := NewServer(cfg, newTestStore(t), nil)

	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/room/abc", nil))
	require.Equal(t, hsts, response.Header().Get("Strict-Transport-Security"))
	require.Equal(t, "frame-ancestors 'none'", response.Header().Get("Content-Security-Policy"))
	policy := response.Header().Get("Content-Security-Policy-Report-Only")
	require.Contains(t, policy, "frame-src 'self' https://challenges.cloudflare.com https://*.santamagia.com")
	require.Contains(t, policy, "object-src 'none'")
	require.Contains(t, policy, "report-uri "+cspReportPath)

	tv := httptest.NewRecorder()
	server.ServeHTTP(tv, httptest.NewRequest(http.MethodGet, "/tv", nil))
	require.Empty(t, tv.Header().Get("Content-Security-Policy"), "a casca da Samsung emoldura /tv")
	require.Empty(t, tv.Header().Get("X-Frame-Options"))
	require.Empty(t, tv.Header().Get("Content-Security-Policy-Report-Only"))
}

func TestNoHSTSOverPlainHTTP(t *testing.T) {
	cfg := testCfg(t)
	cfg.PublicOrigin = "http://localhost:8080"
	response := httptest.NewRecorder()
	NewServer(cfg, newTestStore(t), nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	require.Empty(t, response.Header().Get("Strict-Transport-Security"))
}

func TestCSPReportsAreTakenAFewPerAddress(t *testing.T) {
	server := NewServer(testCfg(t), newTestStore(t), nil)
	report := `{"csp-report":{"document-uri":"https://juntos.lol/room/X?k=1","effective-directive":"script-src-elem","blocked-uri":"https://evil.example/x.js?t=2"}}`
	for range cspReportsPerIP + 2 {
		request := httptest.NewRequest(http.MethodPost, cspReportPath, strings.NewReader(report))
		request.Header.Set("Content-Type", "application/csp-report")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		require.Equal(t, http.StatusNoContent, response.Code)
	}
}
