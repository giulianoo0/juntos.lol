// Package discord is the Juntos app on Discord: the /juntos new command that
// opens a room, and the card that shows the room in the channel it came from.
// Discord calls the server over HTTP; the server writes back through the
// interaction's token while it lasts, or through the bot when the app is
// installed on the server.
package discord

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// NewRoom is what /juntos new asks for. The one who ran it is the host.
type NewRoom struct {
	Nickname string
	Name     string
	Password string
}

type CreatedRoom struct {
	ID         string
	OwnerToken string
}

// ErrPasswordTooShort is a RoomCreator refusing the password the command gave.
var ErrPasswordTooShort = errors.New("password too short")

// RoomCreator opens a room the same way the site's own form does.
type RoomCreator interface {
	CreateRoom(ctx context.Context, request NewRoom) (CreatedRoom, error)
}

// interactionTokenLife is how long Discord honours an interaction's token for
// follow-ups and edits.
const interactionTokenLife = 15 * time.Minute

const maxInteractionBytes = 64 << 10

// maxSignatureSkew is how far a call's signed timestamp may sit from now: a
// captured call replayed later is refused.
const maxSignatureSkew = 5 * time.Minute

// roomsPerUser bounds the rooms one Discord account opens with /juntos new
// in roomsWindow.
const (
	roomsPerUser = 5
	roomsWindow  = time.Hour
)

const (
	interactionPing      = 1
	interactionCommand   = 2
	interactionComponent = 3

	responsePong    = 1
	responseMessage = 4

	flagEphemeral = 64

	componentRow    = 1
	componentButton = 2
	buttonSecondary = 2
	buttonLink      = 5

	optionSubcommand = 1
)

// Handler serves POST /api/discord/interactions.
type Handler struct {
	PublicKey ed25519.PublicKey
	Rooms     RoomCreator
	Links     *LinkStore
	// Friends answers the buttons of a friend request's DM; nil leaves them dead.
	Friends FriendAnswerer
	// Origin is the site's public origin, for the links the app hands out.
	Origin string
	Now    func() time.Time

	createdMu sync.Mutex
	created   map[string][]time.Time
}

// Verify checks Discord's signature over the timestamp and the raw body.
func Verify(key ed25519.PublicKey, signatureHex, timestamp string, body []byte) bool {
	signature, err := hex.DecodeString(signatureHex)
	if err != nil || len(signature) != ed25519.SignatureSize || timestamp == "" || len(key) != ed25519.PublicKeySize {
		return false
	}
	message := make([]byte, 0, len(timestamp)+len(body))
	message = append(message, timestamp...)
	message = append(message, body...)
	return ed25519.Verify(key, message, signature)
}

type user struct {
	ID         string `json:"id"`
	Username   string `json:"username"`
	GlobalName string `json:"global_name"`
}

type option struct {
	Type    int             `json:"type"`
	Name    string          `json:"name"`
	Value   json.RawMessage `json:"value"`
	Options []option        `json:"options"`
}

type interaction struct {
	Type                         int               `json:"type"`
	Token                        string            `json:"token"`
	ChannelID                    string            `json:"channel_id"`
	GuildID                      string            `json:"guild_id"`
	AuthorizingIntegrationOwners map[string]string `json:"authorizing_integration_owners"`
	Member                       *struct {
		User user `json:"user"`
	} `json:"member"`
	User *user `json:"user"`
	Data struct {
		Name     string   `json:"name"`
		Options  []option `json:"options"`
		CustomID string   `json:"custom_id"`
	} `json:"data"`
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxInteractionBytes))
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	timestamp := r.Header.Get("X-Signature-Timestamp")
	if !Verify(h.PublicKey, r.Header.Get("X-Signature-Ed25519"), timestamp, body) || !recent(timestamp, time.Now()) {
		http.Error(w, "invalid request signature", http.StatusUnauthorized)
		return
	}
	var call interaction
	if err := json.Unmarshal(body, &call); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	switch call.Type {
	case interactionPing:
		writeJSON(w, map[string]any{"type": responsePong})
	case interactionCommand:
		h.command(w, r.Context(), call)
	case interactionComponent:
		h.component(w, r.Context(), call)
	default:
		http.Error(w, "unsupported interaction", http.StatusBadRequest)
	}
}

