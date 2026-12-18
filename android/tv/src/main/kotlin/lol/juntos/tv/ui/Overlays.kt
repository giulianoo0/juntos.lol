package lol.juntos.tv.ui

import androidx.activity.compose.BackHandler
import androidx.compose.animation.core.Animatable
import androidx.compose.foundation.background
import androidx.compose.foundation.focusable
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.interaction.collectIsFocusedAsState
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Movie
import androidx.compose.material.icons.rounded.Check
import androidx.compose.material.icons.rounded.Close
import androidx.compose.material3.Icon
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.TransformOrigin
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.input.key.KeyEventType
import androidx.compose.ui.input.key.onKeyEvent
import androidx.compose.ui.input.key.type
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import kotlin.math.ceil
import kotlinx.coroutines.delay
import lol.juntos.design.JuntosMotion
import lol.juntos.design.LocalMotionEnabled
import lol.juntos.player.TrackOption
import lol.juntos.tv.RemoteAction
import lol.juntos.tv.remoteAction

/** Born from [origin] at scale 0 and settling on the site's spring pop, as every popover of the site. */
@Composable
fun Modifier.popIn(origin: TransformOrigin): Modifier {
    val moving = LocalMotionEnabled.current
    val progress = remember { Animatable(if (moving) 0f else 1f) }
    LaunchedEffect(Unit) { if (moving) progress.animateTo(1f, androidx.compose.animation.core.tween(JuntosMotion.POP_MS, easing = JuntosMotion.SpringPop)) }
    return graphicsLayer {
        val p = progress.value
        transformOrigin = origin
        scaleX = p
        scaleY = p
        alpha = p.coerceIn(0f, 1f)
    }
}

private fun requestSafely(focus: FocusRequester) = runCatching { focus.requestFocus() }

/** The question Back asks at the top: the focus starts on staying, so a second press never leaves by accident. */
@Composable
fun ConfirmLeave(title: String, leave: String, onStay: () -> Unit, onLeave: () -> Unit) {
    val stay = remember { FocusRequester() }
    BackHandler(onBack = onStay)
    LaunchedEffect(Unit) { requestSafely(stay) }
    Box(Modifier.fillMaxSize().background(Color.Black.copy(alpha = 0.4f)), contentAlignment = Alignment.Center) {
        Column(
            Modifier
                .popIn(TransformOrigin.Center)
                .widthIn(min = 36.rem)
                .background(TvColors.overlay, RoundedCornerShape(2.5.rem))
                .padding(3.rem),
            horizontalAlignment = Alignment.CenterHorizontally,
        ) {
            Text(title, style = TvType.display.copy(fontSize = 2.5.remSp, letterSpacing = TvType.display.letterSpacing), textAlign = TextAlign.Center)
            Spacer(Modifier.height(2.rem))
            Row(horizontalArrangement = Arrangement.spacedBy(1.25.rem)) {
                ConfirmButton("Continuar", danger = false, onClick = onStay, modifier = Modifier.focusRequester(stay))
                ConfirmButton(leave, danger = true, onClick = onLeave)
            }
        }
    }
}

@Composable
private fun ConfirmButton(label: String, danger: Boolean, onClick: () -> Unit, modifier: Modifier = Modifier) {
    TvButton(
        onClick = onClick,
        shape = RoundedCornerShape(999.dp),
        modifier = modifier.heightIn(min = 4.5.rem).widthIn(min = 15.rem),
        focused = if (danger) TvColors.danger else Color.White,
        lift = 1.06f,
    ) { focused ->
        Text(
            label,
            style = TvType.body.copy(fontSize = 1.5.remSp, fontWeight = FontWeight.Medium, color = if (focused && !danger) Color(0xFF111111) else Color.White),
            modifier = Modifier.padding(horizontal = 1.75.rem, vertical = 1.25.rem),
        )
    }
}

