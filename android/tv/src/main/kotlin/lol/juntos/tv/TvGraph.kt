package lol.juntos.tv

import android.app.Application
import android.content.Context
import android.os.Build
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import lol.juntos.core.api.HttpJuntosApi
import lol.juntos.core.api.MemoryCookieStorage
import lol.juntos.core.api.PersistentCookieJar
import lol.juntos.core.api.juntosHttpClient
import lol.juntos.core.sync.SocketSyncSessionFactory
import lol.juntos.core.tv.HttpTvService
import lol.juntos.core.tv.SocketTvChannelFactory
import lol.juntos.core.tv.TokenStore
import lol.juntos.core.tv.TvLink
import lol.juntos.player.Media3Player
import lol.juntos.player.PlayerFactory
import lol.juntos.update.GithubUpdater
import lol.juntos.update.TV_MANIFEST_URL

private class PrefsTokenStore(context: Context) : TokenStore {
    private val preferences = context.getSharedPreferences("juntos.tv", Context.MODE_PRIVATE)
    override fun load(): String? = preferences.getString("token", null)
    override fun save(token: String?) = preferences.edit().apply { if (token == null) remove("token") else putString("token", token) }.apply()
}

/**
 * The TV's pieces: one OkHttp client for the API, the sockets and the media. The token is the
 * whole credential, so no cookie needs to outlive the process.
 */
class TvGraph(context: Context, val baseUrl: String = BuildConfig.BASE_URL) {
    private val app = context.applicationContext
    // "Android" and "TV" in the agent are what the server's telemetry counts it by.
    val client = juntosHttpClient(
        PersistentCookieJar(MemoryCookieStorage()),
        "${System.getProperty("http.agent") ?: "Android"} AndroidTV JuntosTV/${BuildConfig.VERSION_NAME} (${Build.MODEL})",
    ).newBuilder().pingInterval(20, TimeUnit.SECONDS).build()
    val service = HttpTvService(baseUrl, client)
    val link = TvLink(service, SocketTvChannelFactory(baseUrl, client), PrefsTokenStore(app), CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate))
    private val api = HttpJuntosApi(baseUrl, client)
    val sessions = SocketSyncSessionFactory(baseUrl, client, api)
    val players = PlayerFactory { Media3Player(app, client) }
    val updater = GithubUpdater(app, client, TV_MANIFEST_URL)
}

class TvApplication : Application() {
    val graph by lazy { TvGraph(this) }
}
