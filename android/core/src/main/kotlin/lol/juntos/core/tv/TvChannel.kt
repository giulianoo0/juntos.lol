package lol.juntos.core.tv

import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import lol.juntos.core.JuntosJson
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import java.util.concurrent.Executors
import java.util.concurrent.ScheduledFuture
import java.util.concurrent.TimeUnit
import kotlin.math.min
import kotlin.random.Random

/** What the server pushes down `/ws/tv`. */
sealed interface TvMessage {
    data class Cast(val roomId: String, val ticket: String) : TvMessage
    data object Stop : TvMessage
    data class MixChanged(val mix: Mix) : TvMessage
    data object Revoked : TvMessage
}

interface TvChannelListener {
    /** Each time the socket opens, the first time and after every drop. */
    fun onOpen()
    fun onMessage(message: TvMessage)

    /** A socket turned away before it opened: the token may be gone. */
    fun onRefused()
}

interface TvChannel {
    /** False while the socket is down; nothing is queued. */
    fun sendState(roomId: String?): Boolean
    fun sendMix(mix: Mix): Boolean
    fun close()
}

fun interface TvChannelFactory {
    fun open(token: String, listener: TvChannelListener): TvChannel
}

internal fun parseTvMessage(text: String): TvMessage? {
    val body = runCatching { JuntosJson.decodeFromString<Inbound>(text) }.getOrNull() ?: return null
    return when (body.type) {
        "cast" -> if (body.roomId != null && body.ticket != null) TvMessage.Cast(body.roomId, body.ticket) else null
        "stop" -> TvMessage.Stop
        "mix" -> body.mix?.let { TvMessage.MixChanged(it) }
        "revoked" -> TvMessage.Revoked
        else -> null
    }
}

private val MixJson = Json(JuntosJson) { encodeDefaults = true }

@Serializable
private class Inbound(val type: String, val roomId: String? = null, val ticket: String? = null, val mix: Mix? = null)

/**
 * web/src/tv/channel.ts on OkHttp: the TV's own socket, back by itself after a drop, waiting
 * longer each time (0.5 s to 8 s), until closed.
 */
class SocketTvChannel(
    baseUrl: String,
    private val client: OkHttpClient,
    token: String,
    private val listener: TvChannelListener,
    private val minMs: Long = 500,
    private val maxMs: Long = 8_000,
) : TvChannel {
    private val url = baseUrl.toHttpUrl().newBuilder().encodedPath("/ws/tv").addQueryParameter("token", token).build()
    private val timer = Executors.newSingleThreadScheduledExecutor { Thread(it, "tv-channel").apply { isDaemon = true } }
    private val lock = Any()
    private var socket: WebSocket? = null
    private var opened = false
    private var closed = false
    private var attempt = 0
    private var retry: ScheduledFuture<*>? = null

    init {
        connect()
    }

    private fun connect() = synchronized(lock) {
        if (closed) return
        opened = false
        socket = client.newWebSocket(Request.Builder().url(url).build(), Listener())
    }

    private inner class Listener : WebSocketListener() {
        override fun onOpen(webSocket: WebSocket, response: Response) {
            synchronized(lock) {
                if (webSocket !== socket) return
                opened = true
                attempt = 0
            }
            listener.onOpen()
        }

        override fun onMessage(webSocket: WebSocket, text: String) {
            if (webSocket !== socket) return
            parseTvMessage(text)?.let(listener::onMessage)
        }

        override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
            webSocket.close(1000, null)
        }

        override fun onClosed(webSocket: WebSocket, code: Int, reason: String) = dropped(webSocket)

        override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) = dropped(webSocket)
    }

    private fun dropped(webSocket: WebSocket) {
        val refused: Boolean
        synchronized(lock) {
            if (closed || webSocket !== socket) return
            socket = null
            refused = !opened
            val backoff = min(minMs shl min(attempt, 16), maxMs)
            attempt += 1
            retry = timer.schedule(::connect, (backoff * (0.75 + Random.nextDouble() * 0.5)).toLong(), TimeUnit.MILLISECONDS)
        }
        if (refused) listener.onRefused()
    }

    override fun sendState(roomId: String?): Boolean = send(buildJsonObject {
        put("type", JsonPrimitive("state"))
        put("roomId", roomId?.let(::JsonPrimitive) ?: JsonNull)
    }.toString())

    override fun sendMix(mix: Mix): Boolean = send(buildJsonObject {
        put("type", JsonPrimitive("mix"))
        // The server reads a missing media as 0: defaults go out too.
        put("mix", MixJson.encodeToJsonElement(Mix.serializer(), mix))
    }.toString())

    private fun send(text: String): Boolean = synchronized(lock) {
        val live = socket?.takeIf { opened } ?: return false
        live.send(text)
    }

    override fun close() {
        synchronized(lock) {
            closed = true
            retry?.cancel(false)
            socket?.close(1000, null)
            socket = null
        }
        timer.shutdown()
    }
}

class SocketTvChannelFactory(private val baseUrl: String, private val client: OkHttpClient) : TvChannelFactory {
    override fun open(token: String, listener: TvChannelListener): TvChannel = SocketTvChannel(baseUrl, client, token, listener)
}
