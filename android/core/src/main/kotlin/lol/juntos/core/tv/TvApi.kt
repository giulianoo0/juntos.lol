package lol.juntos.core.tv

import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.serialization.Serializable
import lol.juntos.core.JuntosJson
import lol.juntos.core.api.reply
import okhttp3.Call
import okhttp3.Callback
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import java.io.IOException

// web/src/tv/api.ts: the TV's side of the server, linking by code and the token that stands for it.

@Serializable
data class TvAccount(val id: Long, val nickname: String, val avatar: String = "")

@Serializable
data class TvDevice(val id: String, val name: String = "")

/** [code] is eight letters of the room-code alphabet, shown `ABCD-EFGH`. */
@Serializable
data class Pairing(val pairId: String, val code: String, val expiresAt: String = "")

sealed interface PairStatus {
    data object Pending : PairStatus
    data class Linked(val token: String, val device: TvDevice, val account: TvAccount) : PairStatus

    /** The code ran out, or its token was already handed over. */
    data object Expired : PairStatus
}

/** What /api/tv/me says of a kept token. */
sealed interface TvMe {
    data class Signed(val account: TvAccount, val device: TvDevice) : TvMe
    data object Revoked : TvMe
}

@Serializable
data class TvPresence(
    val online: Boolean = false,
    val discord: String? = null,
    val inRoom: Boolean = false,
    val roomId: String? = null,
    val roomName: String? = null,
)

@Serializable
data class TvFriend(val id: Long, val nickname: String, val avatar: String = "", val presence: TvPresence = TvPresence())

fun formatCode(code: String): String = if (code.length == 8) "${code.take(4)}-${code.drop(4)}" else code

/** What the QR opens on the phone: the page that links this code to its account. */
fun linkUrl(baseUrl: String, code: String): String =
    baseUrl.toHttpUrl().newBuilder().encodedPath("/tv/vincular").addQueryParameter("c", code).build().toString()

interface TvService {
    suspend fun startPairing(): Pairing
    suspend fun pairStatus(pairId: String): PairStatus

    /** Throws on anything but an answer or a revoked token: the caller asks again later. */
    suspend fun me(token: String): TvMe
    suspend fun friends(token: String): List<TvFriend>

    /** A friend's Discord picture, or null when they have none. */
    suspend fun discordAvatar(token: String, friendId: Long): ByteArray?
}

class HttpTvService(baseUrl: String, private val client: OkHttpClient) : TvService {
    private val base = baseUrl.toHttpUrl()

    override suspend fun startPairing(): Pairing {
        val reply = client.newCall(Request.Builder().url(url("api", "tv", "pair")).post(ByteArray(0).toRequestBody()).build()).reply()
        if (!reply.ok) throw IOException("pair failed: ${reply.status}")
        return JuntosJson.decodeFromString(reply.body)
    }

    override suspend fun pairStatus(pairId: String): PairStatus {
        val reply = client.newCall(Request.Builder().url(url("api", "tv", "pair", pairId)).header("Cache-Control", "no-store").build()).reply()
        if (reply.status == 404) return PairStatus.Expired
        if (!reply.ok) throw IOException("pair status failed: ${reply.status}")
        val body = JuntosJson.decodeFromString<PairStatusBody>(reply.body)
        return when (body.status) {
            "linked" -> if (body.token != null && body.device != null && body.account != null) PairStatus.Linked(body.token, body.device, body.account) else PairStatus.Pending
            "expired" -> PairStatus.Expired
            else -> PairStatus.Pending
        }
    }

    override suspend fun me(token: String): TvMe {
        val reply = client.newCall(signed(url("api", "tv", "me"), token)).reply()
        if (reply.status == 401) return TvMe.Revoked
        if (!reply.ok) throw IOException("tv me failed: ${reply.status}")
        val body = JuntosJson.decodeFromString<MeBody>(reply.body)
        return TvMe.Signed(body.account, body.device)
    }

    override suspend fun friends(token: String): List<TvFriend> {
        val reply = client.newCall(signed(url("api", "tv", "friends"), token)).reply()
        if (!reply.ok) throw IOException("tv friends failed: ${reply.status}")
        return JuntosJson.decodeFromString<FriendsBody>(reply.body).friends
    }

    override suspend fun discordAvatar(token: String, friendId: Long): ByteArray? {
        val call = client.newCall(signed(url("api", "tv", "friends", friendId.toString(), "discord-avatar"), token))
        return suspendCancellableCoroutine { continuation ->
            continuation.invokeOnCancellation { call.cancel() }
            call.enqueue(object : Callback {
                override fun onFailure(call: Call, e: IOException) = continuation.resumeWith(Result.success(null))
                override fun onResponse(call: Call, response: Response) {
                    val bytes = runCatching { response.use { if (it.isSuccessful) it.body?.bytes() else null } }.getOrNull()
                    continuation.resumeWith(Result.success(bytes))
                }
            })
        }
    }

    private fun url(vararg segments: String): HttpUrl = base.newBuilder().apply { segments.forEach(::addPathSegment) }.build()

    private fun signed(url: HttpUrl, token: String) =
        Request.Builder().url(url).header("Authorization", "Bearer $token").header("Cache-Control", "no-store").build()

    @Serializable
    private class PairStatusBody(val status: String, val token: String? = null, val device: TvDevice? = null, val account: TvAccount? = null)

    @Serializable
    private class MeBody(val device: TvDevice, val account: TvAccount)

    @Serializable
    private class FriendsBody(val friends: List<TvFriend> = emptyList())
}
