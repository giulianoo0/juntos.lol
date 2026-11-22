package config

import (
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const mediaLifecycleHours = 5

type Config struct {
	Port     int
	DataDir  string
	WebDir   string
	RedisURL string
	// DatabaseURL is the Postgres that keeps accounts and enrolled workers.
	DatabaseURL       string
	MaxUploadMB       int64
	RoomTTLHours      int
	MaxParticipants   int
	RoomIdleSeconds   int
	UploadIdleMinutes int
	MoqRelayURL       string
	MoqPublishToken   string
	MoqSubscribeToken string
	// MoqBridgeURL is where WebKit viewers reach the relay's broadcasts over
	// WebSocket (ss-moq-bridge); relative to the site, or absolute. Empty
	// leaves them without screens.
	MoqBridgeURL string
	// MoqBridgeSecret signs the tickets the bridge asks of every viewer.
	MoqBridgeSecret string
	// MoqAPIToken and MoqAccountID give every room a relay of its own on
	// Cloudflare. Without them every room shares the relay of the fixed
	// tokens, which only a single-tenant setup (local tests) can afford.
	MoqAPIToken  string
	MoqAccountID string
	// MoqRelayOwner names this deployment in its relays' names. Each server
	// sweeps only the relays with its own name, so two servers on one account
	// (production and a laptop) never delete each other's rooms' relays.
	MoqRelayOwner string
	// MoqMaxRelays caps the relays this deployment keeps alive at once, under
	// the account's quota; a room past it waits for one to free up.
	MoqMaxRelays int
	// ClientMediaMaxObjects caps the distinct objects a room's producers may
	// have signed over its whole life: every one is a class A write.
	ClientMediaMaxObjects int64
	R2AccountID           string
	R2Bucket              string
	R2AccessKeyID         string
	R2SecretAccessKey     string
	R2Endpoint            string
	R2Insecure            bool
	MediaPublicURL        string

	SessionTTLDays         int
	SessionsPerIPPerHour   int
	TorrentDispatchPerHour int
	TorrentConcurrentJobs  int
	// Per client address (an IPv4, or an IPv6 /64), across its sessions:
	// TORRENT_IP_DISPATCH_PER_HOUR and TORRENT_IP_CONCURRENT_JOBS.
	TorrentIPDispatchPerHour int
	TorrentIPConcurrentJobs  int
	TorrentBytesPerDayGB     int64
	TorrentBlocklistFile     string

	WorkerEnrollmentSecret string
	WorkerSigningKeyFile   string
	WorkerTicketMinutes    int
	PublicOrigin           string
	BehindCloudflare       bool
	WorkerRelayBase        string
	// WorkerAllowPrivateBase lets a worker name an http or private address
	// as its public base: local stacks and tests. WORKER_ALLOW_PRIVATE_BASE,
	// on by default only when PUBLIC_ORIGIN is plain http.
	WorkerAllowPrivateBase bool
	// WorkerBaseAllowCIDRs are non-public ranges a worker base may still
	// resolve into (a tailnet the server reaches). WORKER_BASE_ALLOW_CIDRS.
	WorkerBaseAllowCIDRs []netip.Prefix
	// WorkerSharedSecretEnroll keeps WORKER_ENROLLMENT_SECRET good for new
	// enrollments beside the one-shot tokens. WORKER_SHARED_SECRET_ENROLL,
	// on unless "false" or "0".
	WorkerSharedSecretEnroll bool

	RemoteRemuxAPIBase string
	// YoutubeFleetEnabled lets a browser start a YouTube link on the fleet;
	// off, YouTube starts only from the desktop app. YOUTUBE_FLEET_ENABLED,
	// on unless "false" or "0".
	YoutubeFleetEnabled bool

	// RoomsPerIPPerHour caps room creation per client address; 0 turns it off.
	RoomsPerIPPerHour int

	// The Discord app behind /juntos new. Without an app id and public key
	// the interactions endpoint is not mounted; without a bot token the room
	// card can only be posted while the interaction's own token lasts.
	DiscordAppID     string
	DiscordPublicKey ed25519.PublicKey
	DiscordBotToken  string
	DiscordAPIBase   string

	// Sign-in with Discord. The client id falls back to the app's; without a
	// secret and a public origin to come back to, the login routes are off.
	DiscordClientID     string
	DiscordClientSecret string
	// Who signs in with Discord joins this server with this role, through
	// the bot; without a guild nobody is added anywhere.
	DiscordGuildID      string
	DiscordMemberRoleID string

	// Where extensions are served, one subdomain each: <sub>.ExtensionBase
	// over ExtensionScheme. EXTENSION_BASE and EXTENSION_SCHEME.
	ExtensionBase   string
	ExtensionScheme string
	// ExtensionPublishers are the accounts that may register an extension
	// id: EXTENSION_PUBLISHERS, comma separated, account 1 by default.
	ExtensionPublishers []int64
	// ExtensionDefaults are the ids every device installs on its own and keeps
	// up to date without asking: EXTENSION_DEFAULTS, comma separated.
	ExtensionDefaults []string
	// The key media tickets are signed with, shared with the extension host
	// Worker: EXTENSION_MEDIA_KEY. Without it the media proxy lets nothing through.
	ExtensionMediaKey string
	// Where extensions are read from on GitHub: GITHUB_API_BASE and
	// GITHUB_RAW_BASE, GitHub itself by default and a local server in dev.
	GitHubAPIBase string
	// GITHUB_TOKEN, optional: lifts the API's limit of 60 calls an hour.
	GitHubToken   string
	GitHubRawBase string

	// Turnstile in front of opening and entering rooms; without a secret
	// nobody is asked. Hostnames are where the widget may have been solved.
	TurnstileSiteKey   string
	TurnstileSecret    string
	TurnstileHostnames []string
}

// DiscordLoginEnabled reports whether accounts can be signed into through Discord.
// CanPublishExtensions says whether the account may register extension ids.
func (c Config) CanPublishExtensions(accountID int64) bool {
	return accountID != 0 && slices.Contains(c.ExtensionPublishers, accountID)
}

func (c Config) DiscordLoginEnabled() bool {
	return c.DiscordClientID != "" && c.DiscordClientSecret != "" && c.PublicOrigin != ""
}

// DiscordRedirectURI is where Discord sends the browser back after sign-in;
// it must be registered as is in the app's OAuth2 settings.
func (c Config) DiscordRedirectURI() string {
	return c.PublicOrigin + "/api/auth/discord/callback"
}

// DiscordEnabled reports whether the interactions endpoint can verify Discord's calls.
func (c Config) DiscordEnabled() bool {
	return c.DiscordAppID != "" && len(c.DiscordPublicKey) == ed25519.PublicKeySize
}

// extensionID is the registry's id rule (internal/extension).
var extensionID = regexp.MustCompile(`^[a-z][a-z0-9-]{2,31}$`)

func Load() (Config, error) {
	cfg := Config{
		Port:              8080,
		DataDir:           "/data",
		WebDir:            "web/dist",
		RedisURL:          "redis://localhost:6379",
		DatabaseURL:       "postgres://localhost:5432/juntos?sslmode=disable",
		MaxUploadMB:       51200,
		RoomTTLHours:      5,
		MaxParticipants:   20,
		RoomIdleSeconds:   60,
		UploadIdleMinutes: 10,

		SessionTTLDays:           7,
		SessionsPerIPPerHour:     20,
		TorrentDispatchPerHour:   10,
		TorrentConcurrentJobs:    2,
		TorrentIPDispatchPerHour: 30,
		TorrentIPConcurrentJobs:  6,
		TorrentBytesPerDayGB:     60,
		RoomsPerIPPerHour:        30,
		MoqMaxRelays:             200,
		ClientMediaMaxObjects:    300_000,
		DiscordAPIBase:           "https://discord.com/api/v10",
		ExtensionBase:            "santamagia.com",
		ExtensionScheme:          "https",
		GitHubAPIBase:            "https://api.github.com",
		GitHubRawBase:            "https://raw.githubusercontent.com",
	}

	var err error
	if cfg.Port, err = envInt("PORT", cfg.Port); err != nil {
		return Config{}, err
	}
	if v := os.Getenv("DATA_DIR"); v != "" {
		cfg.DataDir = v
	}
	if v := os.Getenv("WEB_DIR"); v != "" {
		cfg.WebDir = v
	}
	if v := os.Getenv("REDIS_URL"); v != "" {
		cfg.RedisURL = v
	}
	if v := os.Getenv("DATABASE_URL"); v != "" {
		cfg.DatabaseURL = v
	}
	if cfg.MaxUploadMB, err = envInt64("MAX_UPLOAD_MB", cfg.MaxUploadMB); err != nil {
		return Config{}, err
	}
	if cfg.ClientMediaMaxObjects, err = envInt64("CLIENT_MEDIA_MAX_OBJECTS", cfg.ClientMediaMaxObjects); err != nil {
		return Config{}, err
	}
	if cfg.MoqMaxRelays, err = envInt("MOQ_MAX_RELAYS", cfg.MoqMaxRelays); err != nil {
		return Config{}, err
	}
	if cfg.UploadIdleMinutes, err = envInt("UPLOAD_IDLE_MINUTES", cfg.UploadIdleMinutes); err != nil {
		return Config{}, err
	}
	if cfg.RoomTTLHours, err = envInt("ROOM_TTL_HOURS", cfg.RoomTTLHours); err != nil {
		return Config{}, err
	}
	if cfg.MaxParticipants, err = envInt("MAX_PARTICIPANTS", cfg.MaxParticipants); err != nil {
		return Config{}, err
	}
	if cfg.RoomIdleSeconds, err = envInt("ROOM_IDLE_SECONDS", cfg.RoomIdleSeconds); err != nil {
		return Config{}, err
	}
	cfg.MoqRelayURL = strings.TrimSuffix(strings.TrimSpace(os.Getenv("MOQ_RELAY_URL")), "/")
	cfg.MoqPublishToken = strings.TrimSpace(os.Getenv("MOQ_PUBLISH_TOKEN"))
	cfg.MoqSubscribeToken = strings.TrimSpace(os.Getenv("MOQ_SUBSCRIBE_TOKEN"))
	cfg.MoqBridgeURL = strings.TrimSuffix(strings.TrimSpace(os.Getenv("MOQ_BRIDGE_URL")), "/")
	cfg.MoqBridgeSecret = strings.TrimSpace(os.Getenv("MOQ_BRIDGE_SECRET"))
	cfg.MoqAPIToken = strings.TrimSpace(os.Getenv("MOQ_API_TOKEN"))
	cfg.MoqAccountID = strings.TrimSpace(os.Getenv("MOQ_ACCOUNT_ID"))
	cfg.MoqRelayOwner = strings.TrimSpace(os.Getenv("MOQ_RELAY_OWNER"))
	if err := cfg.validateScreenshare(); err != nil {
		return Config{}, err
	}

	cfg.R2Endpoint = os.Getenv("R2_ENDPOINT")
	cfg.R2Insecure = os.Getenv("R2_INSECURE") == "1"
	cfg.R2AccountID = os.Getenv("R2_ACCOUNT_ID")
	cfg.R2Bucket = os.Getenv("R2_BUCKET")
	cfg.R2AccessKeyID = os.Getenv("R2_ACCESS_KEY_ID")
	cfg.R2SecretAccessKey = os.Getenv("R2_SECRET_ACCESS_KEY")
	cfg.MediaPublicURL = strings.TrimSuffix(os.Getenv("MEDIA_PUBLIC_URL"), "/")
	if err := cfg.validateMedia(); err != nil {
		return Config{}, err
	}

	if cfg.SessionTTLDays, err = envInt("SESSION_TTL_DAYS", cfg.SessionTTLDays); err != nil {
		return Config{}, err
	}
	if cfg.SessionsPerIPPerHour, err = envInt("SESSIONS_PER_IP_PER_HOUR", cfg.SessionsPerIPPerHour); err != nil {
		return Config{}, err
	}
	if cfg.TorrentDispatchPerHour, err = envInt("TORRENT_DISPATCH_PER_HOUR", cfg.TorrentDispatchPerHour); err != nil {
		return Config{}, err
	}
	if cfg.TorrentConcurrentJobs, err = envInt("TORRENT_CONCURRENT_JOBS", cfg.TorrentConcurrentJobs); err != nil {
		return Config{}, err
	}
	if cfg.TorrentIPDispatchPerHour, err = envInt("TORRENT_IP_DISPATCH_PER_HOUR", cfg.TorrentIPDispatchPerHour); err != nil {
		return Config{}, err
	}
	if cfg.TorrentIPConcurrentJobs, err = envInt("TORRENT_IP_CONCURRENT_JOBS", cfg.TorrentIPConcurrentJobs); err != nil {
		return Config{}, err
	}
	if cfg.TorrentBytesPerDayGB, err = envInt64("TORRENT_BYTES_PER_DAY_GB", cfg.TorrentBytesPerDayGB); err != nil {
		return Config{}, err
	}
	cfg.TorrentBlocklistFile = os.Getenv("TORRENT_BLOCKLIST_FILE")
	cfg.WorkerEnrollmentSecret = os.Getenv("WORKER_ENROLLMENT_SECRET")
	cfg.WorkerSigningKeyFile = os.Getenv("WORKER_SIGNING_KEY_FILE")
	if cfg.WorkerTicketMinutes, err = envInt("WORKER_TICKET_MINUTES", 15); err != nil {
		return Config{}, err
	}
	cfg.PublicOrigin = strings.TrimSuffix(os.Getenv("PUBLIC_ORIGIN"), "/")
	cfg.BehindCloudflare = os.Getenv("TRUSTED_EDGE") == "cloudflare"
	cfg.WorkerRelayBase = strings.TrimSuffix(os.Getenv("WORKER_RELAY_BASE"), "/")
	switch os.Getenv("WORKER_ALLOW_PRIVATE_BASE") {
	case "1", "true":
		cfg.WorkerAllowPrivateBase = true
	case "":
		cfg.WorkerAllowPrivateBase = strings.HasPrefix(cfg.PublicOrigin, "http://")
	}
	for _, field := range strings.Split(os.Getenv("WORKER_BASE_ALLOW_CIDRS"), ",") {
		if field = strings.TrimSpace(field); field == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(field)
		if err != nil {
			return Config{}, fmt.Errorf("WORKER_BASE_ALLOW_CIDRS: %w", err)
		}
		cfg.WorkerBaseAllowCIDRs = append(cfg.WorkerBaseAllowCIDRs, prefix.Masked())
	}
	switch os.Getenv("WORKER_SHARED_SECRET_ENROLL") {
	case "false", "0":
	default:
		cfg.WorkerSharedSecretEnroll = true
	}
	cfg.RemoteRemuxAPIBase = strings.TrimSuffix(os.Getenv("REMOTE_REMUX_API_BASE"), "/")
	switch os.Getenv("YOUTUBE_FLEET_ENABLED") {
	case "false", "0":
	default:
		cfg.YoutubeFleetEnabled = true
	}
	if cfg.RemoteRemuxAPIBase == "" {
		cfg.RemoteRemuxAPIBase = cfg.PublicOrigin
	}
	if cfg.RoomsPerIPPerHour, err = envInt("ROOMS_PER_IP_PER_HOUR", cfg.RoomsPerIPPerHour); err != nil {
		return Config{}, err
	}
	if v := strings.TrimSpace(os.Getenv("EXTENSION_BASE")); v != "" {
		cfg.ExtensionBase = v
	}
	if v := strings.TrimSpace(os.Getenv("EXTENSION_SCHEME")); v != "" {
		cfg.ExtensionScheme = v
	}
	if cfg.ExtensionScheme != "https" && cfg.ExtensionScheme != "http" {
		return Config{}, fmt.Errorf("EXTENSION_SCHEME must be https or http")
	}
	if v := strings.TrimSpace(os.Getenv("GITHUB_API_BASE")); v != "" {
		cfg.GitHubAPIBase = strings.TrimSuffix(v, "/")
	}
	cfg.GitHubToken = strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))
	if v := strings.TrimSpace(os.Getenv("GITHUB_RAW_BASE")); v != "" {
		cfg.GitHubRawBase = strings.TrimSuffix(v, "/")
	}
	publishers := "1"
	if v, ok := os.LookupEnv("EXTENSION_PUBLISHERS"); ok {
		publishers = v
	}
	for _, field := range strings.Split(publishers, ",") {
		if field = strings.TrimSpace(field); field == "" {
			continue
		}
		id, err := strconv.ParseInt(field, 10, 64)
		if err != nil || id <= 0 {
			return Config{}, fmt.Errorf("EXTENSION_PUBLISHERS must be account ids separated by commas")
		}
		cfg.ExtensionPublishers = append(cfg.ExtensionPublishers, id)
	}
	for _, field := range strings.Split(os.Getenv("EXTENSION_DEFAULTS"), ",") {
		if field = strings.TrimSpace(field); field == "" {
			continue
		}
		if !extensionID.MatchString(field) {
			return Config{}, fmt.Errorf("EXTENSION_DEFAULTS must be extension ids separated by commas")
		}
		cfg.ExtensionDefaults = append(cfg.ExtensionDefaults, field)
	}
	cfg.ExtensionMediaKey = strings.TrimSpace(os.Getenv("EXTENSION_MEDIA_KEY"))
	cfg.TurnstileSiteKey = strings.TrimSpace(os.Getenv("TURNSTILE_SITE_KEY"))
	cfg.TurnstileSecret = strings.TrimSpace(os.Getenv("TURNSTILE_SECRET"))
	for _, host := range strings.Split(os.Getenv("TURNSTILE_HOSTNAMES"), ",") {
		if host = strings.TrimSpace(host); host != "" {
			cfg.TurnstileHostnames = append(cfg.TurnstileHostnames, host)
		}
	}
	if cfg.TurnstileSecret != "" && (cfg.TurnstileSiteKey == "" || len(cfg.TurnstileHostnames) == 0) {
		return Config{}, fmt.Errorf("TURNSTILE_SITE_KEY and TURNSTILE_HOSTNAMES are required with TURNSTILE_SECRET")
	}
	cfg.DiscordAppID = strings.TrimSpace(os.Getenv("DISCORD_APP_ID"))
	cfg.DiscordBotToken = strings.TrimSpace(os.Getenv("DISCORD_BOT_TOKEN"))
	cfg.DiscordClientID = strings.TrimSpace(os.Getenv("DISCORD_CLIENT_ID"))
	if cfg.DiscordClientID == "" {
		cfg.DiscordClientID = cfg.DiscordAppID
	}
	cfg.DiscordClientSecret = strings.TrimSpace(os.Getenv("DISCORD_CLIENT_SECRET"))
	cfg.DiscordGuildID = strings.TrimSpace(os.Getenv("DISCORD_GUILD_ID"))
	cfg.DiscordMemberRoleID = strings.TrimSpace(os.Getenv("DISCORD_MEMBER_ROLE_ID"))
	if v := strings.TrimSuffix(strings.TrimSpace(os.Getenv("DISCORD_API_BASE")), "/"); v != "" {
		cfg.DiscordAPIBase = v
	}
	if v := strings.TrimSpace(os.Getenv("DISCORD_PUBLIC_KEY")); v != "" {
		key, err := hex.DecodeString(v)
		if err != nil || len(key) != ed25519.PublicKeySize {
			return Config{}, fmt.Errorf("config: DISCORD_PUBLIC_KEY must be the app's 32-byte hex public key")
		}
		cfg.DiscordPublicKey = key
	}

	return cfg, nil
}

