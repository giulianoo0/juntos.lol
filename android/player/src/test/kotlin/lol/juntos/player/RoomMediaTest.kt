package lol.juntos.player

import lol.juntos.core.model.RoomInfo
import lol.juntos.core.model.TrackInfo
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class RoomMediaTest {
    private val room = RoomInfo(
        id = "R1",
        mediaBaseUrl = "https://media/r1",
        subtitleTracks = listOf(TrackInfo(2, "eng", "English"), TrackInfo(5, "por", "Portuguese (Brazil)"), TrackInfo(7, "spa", "")),
    )

    @Test
    fun `the host's pick is found where the player lists it, Portuguese first`() {
        assertEquals(listOf("Português (Brasil)", "Inglês", "Espanhol"), roomSubtitles(room).map { it.label })
        assertEquals(0, roomSubtitlePosition(room, 5))
        assertEquals(1, roomSubtitlePosition(room, 2))
        assertNull(roomSubtitlePosition(room, 9))
        assertNull("no bucket yet, no subtitle", roomSubtitlePosition(room.copy(mediaBaseUrl = null), 5))
    }
}
