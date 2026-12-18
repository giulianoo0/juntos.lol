package lol.juntos.tv

import lol.juntos.core.model.ChatMessage
import lol.juntos.core.model.Member
import lol.juntos.core.model.RoomInfo

/** Whether the room has media on its stage: a file, a torrent or a video, ready or on its way. */
fun hasMedia(room: RoomInfo?): Boolean = room != null && room.status.isNotEmpty() && room.status != "empty"

private fun mayDrive(room: RoomInfo, controllerId: String, memberId: String?): Boolean {
    if (memberId.isNullOrEmpty()) return false
    return memberId == controllerId || (hasMedia(room) && memberId == room.sourceMemberId && room.sourceYielded != true)
}

/** The TV drives what its account may drive (canDriveMedia in web/src/room/stages.ts, for its seat or the owner's). */
fun canDrive(room: RoomInfo?, controllerId: String?, memberId: String?, ownerId: String?): Boolean {
    room ?: return false
    val controller = controllerId?.takeIf { it.isNotEmpty() } ?: room.controllerId
    return mayDrive(room, controller, memberId) || mayDrive(room, controller, ownerId)
}

/** What the top of the screen names: the file, else the room. */
fun stageTitle(room: RoomInfo?): String = room?.fileName?.takeIf { it.isNotBlank() } ?: room?.name?.takeIf { it.isNotBlank() } ?: "Sala"

fun clock(ms: Long): String {
    val whole = (ms / 1000).coerceAtLeast(0)
    val h = whole / 3600
    val m = (whole % 3600) / 60
    val s = whole % 60
    return if (h > 0) "%d:%02d:%02d".format(h, m, s) else "%d:%02d".format(m, s)
}

/** A line over the picture: someone's message, or the room saying who came and went. */
data class ChatLine(val id: Long, val author: String?, val text: String)

/**
 * What changed since the last look, as lines: messages past [seenChat] and people who came in
 * or went out of [before]. Nothing the first time, so the history never floods the screen. The
 * TV's own seat is never among the members.
 */
fun newLines(before: List<Member>?, after: List<Member>, seenChat: Int, chat: List<ChatMessage>, nextId: Long): List<ChatLine> {
    var id = nextId
    val lines = mutableListOf<ChatLine>()
    chat.drop(seenChat).forEach { lines += ChatLine(id++, it.author, it.text) }
    if (before != null) {
        val had = before.associateBy { it.id }
        val has = after.associateBy { it.id }
        after.filter { it.id !in had }.forEach { lines += ChatLine(id++, null, "${it.nickname} entrou na sala") }
        before.filter { it.id !in has }.forEach { lines += ChatLine(id++, null, "${it.nickname} saiu da sala") }
    }
    return lines
}