// ScreenshareEnabled reports whether screen sharing has a relay to run on.
// Rooms of every other kind work without one.
func (c Config) ScreenshareEnabled() bool {
	return c.MoqRelayURL != "" && (c.MoqRelaysPerRoom() || c.MoqPublishToken != "" && c.MoqSubscribeToken != "")
}

// MoqRelaysPerRoom reports whether each room gets a relay of its own.
func (c Config) MoqRelaysPerRoom() bool {
	return c.MoqAPIToken != "" && c.MoqAccountID != ""
}

// validateScreenshare accepts no relay at all or a complete one: a partial
// setting would hand out a URL nobody can connect to.
func (c Config) validateScreenshare() error {
	if c.MoqRelayURL == "" && c.MoqPublishToken == "" && c.MoqSubscribeToken == "" && c.MoqAPIToken == "" {
		return nil
	}
	if (c.MoqAPIToken == "") != (c.MoqAccountID == "") {
		return fmt.Errorf("config: relays per room need MOQ_API_TOKEN and MOQ_ACCOUNT_ID together")
	}
	if c.MoqRelaysPerRoom() && !validRelayOwner(c.MoqRelayOwner) {
		return fmt.Errorf("config: relays per room need MOQ_RELAY_OWNER, this deployment's name (letters, digits, dots and dashes)")
	}
	if !c.ScreenshareEnabled() {
		return fmt.Errorf("config: screen sharing needs MOQ_RELAY_URL with MOQ_API_TOKEN and MOQ_ACCOUNT_ID, or with MOQ_PUBLISH_TOKEN and MOQ_SUBSCRIBE_TOKEN")
	}
	if c.MoqBridgeURL != "" && len(c.MoqBridgeSecret) < 32 {
		return fmt.Errorf("config: MOQ_BRIDGE_URL needs MOQ_BRIDGE_SECRET of at least 32 characters")
	}
	u, err := url.Parse(c.MoqRelayURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("config: MOQ_RELAY_URL must be an https url")
	}
	return nil
}

