import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { keepAskingForRelay } from '../call/moq'
import type { ScreenShareInfo } from '../types'
import {
  fetchScreenRelay,
  isScreenShareCancelled,
  loadScreenQuality,
  publishScreen,
  requestScreenStream,
  saveScreenQuality,
  screenPath,
  screenShareSupported,
  setScreenLive,
  takeScreenStream,
  watchScreen,
  publishEncodedScreen,
  type ScreenPublisher,
  type ScreenQualityId,
  type ScreenRelay,
  type ScreenSendStats,
  type ScreenWatcher,
  type ScreenWatchStatus,
} from '../screenshare'
import { previewH264, type H264Feed } from '../jlocal/h264Feed'
import { getSoundChoice, subscribeSoundChoice } from '../jlocal/soundChoice'
import { encodedOrigin, type EncodedOrigin, type OriginSound } from './encodedOrigin'
import { loadStageVolume, saveStageVolume } from '../ui/stageVolume'
import { SubscriptionPool } from '../call/subscriptions'

/** How often a subscription that has not gone live is looked at again. */
const WATCH_TICK_MS = 1_000
/** How often the encoder is asked what it is really sending. */
const STATS_SAMPLE_MS = 1_000

export type ScreenShareState = 'idle' | 'starting' | 'sharing' | 'failed'

/** What the jlocal or desktop-app picker chose. */
export interface JlocalPick {
  target: { kind: 'display' | 'window'; id: string }
  quality: ScreenQualityId
  audio: boolean
}

/** A share of already-encoded frames, and where they come from. */
interface Encoded {
  origin: EncodedOrigin
  feed: H264Feed
  audio: OriginSound | null
  preview: (() => void) | null
  /** What is on air now, so a live quality change can keep the surface. */
  pick: JlocalPick
}

/** Why sharing stopped short. A picker the member dismissed is not an error. */
export type ScreenShareError = 'closed' | 'full' | 'failed'

/** As many screens as the room accepts at once; mirrors `MaxScreenShares` on the server. */
export const MAX_SCREENS = 4

/** One live screen of the room, as a stage needs it. */
export interface ScreenTile {
  memberId: string
  nickname: string
  since: string
  /** Mine — painted from {@link ScreenShareApi.preview}, not from a watcher. */
  self: boolean
  /** A remote tile's subscription state; always `live` for my own tile. */
  status: ScreenWatchStatus
  /** Frames arrived and then stopped: the canvas holds a stale picture. */
  stalled: boolean
}

export interface ScreenShareApi {
  /** Whether this browser can carry a screen either way. */
  supported: boolean
  /** Whether this member may publish right now: the host always, guests while open. */
  mayPublish: boolean
  /** The room already carries as many screens as it takes; starting another is refused. */
  full: boolean
  /** The host's switch, as the room has it. */
  shareOpen: boolean
  /** Every live screen, mine included, oldest first. */
  screens: ScreenTile[]
  /** My own publishing state. */
  state: ScreenShareState
  /** Why my last attempt stopped short; cleared by the next attempt. */
  error: ScreenShareError | null
  quality: ScreenQualityId
  /** What my encoder is really sending; null until it has been sampled. */
  stats: ScreenSendStats | null
  /** My own stream, for a muted `<video>` preview. */
  preview: MediaStream | null
  muted: boolean
  volume: number
  /** My browser share is going out without sound: the surface offered none, or its checkbox was off. */
  sendingSilent: boolean
  /** Every remote screen that has told us so far carries no sound. */
  remoteSilent: boolean
  /** Opens the picker and publishes what it returns. A dismissed picker is a no-op. */
  start(quality?: ScreenQualityId): void
  /** Publishes what the desktop app or the jlocal companion captures: hardware H.264, no re-encode. */
  startWithJlocal(pick: JlocalPick): Promise<void>
  /** Another surface from the browser's picker, on the same broadcast. */
  switchSource(): void
  /** Another display or window from the app or the companion, on the same broadcast. */
  switchJlocal(pick: JlocalPick): Promise<void>
  /** The live share is already-encoded frames, from the app or the companion. */
  viaJlocal: boolean
  /** Those frames come from the desktop app, which also re-sizes and re-mixes them live. */
  viaApp: boolean
  /** Where my own jlocal share paints itself; null when publishing from the browser. */
  selfCanvasRef: (canvas: HTMLCanvasElement | null) => void
  stop(): void
  /** Re-sizes a live share in place, and remembers the choice for the next one. */
  setQuality(id: ScreenQualityId): void
  setMuted(muted: boolean): void
  setVolume(volume: number): void
  /** Binds a remote member's screen to a canvas, or unbinds it when passed null. */
  attach(memberId: string, canvas: HTMLCanvasElement | null): void
  /**
   * The same thing as a ref callback, one stable function per member, so
   * `ref={canvasRef(memberId)}` does not resubscribe on every render.
   */
  canvasRef(memberId: string): (canvas: HTMLCanvasElement | null) => void
}

