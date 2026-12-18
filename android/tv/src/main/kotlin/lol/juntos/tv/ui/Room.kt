package lol.juntos.tv.ui

import android.util.Log
import androidx.activity.compose.BackHandler
import androidx.compose.animation.core.Animatable
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.keyframes
import androidx.compose.animation.core.tween
import androidx.compose.foundation.background
import androidx.compose.foundation.focusable
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.interaction.collectIsFocusedAsState
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.ClosedCaption
import androidx.compose.material.icons.rounded.CancelPresentation
import androidx.compose.material.icons.rounded.Forward10
import androidx.compose.material.icons.rounded.Pause
import androidx.compose.material.icons.rounded.PlayArrow
import androidx.compose.material.icons.rounded.Replay10
import androidx.compose.material.icons.rounded.Tune
import androidx.compose.material3.Icon
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusProperties
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.focus.onFocusChanged
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.input.key.KeyEventType
import androidx.compose.ui.input.key.onPreviewKeyEvent
import androidx.compose.ui.input.key.type
import androidx.compose.ui.layout.layout
import androidx.compose.ui.text.SpanStyle
import androidx.compose.ui.text.buildAnnotatedString
import androidx.compose.ui.unit.Constraints
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.drop
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.withTimeoutOrNull
import lol.juntos.core.media.MediaPick
import lol.juntos.core.model.ChatMessage
import lol.juntos.core.model.Member
import lol.juntos.core.sync.Door
import lol.juntos.core.sync.ReadyReport
import lol.juntos.core.sync.SessionRequest
import lol.juntos.core.sync.SyncDriver
import lol.juntos.core.sync.SyncSession
import lol.juntos.core.sync.follow
import lol.juntos.core.sync.reportReadiness
import lol.juntos.core.tv.Mix
import lol.juntos.core.tv.TvSession
import lol.juntos.core.tv.ownerMemberId
import lol.juntos.core.tv.withMedia
import lol.juntos.design.Avatar
import lol.juntos.design.LocalMotionEnabled
import lol.juntos.design.Wordmark
import lol.juntos.player.JuntosPlayer
import lol.juntos.player.Media3Player
import lol.juntos.player.MediaSource
import lol.juntos.player.PlayerSurface
import lol.juntos.player.SidecarSubtitle
import lol.juntos.player.TrackOption
import lol.juntos.player.needsReload
import lol.juntos.player.roomPositionMs
import lol.juntos.player.roomSubtitlePosition
import lol.juntos.player.roomSubtitles
import lol.juntos.tv.BuildConfig
import lol.juntos.tv.ChatLine
import lol.juntos.tv.RemoteAction
import lol.juntos.tv.TvGraph
import lol.juntos.tv.canDrive
import lol.juntos.tv.clock
import lol.juntos.tv.hasMedia
import lol.juntos.tv.isMedia
import lol.juntos.tv.newLines
import lol.juntos.tv.remoteAction
import lol.juntos.tv.stageTitle

private const val BAR_MS = 4_000L
private const val HOLD_MS = 600L
private const val CHAT_MS = 8_000L
private const val SKIP_MS = 10_000L

/** What the room asks of Back before the TV asks whether to stop: true when it closed something of its own. */
class RoomBack {
    var handle: () -> Boolean = { false }
}

/**
 * The player on the room for as long as it is composed (FollowRoom in the phone app, a viewer
 * only): loads the region holding the room's position, follows the play state and answers the
 * gate with what is buffered.
 */
