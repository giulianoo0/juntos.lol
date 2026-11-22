// Package httpapi assembles the HTTP API of the server.
package httpapi

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/giulianoo0/ss/internal/account"
	"github.com/giulianoo0/ss/internal/config"
	"github.com/giulianoo0/ss/internal/moqrelay"
	"github.com/giulianoo0/ss/internal/room"
	syncapi "github.com/giulianoo0/ss/internal/sync"
	"github.com/giulianoo0/ss/internal/usage"
)

type ServerOption func(*serverOptions)

type serverOptions struct {
	relays            *moqrelay.Rooms
	sourceHooks       SourceHooks
	subtitlePublisher SubtitlePublisher
	clientMediaBucket ClientMediaBucket
	clientMediaHooks  ClientMediaHooks
	torrentAccess     TorrentAccess
	workerLink        gin.HandlerFunc
	extensions        *ExtensionAccess
	discord           http.Handler
	accounts          *account.Store
	tv                *TVAccess
	usage             *usage.Counter
	social            *Social
}

// WithRelays shares the room relays with the rest of the process (the kick
// moves a room to a new one).
func WithRelays(relays *moqrelay.Rooms) ServerOption {
	return func(o *serverOptions) { o.relays = relays }
}

// WithExtensions mounts the extension registry under /api/extensions.
func WithExtensions(access ExtensionAccess) ServerOption {
	return func(o *serverOptions) { o.extensions = &access }
}

func WithTorrents(access TorrentAccess, workerLink gin.HandlerFunc) ServerOption {
	return func(o *serverOptions) {
		o.torrentAccess = access
		o.workerLink = workerLink
	}
}

func WithSourceHooks(hooks SourceHooks) ServerOption {
	return func(o *serverOptions) { o.sourceHooks = hooks }
}

// WithSubtitlePublisher sends browser-extracted subtitles to the bucket they are
// served from; without it they are stored but never delivered.
func WithSubtitlePublisher(publisher SubtitlePublisher) ServerOption {
	return func(o *serverOptions) { o.subtitlePublisher = publisher }
}

// WithClientMedia enables the only path by which media reaches a room: the host's
// browser remuxes the source and writes segments into the bucket via presigned URLs.
func WithClientMedia(bucket ClientMediaBucket, hooks ClientMediaHooks) ServerOption {
	return func(o *serverOptions) {
		o.clientMediaBucket = bucket
		o.clientMediaHooks = hooks
	}
}

