package lol.juntos.core.tv

import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

@OptIn(ExperimentalCoroutinesApi::class)
class TvLinkTest {
    private val account = TvAccount(7, "Ana")
    private val device = TvDevice("d1", "Sala")

    private class Store(var token: String?) : TokenStore {
        override fun load() = token
        override fun save(token: String?) { this.token = token }
    }

    private class FakeService(val answers: ArrayDeque<Any>) : TvService {
        var asked = 0
        override suspend fun startPairing() = error("unused")
        override suspend fun pairStatus(pairId: String) = error("unused")
        override suspend fun me(token: String): TvMe {
            asked += 1
            return when (val next = answers.removeFirst()) {
                is TvMe -> next
                else -> throw java.io.IOException("offline")
            }
        }
        override suspend fun friends(token: String) = emptyList<TvFriend>()
        override suspend fun discordAvatar(token: String, friendId: Long): ByteArray? = null
    }

    private class FakeChannels : TvChannelFactory {
        val sent = mutableListOf<String>()
        var listener: TvChannelListener? = null
        var openedWith: String? = null
        var closed = 0
        override fun open(token: String, listener: TvChannelListener): TvChannel {
            openedWith = token
            this.listener = listener
            return object : TvChannel {
                override fun sendState(roomId: String?): Boolean { sent += "state:$roomId"; return true }
                override fun sendMix(mix: Mix): Boolean { sent += "mix:${mix.media}"; return true }
                override fun close() { closed += 1 }
            }
        }
    }

    private fun TestScope.link(store: Store, service: FakeService, channels: FakeChannels) =
        TvLink(service, channels, store, backgroundScope, meRetryMs = 1_000).also { runCurrent() }

    @Test
    fun `a kept token is checked again after a failure, then the socket opens`() = runTest {
        val store = Store("tok")
        val service = FakeService(ArrayDeque(listOf("down", TvMe.Signed(account, device))))
        val channels = FakeChannels()
        val link = link(store, service, channels)
        assertEquals(TvSession.Checking("tok"), link.session.value)
        assertNull(channels.openedWith)
        advanceTimeBy(1_001)
        assertEquals(TvSession.Waiting("tok", account, device), link.session.value)
        assertEquals("tok", channels.openedWith)
    }

    @Test
    fun `a revoked token is forgotten and the code shows`() = runTest {
        val store = Store("tok")
        val link = link(store, FakeService(ArrayDeque(listOf(TvMe.Revoked))), FakeChannels())
        assertEquals(TvSession.Pairing, link.session.value)
        assertNull(store.token)
    }

    @Test
    fun `linking keeps the token, a cast opens the room and the socket hears where the TV is`() = runTest {
        val store = Store(null)
        val channels = FakeChannels()
        val link = link(store, FakeService(ArrayDeque()), channels)
        link.linked("tok", account, device)
        runCurrent()
        assertEquals("tok", store.token)
        channels.listener!!.onOpen()
        channels.listener!!.onMessage(TvMessage.Cast("R1", "t1"))
        runCurrent()
        assertEquals("R1", link.session.value.roomId)
        link.roomClosed("R1")
        runCurrent()
        assertEquals(listOf("state:null", "state:R1", "state:null"), channels.sent)
        assertEquals(0, channels.closed)
    }

    @Test
    fun `the mix comes from the server and goes back when the TV changes it`() = runTest {
        val channels = FakeChannels()
        val link = link(Store(null), FakeService(ArrayDeque()), channels)
        link.linked("tok", account, device)
        runCurrent()
        channels.listener!!.onMessage(TvMessage.MixChanged(Mix(0.3)))
        assertEquals(0.3, link.mix.value.media, 0.0)
        link.changeMix(Mix(0.7))
        assertEquals(listOf("mix:0.7"), channels.sent)
    }

    @Test
    fun `a refused socket asks whether the token still opens anything`() = runTest {
        val channels = FakeChannels()
        val service = FakeService(ArrayDeque(listOf(TvMe.Revoked)))
        val link = link(Store(null), service, channels)
        link.linked("tok", account, device)
        runCurrent()
        channels.listener!!.onRefused()
        runCurrent()
        assertEquals(TvSession.Pairing, link.session.value)
        assertEquals(1, channels.closed)
    }
}