/**
 * The whole screen-sharing machine of a room: who is publishing, what I am
 * publishing, and one subscription per remote screen, reopened until it shows frames.
 */
export function useScreenShare({ roomId, memberId, nickname, capability, isController, shareOpen, screens, relayEpoch = 0, onScreenStarted }: {
  roomId: string
  memberId: string
  nickname: string
  capability: string
  isController: boolean
  shareOpen: boolean
  screens: ScreenShareInfo[]
  /** The room's relay epoch: a kick moves the room to a new relay, and every screen with it. */
  relayEpoch?: number
  onScreenStarted?: (share: ScreenShareInfo) => void
}): ScreenShareApi {
  const publisherRef = useRef<ScreenPublisher | null>(null)
  const streamRef = useRef<MediaStream | null>(null)
  const jlocalRef = useRef<Encoded | null>(null)
  /** My own tile's canvas, bound whenever the tile exists, whichever path is publishing. */
  const selfCanvasElRef = useRef<HTMLCanvasElement | null>(null)
  const relayRef = useRef<ScreenRelay | null>(null)
  const canvasesRef = useRef(new Map<string, HTMLCanvasElement>())
  const mutedRef = useRef(false)
  const volumeRef = useRef(loadStageVolume())
  const startedRef = useRef<Set<string> | null>(null)
  const canvasRefsRef = useRef(new Map<string, (canvas: HTMLCanvasElement | null) => void>())
  const noticeRef = useRef(onScreenStarted)
  noticeRef.current = onScreenStarted

  const [relay, setRelay] = useState<ScreenRelay | null>(null)
  const [state, setState] = useState<ScreenShareState>('idle')
  const [error, setError] = useState<ScreenShareError | null>(null)
  const [quality, setQualityState] = useState<ScreenQualityId>(() => loadScreenQuality())
  const [stats, setStats] = useState<ScreenSendStats | null>(null)
  const [preview, setPreview] = useState<MediaStream | null>(null)
  const [muted, setMutedState] = useState(false)
  const [volume, setVolumeState] = useState(volumeRef.current)
  const [sendingSilent, setSendingSilent] = useState(false)
  const [remoteAudio, setRemoteAudio] = useState<Record<string, boolean | undefined>>({})
  /** Whether the live share is the companion's feed rather than the browser's stream. */
  const [viaJlocal, setViaJlocal] = useState(false)
  const [viaApp, setViaApp] = useState(false)
  const [watchStatus, setWatchStatus] = useState<Record<string, ScreenWatchStatus>>({})
  const [seenLive, setSeenLive] = useState<Record<string, boolean>>({})

  const supported = useMemo(() => screenShareSupported(), [])

  // One subscription per bound tile, kept alive until it paints.
  const [pool] = useState(() => new SubscriptionPool<ScreenWatcher>({
    open: (target) => {
      const current = relayRef.current
      const canvas = canvasesRef.current.get(target)
      if (!current?.url || !canvas) return null
      return watchScreen(current, screenPath(current.base, target), canvas, mutedRef.current, undefined, volumeRef.current)
        .then((watcher) => {
          const applyAudio = (audio: boolean | undefined) => setRemoteAudio((all) => (all[target] === audio ? all : { ...all, [target]: audio }))
          applyAudio(watcher.hasAudio.peek())
          const offAudio = watcher.hasAudio.subscribe(applyAudio)
          return {
            ...watcher,
            close() {
              offAudio()
              setRemoteAudio((all) => {
                if (!(target in all)) return all
                const next = { ...all }
                delete next[target]
                return next
              })
              watcher.close()
            },
          }
        })
    },
    onStatus: (target, status) => {
      if (!status) return
      setWatchStatus((all) => (all[target] === status ? all : { ...all, [target]: status }))
      if (status === 'live') setSeenLive((all) => (all[target] ? all : { ...all, [target]: true }))
    },
  }))
  const mayPublish = isController || shareOpen

  const stop = useCallback(() => {
    publisherRef.current?.close()
    publisherRef.current = null
    streamRef.current?.getTracks().forEach((track) => track.stop())
    streamRef.current = null
    const companion = jlocalRef.current
    if (companion) {
      jlocalRef.current = null
      companion.preview?.()
      companion.audio?.stop()
      companion.feed.stop()
    }
    setPreview(null)
    setStats(null)
    setViaJlocal(false)
    setViaApp(false)
    setState('idle')
    if (memberId && capability) void setScreenLive(roomId, memberId, capability, false).catch(() => undefined)
  }, [roomId, memberId, capability])
  const stopRef = useRef(stop)
  stopRef.current = stop

  // The picker decides the sound: a tab offers it behind a checkbox, a window
  // never, a whole screen only where the OS lets the browser mix it.
  const watchSound = useCallback((stream: MediaStream) => {
    const [track] = stream.getAudioTracks()
    setSendingSilent(!track || track.readyState === 'ended')
    track?.addEventListener('ended', () => { if (streamRef.current === stream) setSendingSilent(true) }, { once: true })
  }, [])

  const publish = useCallback(async (stream: MediaStream, qualityId: ScreenQualityId) => {
    setState('starting')
    setError(null)
    const current = await fetchScreenRelay(roomId, memberId, capability, true)
    if (!current.publish) throw new Error('sharing_closed')
    const publisher = await publishScreen(current, stream, qualityId)
    try {
      publisherRef.current = publisher
      streamRef.current = stream
      setPreview(stream)
      setViaJlocal(false)
      setViaApp(false)
      setState('sharing')
      watchSound(stream)
      stream.getVideoTracks()[0]?.addEventListener('ended', stop, { once: true })
      await publisher.ready
      await setScreenLive(roomId, memberId, capability, true)
    } catch (failure) {
      stop()
      throw failure
    }
  }, [roomId, memberId, capability, stop, watchSound])

  const encodedSource = (feed: H264Feed) => ({ width: feed.width, height: feed.height, frameRate: feed.fps, bitrate: feed.bitrate, open: feed.open })

  /** Publishes the companion's feed under this member; `startWithJlocal` and a reconnect both come here. */
  const publishJlocal = useCallback(async (companion: Encoded, qualityId: ScreenQualityId) => {
    const relay = await fetchScreenRelay(roomId, memberId, capability, true)
    if (!relay.publish) throw new Error('sharing_closed')
    const publisher = await publishEncodedScreen(relay, encodedSource(companion.feed), companion.audio?.track)
    publisherRef.current = publisher
    // A stream stands in for the browser's own so the tile knows it is mine.
    streamRef.current = new MediaStream()
    setQualityState(qualityId)
    saveScreenQuality(qualityId)
    setViaJlocal(true)
    setViaApp(companion.origin.kind === 'app')
    setState('sharing')
    companion.preview?.()
    companion.preview = selfCanvasElRef.current ? previewH264(companion.feed, selfCanvasElRef.current) : null
    // The app keeps one feed through every move, so it only ends when the shared window or screen is gone.
    if (companion.origin.kind === 'app') {
      companion.feed.open(() => undefined, () => { if (jlocalRef.current === companion) stopRef.current() })
    }
    await publisher.ready
    await setScreenLive(roomId, memberId, capability, true)
  }, [roomId, memberId, capability])

  const startWithJlocal = useCallback(async (pick: JlocalPick) => {
    setState('starting')
    setError(null)
    const origin = encodedOrigin()
    const feed = await origin.start(pick)
    const audio = pick.audio ? origin.sound() : null
    const companion: Encoded = { origin, feed, audio, preview: null, pick }
    jlocalRef.current = companion
    try {
      await publishJlocal(companion, pick.quality)
    } catch (failure) {
      stop()
      throw failure
    }
  }, [publishJlocal, stop])

  /**
   * Another display or window from the companion, without leaving the relay:
   * the new feed is opened first, the publisher swapped onto it, and only then
   * the old capture ended. The desktop app moves its one capture instead, and
   * the publisher reopens it from the keyframe the move brings. A share that
   * came from the browser is restarted, since the two publishers cannot trade
   * places.
   */
  const switchJlocal = useCallback(async (pick: JlocalPick) => {
    const companion = jlocalRef.current
    const publisher = publisherRef.current
    if (!companion || !publisher) {
      stop()
      await startWithJlocal(pick)
      return
    }
    const previous = companion.feed
    const feed = await companion.origin.move(previous, pick)
    try {
      await publisher.switchSource(encodedSource(feed))
    } catch (failure) {
      if (feed !== previous) feed.stop()
      throw failure
    }
    companion.feed = feed
    companion.pick = pick
    companion.preview?.()
    companion.preview = selfCanvasElRef.current ? previewH264(feed, selfCanvasElRef.current) : null
    if (pick.audio && !companion.audio) {
      companion.audio = companion.origin.sound()
      publisher.setAudio(companion.audio?.track)
    } else if (!pick.audio && companion.audio) {
      publisher.setAudio(undefined)
      companion.audio.stop()
      companion.audio = null
    }
    if (feed !== previous) previous.stop()
    setQualityState(pick.quality)
    saveScreenQuality(pick.quality)
    setStats(null)
  }, [startWithJlocal, stop])

  const selfCanvasRef = useCallback((canvas: HTMLCanvasElement | null) => {
    if (selfCanvasElRef.current === canvas) return
    selfCanvasElRef.current = canvas
    const companion = jlocalRef.current
    if (!companion) return
    companion.preview?.()
    companion.preview = canvas && publisherRef.current ? previewH264(companion.feed, canvas) : null
  }, [])

  const fail = useCallback((failure: unknown) => {
    if (isScreenShareCancelled(failure)) { setState('idle'); return }
    setState('failed')
    const reason = failure instanceof Error ? failure.message : ''
    setError(reason === 'sharing_closed' ? 'closed' : reason === 'too_many_screens' ? 'full' : 'failed')
  }, [])

  const startJlocal = useCallback((pick: JlocalPick) => startWithJlocal(pick).catch((failure: unknown) => { fail(failure); throw failure }), [startWithJlocal, fail])

  const start = useCallback((pick?: ScreenQualityId) => {
    const qualityId = pick ?? quality
    // The picker must be opened inside the click, before any await.
    void requestScreenStream(qualityId).then(async (stream) => {
      try {
        await publish(stream, qualityId)
      } catch (failure) {
        stream.getTracks().forEach((track) => track.stop())
        throw failure
      }
    }).catch(fail)
  }, [quality, publish, fail])

  /**
   * The browser's picker again, for another surface on the same broadcast.
   * Dismissing it keeps the current share; a share that came from the
   * companion is restarted through the browser instead.
   */
  const switchSource = useCallback(() => {
    const publisher = publisherRef.current
    if (!publisher || jlocalRef.current) {
      stop()
      start()
      return
    }
    // Opened inside the click, before any await, or the browser refuses.
    void requestScreenStream(quality).then(async (stream) => {
      const current = publisherRef.current
      if (current !== publisher) { stream.getTracks().forEach((track) => track.stop()); return }
      const previous = streamRef.current
      await publisher.switchStream(stream)
      previous?.getTracks().forEach((track) => track.stop())
      streamRef.current = stream
      setPreview(stream)
      setStats(null)
      watchSound(stream)
      stream.getVideoTracks()[0]?.addEventListener('ended', stop, { once: true })
    }).catch((failure: unknown) => { if (!isScreenShareCancelled(failure)) fail(failure) })
  }, [quality, start, stop, fail, watchSound])

  const setQuality = useCallback((id: ScreenQualityId) => {
    setQualityState(id)
    saveScreenQuality(id)
    // The app re-sizes its capture live; jlocal's size is fixed per share.
    const companion = jlocalRef.current
    if (companion?.origin.kind === 'app') {
      void switchJlocal({ ...companion.pick, quality: id }).catch(() => undefined)
      return
    }
    void publisherRef.current?.setQuality(id).catch(() => undefined)
  }, [switchJlocal])

  // The app's sound follows the choice live: switching an app off reaches
  // the mix without a restart, and turning sound off takes the track away.
  useEffect(() => {
    if (!viaApp) return
    return subscribeSoundChoice(() => {
      const companion = jlocalRef.current
      const publisher = publisherRef.current
      if (!companion || !publisher) return
      const choice = getSoundChoice()
      if (!choice.enabled) {
        if (!companion.audio) return
        publisher.setAudio(undefined)
        companion.audio.stop()
        companion.audio = null
        return
      }
      if (companion.audio) { companion.audio.setMuted?.(choice); return }
      companion.audio = companion.origin.sound()
      publisher.setAudio(companion.audio?.track)
    })
  }, [viaApp])

  const setMuted = useCallback((next: boolean) => {
    mutedRef.current = next
    setMutedState(next)
    for (const target of pool.keys()) pool.get(target)?.muted.set(next)
  }, [pool])

  const setVolume = useCallback((next: number) => {
    volumeRef.current = next
    setVolumeState(next)
    saveStageVolume(next)
    for (const target of pool.keys()) pool.get(target)?.volume.set(next)
    if (next > 0 && mutedRef.current) setMuted(false)
  }, [pool, setMuted])

  // Everyone needs the relay to watch, and its answer also says whether this
  // member may publish, so it is refetched when the host grants or takes back a stage.
  // A room nobody shares in has no relay yet: it is asked again the moment a screen goes up.
  const idle = relay !== null && !relay.url
  const someoneSharing = screens.some((screen) => screen.memberId !== memberId)
  useEffect(() => {
    if (!memberId || !capability) return
    return keepAskingForRelay(() => fetchScreenRelay(roomId, memberId, capability), (current) => {
      relayRef.current = current
      setRelay(current)
    }, 'screenshare_disabled')
  }, [roomId, memberId, capability, shareOpen, relayEpoch, idle && someoneSharing])

  // A stream granted on the home page is published as soon as the room knows who we are.
  useEffect(() => {
    if (!memberId || !capability) return
    const granted = takeScreenStream(roomId)
    if (!granted) return
    if (!mayPublish || !supported) {
      granted.getTracks().forEach((track) => track.stop())
      return
    }
    publish(granted, loadScreenQuality()).catch((failure: unknown) => {
      granted.getTracks().forEach((track) => track.stop())
      fail(failure)
    })
    // The stash is taken once, on the first render that knows the member.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [roomId, memberId, capability])

  // Leaving the room or closing the tab ends the broadcast; the room learns it
  // either way, because the live flag is sent with keepalive. Registered once:
  // a member id that changes must not count as leaving.
  useEffect(() => {
    const leave = () => { if (streamRef.current) stopRef.current() }
    window.addEventListener('pagehide', leave)
    return () => {
      window.removeEventListener('pagehide', leave)
      leave()
    }
  }, [])

  // A socket that reconnects comes back as a new member, and the room has
  // already dropped the old one's screen. The surface the member picked is
  // kept and published again under the new name.
  const identityRef = useRef(memberId)
  useEffect(() => {
    const previous = identityRef.current
    identityRef.current = memberId
    const stream = streamRef.current
    if (!memberId || previous === memberId || !stream) return
    publisherRef.current?.close()
    publisherRef.current = null
    const companion = jlocalRef.current
    if (companion) {
      publishJlocal(companion, loadScreenQuality()).catch((failure: unknown) => {
        stopRef.current()
        fail(failure)
      })
      return
    }
    publish(stream, loadScreenQuality()).catch((failure: unknown) => {
      stream.getTracks().forEach((track) => track.stop())
      fail(failure)
    })
  }, [memberId, publish, publishJlocal, fail])

  // A kick moves the room to a new relay; the screen I share moves with it,
  // and whoever was put out is left on a relay that gets nothing more.
  const epochRef = useRef(relayEpoch)
  useEffect(() => {
    const previous = epochRef.current
    epochRef.current = relayEpoch
    const stream = streamRef.current
    if (previous === relayEpoch || !stream || !memberId) return
    publisherRef.current?.close()
    publisherRef.current = null
    const companion = jlocalRef.current
    const again = companion ? publishJlocal(companion, loadScreenQuality()) : publish(stream, loadScreenQuality())
    again.catch((failure: unknown) => {
      stopRef.current()
      fail(failure)
    })
  }, [relayEpoch, memberId, publish, publishJlocal, fail])

  // A host closing the room to guests takes the guests' screens down with it.
  useEffect(() => {
    if (shareOpen || isController || !streamRef.current) return
    stop()
    setError('closed')
  }, [shareOpen, isController, stop])

  useEffect(() => {
    if (state !== 'sharing') return
    const timer = setInterval(() => {
      const sample = publisherRef.current?.sample()
      if (sample) setStats(sample)
    }, STATS_SAMPLE_MS)
    return () => clearInterval(timer)
  }, [state])

  const attach = useCallback((target: string, canvas: HTMLCanvasElement | null) => {
    const canvases = canvasesRef.current
    const existing = canvases.get(target)
    if (!canvas) {
      if (existing) { canvases.delete(target); pool.drop(target) }
      return
    }
    if (existing === canvas) return
    if (existing) pool.drop(target)
    canvases.set(target, canvas)
    pool.want(target)
  }, [pool])

  const canvasRef = useCallback((target: string) => {
    const cached = canvasRefsRef.current.get(target)
    if (cached) return cached
    const callback = (canvas: HTMLCanvasElement | null) => attach(target, canvas)
    canvasRefsRef.current.set(target, callback)
    return callback
  }, [attach])

  // A tile can be bound before the relay answers; it gets its subscription the
  // moment it does, instead of waiting out a retry.
  // A relay of its own after a move: what was watched on the old one is watched again here.
  const watchedOnRef = useRef<string | null>(null)
  useEffect(() => {
    if (!relay) return
    const moved = watchedOnRef.current !== null && watchedOnRef.current !== relay.url
    watchedOnRef.current = relay.url
    if (moved) for (const key of pool.keys()) pool.reopen(key)
    else pool.refresh()
  }, [relay, pool])

  useEffect(() => {
    const timer = setInterval(() => pool.tick(), WATCH_TICK_MS)
    return () => clearInterval(timer)
  }, [pool])

  useEffect(() => () => {
    pool.close()
    canvasesRef.current.clear()
  }, [pool])

  const sharing = state === 'sharing' || state === 'starting'
  const full = !sharing && screens.filter((screen) => screen.memberId !== memberId).length >= MAX_SCREENS

  const tiles = useMemo<ScreenTile[]>(() => {
    const listed = screens.filter((screen) => screen.memberId !== memberId)
    const mine = screens.find((screen) => screen.memberId === memberId)
    const all: ScreenShareInfo[] = sharing
      ? [...listed, mine ?? { memberId, nickname, since: new Date().toISOString() }]
      : listed
    return all
      .sort((left, right) => left.since.localeCompare(right.since))
      .map((screen) => {
        const self = screen.memberId === memberId
        const status = self ? 'live' : watchStatus[screen.memberId] ?? 'offline'
        return {
          ...screen,
          self,
          status,
          stalled: !self && status !== 'live' && seenLive[screen.memberId] === true,
        }
      })
  }, [screens, memberId, nickname, sharing, watchStatus, seenLive])

  // Screens the room gained since the last render are news; the first list is
  // the room as we found it.
  useEffect(() => {
    const ids = new Set(screens.map((screen) => screen.memberId))
    const known = startedRef.current
    startedRef.current = ids
    if (!known) return
    for (const screen of screens) {
      if (known.has(screen.memberId) || screen.memberId === memberId) continue
      noticeRef.current?.(screen)
    }
  }, [screens, memberId])

  return {
    supported,
    mayPublish,
    full,
    shareOpen,
    screens: tiles,
    state,
    error,
    quality,
    stats,
    preview,
    muted,
    volume,
    sendingSilent: sendingSilent && state === 'sharing' && !viaJlocal,
    remoteSilent: Object.keys(remoteAudio).length > 0 && Object.values(remoteAudio).every((audio) => audio === false),
    start,
    startWithJlocal: startJlocal,
    switchSource,
    switchJlocal,
    viaJlocal,
    viaApp,
    selfCanvasRef,
    stop,
    setQuality,
    setMuted,
    setVolume,
    attach,
    canvasRef,
  }
}