@Composable
private fun FollowRoom(baseUrl: String, session: SyncSession, player: JuntosPlayer) {
    var loaded by remember(session, player) { mutableStateOf<MediaPick?>(null) }
    LaunchedEffect(session, player) {
        var sidecars = emptyList<SidecarSubtitle>()
        while (true) {
            val now = session.state.value
            // Loaded before the welcome's play state, a paused room would open at 0 and stay there:
            // the sync only corrects a paused player once, while it is still buffering.
            val room = now.room?.takeIf { it.status == "ready" && now.playState != null }
            if (room != null) {
                val position = roomPositionMs(now)
                val subtitles = roomSubtitles(room)
                val pick = needsReload(loaded, baseUrl, room, position)
                if (pick != null) {
                    player.load(MediaSource(pick.masterUrl, pick.offsetMs, subtitles), startAtMs = position)
                    loaded = pick
                } else if (subtitles != sidecars) {
                    player.setSidecarSubtitles(subtitles)
                }
                sidecars = subtitles
            }
            withTimeoutOrNull(1_000) { session.state.drop(1).first() }
        }
    }
    LaunchedEffect(session, player) { SyncDriver(player).follow(session) }
    LaunchedEffect(session, player) {
        session.reportReadiness({
            if (loaded == null) return@reportReadiness null
            val snapshot = player.snapshot.value
            ReadyReport(
                positionMs = snapshot.positionMs,
                bufferAheadMs = snapshot.bufferedAheadMs,
                stalled = snapshot.buffering,
                droppedFrames = snapshot.droppedFrames,
                decodedFrames = snapshot.decodedFrames,
            )
        })
    }
}

/**
 * A room mirrored on the TV (TvRoom.tsx): the room's socket joined with the TV's token and the
 * cast's ticket, the player, and none of what prepares media. It hands the room back
 * ([onClosed]) when the room lets it go.
 */
@Composable
fun TvRoom(graph: TvGraph, cast: TvSession.Room, mix: Mix, onMix: (Mix) -> Unit, onClosed: () -> Unit, back: RoomBack) {
    val session = remember(cast.roomId, cast.ticket) {
        graph.sessions.open(SessionRequest(cast.roomId, cast.account.nickname, ticket = cast.ticket, tvToken = cast.token))
    }
    DisposableEffect(session) { onDispose { session.leave() } }
    val player = remember(session) { graph.players.create() }
    DisposableEffect(player) { onDispose { player.release() } }
    FollowRoom(graph.baseUrl, session, player)

    val state by session.state.collectAsState()
    val snapshot by player.snapshot.collectAsState()
    val latestClosed by rememberUpdatedState(onClosed)
    val closed = state.ended != null || state.door == Door.Denied || state.door == Door.Password || state.door == Door.BadPassword
    LaunchedEffect(closed) { if (closed) latestClosed() }

    LaunchedEffect(player, mix.media) { player.setVolume(mix.media.toFloat()) }

    val room = state.room
    val ownerId = ownerMemberId(state.members, cast.account.id)
    val drive = canDrive(room, state.controllerId, state.memberId, ownerId)
    val media = hasMedia(room)
    if (BuildConfig.DEBUG) LaunchedEffect(state.door, state.memberId, state.controllerId, state.members, room?.mediaBaseUrl, snapshot.error) {
        Log.d("JuntosTv", "door=${state.door} me=${state.memberId} controller=${state.controllerId} owner=$ownerId drive=$drive members=${state.members.map { "${it.id}:${it.accountId}:${it.tv}" }} media=${room?.status}@${room?.mediaBaseUrl} error=${snapshot.error}")
    }

    // Someone who doesn't drive sees the subtitles the host picked, as the site's followHost.
    val hostSubtitles = state.hostSubtitles
    LaunchedEffect(hostSubtitles, room?.subtitleTracks, snapshot.subtitles.size, drive) {
        val host = hostSubtitles ?: return@LaunchedEffect
        if (drive || room == null) return@LaunchedEffect
        player.setSubtitleDelay(host.delayMs)
        if (host.track == -1) player.selectSubtitle(null) else roomSubtitlePosition(room, host.track)?.let(player::selectSubtitle)
    }

    var panel by remember { mutableStateOf<String?>(null) }
    var flash by remember { mutableStateOf<Pair<Int, RemoteAction>?>(null) }
    var flashes by remember { mutableIntStateOf(0) }

    val steer: (RemoteAction) -> Unit = steer@{ action ->
        if (!media || !drive) return@steer
        val now = player.snapshot.value
        val position = now.positionMs
        val duration = room?.durationMs?.takeIf { it > 0 } ?: now.durationMs
        val shown = when (action) {
            RemoteAction.Play -> if (now.playing) null else RemoteAction.Play.also { session.play(position) }
            RemoteAction.Pause -> if (!now.playing) null else RemoteAction.Pause.also { session.pause(position) }
            RemoteAction.PlayPause -> if (now.playing) RemoteAction.Pause.also { session.pause(position) } else RemoteAction.Play.also { session.play(position) }
            RemoteAction.Forward -> RemoteAction.Forward.also { session.seek((position + SKIP_MS).let { if (duration > 0) it.coerceAtMost(duration) else it }) }
            RemoteAction.Rewind -> RemoteAction.Rewind.also { session.seek((position - SKIP_MS).coerceAtLeast(0)) }
            else -> null
        }
        if (shown != null) flash = (++flashes) to shown
    }

    val tracks = buildList {
        if (snapshot.subtitles.isNotEmpty()) {
            val off = TrackOption(-1, "Desligadas", selected = snapshot.subtitles.none { it.selected })
            add(TrackGroup("Legendas", listOf(off) + snapshot.subtitles) { player.selectSubtitle(it.index.takeIf { i -> i >= 0 }) })
        }
        if (snapshot.audio.size > 1) add(TrackGroup("Áudio", snapshot.audio) { player.selectAudio(it.index) })
    }

    Box(Modifier.fillMaxSize().background(Color.Black)) {
        RoomView(
            title = stageTitle(room),
            people = state.members,
            media = media,
            status = room?.status.orEmpty(),
            player = player,
            playing = snapshot.playing,
            positionMs = snapshot.positionMs,
            durationMs = room?.durationMs?.takeIf { it > 0 } ?: snapshot.durationMs,
            drive = drive,
            hasTracks = tracks.isNotEmpty(),
            panelOpen = panel != null,
            flash = flash,
            lines = rememberLines(state.members, state.chat),
            onMedia = steer,
            onAudio = { panel = "audio" },
            onTracks = { panel = "tracks" },
            onStop = onClosed,
            back = back,
        )
        when (panel) {
            "audio" -> AudioPanel(mix.media, onMedia = { onMix(mix.withMedia(it)) }, onClose = { panel = null })
            "tracks" -> TrackPanel(tracks, onClose = { panel = null })
        }
        state.stillThereDeadlineMs?.let { deadline ->
            StillThere(deadline, state.serverOffsetMs, onStay = session::stillHere, onExpired = onClosed)
        }
    }
}

