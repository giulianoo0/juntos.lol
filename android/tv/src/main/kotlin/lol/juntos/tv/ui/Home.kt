package lol.juntos.tv.ui

import android.graphics.BitmapFactory
import androidx.compose.foundation.Canvas
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.interaction.collectIsFocusedAsState
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.draw.clip
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import java.text.SimpleDateFormat
import java.util.Calendar
import java.util.Date
import java.util.Locale
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import lol.juntos.core.tv.TvAccount
import lol.juntos.core.tv.TvFriend
import lol.juntos.core.tv.TvService
import lol.juntos.design.Avatar
import lol.juntos.design.Wordmark
import lol.juntos.update.UpdateState
import lol.juntos.update.Updater

private const val FRIENDS_MS = 30_000L

enum class Where { Room, Juntos, Discord, Away }

fun whereOf(friend: TvFriend): Where = when {
    friend.presence.inRoom -> Where.Room
    friend.presence.online -> Where.Juntos
    friend.presence.discord != null && friend.presence.discord != "offline" -> Where.Discord
    else -> Where.Away
}

/** The friends worth showing, in a room first, then on juntos, then on Discord. */
fun shelfOf(friends: List<TvFriend>): List<TvFriend> = friends.filter { whereOf(it) != Where.Away }.sortedBy { whereOf(it).ordinal }

fun greeting(hour: Int, name: String): String = when {
    hour < 5 || hour >= 18 -> "Boa noite, $name"
    hour < 12 -> "Bom dia, $name"
    else -> "Boa tarde, $name"
}

private fun whereLabel(friend: TvFriend): String = when (whereOf(friend)) {
    Where.Room -> friend.presence.roomName?.let { "Em $it" } ?: "Numa sala"
    Where.Juntos -> "No juntos"
    else -> when (friend.presence.discord) {
        "idle" -> "Ausente no Discord"
        "dnd" -> "Não perturbe"
        else -> "No Discord"
    }
}

@Composable
private fun rememberNow(): Date {
    val now by produceState(Date()) {
        while (true) {
            delay(15_000)
            value = Date()
        }
    }
    return now
}

/** The TV at rest, as a TV's own home: the time and who it belongs to, a greeting, and the friends who are around. */
@Composable
fun HomeScreen(service: TvService, token: String, account: TvAccount, updater: Updater) {
    val now = rememberNow()
    var friends by remember { mutableStateOf<List<TvFriend>>(emptyList()) }
    LaunchedEffect(token) {
        while (true) {
            try {
                friends = shelfOf(service.friends(token))
            } catch (e: CancellationException) {
                throw e
            } catch (_: Exception) {
            }
            delay(FRIENDS_MS)
        }
    }
    val hour = Calendar.getInstance().apply { time = now }.get(Calendar.HOUR_OF_DAY)
    val time = remember(now) { SimpleDateFormat("HH:mm", Locale("pt", "BR")).format(now) }
    val firstName = account.nickname.substringBefore(' ')
    val alone = friends.isEmpty()

    Box(Modifier.fillMaxSize()) {
        Backdrop()
        Row(
            Modifier.fillMaxWidth().padding(start = 5.rem, end = 5.rem, top = 3.rem),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Wordmark(ink = TvColors.text.copy(alpha = 0.9f), arrow = TvColors.brand, modifier = Modifier.height(1.75.rem))
            Spacer(Modifier.weight(1f))
            UpdatePill(updater)
            Text(time, style = TvType.body.copy(fontSize = 2.remSp, fontWeight = FontWeight.SemiBold), modifier = Modifier.padding(end = 2.rem))
            Row(
                Modifier.clip(RoundedCornerShape(999.dp)).background(Color.White.copy(alpha = 0.07f)).padding(start = 0.375.rem, end = 1.25.rem, top = 0.375.rem, bottom = 0.375.rem),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Avatar(account.id.toString(), account.nickname, account.avatar, 22.dp)
                Text(account.nickname, style = TvType.body.copy(fontWeight = FontWeight.Medium), modifier = Modifier.padding(start = 0.75.rem))
            }
        }

        if (alone) {
            Column(Modifier.fillMaxSize().rise(60, from = 2f, scaleFrom = 1f), horizontalAlignment = Alignment.CenterHorizontally, verticalArrangement = Arrangement.Center) {
                Avatar(account.id.toString(), account.nickname, account.avatar, 150.dp)
                Spacer(Modifier.height(2.5.rem))
                Text(greeting(hour, firstName), style = TvType.display.copy(fontSize = 4.5.remSp))
            }
        } else {
            Row(
                Modifier.padding(start = 5.rem, end = 5.rem, top = 9.rem).rise(60, from = 2f, scaleFrom = 1f),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Avatar(account.id.toString(), account.nickname, account.avatar, 110.dp)
                Spacer(Modifier.width(3.rem))
                Text(greeting(hour, firstName), style = TvType.display.copy(fontSize = 4.5.remSp))
            }
            Column(Modifier.align(Alignment.BottomStart).padding(bottom = 4.5.rem)) {
                Text(
                    "Agora",
                    style = TvType.body.copy(fontSize = 1.5.remSp, fontWeight = FontWeight.SemiBold, color = TvColors.muted),
                    modifier = Modifier.padding(start = 5.rem, bottom = 1.5.rem).rise(100, from = 2f, scaleFrom = 1f),
                )
                Shelf(service, token, friends)
            }
        }
    }
}

