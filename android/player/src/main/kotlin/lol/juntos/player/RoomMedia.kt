package lol.juntos.player

import lol.juntos.core.media.MediaPick
import lol.juntos.core.media.mediaPick
import lol.juntos.core.media.subtitleUrl
import lol.juntos.core.model.RoomInfo
import lol.juntos.core.sync.SyncState
import lol.juntos.core.sync.expectedPositionMs

// What any viewer of a room plays, on the phone and on the TV.

/** The room's subtitles as the player fetches them, always the bucket's WebVTT: Portuguese on top. */
fun roomSubtitles(room: RoomInfo): List<SidecarSubtitle> = room.subtitleTracks.orEmpty()
    .sortedBy { subtitleRank(it.language, it.title) }
    .mapNotNull { track -> subtitleUrl(room, track)?.let { SidecarSubtitle(it, track.language, subtitleLabel(track.title, track.language), "text/vtt") } }

/** Where the room's subtitle [trackIndex] (the host's pick) sits among [roomSubtitles], or null when it is not there. */
fun roomSubtitlePosition(room: RoomInfo, trackIndex: Int): Int? = room.subtitleTracks.orEmpty()
    .sortedBy { subtitleRank(it.language, it.title) }
    .filter { subtitleUrl(room, it) != null }
    .indexOfFirst { it.index == trackIndex }
    .takeIf { it >= 0 }

/** Where the room is now, on its own clock. */
fun roomPositionMs(state: SyncState, nowMs: Long = System.currentTimeMillis()): Long =
    state.playState?.let { expectedPositionMs(it, nowMs + state.serverOffsetMs) } ?: 0L

/** Whether a loaded pick no longer answers for [room] at [positionMs]: other media, another region, or a reload the server asked for. */
fun needsReload(loaded: MediaPick?, baseUrl: String, room: RoomInfo, positionMs: Long): MediaPick? {
    val pick = mediaPick(baseUrl, room, positionMs, loaded?.regionN)
    return pick.takeIf { it != loaded }
}

private val PROVIDER = Regex("^[A-Za-z]{2,4}_")
private val PARENS = Regex("\\(([^)]*)\\)")
private val REGIONS = mapOf(
    "brazil" to "Brasil", "brasil" to "Brasil", "portugal" to "Portugal", "european" to "Europa",
    "latin america" to "América Latina", "spain" to "Espanha", "castilian" to "Espanha",
    "simplified" to "Simplificado", "traditional" to "Tradicional", "hong kong" to "Hong Kong",
    "cc" to "CC", "auto-generated" to "automática", "sdh" to "SDH", "forced" to "Forçada", "signs" to "Placas",
)

/**
 * A subtitle's name as people read it: "NF_Portuguese(Brazil)" is "Português (Brasil)",
 * YouTube's "Portuguese" is "Português"; a title that names something else stays.
 */
fun subtitleLabel(title: String, language: String): String {
    val cleaned = title.trim().replace(PROVIDER, "").replace('_', ' ').trim()
    val extras = PARENS.findAll(cleaned).map { it.groupValues[1].trim() }.filter { it.isNotEmpty() }.toList()
    val base = cleaned.replace(PARENS, "").trim()
    val english = englishLanguageName(language)
    val named = languageLabel(language)
    val plain = base.isEmpty() || base.equals(english, ignoreCase = true) || (named != null && base.equals(named, ignoreCase = true))
    if (!plain) return cleaned.ifEmpty { title }
    val name = named ?: base.ifEmpty { language }
    if (extras.isEmpty()) return name
    return "$name (${extras.joinToString(", ") { REGIONS[it.lowercase()] ?: it }})"
}

private fun isPortuguese(language: String) = language.lowercase().let { it == "por" || it == "pt" || it.startsWith("pt-") }
private fun isBrazilian(language: String, title: String) =
    language.lowercase() == "pt-br" || title.contains("bra", ignoreCase = true)

/** Where a subtitle goes in the list: Brazilian Portuguese, then Portuguese, then the rest as they came. */
fun subtitleRank(language: String, title: String): Int = when {
    isPortuguese(language) && isBrazilian(language, title) -> 0
    isPortuguese(language) -> 1
    else -> 2
}