/** The room closes when nobody answers: the time left, and staying is one press away. */
@Composable
fun StillThere(deadlineMs: Long, serverOffsetMs: Long, onStay: () -> Unit, onExpired: () -> Unit) {
    var left by remember { mutableLongStateOf(deadlineMs - (System.currentTimeMillis() + serverOffsetMs)) }
    LaunchedEffect(deadlineMs, serverOffsetMs) {
        while (true) {
            left = deadlineMs - (System.currentTimeMillis() + serverOffsetMs)
            if (left <= 0) return@LaunchedEffect onExpired()
            delay(250)
        }
    }
    val stay = remember { FocusRequester() }
    LaunchedEffect(Unit) { requestSafely(stay) }
    Box(Modifier.fillMaxSize().background(Color.Black.copy(alpha = 0.4f)), contentAlignment = Alignment.Center) {
        Column(
            Modifier.popIn(TransformOrigin.Center).widthIn(min = 36.rem).background(TvColors.overlay, RoundedCornerShape(2.5.rem)).padding(3.rem),
            horizontalAlignment = Alignment.CenterHorizontally,
        ) {
            Text("Ainda está aí?", style = TvType.display.copy(fontSize = 2.5.remSp))
            Text("${ceil(left.coerceAtLeast(0) / 1000.0).toInt()} s", style = TvType.mono.copy(fontSize = 3.remSp, color = TvColors.muted), modifier = Modifier.padding(vertical = 1.5.rem))
            ConfirmButton("Continuar", danger = false, onClick = onStay, modifier = Modifier.focusRequester(stay))
        }
    }
}

@Composable
private fun Panel(title: String, onClose: () -> Unit, content: @Composable () -> Unit) {
    BackHandler(onBack = onClose)
    Box(Modifier.fillMaxSize().padding(top = 1.5.rem, bottom = 1.5.rem, end = 2.rem), contentAlignment = Alignment.TopEnd) {
        Column(
            Modifier
                .popIn(TransformOrigin(1f, 0f))
                .width(30.rem)
                .fillMaxHeight()
                .background(TvColors.overlay, RoundedCornerShape(1.75.rem))
                .padding(1.25.rem)
                .verticalScroll(rememberScrollState()),
        ) {
            Row(Modifier.fillMaxWidth().padding(bottom = 1.rem), verticalAlignment = Alignment.CenterVertically) {
                Text(title, style = TvType.display.copy(fontSize = 1.75.remSp), modifier = Modifier.weight(1f).padding(start = 0.5.rem))
                TvButton(onClick = onClose, shape = CircleShape, modifier = Modifier.size(3.5.rem).semantics { contentDescription = "Fechar" }, lift = 1.08f) { focused ->
                    Icon(Icons.Rounded.Close, null, tint = if (focused) Color(0xFF111111) else TvColors.text, modifier = Modifier.size(1.75.rem))
                }
            }
            content()
        }
    }
}

/** How loud the TV plays the media, the same mix the phone that mirrored sees. ← → turn it. */
@Composable
fun AudioPanel(media: Double, onMedia: (Double) -> Unit, onClose: () -> Unit) {
    val first = remember { FocusRequester() }
    LaunchedEffect(Unit) { requestSafely(first) }
    Panel("Volumes", onClose) {
        Level(
            label = "Mídia",
            value = media,
            onChange = onMedia,
            icon = { Icon(Icons.Outlined.Movie, null, tint = TvColors.text, modifier = Modifier.size(2.rem)) },
            modifier = Modifier.focusRequester(first),
        )
    }
}

private const val STEP = 0.05

