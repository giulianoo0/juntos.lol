package lol.juntos.core.tv

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.drop
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

/** Where the TV keeps its token between launches. */
interface TokenStore {
    fun load(): String?
    fun save(token: String?)
}

/**
 * web/src/tv/useTvSession.ts: the TV's whole life outside the room. The token is kept, checked
 * on launch, and while linked `/ws/tv` brings the casts, the stops and the mix.
 */
class TvLink(
    private val service: TvService,
    private val channels: TvChannelFactory,
    private val store: TokenStore,
    scope: CoroutineScope,
    private val meRetryMs: Long = 5_000,
) {
    private val _session = MutableStateFlow(initialSession(store.load()))
    private val _mix = MutableStateFlow(Mix())
    val session: StateFlow<TvSession> = _session.asStateFlow()
    val mix: StateFlow<Mix> = _mix.asStateFlow()

    @Volatile private var channel: TvChannel? = null

    init {
        scope.launch { _session.map { it.token }.distinctUntilChanged().collect { store.save(it) } }
        scope.launch {
            _session.map { (it as? TvSession.Checking)?.token }.distinctUntilChanged().collectLatest { token ->
                if (token != null) check(token)
            }
        }
        scope.launch {
            _session.map { if (it is TvSession.Waiting || it is TvSession.Room) it.token else null }.distinctUntilChanged().collectLatest { token ->
                if (token != null) listen(token)
            }
        }
        // The socket says where the TV is as it opens; this is for each move after.
        scope.launch { _session.map { it.roomId }.distinctUntilChanged().drop(1).collect { channel?.sendState(it) } }
    }

    private fun dispatch(event: TvEvent) = _session.update { reduce(it, event) }

    /** The phone linked this TV: the token is kept from now on. */
    fun linked(token: String, account: TvAccount, device: TvDevice) = dispatch(TvEvent.Linked(token, account, device))

    /** The room let the TV go by itself (closed, gone, put out), or the TV stopped mirroring. */
    fun roomClosed(roomId: String) = dispatch(TvEvent.RoomClosed(roomId))

    /** A change made on the TV, sent for the phone to see. */
    fun changeMix(next: Mix) {
        _mix.value = next
        channel?.sendMix(next)
    }

    /** Asks /api/tv/me until it answers: only a revoked token unlinks, a failure asks again later. */
    private suspend fun check(token: String) {
        while (true) {
            val answer = try {
                service.me(token)
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                null
            }
            when (answer) {
                TvMe.Revoked -> return dispatch(TvEvent.Revoked)
                is TvMe.Signed -> return dispatch(TvEvent.Me(answer.account, answer.device))
                null -> delay(meRetryMs)
            }
        }
    }

    private suspend fun listen(token: String) {
        val refusals = MutableStateFlow(0)
        val opened = channels.open(token, object : TvChannelListener {
            override fun onOpen() {
                channel?.sendState(_session.value.roomId)
            }

            override fun onMessage(message: TvMessage) = when (message) {
                is TvMessage.Cast -> dispatch(TvEvent.Cast(message.roomId, message.ticket))
                TvMessage.Stop -> dispatch(TvEvent.Stop)
                is TvMessage.MixChanged -> _mix.value = message.mix
                TvMessage.Revoked -> dispatch(TvEvent.Revoked)
            }

            override fun onRefused() = refusals.update { it + 1 }
        })
        channel = opened
        try {
            coroutineScope {
                launch {
                    // A socket turned away may be a revoked token: ask once per refusal, never two at a time.
                    refusals.collectLatest { count ->
                        if (count == 0) return@collectLatest
                        val answer = try {
                            service.me(token)
                        } catch (e: CancellationException) {
                            throw e
                        } catch (e: Exception) {
                            null
                        }
                        if (answer == TvMe.Revoked) dispatch(TvEvent.Revoked)
                    }
                }
                awaitCancellation()
            }
        } finally {
            if (channel === opened) channel = null
            opened.close()
        }
    }
}

/**
 * A code and its QR until a phone links them (PairingScreen.tsx): a code that runs out, or that
 * the server no longer knows, is swapped for a new one; [onCode] hears each, and null while asking.
 */
suspend fun TvService.pairUntilLinked(onCode: (Pairing?) -> Unit, pollMs: Long = 2_000, retryMs: Long = 5_000): PairStatus.Linked {
    while (true) {
        val pairing = try {
            startPairing()
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            onCode(null)
            delay(retryMs)
            continue
        }
        onCode(pairing)
        while (true) {
            delay(pollMs)
            val status = try {
                pairStatus(pairing.pairId)
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                PairStatus.Pending
            }
            if (status is PairStatus.Linked) return status
            if (status == PairStatus.Expired) break
        }
    }
}