// validateMedia fails the boot on incomplete object storage settings: media
// has no disk fallback, so a missing variable is a room that breaks on the
// first upload.
func (c Config) validateMedia() error {
	missing := []string{}
	for name, value := range map[string]string{
		"R2_ACCOUNT_ID":        c.R2AccountID,
		"R2_BUCKET":            c.R2Bucket,
		"R2_ACCESS_KEY_ID":     c.R2AccessKeyID,
		"R2_SECRET_ACCESS_KEY": c.R2SecretAccessKey,
		"MEDIA_PUBLIC_URL":     c.MediaPublicURL,
	} {
		if value == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return fmt.Errorf("config: media storage needs %s", strings.Join(missing, ", "))
	}
	if c.RoomTTLHours > mediaLifecycleHours {
		return fmt.Errorf("config: ROOM_TTL_HOURS=%d outlives the %dh media lifecycle",
			c.RoomTTLHours, mediaLifecycleHours)
	}
	return nil
}

func envInt(key string, fallback int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("config: invalid %s=%q: %w", key, v, err)
	}
	return n, nil
}

func envInt64(key string, fallback int64) (int64, error) {
	v := os.Getenv(key)
	if v == "" {
		return fallback, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("config: invalid %s=%q: %w", key, v, err)
	}
	return n, nil
}

func validRelayOwner(owner string) bool {
	if owner == "" || len(owner) > 40 {
		return false
	}
	for _, r := range owner {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-') {
			return false
		}
	}
	return true
}
