package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	gosync "sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/giulianoo0/ss/internal/objectstore"
	"github.com/giulianoo0/ss/internal/room"
)

const validVTT = "WEBVTT\n\n00:00.000 --> 00:02.000\nhello\n"

// postSubtitles posts as the tab preparing the room's media, holding its claim.
func postSubtitles(t *testing.T, store *room.Store, e *gin.Engine, roomID, body string) *httptest.ResponseRecorder {
	t.Helper()
	if err := store.ReserveUpload(t.Context(), roomID, testSubtitleClaim, time.Now()); err != nil && !errors.Is(err, room.ErrUploadReserved) {
		t.Logf("no claim on %s: %v", roomID, err)
	}
	return postSubtitlesAs(t, e, roomID, testSubtitleClaim, body)
}

const testSubtitleClaim = "client:subtitles-test"

func postSubtitlesAs(t *testing.T, e *gin.Engine, roomID, claim, body string) *httptest.ResponseRecorder {
	t.Helper()
	if claim != "" && strings.HasPrefix(body, "{") {
		body = `{"claim":` + strconvQuote(claim) + `,` + strings.TrimPrefix(body, "{")
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/rooms/"+roomID+"/subtitles", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	e.ServeHTTP(w, req)
	return w
}

func TestStoreClientSubtitlesHappyPath(t *testing.T) {
	cfg := testCfg(t)
	store := newTestStore(t)
	now := time.Now()
	require.NoError(t, store.Create(t.Context(), &room.Room{
		ID: "r1", FileName: "movie.mkv", Status: "uploading", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}))
	stored := make(chan string, 1)
	e := gin.New()
	RegisterSubtitlesRoute(e.Group("/api"), store, cfg, testMemberAuthorizer{allowed: true}, nil, func(id string) { stored <- id })

	body := `{"tracks":[` +
		`{"language":"eng","title":"Signs","vtt":` + strconvQuote(validVTT) + `},` +
		`{"language":"en us","title":"","vtt":` + strconvQuote(validVTT) + `}` +
		`]}`
	w := postSubtitles(t, store, e, "r1", body)

	require.Equal(t, http.StatusCreated, w.Code)
	select {
	case id := <-stored:
		require.Equal(t, "r1", id)
	case <-time.After(time.Second):
		t.Fatal("onSubsStored not called")
	}

	got, err := store.Get(t.Context(), "r1")
	require.NoError(t, err)
	require.True(t, got.ClientSubs)
	digest := subtitleDigest(validVTT)
	require.NotEmpty(t, digest)
	require.Equal(t, []room.TrackInfo{
		{Index: 0, Language: "eng", Title: "Signs", Codec: "webvtt", Digest: digest},
		{Index: 1, Language: "und", Codec: "webvtt", Digest: digest},
	}, got.SubtitleTracks)

	for _, name := range []string{"sub_0_eng.vtt", "sub_1_und.vtt"} {
		data, err := os.ReadFile(filepath.Join(cfg.DataDir, "rooms", "r1", "subs", name))
		require.NoError(t, err)
		require.Equal(t, validVTT, string(data))
	}
}

func TestStoreClientSubtitlesMissingRoom(t *testing.T) {
	cfg := testCfg(t)
	e := gin.New()
	RegisterSubtitlesRoute(e.Group("/api"), newTestStore(t), cfg, testMemberAuthorizer{allowed: true}, nil, nil)

	w := postSubtitlesAs(t, e, "missing", testSubtitleClaim, `{"tracks":[{"language":"eng","vtt":"WEBVTT"}]}`)
	require.Equal(t, http.StatusNotFound, w.Code)
}

func TestStoreClientSubtitlesExpiredRoom(t *testing.T) {
	cfg := testCfg(t)
	store := newTestStore(t)
	now := time.Now()
	require.NoError(t, store.Create(t.Context(), &room.Room{
		ID: "expired", Status: "uploading", CreatedAt: now.Add(-2 * time.Hour), ExpiresAt: now.Add(-time.Minute),
	}))
	e := gin.New()
	RegisterSubtitlesRoute(e.Group("/api"), store, cfg, testMemberAuthorizer{allowed: true}, nil, nil)

	w := postSubtitles(t, store, e, "expired", `{"tracks":[{"language":"eng","vtt":"WEBVTT"}]}`)
	require.Equal(t, http.StatusNotFound, w.Code)
}

func TestStoreClientSubtitlesRejectsBadInput(t *testing.T) {
	cfg := testCfg(t)
	store := newTestStore(t)
	now := time.Now()
	require.NoError(t, store.Create(t.Context(), &room.Room{
		ID: "r1", FileName: "movie.mkv", Status: "uploading", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}))
	e := gin.New()
	RegisterSubtitlesRoute(e.Group("/api"), store, cfg, testMemberAuthorizer{allowed: true}, nil, nil)

	tests := []struct {
		name string
		body string
	}{
		{name: "not JSON", body: `{`},
		{name: "no tracks", body: `{"tracks":[]}`},
		{name: "vtt missing WEBVTT header", body: `{"tracks":[{"language":"eng","vtt":"not vtt"}]}`},
		{name: "title too long", body: `{"tracks":[{"language":"eng","title":"` + strings.Repeat("a", 256) + `","vtt":"WEBVTT"}]}`},
		{name: "too many tracks", body: `{"tracks":[` + strings.TrimSuffix(strings.Repeat(`{"language":"eng","vtt":"WEBVTT"},`, maxSubtitleTracks+1), ",") + `]}`},
		{name: "oversize body", body: `{"tracks":[{"language":"eng","vtt":"WEBVTT ` + strings.Repeat("a", 8<<20) + `"}]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := postSubtitles(t, store, e, "r1", tt.body)
			require.Equal(t, http.StatusBadRequest, w.Code)
		})
	}
}

func strconvQuote(value string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range value {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func TestStoreClientSubtitlesPartialKeepsServerExtraction(t *testing.T) {
	cfg := testCfg(t)
	store := newTestStore(t)
	now := time.Now()
	require.NoError(t, store.Create(t.Context(), &room.Room{
		ID: "r2", FileName: "movie.mkv", Status: "uploading", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}))
	e := gin.New()
	RegisterSubtitlesRoute(e.Group("/api"), store, cfg, testMemberAuthorizer{allowed: true}, nil, nil)

	body := `{"complete":false,"tracks":[{"language":"eng","title":"Signs","vtt":` + strconvQuote(validVTT) + `}]}`
	w := postSubtitles(t, store, e, "r2", body)
	require.Equal(t, http.StatusCreated, w.Code)

	got, err := store.Get(t.Context(), "r2")
	require.NoError(t, err)
	require.Equal(t, []room.TrackInfo{
		{Index: 0, Language: "eng", Title: "Signs", Codec: "webvtt", Digest: subtitleDigest(validVTT)},
	}, got.SubtitleTracks)
	data, err := os.ReadFile(filepath.Join(cfg.DataDir, "rooms", "r2", "subs", "sub_0_eng.vtt"))
	require.NoError(t, err)
	require.Equal(t, validVTT, string(data))

	require.False(t, got.ClientSubs)

	w = postSubtitles(t, store, e, "r2", `{"complete":true,"tracks":[{"language":"eng","title":"Signs","vtt":`+strconvQuote(validVTT)+`}]}`)
	require.Equal(t, http.StatusCreated, w.Code)
	got, err = store.Get(t.Context(), "r2")
	require.NoError(t, err)
	require.True(t, got.ClientSubs)
}

type recordingSubtitlePublisher struct {
	dirs []string
	err  error
}

func (p *recordingSubtitlePublisher) PublishSubtitles(_ context.Context, _, subsDir string) error {
	p.dirs = append(p.dirs, subsDir)
	return p.err
}

func oneTrackBody() string {
	return `{"tracks":[{"language":"eng","title":"Signs","vtt":` + strconvQuote(validVTT) + `}]}`
}

func addSubtitlesTestRoom(t *testing.T, store *room.Store, id string) {
	t.Helper()
	now := time.Now()
	require.NoError(t, store.Create(t.Context(), &room.Room{
		ID: id, FileName: "movie.mkv", Status: "uploading", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}))
}

func TestStoreClientSubtitlesUploadsBeforeAnnouncing(t *testing.T) {
	cfg := testCfg(t)
	store := newTestStore(t)
	addSubtitlesTestRoom(t, store, "r1")
	publisher := &recordingSubtitlePublisher{}
	e := gin.New()
	RegisterSubtitlesRoute(e.Group("/api"), store, cfg, testMemberAuthorizer{allowed: true}, publisher, nil)

	w := postSubtitles(t, store, e, "r1", oneTrackBody())

	require.Equal(t, http.StatusCreated, w.Code)
	require.Equal(t, []string{filepath.Join(cfg.DataDir, "rooms", "r1", "subs")}, publisher.dirs)
}

func TestStoreClientSubtitlesFailsWhenTheBucketRefuses(t *testing.T) {
	cfg := testCfg(t)
	store := newTestStore(t)
	addSubtitlesTestRoom(t, store, "r1")
	e := gin.New()
	RegisterSubtitlesRoute(e.Group("/api"), store, cfg, testMemberAuthorizer{allowed: true},
		&recordingSubtitlePublisher{err: errors.New("bucket refused")}, nil)

	w := postSubtitles(t, store, e, "r1", oneTrackBody())

	require.Equal(t, http.StatusInternalServerError, w.Code)
	got, err := store.Get(t.Context(), "r1")
	require.NoError(t, err)
	require.Empty(t, got.SubtitleTracks, "tracks must not be announced without files behind them")
}

func TestStoreClientSubtitlesRejectsAnExtractionFromAReplacedSource(t *testing.T) {
	cfg := testCfg(t)
	store := newTestStore(t)
	now := time.Now()
	require.NoError(t, store.Create(t.Context(), &room.Room{
		ID: "r1", FileName: "first.mkv", Status: "uploading", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}))
	_, generation, err := store.SwapSource(t.Context(), "r1", "m1", "second.mkv", "uploading", now)
	require.NoError(t, err)
	require.Equal(t, 1, generation)

	e := gin.New()
	RegisterSubtitlesRoute(e.Group("/api"), store, cfg, testMemberAuthorizer{allowed: true}, nil, nil)
	body := `{"mediaGeneration":0,"tracks":[` +
		`{"language":"eng","title":"From the first video","vtt":` + strconvQuote(validVTT) + `}` +
		`]}`
	w := postSubtitles(t, store, e, "r1", body)

	require.Equal(t, http.StatusConflict, w.Code)
	got, err := store.Get(t.Context(), "r1")
	require.NoError(t, err)
	require.False(t, got.ClientSubs)
	require.Empty(t, got.SubtitleTracks)
}

func TestStoreClientSubtitlesAcceptsTheCurrentGeneration(t *testing.T) {
	cfg := testCfg(t)
	store := newTestStore(t)
	now := time.Now()
	require.NoError(t, store.Create(t.Context(), &room.Room{
		ID: "r1", FileName: "movie.mkv", Status: "uploading", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}))
	e := gin.New()
	RegisterSubtitlesRoute(e.Group("/api"), store, cfg, testMemberAuthorizer{allowed: true}, nil, nil)

	body := `{"mediaGeneration":0,"tracks":[` +
		`{"language":"eng","title":"Signs","vtt":` + strconvQuote(validVTT) + `}` +
		`]}`
	require.Equal(t, http.StatusCreated, postSubtitles(t, store, e, "r1", body).Code)
}

func TestStoreClientSubtitlesCarriesOverATrackWithNoNewBytes(t *testing.T) {
	cfg := testCfg(t)
	store := newTestStore(t)
	now := time.Now()
	require.NoError(t, store.Create(t.Context(), &room.Room{
		ID: "r5", FileName: "movie.mkv", Status: "uploading", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}))
	e := gin.New()
	RegisterSubtitlesRoute(e.Group("/api"), store, cfg, testMemberAuthorizer{allowed: true}, nil, nil)

	first := `{"complete":false,"tracks":[` +
		`{"language":"eng","title":"Signs","vtt":` + strconvQuote(validVTT) + `},` +
		`{"language":"por","title":"","vtt":` + strconvQuote(validVTT) + `}` +
		`]}`
	require.Equal(t, http.StatusCreated, postSubtitles(t, store, e, "r5", first).Code)

	path := filepath.Join(cfg.DataDir, "rooms", "r5", "subs", "sub_0_eng.vtt")
	before, err := os.Stat(path)
	require.NoError(t, err)

	grown := validVTT + "\n00:00:10.000 --> 00:00:12.000\nlater\n"
	second := `{"complete":true,"tracks":[` +
		`{"language":"eng","title":"Signs"},` +
		`{"language":"por","title":"","vtt":` + strconvQuote(grown) + `}` +
		`]}`
	require.Equal(t, http.StatusCreated, postSubtitles(t, store, e, "r5", second).Code)

	got, err := store.Get(t.Context(), "r5")
	require.NoError(t, err)
	require.Equal(t, []room.TrackInfo{
		{Index: 0, Language: "eng", Title: "Signs", Codec: "webvtt", Digest: subtitleDigest(validVTT)},
		{Index: 1, Language: "por", Codec: "webvtt", Digest: subtitleDigest(grown)},
	}, got.SubtitleTracks)

	after, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, before.ModTime(), after.ModTime())
	data, err := os.ReadFile(filepath.Join(cfg.DataDir, "rooms", "r5", "subs", "sub_1_por.vtt"))
	require.NoError(t, err)
	require.Equal(t, grown, string(data))
}

func TestStoreClientSubtitlesRefusesOmittedBytesForATrackItNeverHad(t *testing.T) {
	cfg := testCfg(t)
	store := newTestStore(t)
	now := time.Now()
	require.NoError(t, store.Create(t.Context(), &room.Room{
		ID: "r6", FileName: "movie.mkv", Status: "uploading", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}))
	e := gin.New()
	RegisterSubtitlesRoute(e.Group("/api"), store, cfg, testMemberAuthorizer{allowed: true}, nil, nil)

	body := `{"tracks":[{"language":"eng","title":"Signs"}]}`
	require.Equal(t, http.StatusBadRequest, postSubtitles(t, store, e, "r6", body).Code)
}

func TestStoreClientSubtitlesLeavesUnchangedBytesAlone(t *testing.T) {
	cfg := testCfg(t)
	store := newTestStore(t)
	now := time.Now()
	require.NoError(t, store.Create(t.Context(), &room.Room{
		ID: "r7", FileName: "movie.mkv", Status: "uploading", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}))
	e := gin.New()
	RegisterSubtitlesRoute(e.Group("/api"), store, cfg, testMemberAuthorizer{allowed: true}, nil, nil)

	body := `{"complete":false,"tracks":[{"language":"eng","title":"Signs","vtt":` + strconvQuote(validVTT) + `}]}`
	require.Equal(t, http.StatusCreated, postSubtitles(t, store, e, "r7", body).Code)
	path := filepath.Join(cfg.DataDir, "rooms", "r7", "subs", "sub_0_eng.vtt")
	before, err := os.Stat(path)
	require.NoError(t, err)

	require.Equal(t, http.StatusCreated, postSubtitles(t, store, e, "r7", body).Code)
	after, err := os.Stat(path)
	require.NoError(t, err)
	require.Equal(t, before.ModTime(), after.ModTime())
}

func TestStoreClientSubtitlesRefusesACarryOverUnderADifferentName(t *testing.T) {
	cfg := testCfg(t)
	store := newTestStore(t)
	now := time.Now()
	require.NoError(t, store.Create(t.Context(), &room.Room{
		ID: "r8", FileName: "movie.mkv", Status: "uploading", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}))
	e := gin.New()
	RegisterSubtitlesRoute(e.Group("/api"), store, cfg, testMemberAuthorizer{allowed: true}, nil, nil)

	first := `{"complete":false,"tracks":[{"language":"spa","title":"Signs","vtt":` + strconvQuote(validVTT) + `}]}`
	require.Equal(t, http.StatusCreated, postSubtitles(t, store, e, "r8", first).Code)

	shifted := `{"complete":false,"tracks":[{"language":"eng","title":"Forced"}]}`
	require.Equal(t, http.StatusBadRequest, postSubtitles(t, store, e, "r8", shifted).Code)
}

const validASS = "[Script Info]\nScriptType: v4.00+\n\n[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\nDialogue: 0,0:00:00.00,0:00:02.00,Default,,0,0,0,,hello\n"

func TestStoreClientSubtitlesWithASS(t *testing.T) {
	cfg := testCfg(t)
	store := newTestStore(t)
	now := time.Now()
	require.NoError(t, store.Create(t.Context(), &room.Room{
		ID: "ra", FileName: "movie.mkv", Status: "uploading", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}))
	e := gin.New()
	RegisterSubtitlesRoute(e.Group("/api"), store, cfg, testMemberAuthorizer{allowed: true}, nil, nil)

	body := `{"tracks":[{"language":"eng","title":"Full","vtt":` + strconvQuote(validVTT) +
		`,"ass":` + strconvQuote(validASS) + `}]}`
	w := postSubtitles(t, store, e, "ra", body)
	require.Equal(t, http.StatusCreated, w.Code)

	got, err := store.Get(t.Context(), "ra")
	require.NoError(t, err)
	require.Len(t, got.SubtitleTracks, 1)
	require.Equal(t, "ass", got.SubtitleTracks[0].Codec)
	require.NotEqual(t, subtitleDigest(validVTT), got.SubtitleTracks[0].Digest)

	for name, want := range map[string]string{"sub_0_eng.vtt": validVTT, "sub_0_eng.ass": validASS} {
		data, err := os.ReadFile(filepath.Join(cfg.DataDir, "rooms", "ra", "subs", name))
		require.NoError(t, err)
		require.Equal(t, want, string(data))
	}
}

func TestStoreClientSubtitlesRejectsBadASS(t *testing.T) {
	cfg := testCfg(t)
	store := newTestStore(t)
	now := time.Now()
	require.NoError(t, store.Create(t.Context(), &room.Room{
		ID: "rb", FileName: "movie.mkv", Status: "uploading", CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}))
	e := gin.New()
	RegisterSubtitlesRoute(e.Group("/api"), store, cfg, testMemberAuthorizer{allowed: true}, nil, nil)

	body := `{"tracks":[{"language":"eng","title":"x","vtt":` + strconvQuote(validVTT) +
		`,"ass":` + strconvQuote("not an ass document") + `}]}`
	w := postSubtitles(t, store, e, "rb", body)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestStoreSubtitleFont(t *testing.T) {
	cfg := testCfg(t)
	store := newTestStore(t)
	addUploadingRoom(t, store, "r1")
	require.NoError(t, store.ReserveUpload(t.Context(), "r1", "client:c", time.Now()))
	require.NoError(t, store.SetSourceHolder(t.Context(), "r1", "m-source", "upload"))
	e := gin.New()
	RegisterSubtitlesRoute(e.Group("/api"), store, cfg, testMemberAuthorizer{allowed: true}, nil, nil)

	post := func(name, payload string, headers map[string]string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/rooms/r1/subtitles/fonts?name="+name, strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/octet-stream")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		e.ServeHTTP(w, req)
		return w
	}
	asProducer := map[string]string{fontClaimHeader: "client:c"}

	require.Equal(t, http.StatusForbidden, post("OpenSans.ttf", "fontbytes", nil).Code, "sem prova não sobe")
	require.Equal(t, http.StatusForbidden, post("OpenSans.ttf", "fontbytes", map[string]string{fontClaimHeader: "client:outro"}).Code)
	require.Equal(t, http.StatusForbidden, post("OpenSans.ttf", "fontbytes",
		map[string]string{fontMemberHeader: "m-convidado", fontCapabilityHeader: "secret-capability"}).Code)

	w := post("OpenSans.ttf", "fontbytes", asProducer)
	require.Equal(t, http.StatusOK, w.Code)

	got, err := store.Get(t.Context(), "r1")
	require.NoError(t, err)
	require.Len(t, got.SubtitleFonts, 1)
	require.Equal(t, "OpenSans.ttf", got.SubtitleFonts[0].Name)
	require.True(t, strings.HasPrefix(got.SubtitleFonts[0].File, "fonts/f_"))
	data, err := os.ReadFile(filepath.Join(cfg.DataDir, "rooms", "r1", "subs", got.SubtitleFonts[0].File))
	require.NoError(t, err)
	require.Equal(t, "fontbytes", string(data))

	w = post("OpenSans.ttf", "fontbytes", map[string]string{fontMemberHeader: "m-source", fontCapabilityHeader: "secret-capability"})
	require.Equal(t, http.StatusOK, w.Code)
	got, err = store.Get(t.Context(), "r1")
	require.NoError(t, err)
	require.Len(t, got.SubtitleFonts, 1)

	w = post("evil.exe", "MZ", asProducer)
	require.Equal(t, http.StatusBadRequest, w.Code)
}

func TestSubtitleFontLimitHoldsUnderConcurrentUploads(t *testing.T) {
	store := newTestStore(t)
	addUploadingRoom(t, store, "r1")
	require.NoError(t, store.ReserveUpload(t.Context(), "r1", "client:c", time.Now()))
	cfg := testCfg(t)
	e := gin.New()
	RegisterSubtitlesRoute(e.Group("/api"), store, cfg, nil, nil, nil)

	var accepted atomic.Int32
	var wg gosync.WaitGroup
	for i := range maxSubtitleFonts + 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/rooms/r1/subtitles/fonts?name=f.ttf", strings.NewReader("fonte-"+strconv.Itoa(i)))
			req.Header.Set(fontClaimHeader, "client:c")
			e.ServeHTTP(w, req)
			if w.Code == http.StatusOK {
				accepted.Add(1)
			}
		}()
	}
	wg.Wait()
	require.LessOrEqual(t, int(accepted.Load()), maxSubtitleFonts)
	files, err := os.ReadDir(filepath.Join(cfg.DataDir, "rooms", "r1", "subs", "fonts"))
	require.NoError(t, err)
	require.LessOrEqual(t, len(files), maxSubtitleFonts, "nada além do limite chega ao disco")
}

func TestStoreFleetSubtitlesNeedsTheProducerClaim(t *testing.T) {
	cfg := testCfg(t)
	store := newTestStore(t)
	addUploadingRoom(t, store, "r1")
	stored := make(chan string, 1)
	e := gin.New()
	api := e.Group("/api")
	RegisterClientMediaRoutes(api, store, cfg, objectstore.NewFake(), nil, ClientMediaHooks{})
	RegisterSubtitlesRoute(api, store, cfg, testMemberAuthorizer{allowed: true}, nil, func(id string) { stored <- id })
	claim := claimRoom(t, e, "r1")

	track := `{"language":"por","title":"Português","vtt":` + strconvQuote(validVTT) +
		`,"ass":` + strconvQuote("[Script Info]\nScriptType: v4.00+\n\n[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\nDialogue: 0,0:00:00.00,0:00:02.00,Default,,0,0,0,,olá\n") + `}`

	w := postJSON(t, e, "/api/rooms/r1/subtitles/fleet",
		`{"claim":"client:wrong","mediaGeneration":0,"complete":false,"tracks":[`+track+`]}`)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())

	w = postJSON(t, e, "/api/rooms/r1/subtitles/fleet",
		`{"claim":`+strconvQuote(claim)+`,"mediaGeneration":1,"complete":false,"tracks":[`+track+`]}`)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	w = postJSON(t, e, "/api/rooms/r1/subtitles/fleet",
		`{"claim":`+strconvQuote(claim)+`,"mediaGeneration":0,"complete":false,"tracks":[`+track+`]}`)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.Equal(t, "r1", <-stored)
	got, err := store.Get(t.Context(), "r1")
	require.NoError(t, err)
	require.Len(t, got.SubtitleTracks, 1)
	require.Equal(t, "ass", got.SubtitleTracks[0].Codec)
	require.Equal(t, "por", got.SubtitleTracks[0].Language)
}

func TestStoreFleetSubtitlesOutliveTheCompletedMedia(t *testing.T) {
	cfg := testCfg(t)
	store := newTestStore(t)
	addUploadingRoom(t, store, "r1")
	e := gin.New()
	api := e.Group("/api")
	RegisterClientMediaRoutes(api, store, cfg, objectstore.NewFake(), nil, ClientMediaHooks{})
	RegisterSubtitlesRoute(api, store, cfg, testMemberAuthorizer{allowed: true}, nil, func(string) {})
	claim := claimRoom(t, e, "r1")

	// The media completed: the claim is released, but its receipt stays.
	require.NoError(t, store.StoreCompleteReceipt(t.Context(), "r1", claim, room.CompleteReceipt{Ready: true}, time.Hour))
	require.NoError(t, store.ReleaseUpload(t.Context(), "r1", claim))

	track := `{"language":"por","title":"Português","vtt":` + strconvQuote(validVTT) + `}`
	w := postJSON(t, e, "/api/rooms/r1/subtitles/fleet",
		`{"claim":`+strconvQuote(claim)+`,"mediaGeneration":0,"complete":true,"tracks":[`+track+`]}`)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	w = postJSON(t, e, "/api/rooms/r1/subtitles/fleet",
		`{"claim":"client:other","mediaGeneration":0,"complete":true,"tracks":[`+track+`]}`)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
}

func postImportedSubtitle(t *testing.T, e *gin.Engine, roomID, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/rooms/"+roomID+"/subtitles/import", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	e.ServeHTTP(w, req)
	return w
}

func newImportTestRoom(t *testing.T) (*gin.Engine, *room.Store, chan string, string) {
	t.Helper()
	cfg := testCfg(t)
	store := newTestStore(t)
	now := time.Now()
	require.NoError(t, store.Create(t.Context(), &room.Room{
		ID: "r1", FileName: "movie.mkv", Status: "uploading", ControllerID: "m1", MediaGeneration: 2,
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}))
	stored := make(chan string, 4)
	e := gin.New()
	RegisterSubtitlesRoute(e.Group("/api"), store, cfg, testMemberAuthorizer{allowed: true}, nil, func(id string) { stored <- id })
	return e, store, stored, cfg.DataDir
}

func TestImportSubtitleByTheControllerReachesEveryone(t *testing.T) {
	e, store, stored, dataDir := newImportTestRoom(t)

	w := postImportedSubtitle(t, e, "r1", `{"memberId":"m1","capability":"secret-capability","mediaGeneration":2,"language":"por","title":"Filme.srt","vtt":`+strconvQuote(validVTT)+`}`)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	select {
	case <-stored:
	case <-time.After(time.Second):
		t.Fatal("onSubsStored not called")
	}
	data, err := os.ReadFile(filepath.Join(dataDir, "rooms", "r1", "subs", "sub_1000_por.vtt"))
	require.NoError(t, err)
	require.Equal(t, validVTT, string(data))

	// The extraction posting later keeps the imported track after its own.
	w = postSubtitles(t, store, e, "r1", `{"tracks":[{"language":"eng","title":"Signs","vtt":`+strconvQuote(validVTT)+`}],"mediaGeneration":2}`)
	require.Equal(t, http.StatusCreated, w.Code)
	got, err := store.Get(t.Context(), "r1")
	require.NoError(t, err)
	require.Equal(t, []room.TrackInfo{
		{Index: 0, Language: "eng", Title: "Signs", Codec: "webvtt", Digest: subtitleDigest(validVTT)},
		{Index: 1000, Language: "por", Title: "Filme.srt", Codec: "webvtt", Digest: subtitleDigest(validVTT)},
	}, got.SubtitleTracks)

	w = postImportedSubtitle(t, e, "r1", `{"memberId":"m1","capability":"secret-capability","mediaGeneration":2,"language":"jpn","title":"Anime.ass","vtt":`+strconvQuote(validVTT)+`,"ass":"[Script Info]\nTitle: x\n"}`)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	got, err = store.Get(t.Context(), "r1")
	require.NoError(t, err)
	require.Len(t, got.SubtitleTracks, 3)
	require.Equal(t, 1001, got.SubtitleTracks[2].Index)
	require.Equal(t, "ass", got.SubtitleTracks[2].Codec)
	_, err = os.Stat(filepath.Join(dataDir, "rooms", "r1", "subs", "sub_1001_jpn.ass"))
	require.NoError(t, err)
}

func TestImportSubtitleRefusesAnyoneButTheController(t *testing.T) {
	e, _, _, _ := newImportTestRoom(t)
	w := postImportedSubtitle(t, e, "r1", `{"memberId":"m2","capability":"secret-capability","mediaGeneration":2,"language":"por","title":"x","vtt":`+strconvQuote(validVTT)+`}`)
	require.Equal(t, http.StatusForbidden, w.Code)
	require.Contains(t, w.Body.String(), "not_controller")
}

// A member id is seen by the whole room; without that seat's capability it
// opens nothing.
func TestImportSubtitleCannotBeForgedWithTheHostsId(t *testing.T) {
	e, store, _, _ := newImportTestRoom(t)
	for _, body := range []string{
		`{"memberId":"m1","mediaGeneration":2,"language":"por","title":"x","vtt":` + strconvQuote(validVTT) + `}`,
		`{"memberId":"m1","capability":"guessed","mediaGeneration":2,"language":"por","title":"x","vtt":` + strconvQuote(validVTT) + `}`,
	} {
		w := postImportedSubtitle(t, e, "r1", body)
		require.Contains(t, []int{http.StatusBadRequest, http.StatusForbidden}, w.Code, body)
	}
	got, err := store.Get(t.Context(), "r1")
	require.NoError(t, err)
	require.Empty(t, got.SubtitleTracks)
}

// The browser's route takes only the claim of the tab preparing the media.
func TestStoreClientSubtitlesCannotBeForgedWithoutTheClaim(t *testing.T) {
	e, store, _, _ := newImportTestRoom(t)
	body := `{"tracks":[{"language":"eng","title":"Fake","vtt":` + strconvQuote(validVTT) + `}],"mediaGeneration":2}`
	require.Equal(t, http.StatusBadRequest, postSubtitlesAs(t, e, "r1", "", body).Code)
	require.Equal(t, http.StatusForbidden, postSubtitlesAs(t, e, "r1", "client:guessed", body).Code)
	got, err := store.Get(t.Context(), "r1")
	require.NoError(t, err)
	require.Empty(t, got.SubtitleTracks)
}

func TestImportSubtitleByWhoeverOpenedTheMedia(t *testing.T) {
	e, store, _, _ := newImportTestRoom(t)
	require.NoError(t, store.SetSourceHolder(t.Context(), "r1", "m2", "file"))
	w := postImportedSubtitle(t, e, "r1", `{"memberId":"m2","capability":"secret-capability","mediaGeneration":2,"language":"por","title":"x","vtt":`+strconvQuote(validVTT)+`}`)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
}

func TestImportSubtitleRefusesAReplacedSource(t *testing.T) {
	e, _, _, _ := newImportTestRoom(t)
	w := postImportedSubtitle(t, e, "r1", `{"memberId":"m1","capability":"secret-capability","mediaGeneration":1,"language":"por","title":"x","vtt":`+strconvQuote(validVTT)+`}`)
	require.Equal(t, http.StatusConflict, w.Code)
}

func TestImportSubtitleRejectsBadInput(t *testing.T) {
	e, _, _, _ := newImportTestRoom(t)
	for _, body := range []string{
		`{"memberId":"m1","capability":"secret-capability","mediaGeneration":2,"language":"por","title":"x","vtt":"not vtt"}`,
		`{"memberId":"m1","capability":"secret-capability","mediaGeneration":2,"language":"por","title":"x"}`,
		`{"memberId":"m1","capability":"secret-capability","mediaGeneration":2,"language":"por","title":"x","vtt":` + strconvQuote(validVTT) + `,"ass":"nope"}`,
	} {
		w := postImportedSubtitle(t, e, "r1", body)
		require.Equal(t, http.StatusBadRequest, w.Code, body)
	}
}

func TestOnlyTheProducingAppPublishesALocalSourcesSubtitles(t *testing.T) {
	cfg := testCfg(t)
	store := newTestStore(t)
	e := sourceRoom(t, cfg, store)
	authorizer := testMemberAuthorizer{allowed: true}
	RegisterSourceRoute(e.Group("/api"), store, cfg, authorizer, SourceHooks{})
	RegisterLocalSubtitlesRoute(e.Group("/api"), store, cfg, authorizer, nil, nil)
	post := func(body string) int {
		return postJSON(t, e, "/api/rooms/r1/subtitles/local", body).Code
	}
	track := `"tracks":[{"language":"por","title":"Português – Brasil","vtt":` + strconvQuote(validVTT) + `}]`

	require.Equal(t, http.StatusConflict, post(`{"memberId":"m1","capability":"secret-capability","mediaGeneration":0,`+track+`}`), "a room the fleet produces")
	require.Equal(t, http.StatusOK, postSource(t, e, "r1", `{"memberId":"m1","capability":"secret-capability","kind":"local","title":"Filme"}`).Code)

	require.Equal(t, http.StatusBadRequest, post(`{"mediaGeneration":1,`+track+`}`), "no member at all")
	require.Equal(t, http.StatusForbidden, post(`{"memberId":"m2","capability":"secret-capability","mediaGeneration":1,`+track+`}`), "a member who did not open it")
	require.Equal(t, http.StatusConflict, post(`{"memberId":"m1","capability":"secret-capability","mediaGeneration":0,`+track+`}`), "the source before")
	require.Equal(t, http.StatusCreated, post(`{"memberId":"m1","capability":"secret-capability","mediaGeneration":1,"complete":true,`+track+`}`))

	got, err := store.Get(t.Context(), "r1")
	require.NoError(t, err)
	require.Len(t, got.SubtitleTracks, 1)
	require.Equal(t, "Português – Brasil", got.SubtitleTracks[0].Title)
	require.Equal(t, "por", got.SubtitleTracks[0].Language)

	e2 := gin.New()
	RegisterLocalSubtitlesRoute(e2.Group("/api"), store, cfg, testMemberAuthorizer{allowed: false}, nil, nil)
	w := postJSON(t, e2, "/api/rooms/r1/subtitles/local", `{"memberId":"m1","capability":"wrong","mediaGeneration":1,`+track+`}`)
	require.Equal(t, http.StatusForbidden, w.Code, "a capability the room does not know")
}