@Composable
private fun Level(label: String, value: Double, onChange: (Double) -> Unit, icon: @Composable () -> Unit, modifier: Modifier = Modifier) {
    val interaction = remember { MutableInteractionSource() }
    val focused by interaction.collectIsFocusedAsState()
    Row(
        modifier
            .fillMaxWidth()
            .heightIn(min = 4.rem)
            .clip(RoundedCornerShape(1.rem))
            .background(if (focused) Color.White.copy(alpha = 0.07f) else Color.Transparent)
            .onKeyEvent { event ->
                if (event.type != KeyEventType.KeyDown) return@onKeyEvent false
                when (remoteAction(event.nativeKeyEvent.keyCode)) {
                    RemoteAction.Left -> { onChange((value - STEP).coerceAtLeast(0.0)); true }
                    RemoteAction.Right -> { onChange((value + STEP).coerceAtMost(1.0)); true }
                    else -> false
                }
            }
            .focusable(interactionSource = interaction)
            .semantics { contentDescription = "$label ${(value * 100).toInt()}%" }
            .padding(horizontal = 0.5.rem),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Box(Modifier.size(3.25.rem), contentAlignment = Alignment.Center) { icon() }
        Text(label, style = TvType.body, maxLines = 1, overflow = TextOverflow.Ellipsis, modifier = Modifier.weight(1f).padding(horizontal = 0.75.rem))
        Box(Modifier.width(11.rem).height(1.5.rem), contentAlignment = Alignment.CenterStart) {
            Box(Modifier.fillMaxWidth().height(0.5.rem).clip(CircleShape).background(Color(0xFF3D3F40)))
            Box(Modifier.fillMaxWidth(value.toFloat()).height(0.5.rem).clip(CircleShape).background(TvColors.primary))
            Box(
                Modifier
                    .padding(start = (11.rem - 1.5.rem) * value.toFloat())
                    .size(1.5.rem)
                    .background(Color.White, CircleShape),
            )
        }
    }
}

/** A group of choices the player offers: the subtitles (off among them) or the dubs. */
data class TrackGroup(val label: String, val options: List<TrackOption>, val pick: (TrackOption) -> Unit)

/** The player's subtitles and audio as rows for the remote: ↑ ↓ walk them, OK picks one. */
@Composable
fun TrackPanel(groups: List<TrackGroup>, onClose: () -> Unit) {
    val current = remember { FocusRequester() }
    LaunchedEffect(Unit) { requestSafely(current) }
    var focusGiven = false
    Panel("Legendas e áudio", onClose) {
        groups.filter { it.options.isNotEmpty() }.forEachIndexed { index, group ->
            if (index > 0) Spacer(Modifier.height(1.25.rem))
            Text(group.label, style = TvType.label.copy(letterSpacing = TvType.body.letterSpacing), modifier = Modifier.padding(start = 1.rem, bottom = 0.5.rem))
            group.options.forEach { option ->
                val takesFocus = !focusGiven && option.selected
                if (takesFocus) focusGiven = true
                TrackRow(option, onClick = { group.pick(option) }, modifier = if (takesFocus) Modifier.focusRequester(current) else Modifier)
            }
        }
    }
}

@Composable
private fun TrackRow(option: TrackOption, onClick: () -> Unit, modifier: Modifier) {
    TvButton(
        onClick = onClick,
        shape = RoundedCornerShape(1.rem),
        modifier = modifier.fillMaxWidth().padding(bottom = 0.25.rem),
        idle = Color.Transparent,
        lift = 1.02f,
    ) { focused ->
        Row(Modifier.fillMaxWidth().heightIn(min = 3.5.rem).padding(horizontal = 1.rem), verticalAlignment = Alignment.CenterVertically) {
            val ink = if (focused) Color(0xFF111111) else TvColors.text
            Text(
                option.label,
                style = TvType.body.copy(fontSize = 1.375.remSp, fontWeight = if (option.selected) FontWeight.SemiBold else FontWeight.Normal, color = ink),
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
                modifier = Modifier.weight(1f),
            )
            if (option.selected) Icon(Icons.Rounded.Check, null, tint = ink, modifier = Modifier.size(2.rem))
        }
    }
}

/** The top and bottom shades the bar's text sits on. */
val TopShade = Brush.verticalGradient(listOf(Color.Black.copy(alpha = 0.7f), Color.Transparent))
val BottomShade = Brush.verticalGradient(listOf(Color.Transparent, Color.Black.copy(alpha = 0.82f)))
