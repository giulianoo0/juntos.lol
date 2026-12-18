package lol.juntos.core.tv

import kotlinx.serialization.Serializable
import lol.juntos.core.model.Member

// web/src/tv/session.ts and mix.ts.

/** Where the TV is: showing a code, checking the token it kept, waiting for a cast, or in a room. */
sealed interface TvSession {
    data object Pairing : TvSession
    data class Checking(val token: String) : TvSession
    data class Waiting(val token: String, val account: TvAccount, val device: TvDevice) : TvSession
    data class Room(val token: String, val account: TvAccount, val device: TvDevice, val roomId: String, val ticket: String) : TvSession
}

val TvSession.token: String?
    get() = when (this) {
        TvSession.Pairing -> null
        is TvSession.Checking -> token
        is TvSession.Waiting -> token
        is TvSession.Room -> token
    }

val TvSession.roomId: String? get() = (this as? TvSession.Room)?.roomId

sealed interface TvEvent {
    data class Linked(val token: String, val account: TvAccount, val device: TvDevice) : TvEvent
    data class Me(val account: TvAccount, val device: TvDevice) : TvEvent
    data class Cast(val roomId: String, val ticket: String) : TvEvent
    data object Stop : TvEvent

    /** The room let the TV go: closed, gone, or it was put out. */
    data class RoomClosed(val roomId: String) : TvEvent
    data object Revoked : TvEvent
}

fun initialSession(token: String?): TvSession = if (token.isNullOrEmpty()) TvSession.Pairing else TvSession.Checking(token)

fun reduce(state: TvSession, event: TvEvent): TvSession = when (event) {
    TvEvent.Revoked -> TvSession.Pairing
    is TvEvent.Linked -> TvSession.Waiting(event.token, event.account, event.device)
    is TvEvent.Me -> if (state is TvSession.Checking) TvSession.Waiting(state.token, event.account, event.device) else state
    is TvEvent.Cast -> when (state) {
        is TvSession.Waiting -> TvSession.Room(state.token, state.account, state.device, event.roomId, event.ticket)
        is TvSession.Room -> TvSession.Room(state.token, state.account, state.device, event.roomId, event.ticket)
        else -> state
    }
    TvEvent.Stop -> if (state is TvSession.Room) TvSession.Waiting(state.token, state.account, state.device) else state
    is TvEvent.RoomClosed ->
        if (state is TvSession.Room && state.roomId == event.roomId) TvSession.Waiting(state.token, state.account, state.device) else state
}

/**
 * What the TV plays how loud: the media and each person's voice, 0..1. The phone that mirrored
 * and the TV both change it; the server keeps one copy per TV. A person absent is 1, except
 * the owner, who is already in the living room: absent is 0.
 */
@Serializable
data class Mix(val media: Double = 1.0, val people: Map<String, Double> = emptyMap())

private fun clamp(value: Double) = if (value.isFinite()) value.coerceIn(0.0, 1.0) else 1.0

/**
 * The member the TV's account is in the room: the hub marks that seat `tv`; without the mark, the
 * account's. A private account's number never goes out, so then the one seat marked `tv` is it.
 */
fun ownerMemberId(members: List<Member>, accountId: Long): String? {
    val mine = members.filter { it.accountId == accountId }
    return (mine.firstOrNull { it.tv == true } ?: mine.firstOrNull())?.id
        ?: members.singleOrNull { it.tv == true }?.id
}

fun memberVolumes(mix: Mix, memberIds: List<String>, ownerId: String?): Map<String, Double> =
    memberIds.associateWith { id -> mix.people[id]?.let(::clamp) ?: if (id == ownerId) 0.0 else 1.0 }

/** "Só a mídia": every voice off, the media as it was. */
fun onlyMedia(mix: Mix, memberIds: List<String>) = Mix(mix.media, memberIds.associateWith { 0.0 })

fun Mix.withPerson(memberId: String, volume: Double) = Mix(media, people + (memberId to clamp(volume)))

fun Mix.withMedia(volume: Double) = Mix(clamp(volume), people)
