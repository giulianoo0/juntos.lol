// The ss server does no media work: it creates rooms, keeps their members in step
// over WebSocket, signs the bucket writes the host's browser makes while remuxing
// its own source, and accepts the playlists that come out of that.
package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/giulianoo0/ss/internal/account"
	"github.com/giulianoo0/ss/internal/config"
	"github.com/giulianoo0/ss/internal/db"
	"github.com/giulianoo0/ss/internal/discord"
	"github.com/giulianoo0/ss/internal/dm"
	"github.com/giulianoo0/ss/internal/extension"
	"github.com/giulianoo0/ss/internal/httpapi"
	"github.com/giulianoo0/ss/internal/media"
	"github.com/giulianoo0/ss/internal/moqrelay"
	"github.com/giulianoo0/ss/internal/objectstore"
	"github.com/giulianoo0/ss/internal/remux"
	"github.com/giulianoo0/ss/internal/room"
	syncapi "github.com/giulianoo0/ss/internal/sync"
	"github.com/giulianoo0/ss/internal/tv"
	"github.com/giulianoo0/ss/internal/usage"
	"github.com/giulianoo0/ss/internal/worker"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}

	opts, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		log.Fatal(err)
	}
	rdb := redis.NewClient(opts)
	pool, err := db.Open(context.Background(), cfg.DatabaseURL)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()
	store := room.NewStore(rdb, time.Duration(cfg.RoomTTLHours)*time.Hour)

	bucket, err := objectstore.NewR2(objectstore.R2Config{
		AccountID: cfg.R2AccountID,
		Bucket:    cfg.R2Bucket,
		AccessKey: cfg.R2AccessKeyID,
		SecretKey: cfg.R2SecretAccessKey,
		Endpoint:  cfg.R2Endpoint,
		Insecure:  cfg.R2Insecure,
	})
	if err != nil {
		log.Fatal(err)
	}
	media.SetPrefixKey(mediaPrefixKey(cfg))
	publisher := media.NewPublisher(store, bucket, cfg.MediaPublicURL)

	ctx := context.Background()
	hub := syncapi.NewHub(store, cfg, bucket)
	go room.StartSweeper(ctx, store, cfg.DataDir, bucket, time.Minute,
		time.Duration(cfg.UploadIdleMinutes)*time.Minute, hub.RoomRemoved)
	defer hub.Close()
	accounts := account.NewStore(pool)
	tvAccess := httpapi.TVAccess{Devices: tv.NewDevices(pool), Pairs: tv.NewPairs(rdb), Mixes: tv.NewMixes(rdb)}
	hub.SetAccounts(httpapi.HubAccounts(accounts, tvAccess.Devices))
	social := httpapi.NewSocial(cfg, accounts, dm.NewStore(pool))
	hub.OnPresence(social.PresenceChanged)
	if cfg.DiscordBotToken != "" && cfg.DiscordGuildID != "" {
		presences := &discord.Presences{Token: cfg.DiscordBotToken, GuildID: cfg.DiscordGuildID, OnChange: social.DiscordChanged}
		social.SetDiscord(presences)
		go presences.Run(ctx)
	}
	hub.SetClientIP(httpapi.ClientIP(cfg.BehindCloudflare))
	counter := usage.New(rdb, pool)
	hub.SetUsage(counter)
	go counter.Run(ctx, func() int {
		_, members := hub.Live()
		return members
	})

	signer, err := worker.LoadOrCreateSigner(cfg.WorkerSigningKeyFile)
	if err != nil {
		log.Fatal(err)
	}
	blocklist, err := worker.LoadBlocklist(cfg.TorrentBlocklistFile)
	if err != nil {
		log.Fatal(err)
	}
	registry := worker.NewRegistry(rdb, worker.NewPGEnrollments(pool))
	workerHub := worker.NewHub(registry, signer, cfg.WorkerEnrollmentSecret)
	workerHub.NoSharedSecret = !cfg.WorkerSharedSecretEnroll
	workerHub.Bases = worker.BasePolicy{AllowPrivate: cfg.WorkerAllowPrivateBase, Allow: cfg.WorkerBaseAllowCIDRs}
	quota := httpapi.NewQuota(rdb, cfg.TorrentDispatchPerHour, cfg.TorrentConcurrentJobs, cfg.TorrentBytesPerDayGB<<30).
		WithClientLimits(cfg.TorrentIPDispatchPerHour, cfg.TorrentIPConcurrentJobs)
	torrents := &worker.Service{
		Registry:  registry,
		Hub:       workerHub,
		Signer:    signer,
		Blocklist: blocklist,
		Quota:     quota,
		TicketTTL: time.Duration(cfg.WorkerTicketMinutes) * time.Minute,
		RelayBase: cfg.WorkerRelayBase,
		JobTTL:    time.Duration(cfg.RoomTTLHours) * time.Hour,
		Usage:     counter,
	}
	swarms := newSwarmReports()
	torrents.OnLive = httpapi.LiveReporter(store, hub.NotifyRoomUpdated)
	torrents.OnSwarm = func(roomID string, stats worker.SwarmStats) {
		if !swarms.changed(roomID, stats) {
			return
		}
		swarmCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if err := store.SetSwarm(swarmCtx, roomID, room.SwarmStats{
			Peers: stats.Peers, DownSpeed: stats.DownSpeed, HaveBytes: stats.HaveBytes,
			SelectedBytes: stats.SelectedBytes, DiskBytes: stats.DiskBytes,
		}); err != nil {
			return
		}
		hub.NotifyRoomUpdated(roomID)
	}
	remuxOrch := worker.NewRemuxOrchestrator(torrents, store, cfg)
	remuxOrch.Notify = hub.NotifyRoomUpdated
	hub.OnRoomReclaimed(func(roomID string) {
		remuxOrch.CancelRoom(roomID)
		torrents.CancelRoom(roomID)
		swarms.forget(roomID)
	})
	hub.OnPosition(remuxOrch.Follow)
	hub.OnThinLink(func(roomID string) error {
		thinCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		added, err := store.EnableRendition(thinCtx, roomID, remux.Rendition480p)
		if err != nil {
			slog.Error("enable 480p rendition failed", "room_id", roomID, "error", err)
			return err
		}
		if added {
			slog.Info("480p rendition on for the next runs", "room_id", roomID)
			hub.NotifyRoomUpdated(roomID)
		}
		return nil
	})
	workerHub.OnHeartbeat(func(workerID string, hb worker.Heartbeat) {
		torrents.Charge(workerID, hb)
		torrents.ObserveLives(workerID, hb)
		remuxOrch.ObserveHeartbeat(workerID, hb)
	})
	sourceHooks := httpapi.SourceHooks{
		NotifyStatus:      hub.NotifyStatus,
		NotifyRoomUpdated: hub.NotifyRoomUpdated,
		ResetPlayback:     hub.ResetPlayback,
		CancelMedia: func(roomID string) {
			remuxOrch.CancelRoom(roomID)
			torrents.CancelRoomMedia(roomID)
			swarms.forget(roomID)
		},
		CancelLive: torrents.CancelRoomLive,
		RemoveMedia: func(roomID string, generation int) {
			go func() {
				removeCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
				defer cancel()
				if err := bucket.RemovePrefix(removeCtx, media.MediaPrefix(roomID, generation)); err != nil {
					slog.Warn("remove replaced media", "room_id", roomID, "generation", generation, "error", err)
				}
			}()
		},
	}
	hub.OnStageClose(func(roomID, kind string) {
		closeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if err := httpapi.CloseStage(closeCtx, store, cfg, sourceHooks, roomID, kind); err != nil {
			slog.Error("close stage failed", "room_id", roomID, "kind", kind, "error", err)
		}
	})
	go torrents.StartSweeper(ctx, time.Minute, time.Duration(cfg.UploadIdleMinutes)*time.Minute)
	sessions := httpapi.NewSessions(rdb, time.Duration(cfg.SessionTTLDays)*24*time.Hour, cfg.SessionsPerIPPerHour, cfg.BehindCloudflare)

	relays := moqrelay.FromConfig(cfg, store)
	go relays.RunSweeper(ctx, 5*time.Minute)
	hub.OnKick(func(roomID string) {
		moveCtx, cancel := context.WithTimeout(ctx, time.Hour)
		defer cancel()
		relays.MoveAfterKick(moveCtx, roomID, func() {
			// The room hears first, so screens and cameras leave the old relay
			// without waiting on the worker that takes the live over.
			hub.NotifyRoomUpdated(roomID)
			httpapi.MoveFleetLive(moveCtx, store, relays, torrents, roomID)
			hub.NotifyRoomUpdated(roomID)
		})
	})

	r := httpapi.NewServer(cfg, store, hub,
		httpapi.WithRelays(relays),
		httpapi.WithSubtitlePublisher(publisher),
		httpapi.WithClientMedia(bucket, httpapi.ClientMediaHooks{
			NotifyStatus:       hub.NotifyStatus,
			NotifyRoomUpdated:  hub.NotifyRoomUpdated,
			NotifyRoomMedia:    hub.NotifyRoomMedia,
			NotifyRoomProgress: hub.NotifyRoomProgress,
		}),
		httpapi.WithSourceHooks(sourceHooks),
		httpapi.WithTorrents(httpapi.TorrentAccess{Sessions: sessions, Quota: quota, Service: torrents,
			Remux: remuxOrch, Authorizer: hub.AuthorizeMember}, workerHub.HandleLink),
		httpapi.WithExtensions(httpapi.ExtensionAccess{Registry: extension.NewRegistry(pool), GitHub: extension.NewGitHub(cfg.GitHubAPIBase, cfg.GitHubRawBase, cfg.GitHubToken),
			Accounts: accounts, Quota: quota}),
		httpapi.WithDiscord(httpapi.DiscordApp(cfg, store, rdb, hub, accounts)),
		httpapi.WithAccounts(accounts),
		httpapi.WithSocial(social),
		httpapi.WithTV(tvAccess),
		httpapi.WithUsage(counter),
	)

	// No read or write deadline for whole requests: sockets and uploads run
	// for hours. Only a client that never finishes its headers is cut off.
	server := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Port),
		Handler:           r,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}
	if err := server.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}

// mediaPrefixKey must survive restarts, or a room's media would move out from
// under it: MEDIA_KEY when set, otherwise derived from the bucket's secret.
func mediaPrefixKey(cfg config.Config) []byte {
	if key := os.Getenv("MEDIA_KEY"); key != "" {
		return []byte(key)
	}
	if cfg.R2SecretAccessKey == "" {
		return nil
	}
	mac := hmac.New(sha256.New, []byte(cfg.R2SecretAccessKey))
	mac.Write([]byte("juntos media prefix"))
	return mac.Sum(nil)
}