/** The lines over the picture: what was said or who came and went since the TV arrived, for a few seconds each. */
@Composable
private fun rememberLines(members: List<Member>, chat: List<ChatMessage>): List<ChatLine> {
    val lines = remember { mutableStateListOf<ChatLine>() }
    var seenMembers by remember { mutableStateOf<List<Member>?>(null) }
    var seenChat by remember { mutableIntStateOf(-1) }
    var nextId by remember { mutableLongStateOf(0) }
    LaunchedEffect(members, chat) {
        if (seenChat < 0) {
            // The welcome's history is what was said before: the TV starts after it.
            if (members.isEmpty()) return@LaunchedEffect
            seenChat = chat.size
            seenMembers = members
            return@LaunchedEffect
        }
        val fresh = newLines(seenMembers, members, seenChat, chat, nextId)
        seenChat = chat.size
        seenMembers = members
        nextId += fresh.size
        lines += fresh
        while (lines.size > 3) lines.removeAt(0)
    }
    lines.forEach { line ->
        key(line.id) { LaunchedEffect(Unit) { delay(CHAT_MS); lines.remove(line) } }
    }
    return lines.toList()
}

/**
 * The room as a TV shows it, made for the remote (TvRoomView.tsx): the stage fills the screen;
 * OK plays or pauses, ← → skip ten seconds, ↑ ↓ bring up the bar, and OK held opens the sound.
 * The bar hides by itself while it plays.
 */