func (h *Handler) command(w http.ResponseWriter, ctx context.Context, call interaction) {
	if call.Data.Name != "juntos" || len(call.Data.Options) == 0 || call.Data.Options[0].Name != "new" {
		writeJSON(w, ephemeral("Comando desconhecido."))
		return
	}
	request := NewRoom{Nickname: displayName(call)}
	for _, field := range call.Data.Options[0].Options {
		var value string
		if json.Unmarshal(field.Value, &value) != nil {
			continue
		}
		switch field.Name {
		case "nome":
			request.Name = strings.TrimSpace(value)
		case "senha":
			request.Password = value
		}
	}
	if who := clicker(call); who == nil || !h.mayCreate(who.ID, time.Now()) {
		writeJSON(w, ephemeral("Você já criou salas demais nesta hora. Tente mais tarde."))
		return
	}
	created, err := h.Rooms.CreateRoom(ctx, request)
	if errors.Is(err, ErrPasswordTooShort) {
		writeJSON(w, ephemeral("A senha precisa ter pelo menos 6 caracteres."))
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "discord create room failed", "error", err)
		writeJSON(w, ephemeral("Não deu para criar a sala agora. Tente de novo."))
		return
	}
	_, guildInstalled := call.AuthorizingIntegrationOwners["0"]
	link := Link{
		ChannelID:        call.ChannelID,
		GuildID:          call.GuildID,
		InteractionToken: call.Token,
		TokenExpiresAt:   h.now().Add(interactionTokenLife),
		GuildInstalled:   guildInstalled,
		Name:             request.Name,
		Locked:           request.Password != "",
	}
	if err := h.Links.Put(ctx, created.ID, link); err != nil {
		slog.ErrorContext(ctx, "discord store link failed", "room_id", created.ID, "error", err)
	}
	host := h.Origin + "/room/" + created.ID + "#owner=" + created.OwnerToken
	writeJSON(w, map[string]any{
		"type": responseMessage,
		"data": map[string]any{
			"flags":   flagEphemeral,
			"content": "Sala pronta.",
			"components": []any{map[string]any{
				"type": componentRow,
				"components": []any{map[string]any{
					"type": componentButton, "style": buttonLink, "label": "Entrar como host", "url": host,
				}},
			}},
		},
	})
}

// component answers the buttons: a friend request's Aceitar and Recusar, and
// the card's "Copiar link". Discord buttons cannot write to the clipboard,
// so the link comes back as text only the clicker sees.
func (h *Handler) component(w http.ResponseWriter, ctx context.Context, call interaction) {
	if accept, from, to, ok := parseFriendCustomID(call.Data.CustomID); ok {
		h.friendButton(w, ctx, call, accept, from, to)
		return
	}
	roomID, ok := strings.CutPrefix(call.Data.CustomID, "copy:")
	if !ok || roomID == "" {
		http.Error(w, "unsupported component", http.StatusBadRequest)
		return
	}
	writeJSON(w, ephemeral(h.Origin+"/room/"+roomID))
}

// recent says whether a signed timestamp is close enough to now.
func recent(timestamp string, now time.Time) bool {
	unix, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return false
	}
	skew := now.Sub(time.Unix(unix, 0))
	return skew <= maxSignatureSkew && skew >= -maxSignatureSkew
}

// mayCreate spends one of the rooms userID may open this hour.
func (h *Handler) mayCreate(userID string, now time.Time) bool {
	if userID == "" {
		return false
	}
	h.createdMu.Lock()
	defer h.createdMu.Unlock()
	if h.created == nil {
		h.created = make(map[string][]time.Time)
	}
	cutoff := now.Add(-roomsWindow)
	for id, times := range h.created {
		if len(times) == 0 || !times[len(times)-1].After(cutoff) {
			delete(h.created, id)
		}
	}
	recent := h.created[userID][:0]
	for _, at := range h.created[userID] {
		if at.After(cutoff) {
			recent = append(recent, at)
		}
	}
	if len(recent) >= roomsPerUser {
		h.created[userID] = recent
		return false
	}
	h.created[userID] = append(recent, now)
	return true
}

func (h *Handler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

// clicker is who ran the command or pressed the button: the member in a
// server, the user in a DM.
func clicker(call interaction) *user {
	if call.Member != nil {
		return &call.Member.User
	}
	return call.User
}

func displayName(call interaction) string {
	who := clicker(call)
	if who == nil {
		return ""
	}
	if who.GlobalName != "" {
		return who.GlobalName
	}
	return who.Username
}

func ephemeral(content string) map[string]any {
	return map[string]any{"type": responseMessage, "data": map[string]any{"flags": flagEphemeral, "content": content}}
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}