func NewServer(cfg config.Config, store *room.Store, hub *syncapi.Hub, opts ...ServerOption) *gin.Engine {
	var options serverOptions
	for _, apply := range opts {
		apply(&options)
	}
	r := gin.New()
	// Query strings carry claims and OAuth codes: the access log keeps the
	// path, and a relayed path without its ticket.
	r.Use(gin.LoggerWithConfig(gin.LoggerConfig{SkipQueryString: true, Formatter: accessLogLine}), gin.Recovery())
	if err := r.SetTrustedProxies(nil); err != nil {
		panic("configure trusted proxies: " + err.Error())
	}
	r.Use(privacyHeaders())
	r.GET("/healthz", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	var roomReaders memberAuthorizer
	if hub != nil {
		roomReaders = hub
	}
	human := NewHumanGate(cfg)
	r.GET("/api/config", publicConfig(cfg))
	r.POST("/api/human", human.Verify)
	r.POST("/api/human/failure", human.Failure)
	r.POST("/api/visit", countVisit(options.usage, cfg.BehindCloudflare))
	data := dataSources{usage: options.usage, accounts: options.accounts, rooms: store}
	if hub != nil {
		data.live = hub.Live
	}
	if options.torrentAccess.Service != nil {
		data.fleet = options.torrentAccess.Service.Fleet
	}
	r.GET("/api/data", serveData(data))
	counted := r.Group("/api", countRoutes(options.usage))
	RegisterRoomRoutes(counted, store, cfg, roomReaders)
	waiter := newPlaylistWaiter()
	RegisterMediaRoutes(r, store, waiter)
	options.clientMediaHooks.NotifyPlaylists = waiter.Notify
	if hub != nil && options.clientMediaHooks.NotifyRoomMedia == nil {
		options.clientMediaHooks.NotifyRoomMedia = hub.NotifyRoomMedia
	}
	var onSubsStored func(string)
	if hub != nil {
		onSubsStored = hub.NotifyRoomUpdated
	}
	var screenAuthorizer stageAuthorizer
	if hub != nil {
		screenAuthorizer = hub
	}
	relays := options.relays
	if relays == nil {
		relays = moqrelay.FromConfig(cfg, store)
	}
	RegisterScreenshareRoutes(r.Group("/api"), store, cfg, relays, screenAuthorizer, onSubsStored)
	RegisterCallRoutes(r.Group("/api"), store, cfg, relays, screenAuthorizer)
	RegisterSubtitlesRoute(r.Group("/api"), store, cfg, screenAuthorizer, options.subtitlePublisher, onSubsStored)
	var authorizer stageAuthorizer
	if hub != nil {
		authorizer = hub
	}
	RegisterSourceRoute(counted, store, cfg, authorizer, options.sourceHooks)
	RegisterLocalSubtitlesRoute(r.Group("/api"), store, cfg, authorizer, options.subtitlePublisher, onSubsStored)
	RegisterClientMediaRoutes(r.Group("/api"), store, cfg, options.clientMediaBucket, authorizer, options.clientMediaHooks)
	options.torrentAccess.Human = human
	RegisterTorrentRoutes(r.Group("/api"), cfg, options.torrentAccess)
	RegisterYoutubeRoutes(r.Group("/api"), cfg, options.torrentAccess)
	RegisterLiveRoutes(r.Group("/api"), store, cfg, relays, authorizer, options.sourceHooks, options.torrentAccess)
	if hub != nil {
		RegisterJoinRoutes(r.Group("/api"), store, cfg, hub, hub, hub.NotifyRoomUpdated)
		roomGate := human.Require()
		if options.tv != nil {
			roomGate = TVOrHuman(options.tv.Devices, roomGate)
		}
		r.GET("/ws/rooms/:id", roomGate, hub.HandleWS)
		r.GET("/api/live", func(c *gin.Context) {
			_, members := hub.Live()
			census, err := store.Census(c.Request.Context())
			if err != nil {
				c.JSON(http.StatusOK, gin.H{"members": members})
				return
			}
			c.JSON(http.StatusOK, gin.H{"rooms": census.Total, "members": members})
		})
	}
	if options.workerLink != nil {
		r.GET("/ws/worker-link", workerLinkGate(cfg.BehindCloudflare), options.workerLink)
	}
	RegisterRelayRoute(r, options.torrentAccess.Service)
	registerDiscordRoute(r, options.discord)
	if options.accounts != nil {
		var presence PresenceSource
		if hub != nil {
			presence = hub
		}
		routes := RegisterAccountRoutes(r.Group("/api"), cfg, options.accounts, store, presence)
		if options.social != nil {
			routes.social = options.social
			options.social.register(r, routes.viewer)
		}
		if options.tv != nil {
			var rooms TVRooms
			if hub != nil {
				rooms = hub
			}
			tvs := RegisterTVRoutes(r, cfg, options.accounts, *options.tv, rooms)
			r.GET("/api/tv/friends", tvs.asOwner, routes.friends)
			if options.social != nil {
				friendsOf := &socialRoutes{Social: options.social, viewer: routes.viewer}
				r.GET("/api/tv/friends/:id/discord-avatar", tvs.asOwner, friendsOf.discordAvatar)
			}
		}
	}
	if options.extensions != nil {
		access := *options.extensions
		access.Human = human.Require()
		RegisterExtensionRoutes(r.Group("/api"), cfg, access)
	}
	registerFrontend(r, cfg.WebDir)
	return r
}

func privacyHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("X-Content-Type-Options", "nosniff")
		// The Samsung app's local shell shows /tv in an iframe.
		if c.Request.URL.Path != "/tv" {
			c.Header("X-Frame-Options", "DENY")
		}
		if strings.HasPrefix(c.Request.URL.Path, "/api/") || strings.HasPrefix(c.Request.URL.Path, "/ws/") {
			c.Header("Cache-Control", "no-store")
		}
		c.Next()
	}
}

func registerFrontend(r *gin.Engine, webDir string) {
	if webDir == "" {
		return
	}
	// Every folder of the build (assets, docs, emoji…) is served as files,
	// so a missing one answers 404 instead of opening the app shell.
	entries, _ := os.ReadDir(webDir)
	for _, entry := range entries {
		if entry.IsDir() {
			r.Static("/"+entry.Name(), filepath.Join(webDir, entry.Name()))
			continue
		}
		if entry.Name() == "index.html" {
			continue
		}
		r.StaticFile("/"+entry.Name(), filepath.Join(webDir, entry.Name()))
	}
	r.NoRoute(func(c *gin.Context) {
		if c.Request.Method != http.MethodGet || strings.HasPrefix(c.Request.URL.Path, "/api/") ||
			strings.HasPrefix(c.Request.URL.Path, "/media/") || strings.HasPrefix(c.Request.URL.Path, "/ws/") ||
			strings.HasPrefix(c.Request.URL.Path, "/docs/") {
			c.Status(http.StatusNotFound)
			return
		}
		// Asked again on every visit: kept by heuristic, a shell from an
		// older build reopens pointing at chunks the new one no longer has.
		c.Header("Cache-Control", "no-cache")
		c.File(filepath.Join(webDir, shellFor(webDir, c.Request.URL.Path)))
	})
}

// shellFor is the page that opens a path: /tv has its own build for the old
// browsers of TVs, when the build carries it.
func shellFor(webDir, path string) string {
	if path == "/tv" || path == "/tv/" {
		tv := filepath.Join("tv-app", "tv.html")
		if _, err := os.Stat(filepath.Join(webDir, tv)); err == nil {
			return tv
		}
	}
	return "index.html"
}