@Composable
private fun RoomView(
    title: String,
    people: List<Member>,
    media: Boolean,
    status: String,
    player: JuntosPlayer,
    playing: Boolean,
    positionMs: Long,
    durationMs: Long,
    drive: Boolean,
    hasTracks: Boolean,
    panelOpen: Boolean,
    flash: Pair<Int, RemoteAction>?,
    lines: List<ChatLine>,
    onMedia: (RemoteAction) -> Unit,
    onAudio: () -> Unit,
    onTracks: () -> Unit,
    onStop: () -> Unit,
    back: RoomBack,
) {
    val scope = rememberCoroutineScope()
    val root = remember { FocusRequester() }
    val play = remember { FocusRequester() }
    var bar by remember { mutableStateOf(false) }
    var barFocused by remember { mutableStateOf(false) }
    var hide by remember { mutableStateOf<Job?>(null) }
    var hold by remember { mutableStateOf<Job?>(null) }
    var held by remember { mutableStateOf(false) }
    // Paused, the bar stays: there is nothing to watch behind it.
    val visible = bar || (media && !playing && status == "ready")

    fun showBar(focusPlay: Boolean = false) {
        bar = true
        hide?.cancel()
        hide = scope.launch {
            delay(BAR_MS)
            bar = false
        }
        if (focusPlay) scope.launch { delay(16); runCatching { play.requestFocus() } }
    }

    fun hideBar() {
        bar = false
        runCatching { root.requestFocus() }
    }

    LaunchedEffect(Unit) { runCatching { root.requestFocus() } }
    // The bar went away under the focus: the remote speaks to the room again.
    LaunchedEffect(visible) { if (!visible && barFocused) runCatching { root.requestFocus() } }
    LaunchedEffect(panelOpen) { if (!panelOpen) runCatching { root.requestFocus() } }
    LaunchedEffect(visible) { (player as? Media3Player)?.controlsShown?.value = visible }

    back.handle = {
        if (visible && barFocused) {
            hideBar()
            true
        } else {
            false
        }
    }

    Box(
        Modifier
            .fillMaxSize()
            .onPreviewKeyEvent { event ->
                val action = remoteAction(event.nativeKeyEvent.keyCode) ?: return@onPreviewKeyEvent false
                if (action == RemoteAction.Back) return@onPreviewKeyEvent false
                val down = event.type == KeyEventType.KeyDown
                if (action.isMedia) {
                    if (down && event.nativeKeyEvent.repeatCount == 0) {
                        onMedia(action)
                        if (media) showBar()
                    }
                    return@onPreviewKeyEvent true
                }
                if (panelOpen) return@onPreviewKeyEvent false
                if (action == RemoteAction.Menu) {
                    if (down) onAudio()
                    return@onPreviewKeyEvent true
                }
                if (visible && barFocused) {
                    if (down) showBar()
                    return@onPreviewKeyEvent false
                }
                when (action) {
                    RemoteAction.Enter -> {
                        if (down) {
                            if (event.nativeKeyEvent.repeatCount == 0 && hold == null) {
                                held = false
                                hold = scope.launch {
                                    delay(HOLD_MS)
                                    hold = null
                                    held = true
                                    onAudio()
                                }
                            } else if (event.nativeKeyEvent.isLongPress && hold != null) {
                                // The system says it is held before our own wait runs out.
                                hold?.cancel()
                                hold = null
                                held = true
                                onAudio()
                            }
                        } else {
                            val pending = hold
                            if (pending != null) {
                                pending.cancel()
                                hold = null
                                if (media && drive && status == "ready") onMedia(RemoteAction.PlayPause) else showBar(focusPlay = true)
                            }
                        }
                        true
                    }
                    RemoteAction.Left, RemoteAction.Right -> {
                        if (down) {
                            if (media && drive) {
                                onMedia(if (action == RemoteAction.Left) RemoteAction.Rewind else RemoteAction.Forward)
                                showBar()
                            } else {
                                showBar(focusPlay = true)
                            }
                        }
                        true
                    }
                    RemoteAction.Up, RemoteAction.Down -> {
                        if (down) showBar(focusPlay = true)
                        true
                    }
                    else -> false
                }
            }
            .focusRequester(root)
            .focusable(),
    ) {
        // The stage.
        if (media) {
            when (status) {
                "ready" -> PlayerSurface(player, Modifier.fillMaxSize())
                "error" -> Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                    Text("Falha ao processar o vídeo", style = TvType.body.copy(fontSize = 1.5.remSp))
                }
                else -> Waiting()
            }
        } else {
            People(people)
        }

        Header(title, people, visible)
        Chat(lines, raised = visible)
        flash?.let { (id, action) -> key(id) { Osd(action) } }
        Bar(
            visible = visible,
            media = media && status == "ready",
            drive = drive,
            playing = playing,
            positionMs = positionMs,
            durationMs = durationMs,
            hasTracks = hasTracks,
            play = play,
            onFocus = { barFocused = it },
            onMedia = { onMedia(it); showBar() },
            onTracks = onTracks,
            onAudio = onAudio,
            onStop = onStop,
            modifier = Modifier.align(Alignment.BottomCenter),
        )
    }
}

