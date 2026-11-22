package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/giulianoo0/ss/internal/config"
	"github.com/giulianoo0/ss/internal/worker"
)

func relayHarness(t *testing.T, upstream http.HandlerFunc) *gin.Engine {
	t.Helper()
	_, rdb := newRedis(t)
	signer, err := worker.LoadOrCreateSigner("")
	require.NoError(t, err)
	registry := worker.NewRegistry(rdb, worker.NewMemoryEnrollments())
	hub := worker.NewHub(registry, signer, "secret")
	hub.Bases = worker.BasePolicy{AllowPrivate: true}
	service := &worker.Service{Registry: registry, Hub: hub, Signer: signer}
	backend := httptest.NewServer(upstream)
	t.Cleanup(backend.Close)
	registry.Attach(context.Background(), "w_1", "pk", backend.URL, nil)
	registry.Observe(context.Background(), "w_1", nil, worker.Heartbeat{Relayed: true, Ready: true})
	r := gin.New()
	RegisterRelayRoute(r, service)
	return r
}

// relayDo goes through a real server: the proxy needs a writer that can
// tell it when the client left.
func relayDo(t *testing.T, r *gin.Engine, req *http.Request) *http.Response {
	t.Helper()
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	target, err := http.NewRequest(req.Method, srv.URL+req.URL.Path, req.Body)
	require.NoError(t, err)
	target.Header = req.Header
	resp, err := http.DefaultClient.Do(target)
	require.NoError(t, err)
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestRelayCarriesNoneOfTheSitesCredentialsAndNothingActiveBack(t *testing.T) {
	var seen http.Header
	var seenPath string
	r := relayHarness(t, func(w http.ResponseWriter, req *http.Request) {
		seen, seenPath = req.Header.Clone(), req.URL.Path
		w.Header().Set("Set-Cookie", "ss_sid=stolen")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Range", "bytes 0-1/2")
		_, _ = w.Write([]byte("<script>alert(1)</script>"))
	})
	req := httptest.NewRequest(http.MethodGet, "/relay/w_1/v1/f/abc.def", nil)
	req.Header.Set("Cookie", "ss_sid=secret; ss_human=1.x")
	req.Header.Set("Authorization", "Bearer x")
	req.Header.Set("Range", "bytes=0-1")
	rec := relayDo(t, r, req)
	require.Equal(t, http.StatusOK, rec.StatusCode)
	require.Equal(t, "/v1/f/abc.def", seenPath)
	require.Empty(t, seen.Get("Cookie"))
	require.Empty(t, seen.Get("Authorization"))
	require.Equal(t, "bytes=0-1", seen.Get("Range"))
	require.Empty(t, rec.Header.Get("Set-Cookie"))
	require.Equal(t, "application/octet-stream", rec.Header.Get("Content-Type"))
	require.Equal(t, "nosniff", rec.Header.Get("X-Content-Type-Options"))
	require.Contains(t, rec.Header.Get("Content-Security-Policy"), "sandbox")
	require.Equal(t, "bytes 0-1/2", rec.Header.Get("Content-Range"))
}

func TestRelayOnlyReachesTheDataPlane(t *testing.T) {
	r := relayHarness(t, func(w http.ResponseWriter, req *http.Request) { w.WriteHeader(http.StatusOK) })
	cases := []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/relay/w_1/v1/probe/t.s", http.StatusOK},
		{http.MethodPost, "/relay/w_1/v1/hint/t.s", http.StatusOK},
		{http.MethodGet, "/relay/w_1/v1/file/t.s/3", http.StatusOK},
		{http.MethodGet, "/relay/w_1/healthz", http.StatusNotFound},
		{http.MethodGet, "/relay/w_1/relay/x", http.StatusNotFound},
		{http.MethodGet, "/relay/w_1/v1/f/../../admin", http.StatusNotFound},
		{http.MethodPost, "/relay/w_1/v1/f/t.s", http.StatusMethodNotAllowed},
		{http.MethodDelete, "/relay/w_1/v1/f/t.s", http.StatusMethodNotAllowed},
		{http.MethodGet, "/relay/w_9/v1/f/t.s", http.StatusNotFound},
	}
	for _, tc := range cases {
		rec := relayDo(t, r, httptest.NewRequest(tc.method, tc.path, strings.NewReader("")))
		require.Equal(t, tc.want, rec.StatusCode, "%s %s", tc.method, tc.path)
	}
}

func TestRelayRefusesABaseThatResolvesInside(t *testing.T) {
	_, rdb := newRedis(t)
	signer, _ := worker.LoadOrCreateSigner("")
	registry := worker.NewRegistry(rdb, worker.NewMemoryEnrollments())
	service := &worker.Service{Registry: registry, Hub: worker.NewHub(registry, signer, "secret"), Signer: signer}
	registry.Attach(context.Background(), "w_1", "pk", "http://redis:6379", nil)
	registry.Observe(context.Background(), "w_1", nil, worker.Heartbeat{Relayed: true})
	r := gin.New()
	RegisterRelayRoute(r, service)
	rec := relayDo(t, r, httptest.NewRequest(http.MethodGet, "/relay/w_1/v1/f/t.s", nil))
	require.Equal(t, http.StatusNotFound, rec.StatusCode)
}

func TestThePublicFleetDoesNotSayWhichBuildAWorkerRuns(t *testing.T) {
	_, rdb := newRedis(t)
	signer, _ := worker.LoadOrCreateSigner("")
	registry := worker.NewRegistry(rdb, worker.NewMemoryEnrollments())
	service := &worker.Service{Registry: registry, Hub: worker.NewHub(registry, signer, "secret"), Signer: signer, Blocklist: &worker.Blocklist{}}
	registry.Attach(context.Background(), "w_1", "pk", "https://w.example.com", nil)
	registry.Observe(context.Background(), "w_1", nil, worker.Heartbeat{Version: "0.9.1", UptimeSecs: 99, Ready: true})
	r := gin.New()
	RegisterTorrentRoutes(r.Group("/api"), config.Config{}, TorrentAccess{Service: service})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/fleet", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"w_1"`)
	require.NotContains(t, rec.Body.String(), "0.9.1")
	require.NotContains(t, rec.Body.String(), "uptimeSecs")
}
