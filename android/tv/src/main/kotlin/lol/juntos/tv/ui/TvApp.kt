package lol.juntos.tv.ui

import androidx.activity.compose.BackHandler
import androidx.compose.animation.AnimatedContent
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.togetherWith
import androidx.compose.animation.core.tween
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.height
import androidx.compose.material3.ProvideTextStyle
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.animation.core.Animatable
import lol.juntos.core.tv.TvSession
import lol.juntos.design.JuntosTheme
import lol.juntos.design.LocalMotionEnabled
import lol.juntos.design.Wordmark
import lol.juntos.tv.TvGraph

/** Which screen a session shows; a new cast is a new room, so the room is keyed by it. */
private fun screenOf(session: TvSession): Any = when (session) {
    TvSession.Pairing -> "pairing"
    is TvSession.Checking -> "checking"
    is TvSession.Waiting -> "home"
    is TvSession.Room -> "room:${session.roomId}:${session.ticket}"
}

/** The TV's app (TvApp.tsx): the dark ground, Back's question, and the screen the session is on. */
@Composable
fun TvApp(graph: TvGraph, onExit: () -> Unit) {
    JuntosTheme(dark = true) {
        ProvideTextStyle(TvType.body) {
            val session by graph.link.session.collectAsState()
            val mix by graph.link.mix.collectAsState()
            var confirm by remember { mutableStateOf(false) }
            val roomBack = remember { RoomBack() }
            val inRoom = session is TvSession.Room

            // Registered first, so the room's and the panels' own Back go before it.
            BackHandler(enabled = !confirm) {
                if (!(inRoom && roomBack.handle())) confirm = true
            }

            Box(Modifier.fillMaxSize().background(TvColors.splash)) {
                AnimatedContent(
                    targetState = session,
                    contentKey = ::screenOf,
                    transitionSpec = { fadeIn(tween(320)) togetherWith fadeOut(tween(220)) },
                    label = "screen",
                ) { current ->
                    when (current) {
                        TvSession.Pairing -> PairingScreen(graph.service, graph.baseUrl) { graph.link.linked(it.token, it.account, it.device) }
                        is TvSession.Checking -> Splash()
                        is TvSession.Waiting -> HomeScreen(graph.service, current.token, current.account, graph.updater)
                        is TvSession.Room -> TvRoom(
                            graph = graph,
                            cast = current,
                            mix = mix,
                            onMix = graph.link::changeMix,
                            onClosed = { graph.link.roomClosed(current.roomId) },
                            back = roomBack,
                        )
                    }
                }
                if (confirm) {
                    ConfirmLeave(
                        title = if (inRoom) "Parar de espelhar?" else "Sair do juntos?",
                        leave = if (inRoom) "Parar de espelhar" else "Sair",
                        onStay = { confirm = false },
                        onLeave = {
                            confirm = false
                            val now = session
                            if (now is TvSession.Room) graph.link.roomClosed(now.roomId) else onExit()
                        },
                    )
                }
            }
        }
    }
}

/** The same ground and mark as the system's splash, breathing while the kept token is checked. */
@Composable
private fun Splash() {
    val moving = LocalMotionEnabled.current
    val glow = remember { Animatable(0.55f) }
    LaunchedEffect(moving) {
        if (!moving) return@LaunchedEffect glow.snapTo(1f)
        while (true) {
            glow.animateTo(1f, tween(1600))
            glow.animateTo(0.55f, tween(1600))
        }
    }
    Box(Modifier.fillMaxSize().background(TvColors.splash), contentAlignment = Alignment.Center) {
        Wordmark(ink = TvColors.text, arrow = TvColors.brand, modifier = Modifier.height(3.rem).graphicsLayer { alpha = glow.value; scaleX = 0.98f + 0.02f * glow.value; scaleY = scaleX })
    }
}
