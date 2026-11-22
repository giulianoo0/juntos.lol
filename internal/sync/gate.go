package sync

import (
	"context"
	"log/slog"
	"time"

	"github.com/giulianoo0/ss/internal/room"
)

const (
	GateReadyBufferMs   int64 = 3000
	GateMaxWait               = 20 * time.Second
	gatePositionSlackMs int64 = 2000
	stallRegateCooldown       = 20 * time.Second
	// A stall reported with this much media ready is the browser's idle-network
	// event, not playback running dry; the room does not stop for it.
	stallCredibleBufferMs int64 = 5000
	// A stall this close to the end of the media is the episode ending.
	endSlackMs int64 = 1000
	// How short of the container's duration a finished remux may stop and
	// still be the whole film (END_SLACK_MS in the desktop app's local.rs).
	finishedEndSlackMs int64 = 10_000
)

// memberReport is the latest readiness a client reported. Only the room
// goroutine reads or writes it.
type memberReport struct {
	positionMs    int64
	bufferAheadMs int64
	stalled       bool
	received      bool
}

// runningDry reports whether a member's playback has actually stopped for
// lack of media, as opposed to a stall flag raised over a full buffer.
func (m memberReport) runningDry() bool {
	return m.stalled && m.bufferAheadMs < stallCredibleBufferMs
}

// playGate is a pending synchronized start: the room is parked paused at the
// target and playback is released to everyone at once, on quorum or timeout.
type playGate struct {
	targetMs int64
	rate     float64
	timer    *time.Timer
}

// shouldGate reports whether a controller play or seek must wait for the room
// to buffer. The room is read fresh: the setting and the source can both
// change while this connection lives.
func (r *roomConn) shouldGate(ctx context.Context) bool {
	if r.connectedPeople() < 2 {
		return false
	}
	storedRoom, err := r.hub.store.Get(ctx, r.id)
	if err != nil {
		slog.ErrorContext(ctx, "load room for gate decision failed", "room_id", r.id, "error", err)
		return false
	}
	return storedRoom.GatingEnabled && storedRoom.HasMedia()
}

// openGate parks the room paused at targetMs and starts waiting for every
// member to buffer it. state must already carry the rate to resume with.
func (r *roomConn) openGate(ctx context.Context, sender *client, targetMs int64, state room.PlayState, now int64) {
	state.Playing = false
	state.PositionMs = targetMs
	state.ServerTimeMs = now
	if err := r.hub.store.SetState(ctx, r.id, state); err != nil {
		slog.ErrorContext(ctx, "persist gated state failed", "room_id", r.id, "error", err)
		r.send(sender, Outbound{Type: "error", ErrCode: "internal_error"})
		return
	}
	r.playing = false
	stateCopy := state
	r.broadcast(Outbound{Type: "state", State: &stateCopy})
	if r.gate == nil {
		r.gate = &playGate{timer: time.NewTimer(r.hub.gateTimeout)}
	} else {
		if !r.gate.timer.Stop() {
			select {
			case <-r.gate.timer.C:
			default:
			}
		}
		r.gate.timer.Reset(r.hub.gateTimeout)
	}
	r.gate.targetMs = targetMs
	r.gate.rate = state.Rate
	if !r.evaluateGate() {
		r.broadcastWaiting()
	}
}

// evaluateGate releases the gate when every connected member is ready and
// reports whether it did.
func (r *roomConn) evaluateGate() bool {
	if r.gate == nil {
		return false
	}
	for _, connected := range r.clients {
		if !r.clientReady(connected) {
			return false
		}
	}
	r.releaseGate()
	return true
}

func (r *roomConn) clientReady(connected *client) bool {
	if !r.waitsFor(connected) {
		return true
	}
	if _, ignored := r.ignored[connected.id]; ignored {
		return true
	}
	report := connected.report
	if !report.received || report.runningDry() {
		return false
	}
	drift := report.positionMs - r.gate.targetMs
	if drift < 0 {
		drift = -drift
	}
	return drift <= gatePositionSlackMs && report.bufferAheadMs >= GateReadyBufferMs
}

