package lol.juntos.core.tv

import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.OkHttpClient
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import java.util.concurrent.LinkedBlockingQueue
import java.util.concurrent.TimeUnit

class TvServiceTest {
    @get:Rule val server = MockWebServer()
    private val service get() = HttpTvService(server.url("/").toString(), OkHttpClient())

    @Test
    fun `a code is asked with a post and polled until linked`() = runBlocking {
        server.enqueue(MockResponse().setBody("""{"pairId":"p1","code":"ABCDEFGH","expiresAt":"2026-11-22T10:00:00Z"}"""))
        server.enqueue(MockResponse().setBody("""{"status":"pending"}"""))
        server.enqueue(MockResponse().setBody("""{"status":"linked","token":"tok","device":{"id":"d1","name":"Sala"},"account":{"id":7,"nickname":"Ana"}}"""))
        val codes = mutableListOf<Pairing?>()
        val linked = service.pairUntilLinked({ codes += it }, pollMs = 1)
        assertEquals(PairStatus.Linked("tok", TvDevice("d1", "Sala"), TvAccount(7, "Ana")), linked)
        assertEquals(listOf("ABCDEFGH"), codes.map { it?.code })
        assertEquals("POST /api/tv/pair", server.takeRequest().let { "${it.method} ${it.path}" })
        assertEquals("/api/tv/pair/p1", server.takeRequest().path)
    }

    @Test
    fun `a code the server forgot is swapped for a new one`() = runBlocking {
        server.enqueue(MockResponse().setBody("""{"pairId":"p1","code":"AAAAAAAA"}"""))
        server.enqueue(MockResponse().setResponseCode(404))
        server.enqueue(MockResponse().setBody("""{"pairId":"p2","code":"BBBBBBBB"}"""))
        server.enqueue(MockResponse().setBody("""{"status":"linked","token":"tok","device":{"id":"d1"},"account":{"id":7,"nickname":"Ana"}}"""))
        val codes = mutableListOf<String?>()
        service.pairUntilLinked({ codes += it?.code }, pollMs = 1)
        assertEquals(listOf("AAAAAAAA", "BBBBBBBB"), codes)
    }

    @Test
    fun `the token goes as a bearer, and a 401 is a revoked token`() = runBlocking {
        server.enqueue(MockResponse().setBody("""{"device":{"id":"d1","name":"Sala"},"account":{"id":7,"nickname":"Ana","avatar":"gato"}}"""))
        server.enqueue(MockResponse().setResponseCode(401))
        assertEquals(TvMe.Signed(TvAccount(7, "Ana", "gato"), TvDevice("d1", "Sala")), service.me("tok"))
        assertEquals("Bearer tok", server.takeRequest().getHeader("Authorization"))
        assertEquals(TvMe.Revoked, service.me("tok"))
    }

    @Test
    fun `friends come with where they are, and a missing picture is null`() = runBlocking {
        server.enqueue(MockResponse().setBody("""{"friends":[{"id":8,"nickname":"Bia","avatar":"","presence":{"inRoom":true,"roomName":"Filme","discord":"idle"}}]}"""))
        server.enqueue(MockResponse().setBody("png"))
        server.enqueue(MockResponse().setResponseCode(404))
        val friends = service.friends("tok")
        assertEquals(TvPresence(inRoom = true, roomName = "Filme", discord = "idle"), friends.single().presence)
        assertArrayEquals("png".toByteArray(), service.discordAvatar("tok", 8))
        assertNull(service.discordAvatar("tok", 9))
        server.takeRequest()
        assertEquals("/api/tv/friends/8/discord-avatar", server.takeRequest().path)
    }

    @Test
    fun `the channel opens with the token, reads casts and says where the TV is`() {
        val frames = LinkedBlockingQueue<String>()
        val ends = LinkedBlockingQueue<WebSocket>()
        server.enqueue(MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) { ends += webSocket }
            override fun onMessage(webSocket: WebSocket, text: String) { frames += text }
        }))
        val heard = LinkedBlockingQueue<TvMessage>()
        val opened = LinkedBlockingQueue<Unit>()
        val channel = SocketTvChannel(server.url("/").toString(), OkHttpClient(), "tok", object : TvChannelListener {
            override fun onOpen() { opened += Unit }
            override fun onMessage(message: TvMessage) { heard += message }
            override fun onRefused() = Unit
        })
        try {
            assertEquals("tok", server.takeRequest(5, TimeUnit.SECONDS)!!.requestUrl!!.queryParameter("token"))
            opened.poll(5, TimeUnit.SECONDS)!!
            val end = ends.poll(5, TimeUnit.SECONDS)!!
            end.send("""{"type":"cast","roomId":"R1","ticket":"t1"}""")
            end.send("""{"type":"mix","mix":{"media":0.5,"people":{"m1":0}}}""")
            assertEquals(TvMessage.Cast("R1", "t1"), heard.poll(5, TimeUnit.SECONDS))
            assertEquals(TvMessage.MixChanged(Mix(0.5, mapOf("m1" to 0.0))), heard.poll(5, TimeUnit.SECONDS))
            assertTrue(channel.sendState(null))
            assertTrue(channel.sendMix(Mix()))
            val state = Json.parseToJsonElement(frames.poll(5, TimeUnit.SECONDS)!!).jsonObject
            assertEquals("state", state["type"]!!.jsonPrimitive.content)
            assertTrue("roomId null says the TV left", state.containsKey("roomId"))
            val mix = Json.parseToJsonElement(frames.poll(5, TimeUnit.SECONDS)!!).jsonObject["mix"]!!.jsonObject
            assertEquals("1.0", mix["media"]!!.jsonPrimitive.content)
        } finally {
            channel.close()
        }
    }
}