@Composable
private fun Waiting() {
    val moving = LocalMotionEnabled.current
    val glow = remember { Animatable(0.55f) }
    LaunchedEffect(moving) {
        if (!moving) return@LaunchedEffect
        while (true) {
            glow.animateTo(1f, tween(1600))
            glow.animateTo(0.55f, tween(1600))
        }
    }
    Box(Modifier.fillMaxSize().background(Color(0xFF111113)), contentAlignment = Alignment.Center) {
        Wordmark(ink = TvColors.text, arrow = TvColors.brand, modifier = Modifier.height(3.rem).graphicsLayer { alpha = glow.value })
    }
}

@Composable
private fun People(people: List<Member>) {
    Box(Modifier.fillMaxSize().background(TvColors.ground).padding(horizontal = 4.rem, vertical = 6.rem), contentAlignment = Alignment.Center) {
        FlowRow(horizontalArrangement = Arrangement.Center, verticalArrangement = Arrangement.Center) {
            people.forEach { person ->
                key(person.id) {
                    Column(Modifier.padding(horizontal = 2.25.rem, vertical = 1.5.rem).rise(0, from = 0f, scaleFrom = 0.86f), horizontalAlignment = Alignment.CenterHorizontally) {
                        Avatar(person.id, person.nickname, person.avatar, 84.dp)
                        Text(person.nickname, style = TvType.body.copy(fontSize = 1.5.remSp, fontWeight = FontWeight.Medium), modifier = Modifier.padding(top = 1.rem))
                    }
                }
            }
        }
    }
}

@Composable
private fun Header(title: String, people: List<Member>, visible: Boolean) {
    val shown by animateFloatAsState(if (visible) 1f else 0f, tween(if (visible) 420 else 320, easing = TvSpring), label = "header")
    Row(
        Modifier
            .fillMaxWidth()
            .graphicsLayer {
                alpha = shown.coerceIn(0f, 1f)
                translationY = -1.5.rem.toPx() * (1 - shown)
            }
            .background(TopShade)
            .padding(start = 3.5.rem, end = 3.5.rem, top = 2.5.rem, bottom = 5.rem),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Box(Modifier.size(0.75.rem).background(TvColors.live, CircleShape))
        Spacer(Modifier.width(1.rem))
        Text(title, style = TvType.body.copy(fontSize = 1.75.remSp, fontWeight = FontWeight.SemiBold, color = Color.White), maxLines = 1, overflow = TextOverflow.Ellipsis, modifier = Modifier.weight(1f))
        Spacer(Modifier.width(2.rem))
        Row(horizontalArrangement = Arrangement.spacedBy((-0.5).rem)) {
            people.take(6).forEach { person ->
                Box(Modifier.background(Color.Black.copy(alpha = 0.55f), CircleShape).padding(0.1875.rem)) {
                    Avatar(person.id, person.nickname, person.avatar, 22.dp)
                }
            }
        }
        if (people.size > 6) Text("+${people.size - 6}", style = TvType.body.copy(color = Color.White.copy(alpha = 0.75f)), modifier = Modifier.padding(start = 0.75.rem))
    }
}

