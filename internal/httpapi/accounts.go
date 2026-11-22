package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/giulianoo0/ss/internal/account"
	"github.com/giulianoo0/ss/internal/config"
	"github.com/giulianoo0/ss/internal/discord"
	"github.com/giulianoo0/ss/internal/room"
	syncapi "github.com/giulianoo0/ss/internal/sync"
	"github.com/giulianoo0/ss/internal/tv"
)

const (
	accountCookie    = "ss_account"
	oauthStateCookie = "ss_oauth"
	oauthStateTTL    = 10 * time.Minute
	maxNextBytes     = 512
	maxAccountBody   = 4 << 10
	historyPageSize  = 50

	// loginCallbacksPerHour caps sign-in attempts per client address, and
	// friendRequestsPerHour the asks one account may send.
	loginCallbacksPerHour = 30
	friendRequestsPerHour = 30
	// profileReadsPerHour caps profile and history reads per client address,
	// so the sequential numbers can't be walked in one go.
	profileReadsPerHour = 600
	// invitesPerHour caps the DMs one account sends through the bot, and
	// invitesPerFriendPerHour the ones it sends to the same friend.
	invitesPerHour          = 10
	invitesPerFriendPerHour = 3
	// askDMsPerPairPerHour caps the friend request DMs between two accounts,
	// so asking, withdrawing and asking again doesn't ring on and on.
	askDMsPerPairPerHour = 2
	// guildChecksPerHour caps how often one account has the bot ask Discord
	// whether it is in the server, while Discord keeps failing to answer.
	guildChecksPerHour = 3
)

// PresenceSource says which room each account is in right now.
type PresenceSource interface {
	Presence(accountIDs []int64) map[int64]string
}

// WithAccounts mounts sign-in with Discord, the account, friends and history.
func WithAccounts(accounts *account.Store) ServerOption {
	return func(o *serverOptions) { o.accounts = accounts }
}

type accountRoutes struct {
	cfg      config.Config
	accounts *account.Store
	rooms    *room.Store
	presence PresenceSource
	login    *discord.OAuth
	// bot sends invites as DMs; nil without a bot token.
	bot       *discord.API
	roomCards discord.CardSource
	callbacks *windowLimiter
	asks      *windowLimiter
	reads     *windowLimiter
	invites   *windowLimiter
	// invitesTo is keyed by inviter and friend.
	invitesTo *windowLimiter
	// askDMs is keyed by asker and asked.
	askDMs *windowLimiter
	// guildChecks is keyed by account.
	guildChecks *windowLimiter
	// handoffs carry a sign-in from the browser over to the phone app.
	handoffs    *appHandoffs
	appStarts   *windowLimiter
	appConfirms *windowLimiter
	appPolls    *windowLimiter
	// social pushes changes to open pages and knows who is online; may be nil.
	social *Social
}

