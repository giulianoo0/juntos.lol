package lol.juntos.tv

import android.view.KeyEvent
import lol.juntos.core.model.ChatMessage
import lol.juntos.core.model.Member
import lol.juntos.core.model.RoomInfo
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class RoomRulesTest {
    private val room = RoomInfo(id = "R1", status = "ready", controllerId = "host", sourceMemberId = "src")

    @Test
    fun `the TV drives as its seat or as its owner, when either holds the remote or the source`() {
        assertTrue(canDrive(room, "", "tv1", "host"))
        assertTrue(canDrive(room, "", "host", null))
        assertTrue(canDrive(room, "host", "tv1", "src"))
        assertFalse(canDrive(room.copy(sourceYielded = true), "host", "tv1", "src"))
        assertFalse(canDrive(room, "host", "tv1", "other"))
        assertFalse(canDrive(null, "host", "host", null))
    }

    @Test
    fun `the socket's controller wins over the room's last read`() {
        assertTrue(canDrive(room, "owner", "tv1", "owner"))
        assertFalse(canDrive(room, "owner", "tv1", "host"))
    }

    @Test
    fun `an empty room has no media`() {
        assertFalse(hasMedia(room.copy(status = "empty")))
        assertFalse(hasMedia(room.copy(status = "")))
        assertTrue(hasMedia(room.copy(status = "processing")))
    }

    @Test
    fun `the title is the file, else the room`() {
        assertEquals("filme.mkv", stageTitle(room.copy(fileName = "filme.mkv", name = "Noite")))
        assertEquals("Noite", stageTitle(room.copy(name = "Noite")))
        assertEquals("Sala", stageTitle(null))
    }

    @Test
    fun `times read as the site does`() {
        assertEquals("0:09", clock(9_999))
        assertEquals("12:05", clock(725_000))
        assertEquals("1:02:03", clock(3_723_000))
    }

    @Test
    fun `lines are what is new, messages after the last look and who came and went`() {
        val ana = Member("m1", "Ana", tv = true)
        val bia = Member("m2", "Bia")
        val chat = listOf(ChatMessage("Ana", "oi"), ChatMessage("Bia", "olá"))
        assertEquals(emptyList<ChatLine>(), newLines(null, listOf(ana), 2, chat, 0))
        val lines = newLines(listOf(ana), listOf(bia), 1, chat, 10)
        assertEquals(
            listOf(ChatLine(10, "Bia", "olá"), ChatLine(11, null, "Bia entrou na sala"), ChatLine(12, null, "Ana saiu da sala")),
            lines,
        )
    }

    @Test
    fun `the remote's keys read as what they ask`() {
        assertEquals(RemoteAction.Enter, remoteAction(KeyEvent.KEYCODE_DPAD_CENTER))
        assertEquals(RemoteAction.Back, remoteAction(KeyEvent.KEYCODE_BACK))
        assertEquals(RemoteAction.Forward, remoteAction(KeyEvent.KEYCODE_MEDIA_FAST_FORWARD))
        assertEquals(RemoteAction.Menu, remoteAction(KeyEvent.KEYCODE_MENU))
        assertTrue(RemoteAction.PlayPause.isMedia)
        assertFalse(RemoteAction.Enter.isMedia)
        assertEquals(null, remoteAction(KeyEvent.KEYCODE_VOLUME_UP))
    }
}