@Composable
private fun Chat(lines: List<ChatLine>, raised: Boolean) {
    val lift by animateFloatAsState(if (raised) 1f else 0f, tween(420, easing = TvSpring), label = "chat")
    BoxWithConstraints(Modifier.fillMaxSize()) {
        Column(
            Modifier
                .align(Alignment.BottomStart)
                .padding(start = 3.5.rem, bottom = 3.5.rem)
                .widthIn(max = 34.rem)
                .graphicsLayer { translationY = -21.rem.toPx() * lift },
        ) {
            lines.forEach { line ->
                key(line.id) {
                    Row(
                        Modifier
                            .padding(top = 0.625.rem)
                            .rise(0, from = 1.5f, scaleFrom = 0.97f)
                            .background(Color(0xFF141416).copy(alpha = 0.86f), RoundedCornerShape(1.25.rem))
                            .padding(horizontal = 1.25.rem, vertical = 0.875.rem),
                    ) {
                        val style = TvType.body.copy(fontSize = 1.375.remSp, color = if (line.author == null) Color.White.copy(alpha = 0.7f) else Color.White)
                        Text(
                            buildAnnotatedString {
                                line.author?.let {
                                    pushStyle(SpanStyle(fontWeight = FontWeight.SemiBold))
                                    append(it)
                                    pop()
                                    append("  ")
                                }
                                append(line.text)
                            },
                            style = style,
                        )
                    }
                }
            }
        }
    }
}

/** A transport key went to the media: shown in the middle, and gone. */
@Composable
private fun Osd(action: RemoteAction) {
    val moving = LocalMotionEnabled.current
    val scale = remember { Animatable(if (moving) 0.7f else 1f) }
    val alpha = remember { Animatable(if (moving) 0f else 1f) }
    LaunchedEffect(Unit) {
        launch { scale.animateTo(1.08f, keyframes { durationMillis = 700; 1.04f at 175; 1f at 420 }) }
        alpha.animateTo(0f, keyframes { durationMillis = 700; 1f at 175; 1f at 420 })
    }
    val icon = when (action) {
        RemoteAction.Rewind -> Icons.Rounded.Replay10
        RemoteAction.Forward -> Icons.Rounded.Forward10
        RemoteAction.Pause -> Icons.Rounded.Pause
        else -> Icons.Rounded.PlayArrow
    }
    Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
        Box(
            Modifier.size(10.rem).graphicsLayer { scaleX = scale.value; scaleY = scale.value; this.alpha = alpha.value }.background(Color.Black.copy(alpha = 0.55f), CircleShape),
            contentAlignment = Alignment.Center,
        ) {
            Icon(icon, null, tint = Color.White, modifier = Modifier.size(4.5.rem))
        }
    }
}