// RegisterAccountRoutes mounts the account API. Without a Discord secret the
// two login routes answer 503 and nobody can sign in; the rest still answers.
func RegisterAccountRoutes(rg *gin.RouterGroup, cfg config.Config, accounts *account.Store, rooms *room.Store, presence PresenceSource) *accountRoutes {
	routes := &accountRoutes{
		cfg: cfg, accounts: accounts, rooms: rooms, presence: presence,
		callbacks: newWindowLimiter(loginCallbacksPerHour, time.Hour),
		asks:      newWindowLimiter(friendRequestsPerHour, time.Hour),
		reads:     newWindowLimiter(profileReadsPerHour, time.Hour),
		invites:   newWindowLimiter(invitesPerHour, time.Hour),
		invitesTo: newWindowLimiter(invitesPerFriendPerHour, time.Hour),
		askDMs:    newWindowLimiter(askDMsPerPairPerHour, time.Hour),
		roomCards: NewDiscordRooms(rooms, cfg),

		guildChecks: newWindowLimiter(guildChecksPerHour, time.Hour),
		handoffs:    newAppHandoffs(),
		appStarts:   newWindowLimiter(appStartsPerIP, appLimitWindow),
		appConfirms: newWindowLimiter(appConfirmsPerIP, appLimitWindow),
		appPolls:    newWindowLimiter(appPollsPerIP, appLimitWindow),
	}
	if cfg.DiscordBotToken != "" && cfg.PublicOrigin != "" {
		routes.bot = &discord.API{Base: cfg.DiscordAPIBase, BotToken: cfg.DiscordBotToken, Client: &http.Client{Timeout: 10 * time.Second}}
	}
	if cfg.DiscordLoginEnabled() {
		routes.login = &discord.OAuth{
			Base: cfg.DiscordAPIBase, ClientID: cfg.DiscordClientID, ClientSecret: cfg.DiscordClientSecret,
			RedirectURI: cfg.DiscordRedirectURI(), Client: &http.Client{Timeout: 10 * time.Second},
			JoinGuild: cfg.DiscordGuildID != "" && routes.bot != nil,
		}
	}
	rg.GET("/auth/discord", routes.startLogin)
	rg.GET("/auth/discord/callback", routes.finishLogin)
	rg.GET("/auth/app", routes.startAppLogin)
	rg.GET("/auth/app/done", routes.appLoginDone)
	rg.Use(sameOrigin(cfg))
	rg.POST("/auth/app/redeem", routes.redeemAppLogin)
	rg.POST("/auth/logout", routes.logout)
	rg.GET("/me", routes.me)
	rg.PATCH("/me", routes.patchMe)
	rg.POST("/me/discord-guild", routes.askGuild)
	rg.GET("/friends", routes.friends)
	rg.DELETE("/friends/:id", routes.removeFriend)
	rg.POST("/friends/:id/invite", routes.inviteFriend)
	rg.GET("/friends/requests", routes.friendRequests)
	rg.POST("/friends/requests", routes.requestFriend)
	rg.POST("/friends/requests/:id/accept", routes.acceptFriend)
	rg.DELETE("/friends/requests/:id", routes.removeFriend)
	rg.GET("/notifications", routes.notifications)
	rg.DELETE("/invites/:id", routes.dismissInvite)
	rg.GET("/users/:id", routes.profile)
	rg.GET("/users/:id/history", routes.history)
	rg.POST("/auth/app/poll", routes.pollAppLogin)
	rg.POST("/auth/app/confirm", routes.confirmAppLogin)
	return routes
}

func (a *accountRoutes) notify(accountID int64) {
	if a.social != nil {
		a.social.Notify(accountID)
	}
}

func (a *accountRoutes) friendsChanged(ids ...int64) {
	if a.social != nil {
		for _, id := range ids {
			a.social.FriendsChanged(id)
		}
	}
}

// HubAccounts is what the hub signs sockets in with and keeps watches
// through. devices may be nil, and then no TV signs in.
func HubAccounts(accounts *account.Store, devices *tv.Devices) syncapi.Accounts {
	return hubAccounts{accounts: accounts, devices: devices}
}

type hubAccounts struct {
	accounts *account.Store
	devices  *tv.Devices
}

func (h hubAccounts) Identify(r *http.Request) (syncapi.Identity, bool) {
	if token := r.URL.Query().Get("tv"); token != "" {
		return h.identifyTV(r, token)
	}
	cookie, err := r.Cookie(accountCookie)
	if err != nil {
		return syncapi.Identity{}, false
	}
	id, err := h.accounts.SessionAccount(r.Context(), cookie.Value)
	if err != nil || id == 0 {
		return syncapi.Identity{}, false
	}
	signed, err := h.accounts.Get(r.Context(), id)
	if err != nil {
		return syncapi.Identity{}, false
	}
	return syncapi.Identity{AccountID: signed.ID, Nickname: signed.Nickname, Avatar: signed.Avatar, Unlisted: signed.Visibility == account.VisibilityPrivate}, true
}

// identifyTV signs a TV in as the account that linked it. A socket that
// names a token is a TV or nobody, never the cookie's account.
func (h hubAccounts) identifyTV(r *http.Request, token string) (syncapi.Identity, bool) {
	if h.devices == nil {
		return syncapi.Identity{}, false
	}
	device, err := h.devices.ByToken(r.Context(), token)
	if err != nil {
		return syncapi.Identity{}, false
	}
	owner, err := h.accounts.Get(r.Context(), device.AccountID)
	if err != nil {
		return syncapi.Identity{}, false
	}
	return syncapi.Identity{AccountID: owner.ID, Nickname: owner.Nickname, Avatar: owner.Avatar,
		Unlisted: owner.Visibility == account.VisibilityPrivate, TV: true}, true
}

func (h hubAccounts) RecordWatch(ctx context.Context, accountID int64, watch account.Watch) error {
	return h.accounts.RecordWatch(ctx, accountID, watch)
}

func (a *accountRoutes) secureCookie(r *http.Request) bool {
	return strings.HasPrefix(a.cfg.PublicOrigin, "https://") || secureRequest(r)
}