func (r *roomConn) releaseGate() {
	gate := r.gate
	if gate == nil {
		return
	}
	r.gate = nil
	gate.timer.Stop()
	r.stallGateReadyAt = time.Now().Add(r.hub.stallCooldown)
	ctx, cancel := context.WithTimeout(r.hub.ctx, storeTimeout)
	defer cancel()
	state, err := r.hub.store.GetState(ctx, r.id)
	if err != nil {
		slog.ErrorContext(ctx, "load state for gate release failed", "room_id", r.id, "error", err)
		state = room.PlayState{Rate: gate.rate}
	}
	if state.Rate == 0 {
		state.Rate = 1
	}
	state.Playing = true
	state.PositionMs = gate.targetMs
	state.ServerTimeMs = time.Now().UnixMilli()
	if err := r.hub.store.SetState(ctx, r.id, state); err != nil {
		slog.ErrorContext(ctx, "persist gate release failed", "room_id", r.id, "error", err)
	}
	r.playing = true
	stateCopy := state
	r.broadcast(Outbound{Type: "state", State: &stateCopy})
}

// dropGate abandons a pending start without releasing playback.
func (r *roomConn) dropGate() {
	if r.gate == nil {
		return
	}
	r.gate.timer.Stop()
	r.gate = nil
}

// waitingEvery is the most often a ready report makes the room tell
// everyone who it is waiting for: each report would otherwise fan out to the
// whole room.
const waitingEvery = 250 * time.Millisecond

// waitingAfterReport is broadcastWaiting for a ready report, at most once per
// waitingEvery; one asked for sooner is held back and goes out then, read
// afresh, so the last word is always the current one.
func (r *roomConn) waitingAfterReport() {
	if r.gate == nil || r.waitingHeld {
		return
	}
	wait := waitingEvery - time.Since(r.waitingSentAt)
	if wait <= 0 {
		r.broadcastWaiting()
		return
	}
	r.waitingHeld = true
	due := r.waitingDue
	time.AfterFunc(wait, func() {
		select {
		case due <- struct{}{}:
		default:
		}
	})
}

func (r *roomConn) broadcastWaiting() {
	if r.gate == nil {
		return
	}
	r.waitingSentAt = time.Now()
	members := r.members()
	readiness := make([]MemberReadiness, 0, len(members))
	for _, member := range members {
		connected := r.clients[member.ID]
		if connected == nil {
			if seat := r.detached[member.ID]; seat != nil {
				connected = seat.client
			} else {
				continue
			}
		}
		_, ignored := r.ignored[member.ID]
		readiness = append(readiness, MemberReadiness{
			MemberID:      member.ID,
			BufferAheadMs: connected.report.bufferAheadMs,
			Stalled:       connected.report.stalled,
			Ready:         r.clientReady(connected),
			Ignored:       ignored,
		})
	}
	r.broadcast(Outbound{Type: "waiting", TargetMs: r.gate.targetMs, Readiness: readiness})
}

// handleGatingToggle applies the controller's room-level gate setting; a
// viewer's toggle is ignored just like a viewer's play would be.
func (r *roomConn) handleGatingToggle(sender *client, message Inbound) {
	if sender.id != r.controllerID {
		r.send(sender, Outbound{Type: "error", ErrCode: "not_controller"})
		return
	}
	if message.Enabled == nil {
		return
	}
	enabled := *message.Enabled
	ctx, cancel := context.WithTimeout(r.hub.ctx, storeTimeout)
	defer cancel()
	if err := r.hub.store.SetGatingDisabled(ctx, r.id, !enabled); err != nil {
		slog.ErrorContext(ctx, "persist gating setting failed", "room_id", r.id, "error", err)
		r.send(sender, Outbound{Type: "error", ErrCode: "internal_error"})
		return
	}
	r.gating = enabled
	r.broadcast(Outbound{Type: "gating", Gating: &enabled})
	if !enabled {
		r.releaseGate()
	}
}

