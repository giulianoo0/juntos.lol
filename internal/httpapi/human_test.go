package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/giulianoo0/ss/internal/config"
)

func humanServer(t *testing.T, result siteverifyResult) (*gin.Engine, *HumanGate) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	gate := NewHumanGate(config.Config{TurnstileSiteKey: "site", TurnstileSecret: "s3cret", TurnstileHostnames: []string{"juntos.lol"}})
	gate.verify = func(_ context.Context, secret, token, _ string) (siteverifyResult, error) {
		if secret != "s3cret" || token != "good" {
			return siteverifyResult{}, nil
		}
		return result, nil
	}
	router := gin.New()
	router.POST("/api/human", gate.Verify)
	router.POST("/api/rooms", gate.Require(), func(c *gin.Context) { c.Status(http.StatusCreated) })
	return router, gate
}

func postHuman(router http.Handler, token string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/human", strings.NewReader(`{"token":"`+token+`"}`))
	request.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(recorder, request)
	return recorder
}

func createWith(router http.Handler, cookies ...*http.Cookie) int {
	return createFrom(router, "", cookies...)
}

// createFrom opens a room from remoteAddr, or httptest's default address.
func createFrom(router http.Handler, remoteAddr string, cookies ...*http.Cookie) int {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
	if remoteAddr != "" {
		request.RemoteAddr = remoteAddr
	}
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	router.ServeHTTP(recorder, request)
	return recorder.Code
}

func TestHumanGateLetsInWhoSolvedTurnstile(t *testing.T) {
	router, _ := humanServer(t, siteverifyResult{Success: true, Action: "human", Hostname: "juntos.lol"})
	require.Equal(t, http.StatusForbidden, createWith(router), "sem passar pelo Turnstile não abre sala")

	solved := postHuman(router, "good")
	require.Equal(t, http.StatusOK, solved.Code)
	cookies := solved.Result().Cookies()
	require.Len(t, cookies, 1)
	require.True(t, cookies[0].HttpOnly)
	require.Equal(t, http.StatusCreated, createWith(router, cookies[0]))
}

func TestHumanGateRefusesATokenForAnotherActionOrHost(t *testing.T) {
	for _, result := range []siteverifyResult{
		{Success: false, Action: "human", Hostname: "juntos.lol"},
		{Success: true, Action: "login", Hostname: "juntos.lol"},
		{Success: true, Action: "human", Hostname: "localhost"},
	} {
		router, _ := humanServer(t, result)
		recorder := postHuman(router, "good")
		require.Equal(t, http.StatusForbidden, recorder.Code, "%+v", result)
		require.Empty(t, recorder.Result().Cookies())
	}
}

func TestHumanGateRefusesAForgedOrExpiredCookie(t *testing.T) {
	router, gate := humanServer(t, siteverifyResult{Success: true, Action: "human", Hostname: "juntos.lol"})
	block := humanBlock("192.0.2.1")
	valid := gate.sign(time.Now().Add(time.Hour), block)
	stamp, _, _ := strings.Cut(valid, ".")
	require.Equal(t, http.StatusForbidden, createWith(router, &http.Cookie{Name: humanCookie, Value: stamp + ".forjado"}))
	require.Equal(t, http.StatusForbidden, createWith(router, &http.Cookie{Name: humanCookie, Value: gate.sign(time.Now().Add(-time.Minute), block)}))
	require.Equal(t, http.StatusCreated, createWith(router, &http.Cookie{Name: humanCookie, Value: valid}))
}

func TestHumanCookieHoldsOnlyOnTheNetworkThatSolvedIt(t *testing.T) {
	router, gate := humanServer(t, siteverifyResult{Success: true, Action: "human", Hostname: "juntos.lol"})
	cookie := postHuman(router, "good").Result().Cookies()[0]
	require.LessOrEqual(t, time.Until(cookie.Expires), humanTTL)

	require.Equal(t, http.StatusCreated, createFrom(router, "192.0.2.77:4000", cookie), "mesmo /24 segue valendo")
	require.Equal(t, http.StatusForbidden, createFrom(router, "198.51.100.1:4000", cookie), "outra rede pede o Turnstile de novo")

	v6 := &http.Cookie{Name: humanCookie, Value: gate.sign(time.Now().Add(time.Hour), humanBlock("2001:db8:1:2::9"))}
	require.Equal(t, http.StatusCreated, createFrom(router, "[2001:db8:1:ffff::1]:4000", v6), "mesmo /48 segue valendo")
	require.Equal(t, http.StatusForbidden, createFrom(router, "[2001:db8:2::1]:4000", v6))

	stamp, _, _ := strings.Cut(cookie.Value, ".")
	legacy := &http.Cookie{Name: humanCookie, Value: stamp + "." + legacyMAC(gate, stamp)}
	require.Equal(t, http.StatusForbidden, createWith(router, legacy), "cookie do formato antigo não vale mais")
}

func legacyMAC(gate *HumanGate, stamp string) string {
	mac := hmac.New(sha256.New, gate.key)
	mac.Write([]byte(stamp))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func TestHumanVerifyIsThrottledPerAddress(t *testing.T) {
	router, gate := humanServer(t, siteverifyResult{Success: true, Action: "human", Hostname: "juntos.lol"})
	calls := 0
	verify := gate.verify
	gate.verify = func(ctx context.Context, secret, token, ip string) (siteverifyResult, error) {
		calls++
		return verify(ctx, secret, token, ip)
	}
	for range humanAttempts {
		require.Equal(t, http.StatusOK, postHuman(router, "good").Code)
	}
	require.Equal(t, http.StatusTooManyRequests, postHuman(router, "good").Code)
	require.Equal(t, humanAttempts, calls, "o excesso não chega ao siteverify")
}

func TestNoTurnstileSecretAsksNobody(t *testing.T) {
	require.Nil(t, NewHumanGate(config.Config{}))
	router := gin.New()
	var gate *HumanGate
	router.POST("/api/rooms", gate.Require(), func(c *gin.Context) { c.Status(http.StatusCreated) })
	require.Equal(t, http.StatusCreated, createWith(router))
}