func (a *accountRoutes) startLogin(c *gin.Context) {
	if a.login == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "accounts_disabled"})
		return
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	state := base64.RawURLEncoding.EncodeToString(raw)
	next := base64.RawURLEncoding.EncodeToString([]byte(safeNext(c.Query("next"))))
	http.SetCookie(c.Writer, &http.Cookie{
		Name: oauthStateCookie, Value: state + "." + next, Path: "/api/auth/",
		MaxAge: int(oauthStateTTL / time.Second), HttpOnly: true, Secure: a.secureCookie(c.Request),
		SameSite: http.SameSiteLaxMode,
	})
	c.Redirect(http.StatusFound, a.login.AuthorizeURL(state))
}

func (a *accountRoutes) finishLogin(c *gin.Context) {
	if a.login == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "accounts_disabled"})
		return
	}
	if !a.callbacks.allow(requestIP(c.Request, a.cfg.BehindCloudflare)) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too_many_logins"})
		return
	}
	http.SetCookie(c.Writer, &http.Cookie{Name: oauthStateCookie, Value: "", Path: "/api/auth/", MaxAge: -1,
		HttpOnly: true, Secure: a.secureCookie(c.Request), SameSite: http.SameSiteLaxMode})
	stored, _ := c.Cookie(oauthStateCookie)
	want, encodedNext, _ := strings.Cut(stored, ".")
	got := c.Query("state")
	if want == "" || len(want) != len(got) || subtle.ConstantTimeCompare([]byte(want), []byte(got)) != 1 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "bad_state"})
		return
	}
	nextBytes, _ := base64.RawURLEncoding.DecodeString(encodedNext)
	next := safeNext(string(nextBytes))
	code := c.Query("code")
	if code == "" {
		// The person said no on Discord's page.
		c.Redirect(http.StatusFound, next)
		return
	}
	ctx := c.Request.Context()
	user, discordToken, err := a.login.User(ctx, code)
	if err != nil {
		slog.WarnContext(ctx, "discord login failed", "error", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "discord_failed"})
		return
	}
	signed, err := a.accounts.SignInDiscord(ctx, account.DiscordUser{ID: user.ID, Username: user.Username, GlobalName: user.GlobalName, Avatar: user.Avatar})
	if err != nil {
		slog.ErrorContext(ctx, "sign in account", "error", err)
		c.Status(http.StatusInternalServerError)
		return
	}
	if a.login.JoinGuild {
		// This sign-in carried guilds.join, so it is the account's ask.
		if _, err := a.accounts.MarkGuildAsked(ctx, signed.ID); err != nil {
			slog.WarnContext(ctx, "mark discord guild asked", "error", err)
		}
		go a.joinGuild(signed.ID, user.ID, discordToken)
	}
	token, err := a.accounts.StartSession(ctx, signed.ID)
	if err != nil {
		slog.ErrorContext(ctx, "start account session", "error", err)
		c.Status(http.StatusInternalServerError)
		return
	}
	http.SetCookie(c.Writer, &http.Cookie{
		Name: accountCookie, Value: token, Path: "/", MaxAge: int((30 * 24 * time.Hour) / time.Second),
		HttpOnly: true, Secure: a.secureCookie(c.Request), SameSite: http.SameSiteLaxMode,
	})
	c.Redirect(http.StatusFound, next)
}

// joinGuild puts the person who just signed in in the juntos server with its
// role. It runs beside the sign-in, which never waits for it nor fails by it.
func (a *accountRoutes) joinGuild(accountID int64, discordID, accessToken string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := a.bot.AddGuildMember(ctx, a.cfg.DiscordGuildID, discordID, accessToken, a.cfg.DiscordMemberRoleID); err != nil {
		slog.WarnContext(ctx, "discord guild join failed", "error", err)
		return
	}
	if err := a.accounts.MarkGuildJoined(ctx, accountID); err != nil {
		slog.WarnContext(ctx, "mark discord guild joined", "error", err)
	}
}

// guildPending is an account that signed in before the server was asked for
// and was never sent to join it.
func (a *accountRoutes) guildPending(me account.Account) bool {
	return a.login != nil && a.login.JoinGuild && !me.GuildAsked
}