@Composable
private fun Shelf(service: TvService, token: String, friends: List<TvFriend>) {
    val first = remember { FocusRequester() }
    LazyRow(
        contentPadding = androidx.compose.foundation.layout.PaddingValues(horizontal = 5.rem, vertical = 1.rem),
        horizontalArrangement = Arrangement.spacedBy(1.75.rem),
    ) {
        itemsIndexed(friends, key = { _, friend -> friend.id }) { index, friend ->
            FriendCard(
                service, token, friend,
                Modifier.rise(120 + index * 60, from = 1.5f, scaleFrom = 0.92f).then(if (index == 0) Modifier.focusRequester(first) else Modifier),
            )
        }
    }
    LaunchedEffect(friends.isNotEmpty()) { if (friends.isNotEmpty()) runCatching { first.requestFocus() } }
}

@Composable
private fun FriendCard(service: TvService, token: String, friend: TvFriend, modifier: Modifier) {
    val where = whereOf(friend)
    val picture by produceState<ImageBitmap?>(null, token, friend.id) {
        value = withContext(Dispatchers.IO) {
            service.discordAvatar(token, friend.id)?.let { bytes -> BitmapFactory.decodeByteArray(bytes, 0, bytes.size)?.asImageBitmap() }
        }
    }
    val interaction = remember { MutableInteractionSource() }
    val focused by interaction.collectIsFocusedAsState()
    TvButton(
        onClick = {},
        shape = RoundedCornerShape(1.75.rem),
        modifier = modifier.semantics { contentDescription = "${friend.nickname}, ${whereLabel(friend)}" },
        idle = Color(0xFF1E1E22).copy(alpha = 0.92f),
        focused = Color.White.copy(alpha = 0.14f),
        lift = 1.08f,
        interaction = interaction,
    ) {
        Box(
            Modifier
                .width(13.5.rem)
                .then(if (focused) Modifier.border(0.1875.rem, Color.White.copy(alpha = 0.92f), RoundedCornerShape(1.75.rem)) else Modifier),
        ) {
            Column(Modifier.fillMaxWidth().padding(top = 1.75.rem, bottom = 1.5.rem, start = 1.rem, end = 1.rem), horizontalAlignment = Alignment.CenterHorizontally) {
                Box {
                    val ring = when (where) {
                        Where.Juntos -> TvColors.juntos
                        Where.Room -> TvColors.brand
                        else -> Color.Transparent
                    }
                    Box(Modifier.border(0.25.rem, ring, CircleShape).padding(0.25.rem).alpha(if (where == Where.Discord) 0.75f else 1f)) {
                        Avatar(friend.id.toString(), friend.nickname, friend.avatar, 66.dp)
                    }
                    picture?.let { DiscordBadge(it, friend.presence.discord, Modifier.align(Alignment.BottomEnd).offset(0.875.rem, 0.625.rem)) }
                }
                Text(
                    friend.nickname,
                    style = TvType.body.copy(fontSize = 1.5.remSp, fontWeight = FontWeight.SemiBold),
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.padding(top = 1.25.rem),
                )
            }
            if (where == Where.Room) {
                Canvas(Modifier.align(Alignment.TopEnd).padding(1.rem).size(0.8.rem, 1.rem)) {
                    drawPath(Path().apply { moveTo(0f, 0f); lineTo(size.width, size.height / 2); lineTo(0f, size.height); close() }, TvColors.brand)
                }
            }
        }
    }
}

@Composable
private fun DiscordBadge(picture: ImageBitmap, status: String?, modifier: Modifier) {
    val dot = when (status) {
        "online" -> TvColors.juntos
        "idle" -> TvColors.idle
        "dnd" -> TvColors.dnd
        else -> Color(0xFF8E8E93)
    }
    Box(modifier.size(2.75.rem).background(TvColors.overlay, CircleShape).padding(0.125.rem)) {
        Image(picture, contentDescription = null, modifier = Modifier.fillMaxSize().clip(CircleShape))
        Canvas(Modifier.align(Alignment.BottomEnd).offset(0.1875.rem, 0.1875.rem).size(1.rem)) {
            drawCircle(TvColors.overlay, radius = size.minDimension / 2 + 0.1875.rem.toPx())
            drawCircle(dot, center = Offset(size.width / 2, size.height / 2))
        }
    }
}

/** "Atualizar para X" while a newer build waits on the `android-tv` release; the remote reaches it with ↑. */
@Composable
private fun UpdatePill(updater: Updater) {
    val state by updater.state.collectAsState()
    val scope = rememberCoroutineScope()
    val label = when (val now = state) {
        is UpdateState.Available -> "Atualizar para ${now.release.versionName}"
        is UpdateState.Downloading -> "Baixando ${(now.fraction * 100).toInt()}%"
        is UpdateState.Installing -> "Instalando"
        else -> return
    }
    TvButton(
        onClick = { scope.launch { updater.install() } },
        shape = RoundedCornerShape(999.dp),
        modifier = Modifier.padding(end = 2.rem),
        idle = TvColors.brand.copy(alpha = 0.18f),
        lift = 1.06f,
    ) { focused ->
        Text(
            label,
            style = TvType.body.copy(fontWeight = FontWeight.SemiBold, color = if (focused) Color(0xFF111111) else TvColors.text),
            modifier = Modifier.padding(horizontal = 1.5.rem, vertical = 0.75.rem),
        )
    }
}