// stalledMember names a connected member whose playback has run dry, or "" if
// everyone is keeping up. Ignored members never qualify: the room already
// decided not to wait for them.
func (r *roomConn) stalledMember() string {
	for id, connected := range r.clients {
		if _, ignored := r.ignored[id]; ignored || !r.waitsFor(connected) {
			continue
		}
		if connected.report.received && connected.report.runningDry() {
			return id
		}
	}
	return ""
}

// gateOnStall stops the room when someone's playback runs dry mid-episode:
// the same gate as a play or a seek, opened at wherever the room is now.
func (r *roomConn) gateOnStall(ctx context.Context, now int64) {
	if r.gate != nil || !r.gating || r.connectedPeople() < 2 {
		return
	}
	if !r.stallGateReadyAt.IsZero() && time.Now().Before(r.stallGateReadyAt) {
		return
	}
	if r.stalledMember() == "" {
		return
	}

	// Running dry at the end of the media is the episode ending: a remux can
	// stop a few seconds short of the container's duration.
	if r.pauseAtEnd(ctx, now, endSlackMs) {
		return
	}
	state, err := r.hub.store.GetState(ctx, r.id)
	if err != nil {
		slog.ErrorContext(ctx, "load state for stall gate failed", "room_id", r.id, "error", err)
		return
	}
	if !state.Playing {
		return
	}
	positionMs := ExpectedPositionMs(state, now)
	slog.InfoContext(ctx, "room stopped for a stalled viewer", "room_id", r.id)
	r.openGate(ctx, nil, positionMs, state, now)
}

// pauseAtEnd stops the room's clock at the end of the media, or slackMs short
// of it: past the end there is nothing for anyone to play, and a player that
// stops on the last frame without an ended event (the desktop app's WebKit)
// never asks for the pause. It reports whether it paused.
func (r *roomConn) pauseAtEnd(ctx context.Context, now, slackMs int64) bool {
	state, err := r.hub.store.GetState(ctx, r.id)
	if err != nil {
		slog.ErrorContext(ctx, "load state for the end of media failed", "room_id", r.id, "error", err)
		return false
	}
	if !state.Playing {
		return false
	}
	stored, err := r.hub.store.Get(ctx, r.id)
	if err != nil || stored.DurationMs <= 0 || ExpectedPositionMs(state, now) < mediaEndMs(stored)-slackMs {
		return false
	}
	state.Playing = false
	state.PositionMs = stored.DurationMs
	state.ServerTimeMs = now
	if err := r.hub.store.SetState(ctx, r.id, state); err != nil {
		slog.ErrorContext(ctx, "persist end of media failed", "room_id", r.id, "error", err)
		return false
	}
	slog.InfoContext(ctx, "room paused at the end of the media", "room_id", r.id, "position_ms", state.PositionMs)
	r.playing = false
	r.broadcast(Outbound{Type: "state", State: &state})
	return true
}

// handleIgnore drops a member from everything the room waits for. It is the
// controller's escape hatch: one person on a hopeless connection would
// otherwise hold the room still indefinitely.
func (r *roomConn) handleIgnore(sender *client, message Inbound) {
	if sender.id != r.controllerID || message.TargetID == "" {
		return
	}
	if message.TargetID == r.controllerID {
		return
	}
	if _, connected := r.clients[message.TargetID]; !connected {
		return
	}
	if r.ignored == nil {
		r.ignored = make(map[string]struct{})
	}
	r.ignored[message.TargetID] = struct{}{}
	slog.Info("member ignored for synchronized playback", "room_id", r.id, "member_id", message.TargetID)

	if !r.evaluateGate() {
		r.broadcastWaiting()
	}
}

// mediaEndMs is where the media runs out for good: the container's duration,
// or the end of a finished region that stops a few seconds short of it, as a
// remux of a torrent can.
func mediaEndMs(stored *room.Room) int64 {
	end := stored.DurationMs
	for _, region := range stored.MediaRegions {
		edge := region.StartMs + region.ProducedMs
		if !region.Growing && edge < end && edge+finishedEndSlackMs >= stored.DurationMs {
			end = edge
		}
	}
	return end
}