// askGuild spends the viewer's one ask to join the server. Someone already
// in it just gets the role from the bot; anyone else is told to go through
// Discord's authorization, whose callback makes the join. The ask is marked
// here, before the page leaves, so saying no or closing the tab never brings
// it back. Nobody else's account can be named: it is always the viewer's.
func (a *accountRoutes) askGuild(c *gin.Context) {
	me, ok := a.viewer(c, true)
	if !ok {
		return
	}
	if !a.guildPending(me) || !a.guildChecks.allow(strconv.FormatInt(me.ID, 10)) {
		c.JSON(http.StatusOK, gin.H{"authorize": false})
		return
	}
	ctx := c.Request.Context()
	member, err := a.bot.IsGuildMember(ctx, a.cfg.DiscordGuildID, me.DiscordID)
	if err != nil {
		slog.WarnContext(ctx, "discord guild member check failed", "error", err)
		c.JSON(http.StatusOK, gin.H{"authorize": false})
		return
	}
	if member {
		if a.cfg.DiscordMemberRoleID != "" {
			if err := a.bot.AddGuildMemberRole(ctx, a.cfg.DiscordGuildID, me.DiscordID, a.cfg.DiscordMemberRoleID); err != nil {
				slog.WarnContext(ctx, "discord guild role failed", "error", err)
				c.JSON(http.StatusOK, gin.H{"authorize": false})
				return
			}
		}
		if err := a.accounts.MarkGuildJoined(ctx, me.ID); err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		c.JSON(http.StatusOK, gin.H{"authorize": false})
		return
	}
	spent, err := a.accounts.MarkGuildAsked(ctx, me.ID)
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	c.JSON(http.StatusOK, gin.H{"authorize": spent})
}

// safeNext keeps a same-site path to come back to, and turns anything that
// could leave the site into "/".
func safeNext(next string) string {
	if next == "" || len(next) > maxNextBytes || !strings.HasPrefix(next, "/") ||
		strings.HasPrefix(next, "//") || strings.ContainsAny(next, "\\\r\n\t") {
		return "/"
	}
	parsed, err := url.Parse(next)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" {
		return "/"
	}
	return next
}

func (a *accountRoutes) logout(c *gin.Context) {
	if cookie, err := c.Cookie(accountCookie); err == nil {
		if err := a.accounts.EndSession(c.Request.Context(), cookie); err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
	}
	http.SetCookie(c.Writer, &http.Cookie{Name: accountCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: a.secureCookie(c.Request), SameSite: http.SameSiteLaxMode})
	c.Status(http.StatusNoContent)
}

// viewer is who the request is signed in as; ok is false for nobody, in
// which case the response has already been written when required is set.
func (a *accountRoutes) viewer(c *gin.Context, required bool) (account.Account, bool) {
	if owner, ok := c.Get(tvViewerKey); ok {
		return owner.(account.Account), true
	}
	cookie, err := c.Cookie(accountCookie)
	if err == nil {
		id, err := a.accounts.SessionAccount(c.Request.Context(), cookie)
		if err != nil {
			c.AbortWithStatus(http.StatusInternalServerError)
			return account.Account{}, false
		}
		if id != 0 {
			signed, err := a.accounts.Get(c.Request.Context(), id)
			if err == nil {
				return signed, true
			}
			if !errors.Is(err, account.ErrNotFound) {
				c.AbortWithStatus(http.StatusInternalServerError)
				return account.Account{}, false
			}
		}
	}
	if required {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "not_signed_in"})
	}
	return account.Account{}, false
}

type accountCard struct {
	ID       int64  `json:"id"`
	Nickname string `json:"nickname"`
	Avatar   string `json:"avatar"`
}

type accountStats struct {
	Sessions int64   `json:"sessions"`
	Hours    float64 `json:"hours"`
	Friends  int64   `json:"friends"`
}

type discordNames struct {
	Username   string `json:"username"`
	GlobalName string `json:"globalName,omitempty"`
}

func discordNamesOf(a account.Account) *discordNames {
	if a.DiscordUsername == "" {
		return nil
	}
	return &discordNames{Username: a.DiscordUsername, GlobalName: a.DiscordGlobalName}
}

func cardOf(a account.Account) accountCard {
	return accountCard{ID: a.ID, Nickname: a.Nickname, Avatar: a.Avatar}
}

func (a *accountRoutes) stats(ctx context.Context, of account.Account) (accountStats, error) {
	friends, err := a.accounts.FriendCount(ctx, of.ID)
	return accountStats{
		Sessions: of.Sessions,
		Hours:    math.Round(float64(of.WatchedSeconds)/360) / 10,
		Friends:  friends,
	}, err
}