@Composable
private fun Bar(
    visible: Boolean,
    media: Boolean,
    drive: Boolean,
    playing: Boolean,
    positionMs: Long,
    durationMs: Long,
    hasTracks: Boolean,
    play: FocusRequester,
    onFocus: (Boolean) -> Unit,
    onMedia: (RemoteAction) -> Unit,
    onTracks: () -> Unit,
    onAudio: () -> Unit,
    onStop: () -> Unit,
    modifier: Modifier,
) {
    val shown by animateFloatAsState(if (visible) 1f else 0f, tween(if (visible) 460 else 320, easing = TvSpring), label = "bar")
    Column(
        modifier
            .fillMaxWidth()
            .graphicsLayer {
                alpha = shown.coerceIn(0f, 1f)
                translationY = 2.rem.toPx() * (1 - shown)
            }
            .background(BottomShade)
            .padding(start = 3.5.rem, end = 3.5.rem, top = 6.rem, bottom = 4.75.rem)
            .onFocusChanged { onFocus(it.hasFocus) },
    ) {
        if (media) {
            val progress = if (durationMs > 0) (positionMs.toFloat() / durationMs).coerceIn(0f, 1f) else 0f
            BoxWithConstraints(Modifier.fillMaxWidth().height(1.25.rem), contentAlignment = Alignment.CenterStart) {
                Box(Modifier.fillMaxWidth().height(0.5.rem).clip(CircleShape).background(Color.White.copy(alpha = 0.24f)))
                Box(Modifier.fillMaxWidth(progress).height(0.5.rem).clip(CircleShape).background(Brush.horizontalGradient(listOf(TvColors.primary, Color(0xFFFF9366)))))
                Box(Modifier.offset(x = maxWidth * progress - 0.625.rem).size(1.25.rem).background(Color.White, CircleShape))
            }
            Row(Modifier.padding(top = 1.rem, bottom = 1.5.rem)) {
                Text(clock(positionMs), style = TvType.body.copy(fontSize = 1.375.remSp, fontWeight = FontWeight.Medium, color = Color.White))
                Text(" / ${clock(durationMs)}", style = TvType.body.copy(fontSize = 1.375.remSp, fontWeight = FontWeight.Medium, color = Color.White.copy(alpha = 0.6f)))
            }
        }
        Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.Center, verticalAlignment = Alignment.CenterVertically) {
            if (media && drive) {
                BarButton("Voltar 10 s", Icons.Rounded.Replay10, visible, onClick = { onMedia(RemoteAction.Rewind) })
                BarButton(if (playing) "Pausar" else "Tocar", if (playing) Icons.Rounded.Pause else Icons.Rounded.PlayArrow, visible, big = true, modifier = Modifier.focusRequester(play), onClick = { onMedia(RemoteAction.PlayPause) })
                BarButton("Avançar 10 s", Icons.Rounded.Forward10, visible, onClick = { onMedia(RemoteAction.Forward) })
                Box(Modifier.padding(horizontal = 1.5.rem).width(1.dp).height(3.rem).background(Color.White.copy(alpha = 0.2f)))
            }
            if (media && hasTracks) BarButton("Legendas e áudio", Icons.Outlined.ClosedCaption, visible, onClick = onTracks)
            BarButton("Volumes", Icons.Rounded.Tune, visible, onClick = onAudio, modifier = if (media && drive) Modifier else Modifier.focusRequester(play))
            BarButton("Parar de espelhar", Icons.Rounded.CancelPresentation, visible, onClick = onStop)
        }
    }
}

@Composable
private fun BarButton(label: String, icon: ImageVector, visible: Boolean, onClick: () -> Unit, modifier: Modifier = Modifier, big: Boolean = false) {
    val interaction = remember { MutableInteractionSource() }
    val focused by interaction.collectIsFocusedAsState()
    val labelShown by animateFloatAsState(if (focused) 1f else 0f, tween(260, easing = TvSpring), label = "label")
    Box(Modifier.padding(horizontal = 0.875.rem), contentAlignment = Alignment.TopCenter) {
        TvButton(
            onClick = onClick,
            shape = CircleShape,
            // Hidden, the bar is out of the remote's way.
            modifier = modifier.size(if (big) 6.75.rem else 5.25.rem).focusProperties { canFocus = visible }.semantics { contentDescription = label },
            idle = Color.White.copy(alpha = 0.12f),
            interaction = interaction,
        ) { isFocused ->
            Icon(icon, null, tint = if (isFocused) Color(0xFF111111) else Color.White, modifier = Modifier.size(if (big) 3.5.rem else 2.75.rem))
        }
        Text(
            label,
            style = TvType.body.copy(fontSize = 1.125.remSp, fontWeight = FontWeight.Medium, color = Color.White),
            maxLines = 1,
            softWrap = false,
            modifier = Modifier
                .padding(top = (if (big) 6.75.rem else 5.25.rem) + 0.875.rem)
                .wrapUnbounded()
                .graphicsLayer {
                    alpha = labelShown.coerceIn(0f, 1f)
                    translationY = -0.5.rem.toPx() * (1 - labelShown)
                },
        )
    }
}

/** The label under a round button is wider than it: it centers on the button and spills both ways. */
private fun Modifier.wrapUnbounded() = this.then(Modifier.layout { measurable, constraints ->
    val placeable = measurable.measure(constraints.copy(minWidth = 0, maxWidth = Constraints.Infinity))
    layout(constraints.minWidth.coerceAtLeast(0), placeable.height) {
        placeable.place((constraints.minWidth - placeable.width) / 2, 0)
    }
})
