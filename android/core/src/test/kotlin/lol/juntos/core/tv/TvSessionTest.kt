package lol.juntos.core.tv

import lol.juntos.core.model.Member
import org.junit.Assert.assertEquals
import org.junit.Assert.assertSame
import org.junit.Test

class TvSessionTest {
    private val account = TvAccount(7, "Ana")
    private val device = TvDevice("d1", "Sala")
    private val waiting = TvSession.Waiting("tok", account, device)

    @Test
    fun `a kept token is checked before anything, none shows the code`() {
        assertEquals(TvSession.Checking("tok"), initialSession("tok"))
        assertEquals(TvSession.Pairing, initialSession(null))
        assertEquals(TvSession.Pairing, initialSession(""))
    }

    @Test
    fun `the check's answer seats the account, but only while checking`() {
        assertEquals(waiting, reduce(TvSession.Checking("tok"), TvEvent.Me(account, device)))
        assertSame(TvSession.Pairing, reduce(TvSession.Pairing, TvEvent.Me(account, device)))
    }

    @Test
    fun `a cast opens the room from waiting and swaps it from another room, never from the code`() {
        val room = reduce(waiting, TvEvent.Cast("R1", "t1"))
        assertEquals(TvSession.Room("tok", account, device, "R1", "t1"), room)
        assertEquals("R2", reduce(room, TvEvent.Cast("R2", "t2")).roomId)
        assertSame(TvSession.Pairing, reduce(TvSession.Pairing, TvEvent.Cast("R1", "t1")))
    }

    @Test
    fun `a room that closes sends the TV back to waiting, unless it is another room`() {
        val room = reduce(waiting, TvEvent.Cast("R1", "t1"))
        assertEquals(waiting, reduce(room, TvEvent.RoomClosed("R1")))
        assertSame(room, reduce(room, TvEvent.RoomClosed("R0")))
        assertEquals(waiting, reduce(room, TvEvent.Stop))
    }

    @Test
    fun `a revoked token goes back to the code from anywhere`() {
        assertEquals(TvSession.Pairing, reduce(reduce(waiting, TvEvent.Cast("R1", "t")), TvEvent.Revoked))
        assertEquals(TvSession.Pairing, reduce(TvSession.Checking("tok"), TvEvent.Revoked))
    }

    @Test
    fun `the owner is the account's TV seat, else its first seat`() {
        val members = listOf(
            Member("m1", "Ana", accountId = 7),
            Member("tv1", "Ana", accountId = 7, tv = true),
            Member("m2", "Bia", accountId = 8),
        )
        assertEquals("tv1", ownerMemberId(members, 7))
        assertEquals("m1", ownerMemberId(members.take(1), 7))
        assertEquals(null, ownerMemberId(members.filter { it.tv != true }, 9))
    }

    @Test
    fun `a private account's seat is the only one marked tv`() {
        val members = listOf(Member("m1", "Ana", tv = true), Member("m2", "Bia"))
        assertEquals("m1", ownerMemberId(members, 7))
        assertEquals(null, ownerMemberId(members + Member("m3", "Caio", tv = true), 7))
    }

    @Test
    fun `voices are full by default, the owner's off, and a set level is held in 0 to 1`() {
        val mix = Mix(people = mapOf("m2" to 0.4, "m3" to 3.0))
        assertEquals(mapOf("m1" to 0.0, "m2" to 0.4, "m3" to 1.0, "m4" to 1.0), memberVolumes(mix, listOf("m1", "m2", "m3", "m4"), "m1"))
    }

    @Test
    fun `only the media turns every voice off and keeps the media`() {
        val mix = Mix(media = 0.6).withPerson("m1", 0.8)
        assertEquals(Mix(0.6, mapOf("m1" to 0.0, "m2" to 0.0)), onlyMedia(mix, listOf("m1", "m2")))
        assertEquals(0.0, mix.withMedia(-1.0).media, 0.0)
    }

    @Test
    fun `codes read in two halves`() {
        assertEquals("ABCD-EFGH", formatCode("ABCDEFGH"))
        assertEquals("ABC", formatCode("ABC"))
        assertEquals("https://juntos.lol/tv/vincular?c=ABCDEFGH", linkUrl("https://juntos.lol", "ABCDEFGH"))
    }
}
