package httpapi

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const appVerifier = "verificador-do-app-com-bem-mais-de-quarenta-e-tres-caracteres"

func appChallengeOf(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func handoffCode(t *testing.T, w interface{ Header() http.Header }) string {
	t.Helper()
	done, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, AppLoginDonePath, done.Path)
	return done.Query().Get("code")
}

// confirmApp is the browser's yes on the confirmation page.
func confirmApp(rig accountRig, challenge string, poll bool, session *http.Cookie) *httptest.ResponseRecorder {
	form := url.Values{"challenge": {challenge}}
	if poll {
		form.Set("poll", "1")
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/auth/app/confirm", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(session)
	rig.router.ServeHTTP(w, req)
	return w
}

// appCode walks the phone flow: the page, the yes, and the code it hands back.
func appCode(t *testing.T, rig accountRig, browser *http.Cookie) string {
	t.Helper()
	challenge := appChallengeOf(appVerifier)
	page := rig.do(http.MethodGet, "/api/auth/app?challenge="+challenge, "", browser)
	require.Equal(t, http.StatusOK, page.Code)
	require.Contains(t, page.Body.String(), `action="/api/auth/app/confirm"`)
	require.NotContains(t, page.Body.String(), `name="poll"`)
	yes := confirmApp(rig, challenge, false, browser)
	require.Equal(t, http.StatusSeeOther, yes.Code)
	return handoffCode(t, yes)
}

func TestAppLoginHandsTheBrowsersAccountToTheAppByCode(t *testing.T) {
	rig := newAccountRig(t, nil)
	_, browser := rig.signIn(t, "1", "Ana")

	code := appCode(t, rig, browser)

	page := rig.do(http.MethodGet, AppLoginDonePath+"?code="+url.QueryEscape(code), "")
	require.Contains(t, page.Body.String(), `juntos://signed-in?code=`+url.QueryEscape(code))

	redeem := rig.do(http.MethodPost, "/api/auth/app/redeem", `{"code":"`+code+`","verifier":"`+appVerifier+`"}`)
	require.Equal(t, http.StatusNoContent, redeem.Code)
	app := cookieNamed(redeem, accountCookie)
	require.NotNil(t, app)
	require.NotEqual(t, browser.Value, app.Value, "o app ganha uma sessão própria")
	me := rig.do(http.MethodGet, "/api/me", "", app)
	require.Equal(t, http.StatusOK, me.Code)
	require.JSONEq(t, `"Ana"`, jsonField(t, me, "nickname"))

	again := rig.do(http.MethodPost, "/api/auth/app/redeem", `{"code":"`+code+`","verifier":"`+appVerifier+`"}`)
	require.Equal(t, http.StatusUnauthorized, again.Code, "o código vale uma vez só")
}

func TestAppLoginCodeIsWorthNothingWithoutItsVerifier(t *testing.T) {
	rig := newAccountRig(t, nil)
	_, browser := rig.signIn(t, "1", "Ana")
	code := appCode(t, rig, browser)

	stolen := rig.do(http.MethodPost, "/api/auth/app/redeem", `{"code":"`+code+`","verifier":"`+strings.Repeat("x", 50)+`"}`)

	require.Equal(t, http.StatusUnauthorized, stolen.Code)
	require.Nil(t, cookieNamed(stolen, accountCookie))
}

func TestAppLoginLinkFromSomeoneElseGivesTheirPollNothing(t *testing.T) {
	rig := newAccountRig(t, nil)
	_, victim := rig.signIn(t, "1", "Ana")
	challenge := appChallengeOf(appVerifier)
	poll := func() *httptest.ResponseRecorder {
		return rig.do(http.MethodPost, "/api/auth/app/poll", `{"verifier":"`+appVerifier+`"}`)
	}

	require.Equal(t, http.StatusOK, rig.do(http.MethodGet, "/api/auth/app?challenge="+challenge, "", victim).Code)
	require.Equal(t, http.StatusAccepted, poll().Code, "abrir o link não cria sessão")

	require.Equal(t, http.StatusSeeOther, confirmApp(rig, challenge, false, victim).Code)
	stolen := poll()
	require.Equal(t, http.StatusAccepted, stolen.Code, "o código do celular não sai pelo poll")
	require.Nil(t, cookieNamed(stolen, accountCookie))
}

func TestAppLoginCodeExpires(t *testing.T) {
	clock := time.Now()
	handoffs := newAppHandoffs()
	handoffs.now = func() time.Time { return clock }
	handoffs.put("cedo", appHandoff{session: "s", challenge: "c", expires: clock.Add(appHandoffTTL)})
	handoffs.put("tarde", appHandoff{session: "s", challenge: "c", expires: clock.Add(appHandoffTTL)})

	_, ok := handoffs.take("cedo")
	require.True(t, ok)
	clock = clock.Add(appHandoffTTL + time.Second)
	_, ok = handoffs.take("tarde")
	require.False(t, ok)
}

func TestAppLoginWithoutAnAccountGoesThroughDiscordAndComesBack(t *testing.T) {
	rig := newAccountRig(t, nil)
	challenge := appChallengeOf(appVerifier)

	start := rig.do(http.MethodGet, "/api/auth/app?challenge="+challenge, "")

	require.Equal(t, http.StatusFound, start.Code)
	login, err := url.Parse(start.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "/api/auth/discord", login.Path)
	require.Equal(t, "/api/auth/app?challenge="+challenge, login.Query().Get("next"))
	require.Equal(t, http.StatusBadRequest, rig.do(http.MethodGet, "/api/auth/app?challenge=curto", "").Code)
}

func TestAppHandoffsByChallengeOnlyServeWaitingApps(t *testing.T) {
	handoffs := newAppHandoffs()
	handoffs.put("celular", appHandoff{session: "s1", challenge: "c", expires: time.Now().Add(appHandoffTTL)})
	_, ok := handoffs.takeChallenge("c")
	require.False(t, ok)

	handoffs.put("desktop", appHandoff{session: "s2", challenge: "c", poll: true, expires: time.Now().Add(appHandoffTTL)})
	got, ok := handoffs.takeChallenge("c")
	require.True(t, ok)
	require.Equal(t, "s2", got.session)
	_, ok = handoffs.takeChallenge("c")
	require.False(t, ok)
	_, ok = handoffs.take("celular")
	require.True(t, ok)
}