func (a *accountRoutes) writeMe(c *gin.Context, me account.Account) {
	stats, err := a.stats(c.Request.Context(), me)
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"id": me.ID, "nickname": me.Nickname, "avatar": me.Avatar, "visibility": me.Visibility,
		"discord": discordNamesOf(me), "discordVisibility": me.DiscordVisibility,
		"createdAt": me.CreatedAt, "stats": stats, "guildPending": a.guildPending(me),
		"canPublishExtensions": a.cfg.CanPublishExtensions(me.ID),
	})
}

func (a *accountRoutes) me(c *gin.Context) {
	me, ok := a.viewer(c, true)
	if !ok {
		return
	}
	a.writeMe(c, me)
}

func (a *accountRoutes) patchMe(c *gin.Context) {
	me, ok := a.viewer(c, true)
	if !ok {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxAccountBody)
	var changes account.Changes
	if err := c.ShouldBindJSON(&changes); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	updated, err := a.accounts.Update(c.Request.Context(), me.ID, changes)
	if errors.Is(err, account.ErrInvalid) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_account"})
		return
	}
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	a.writeMe(c, updated)
}

// lookup fetches each account once, skipping the ones gone. seen carries
// what earlier calls already fetched.
func (a *accountRoutes) lookup(ctx context.Context, ids []int64, seen map[int64]*account.Account) ([]account.Account, error) {
	found := make([]account.Account, 0, len(ids))
	for _, id := range ids {
		cached, known := seen[id]
		if !known {
			got, err := a.accounts.Get(ctx, id)
			if err != nil && !errors.Is(err, account.ErrNotFound) {
				return nil, err
			}
			if err == nil {
				cached = &got
			}
			seen[id] = cached
		}
		if cached != nil {
			found = append(found, *cached)
		}
	}
	return found, nil
}

// cards looks up how each account shows up, skipping the ones gone.
func (a *accountRoutes) cards(ctx context.Context, ids []int64) ([]accountCard, error) {
	found, err := a.lookup(ctx, ids, map[int64]*account.Account{})
	if err != nil {
		return nil, err
	}
	cards := make([]accountCard, 0, len(found))
	for _, each := range found {
		cards = append(cards, cardOf(each))
	}
	return cards, nil
}

// sameOrigin turns away a change sent from a page that isn't the site: the
// SameSite cookie already stops other sites, this also stops a sibling host.
func sameOrigin(cfg config.Config) gin.HandlerFunc {
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			return
		}
		origin := c.GetHeader("Origin")
		if origin != "" && cfg.PublicOrigin != "" && origin != cfg.PublicOrigin {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "bad_origin"})
		}
	}
}

type friendPresence struct {
	// Online: juntos is open on one of the friend's devices, or they are in a room.
	Online bool `json:"online"`
	// Discord is the friend's status on the juntos server, "" when unknown.
	Discord string `json:"discord,omitempty"`
	InRoom  bool   `json:"inRoom"`
	// RoomName is the room's name, shown like RoomID.
	RoomName string `json:"roomName,omitempty"`
	// RoomID is only shown for a room anyone may walk into.
	RoomID string `json:"roomId,omitempty"`
	// WithMe is set when the friend is in the viewer's own room.
	WithMe bool `json:"withMe,omitempty"`
}

type friendCard struct {
	accountCard
	Presence friendPresence `json:"presence"`
}

func (a *accountRoutes) friends(c *gin.Context) {
	me, ok := a.viewer(c, true)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	ids, err := a.accounts.Friends(ctx, me.ID)
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	found, err := a.lookup(ctx, ids, map[int64]*account.Account{})
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	var present map[int64]string
	if a.presence != nil {
		present = a.presence.Presence(append([]int64{me.ID}, ids...))
	}
	myRoom := present[me.ID]
	type openRoom struct {
		open bool
		name string
	}
	openRooms := map[string]openRoom{}
	friends := make([]friendCard, 0, len(found))
	for _, each := range found {
		friend := friendCard{accountCard: cardOf(each)}
		roomID, here := present[each.ID]
		friend.Presence.Online = here
		if a.social != nil {
			friend.Presence.Online = here || a.social.Online(each.ID)
			friend.Presence.Discord = a.social.DiscordStatus(each)
		}
		// A private account shows that it is online, never which room.
		if here && each.Visibility != account.VisibilityPrivate {
			friend.Presence.InRoom = true
			friend.Presence.WithMe = roomID == myRoom
			known, ok := openRooms[roomID]
			if !ok {
				stored, err := a.rooms.Get(ctx, roomID)
				known = openRoom{open: err == nil && joinModeOf(stored) == room.JoinOpen, name: stored.Name}
				openRooms[roomID] = known
			}
			if known.open {
				friend.Presence.RoomID = roomID
				friend.Presence.RoomName = known.name
			}
		}
		friends = append(friends, friend)
	}
	c.JSON(http.StatusOK, gin.H{"friends": friends})
}

