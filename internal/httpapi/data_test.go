package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/giulianoo0/ss/internal/room"
	"github.com/giulianoo0/ss/internal/usage"
)

func TestLiveIsCountedOnceForEveryoneWhoAsksAtOnce(t *testing.T) {
	store := newTestStore(t)
	calls := 0
	router := gin.New()
	router.GET("/api/live", serveLive(func() (int, int) { calls++; return 1, 3 }, store))
	for range 5 {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/live", nil))
		require.Equal(t, http.StatusOK, response.Code)
		require.JSONEq(t, `{"rooms":0,"members":3}`, response.Body.String())
	}
	require.Equal(t, 1, calls)
}

func TestVisitsPastAPersonsWorthAreNotCounted(t *testing.T) {
	_, rdb := newRedis(t)
	server := NewServer(testCfg(t), room.NewStore(rdb, 5*time.Hour), nil, WithUsage(usage.New(rdb, nil)))
	for range visitsPerIP + 5 {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/api/visit", nil)
		request.Header.Set("User-Agent", "Mozilla/5.0 Firefox/140.0")
		server.ServeHTTP(response, request)
		require.Equal(t, http.StatusNoContent, response.Code, "o excesso segue com 204, só não conta")
	}
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/data", nil))
	var report dataReport
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &report))
	require.Equal(t, int64(visitsPerIP), report.Days[len(report.Days)-1].Metrics["visits"])
}