func (a *accountRoutes) friendRequests(c *gin.Context) {
	me, ok := a.viewer(c, true)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	incomingIDs, outgoingIDs, err := a.accounts.FriendRequests(ctx, me.ID)
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	incoming, err := a.cards(ctx, incomingIDs)
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	outgoing, err := a.cards(ctx, outgoingIDs)
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	c.JSON(http.StatusOK, gin.H{"incoming": incoming, "outgoing": outgoing})
}

func (a *accountRoutes) requestFriend(c *gin.Context) {
	me, ok := a.viewer(c, true)
	if !ok {
		return
	}
	if !a.asks.allow(strconv.FormatInt(me.ID, 10)) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too_many_requests"})
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxAccountBody)
	var request struct {
		ID int64 `json:"id"`
	}
	if err := c.ShouldBindJSON(&request); err != nil || request.ID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body"})
		return
	}
	state, fresh, err := a.accounts.AskFriend(c.Request.Context(), me.ID, request.ID)
	switch {
	case errors.Is(err, account.ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "user_not_found"})
	case errors.Is(err, account.ErrInvalid):
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_friend"})
	case err != nil:
		c.Status(http.StatusInternalServerError)
	default:
		if fresh {
			a.dmFriendRequest(me, request.ID)
		}
		a.notify(request.ID)
		a.friendsChanged(me.ID, request.ID)
		c.JSON(http.StatusOK, gin.H{"state": state})
	}
}

// dmFriendRequest has the bot tell the asked account on Discord, with the
// buttons to answer there. The ask stands whether the DM lands or not, so
// it goes out on its own.
func (a *accountRoutes) dmFriendRequest(from account.Account, to int64) {
	if a.bot == nil || !a.askDMs.allow(strconv.FormatInt(from.ID, 10)+":"+strconv.FormatInt(to, 10)) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		target, err := a.accounts.Get(ctx, to)
		if err != nil || target.DiscordID == "" {
			return
		}
		message := discord.FriendRequestMessage(a.cfg.PublicOrigin, discord.FriendRequest{From: from.Nickname, Number: from.ID, To: to})
		if err := a.bot.SendDM(ctx, target.DiscordID, message); err != nil && !errors.Is(err, discord.ErrDMClosed) {
			slog.WarnContext(ctx, "discord friend request dm failed", "error", err)
		}
	}()
}

func (a *accountRoutes) acceptFriend(c *gin.Context) {
	me, ok := a.viewer(c, true)
	if !ok {
		return
	}
	from, ok := accountIDParam(c)
	if !ok {
		return
	}
	err := a.accounts.AcceptFriend(c.Request.Context(), me.ID, from)
	switch {
	case errors.Is(err, account.ErrNoRequest):
		c.JSON(http.StatusNotFound, gin.H{"error": "request_not_found"})
	case err != nil:
		c.Status(http.StatusInternalServerError)
	default:
		a.notify(me.ID)
		a.friendsChanged(me.ID, from)
		c.Status(http.StatusNoContent)
	}
}

// removeFriend ends a friendship, or withdraws or declines a request.
func (a *accountRoutes) removeFriend(c *gin.Context) {
	me, ok := a.viewer(c, true)
	if !ok {
		return
	}
	other, ok := accountIDParam(c)
	if !ok {
		return
	}
	if err := a.accounts.RemoveFriend(c.Request.Context(), me.ID, other); err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	a.notify(me.ID)
	a.notify(other)
	a.friendsChanged(me.ID, other)
	c.Status(http.StatusNoContent)
}

// inviteFriend has the bot DM a friend a link to the room the viewer is in
// right now, as the hub sees it.
func (a *accountRoutes) inviteFriend(c *gin.Context) {
	me, ok := a.viewer(c, true)
	if !ok {
		return
	}
	if a.bot == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "invites_disabled"})
		return
	}
	friendID, ok := accountIDParam(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	friends, err := a.accounts.AreFriends(ctx, me.ID, friendID)
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	if !friends {
		c.JSON(http.StatusForbidden, gin.H{"error": "not_friends"})
		return
	}
	friend, err := a.accounts.Get(ctx, friendID)
	if errors.Is(err, account.ErrNotFound) {
		c.JSON(http.StatusForbidden, gin.H{"error": "not_friends"})
		return
	}
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	var roomID string
	if a.presence != nil {
		roomID = a.presence.Presence([]int64{me.ID})[me.ID]
	}
	if roomID == "" {
		c.JSON(http.StatusConflict, gin.H{"error": "not_in_room"})
		return
	}
	card, err := a.roomCards.Card(ctx, roomID)
	if errors.Is(err, room.ErrNotFound) {
		c.JSON(http.StatusConflict, gin.H{"error": "not_in_room"})
		return
	}
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	// The friend's own budget goes first, so a refusal there leaves the
	// account's whole budget untouched.
	if !a.invitesTo.allow(strconv.FormatInt(me.ID, 10)+":"+strconv.FormatInt(friendID, 10)) ||
		!a.invites.allow(strconv.FormatInt(me.ID, 10)) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too_many_invites"})
		return
	}
	// The site shows the invite too, whatever happens to the DM.
	if err := a.accounts.AddInvite(ctx, friend.ID, account.RoomInvite{From: me.ID, RoomID: roomID, At: time.Now().UTC()}); err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	a.notify(friend.ID)
	// Someone with juntos open sees the call there; the DM is for the rest.
	if a.social != nil && a.social.Online(friend.ID) {
		c.Status(http.StatusNoContent)
		return
	}
	message := discord.InviteMessage(a.cfg.PublicOrigin, discord.Invite{From: me.Nickname, Number: me.ID, RoomID: roomID, Room: card})
	err = a.bot.SendDM(ctx, friend.DiscordID, message)
	switch {
	case errors.Is(err, discord.ErrDMClosed):
		// The viewer is in that room, so it is theirs to copy as a link.
		c.JSON(http.StatusConflict, gin.H{"error": "dm_closed", "roomId": roomID})
	case err != nil:
		slog.WarnContext(ctx, "discord invite failed", "error", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "discord_failed"})
	default:
		c.Status(http.StatusNoContent)
	}
}

type pendingInvite struct {
	From     accountCard `json:"from"`
	RoomID   string      `json:"roomId"`
	RoomName string      `json:"roomName,omitempty"`
	At       time.Time   `json:"at"`
}

// notifications is what waits on the viewer, in one read for the badge:
// friend requests to answer and calls into rooms still open, minus the room
// the viewer is already in.
func (a *accountRoutes) notifications(c *gin.Context) {
	me, ok := a.viewer(c, true)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	incomingIDs, _, err := a.accounts.FriendRequests(ctx, me.ID)
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	seen := map[int64]*account.Account{}
	askers, err := a.lookup(ctx, incomingIDs, seen)
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	requests := make([]accountCard, 0, len(askers))
	for _, each := range askers {
		requests = append(requests, cardOf(each))
	}
	stored, err := a.accounts.Invites(ctx, me.ID, time.Now())
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	var myRoom string
	if a.presence != nil && len(stored) > 0 {
		myRoom = a.presence.Presence([]int64{me.ID})[me.ID]
	}
	invites := make([]pendingInvite, 0, len(stored))
	for _, invite := range stored {
		if invite.RoomID == myRoom {
			continue
		}
		storedRoom, err := a.rooms.Get(ctx, invite.RoomID)
		if errors.Is(err, room.ErrNotFound) {
			_ = a.accounts.DropInvite(ctx, me.ID, invite.From)
			continue
		}
		if err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		from, err := a.lookup(ctx, []int64{invite.From}, seen)
		if err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		if len(from) == 0 {
			continue
		}
		invites = append(invites, pendingInvite{From: cardOf(from[0]), RoomID: invite.RoomID, RoomName: storedRoom.Name, At: invite.At})
	}
	c.JSON(http.StatusOK, gin.H{"friendRequests": requests, "invites": invites})
}

// dismissInvite clears the call from friend :id, joined or not.
func (a *accountRoutes) dismissInvite(c *gin.Context) {
	me, ok := a.viewer(c, true)
	if !ok {
		return
	}
	from, ok := accountIDParam(c)
	if !ok {
		return
	}
	if err := a.accounts.DropInvite(c.Request.Context(), me.ID, from); err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	a.notify(me.ID)
	c.Status(http.StatusNoContent)
}

func accountIDParam(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "user_not_found"})
		return 0, false
	}
	return id, true
}

// visibleTo answers whether the viewer may see an account's counters and
// history: anyone for public, friends for friends, only its owner for private.
func (a *accountRoutes) visibleTo(ctx context.Context, owner account.Account, viewer account.Account, signed bool) (bool, error) {
	if signed && viewer.ID == owner.ID {
		return true, nil
	}
	switch owner.Visibility {
	case account.VisibilityPublic:
		return true, nil
	case account.VisibilityFriends:
		if !signed {
			return false, nil
		}
		return a.accounts.AreFriends(ctx, owner.ID, viewer.ID)
	default:
		return false, nil
	}
}

// subject is the account named in the path, with whether the viewer may see
// past its card. A response is already written when ok is false.
func (a *accountRoutes) subject(c *gin.Context) (owner, viewer account.Account, signed, visible, ok bool) {
	if !a.reads.allow(requestIP(c.Request, a.cfg.BehindCloudflare)) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too_many_requests"})
		return account.Account{}, account.Account{}, false, false, false
	}
	id, ok := accountIDParam(c)
	if !ok {
		return account.Account{}, account.Account{}, false, false, false
	}
	ctx := c.Request.Context()
	owner, err := a.accounts.Get(ctx, id)
	if errors.Is(err, account.ErrNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "user_not_found"})
		return account.Account{}, account.Account{}, false, false, false
	}
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return account.Account{}, account.Account{}, false, false, false
	}
	viewer, signed = a.viewer(c, false)
	if c.IsAborted() {
		return account.Account{}, account.Account{}, false, false, false
	}
	visible, err = a.visibleTo(ctx, owner, viewer, signed)
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return account.Account{}, account.Account{}, false, false, false
	}
	return owner, viewer, signed, visible, true
}

func (a *accountRoutes) profile(c *gin.Context) {
	owner, viewer, signed, visible, ok := a.subject(c)
	if !ok {
		return
	}
	body := gin.H{"id": owner.ID, "nickname": owner.Nickname, "avatar": owner.Avatar}
	// The Discord name is its own setting: public for anyone who sees the
	// profile, private for its owner alone.
	if names := discordNamesOf(owner); names != nil && (owner.DiscordVisibility == account.VisibilityPublic || (signed && viewer.ID == owner.ID)) {
		body["discord"] = names
	}
	if visible {
		stats, err := a.stats(c.Request.Context(), owner)
		if err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		body["stats"] = stats
	}
	c.JSON(http.StatusOK, body)
}

type historyEntry struct {
	// RoomID is only shown to the account's owner.
	RoomID      string        `json:"roomId,omitempty"`
	Title       string        `json:"title"`
	Kind        string        `json:"kind"`
	StartedAt   time.Time     `json:"startedAt"`
	DurationSec int64         `json:"durationSec"`
	With        []accountCard `json:"with"`
}

func (a *accountRoutes) history(c *gin.Context) {
	owner, viewer, signed, visible, ok := a.subject(c)
	if !ok {
		return
	}
	self := signed && viewer.ID == owner.ID
	if !visible {
		c.JSON(http.StatusForbidden, gin.H{"error": "history_hidden"})
		return
	}
	ctx := c.Request.Context()
	watches, err := a.accounts.History(ctx, owner.ID, historyPageSize)
	if err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	seen := map[int64]*account.Account{}
	shown := map[int64]bool{}
	entries := make([]historyEntry, 0, len(watches))
	for _, watch := range watches {
		companions, err := a.lookup(ctx, watch.With, seen)
		if err != nil {
			c.Status(http.StatusInternalServerError)
			return
		}
		// Who was there is each companion's own to show: someone whose
		// history the viewer may not see is left out of this one too.
		with := make([]accountCard, 0, len(companions))
		for _, companion := range companions {
			visible, known := shown[companion.ID]
			if !known {
				visible, err = a.visibleTo(ctx, companion, viewer, signed)
				if err != nil {
					c.Status(http.StatusInternalServerError)
					return
				}
				shown[companion.ID] = visible
			}
			if visible {
				with = append(with, cardOf(companion))
			}
		}
		entry := historyEntry{Title: watch.Title, Kind: watch.Kind, StartedAt: watch.StartedAt,
			DurationSec: watch.DurationSec, With: with}
		if self {
			entry.RoomID = watch.RoomID
		}
		entries = append(entries, entry)
	}
	c.JSON(http.StatusOK, gin.H{"history": entries})
}
