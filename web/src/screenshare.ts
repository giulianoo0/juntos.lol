/**
 * Screen sharing over MoQ: the publisher encodes with WebCodecs onto a
 * Cloudflare relay that fans out to viewers. The VPS carries no media; it only
 * hands out the relay URL, the role's token and the room's broadcast base.
 *
 * The relay announces nothing and keeps no history, so the room's list of live
 * screens says which paths exist, and viewers resubscribe while they see no frames.
 */
import type * as Publish from '@moq/publish'
import type * as Watch from '@moq/watch'
import type { EncodedFrame } from './jlocal/h264Feed'
import { codecFromAnnexB } from './jlocal/h264Feed'
import { audioLocked } from './ui/audioUnlock'
import { isWebKit, relayConnection, relayPublishSupported, relayRefusal, watchConnection, whenPublished } from './call/moq'
import { appCanCapture } from './desktop/screen'

export { isWebKit }

const pendingStreams = new Map<string, MediaStream>()

/** Opus for a film soundtrack, not a voice call: stereo at a rate that keeps music intact. */
const SCREEN_AUDIO_BITRATE = 160_000
/** Two seconds of GOP: a late viewer waits at most that long for its first picture. */
const KEYFRAME_INTERVAL_MS = 2_000 as NonNullable<Publish.Video.Config['keyframeInterval']>
/**
 * Bits per pixel per nominal frame the encoder is allowed to ask for. Set well
 * above what any preset needs, whichever codec is picked, so the ceiling we
 * compute below is what binds rather than the encoder's own formula.
 */
const BITRATE_SCALE = 0.2
/** A surface smaller than its preset still gets this much, so a tiny window is not starved. */
const MIN_BITRATE = 2_000_000
/**
 * The ceiling `auto` gets for a 1080p surface at 30 fps; other sizes scale by
 * pixels, and 60 fps gets half again. It never follows the session's send
 * estimate: that estimate only measures what is being sent, so capping the
 * encoder at 90% of it shrank the bitrate every half second until the picture
 * froze at 0 Mb/s.
 */
const AUTO_BITRATE_1080P30 = 6_000_000

/**
 * Whether this page can send a screen: QUIC to the relay and codecs in both
 * directions, or the desktop app capturing and encoding it. The Mac app runs
 * in WebKit, whose WebTransport only breaks on what it receives; a publisher
 * receives next to nothing, so the app sends over it.
 */
export function screenShareSupported(): boolean {
  return relayPublishSupported() || (appCanCapture() && typeof WebTransport !== 'undefined')
}

/** Whether this browser can capture a screen at all: phones have no getDisplayMedia. */
export function displayCaptureAvailable(): boolean {
  return typeof navigator !== 'undefined' && typeof navigator.mediaDevices?.getDisplayMedia === 'function'
}

export type ScreenQualityId = 'auto' | '1080p30' | '1080p60' | '1440p60' | '2160p30' | '2160p60'

/**
 * One rung of the quality picker. `maxBitrate` is a real ceiling in bits per
 * second, sized for screen content at that resolution and frame rate — a 4K60
 * film needs tens of megabits, and asking for less is what turns a sharp
 * screen into mush.
 */
export interface ScreenQuality {
  id: ScreenQualityId
  /** Technical label, the same in every language; `auto` is the one a UI may want to translate. */
  label: string
  width?: number
  height?: number
  frameRate?: number
  maxBitrate?: number
}

export const SCREEN_QUALITIES: readonly ScreenQuality[] = [
  { id: 'auto', label: 'auto' },
  { id: '1080p30', label: '1080p · 30 fps', width: 1920, height: 1080, frameRate: 30, maxBitrate: 6_000_000 },
  { id: '1080p60', label: '1080p · 60 fps', width: 1920, height: 1080, frameRate: 60, maxBitrate: 10_000_000 },
  { id: '1440p60', label: '1440p · 60 fps', width: 2560, height: 1440, frameRate: 60, maxBitrate: 18_000_000 },
  { id: '2160p30', label: '4K · 30 fps', width: 3840, height: 2160, frameRate: 30, maxBitrate: 26_000_000 },
  { id: '2160p60', label: '4K · 60 fps', width: 3840, height: 2160, frameRate: 60, maxBitrate: 45_000_000 },
]

export const DEFAULT_SCREEN_QUALITY: ScreenQualityId = 'auto'

const QUALITY_STORAGE_KEY = 'ss.screen-quality.v1'

export function screenQuality(id: ScreenQualityId): ScreenQuality {
  return SCREEN_QUALITIES.find((quality) => quality.id === id) ?? SCREEN_QUALITIES[0]
}

export function loadScreenQuality(): ScreenQualityId {
  try {
    const stored = localStorage.getItem(QUALITY_STORAGE_KEY)
    if (stored && SCREEN_QUALITIES.some((quality) => quality.id === stored)) return stored as ScreenQualityId
  } catch { /* a browser with storage shut off still gets to share */ }
  return DEFAULT_SCREEN_QUALITY
}

export function saveScreenQuality(id: ScreenQualityId): void {
  try { localStorage.setItem(QUALITY_STORAGE_KEY, id) } catch { /* nothing to do */ }
}

/**
 * The picker's constraints. A chosen rung is asked for as both ideal and max:
 * ideal is what makes the browser hand over a 4K60 surface at all, and max
 * keeps it from handing over a 5K one we would only spend CPU shrinking.
 */
function displayConstraints(quality: ScreenQuality): MediaTrackConstraints {
  if (!quality.width || !quality.height || !quality.frameRate) return {}
  return {
    width: { ideal: quality.width, max: quality.width },
    height: { ideal: quality.height, max: quality.height },
    frameRate: { ideal: quality.frameRate, max: quality.frameRate },
  }
}

/**
 * Must be called from inside the click: browsers require live user activation
 * and Firefox drops it after a single await, so nothing may be awaited first.
 *
 * Audio is always asked for; the picker's own checkbox decides whether it
 * comes. A tab always offers its sound, a whole screen offers the system's
 * where the OS allows it, and the rest offer none.
 */
export function requestScreenStream(qualityId: ScreenQualityId = loadScreenQuality()): Promise<MediaStream> {
  const options: DisplayMediaStreamOptions & Record<string, unknown> = {
    video: displayConstraints(screenQuality(qualityId)),
    // Voice-call processing would squash a film's soundtrack.
    audio: { echoCancellation: false, noiseSuppression: false, autoGainControl: false, channelCount: 2, sampleRate: 48_000 },
    systemAudio: 'include',
    selfBrowserSurface: 'exclude',
    surfaceSwitching: 'include',
  }
  return navigator.mediaDevices.getDisplayMedia(options).then((stream) => {
    // A shared screen is usually a film here, so smooth motion beats crisp text.
    for (const track of stream.getVideoTracks()) track.contentHint = 'motion'
    return stream
  })
}

export function stashScreenStream(roomID: string, stream: MediaStream): void {
  pendingStreams.get(roomID)?.getTracks().forEach((track) => track.stop())
  pendingStreams.set(roomID, stream)
}

export function takeScreenStream(roomID: string): MediaStream | null {
  const stream = pendingStreams.get(roomID) ?? null
  pendingStreams.delete(roomID)
  return stream
}

export function dropScreenStream(roomID: string): void {
  takeScreenStream(roomID)?.getTracks().forEach((track) => track.stop())
}

export function isScreenShareCancelled(error: unknown): boolean {
  return error instanceof DOMException && (error.name === 'NotAllowedError' || error.name === 'AbortError')
}

/** Where a member reaches the room's screens: the relay with their token, and the paths. */
export interface ScreenRelay {
  /** Empty while nobody publishes in the room: it has no relay yet, and nothing to watch. */
  url: string
  /**
   * The WebSocket way onto the same broadcasts, for WebKit and for a network
   * that drops UDP. Read-only; may be relative.
   */
  bridge?: string
  /** The bridge that also takes this member's own screen; only with the publish token. */
  publishBridge?: string
  /** The prefix every screen of this room hangs off. */
  base: string
  /** This member's own broadcast path. */
  path: string
  /** Whether the token allows publishing. */
  publish: boolean
  /** Whether members other than the host may publish right now. */
  open: boolean
  /** Asks again, the same way: a fresh bridge ticket for a connection that outlives one. */
  refresh?: () => Promise<ScreenRelay>
}

/** One member's broadcast path under a room's base. */
export function screenPath(base: string, memberId: string): string {
  return `${base}/${memberId}.hang`
}

export async function fetchScreenRelay(roomId: string, memberId: string, capability: string, publish = false): Promise<ScreenRelay> {
  const response = await fetch(`/api/rooms/${encodeURIComponent(roomId)}/screenshare/token`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ memberId, capability, publish }),
  })
  if (!response.ok) throw await relayRefusal(response, 'screenshare_disabled')
  const relay = await response.json() as ScreenRelay
  relay.refresh = () => fetchScreenRelay(roomId, memberId, capability, publish)
  return relay
}

function renewPublishBridge(relay: ScreenRelay): (() => Promise<string | undefined>) | undefined {
  const refresh = relay.refresh
  return refresh ? () => refresh().then((next) => next.publishBridge) : undefined
}

/** Puts this member on, or takes them off, the room's list of live screens. */
export async function setScreenLive(roomId: string, memberId: string, capability: string, live: boolean): Promise<void> {
  const response = await fetch(`/api/rooms/${encodeURIComponent(roomId)}/screenshare/live`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ memberId, capability, live }),
    keepalive: true,
  })
  if (!response.ok) {
    // The server names its refusals; the caller tells them apart.
    const body = await response.json().catch(() => null) as { error?: string } | null
    throw new Error(body?.error ?? 'screenshare live flag rejected')
  }
}

/**
 * The concrete codec strings the publisher itself probes, in the order we want
 * them tried. Hardware H.264 is the one encoder that exists on every machine
 * that can push 4K60 at all, and the one decoder every viewer has; the rest
 * are fallbacks for the platforms that lack it.
 */
const CODEC_CANDIDATES = ['avc1.640028', 'hev1.1.6.L93.B0', 'vp09.00.10.08', 'av01.0.08M.08'] as const

/**
 * Which codec family can actually take this size and frame rate in hardware.
 * The publisher only filters its own candidates by the prefix we hand back, so
 * probing the same strings it would probe keeps our answer and its answer the
 * same one.
 */
async function preferredCodec(width: number, height: number, framerate: number, bitrate: number): Promise<string | undefined> {
  for (const codec of CODEC_CANDIDATES) {
    try {
      const { supported } = await VideoEncoder.isConfigSupported({
        codec, width, height, framerate, bitrate,
        latencyMode: 'realtime',
        hardwareAcceleration: 'prefer-hardware',
        ...(codec.startsWith('avc1') ? { avc: { format: 'annexb' as const } } : {}),
        ...(codec.startsWith('hev1') ? { hevc: { format: 'annexb' as const } } : {}),
      })
      if (supported) return codec.split('.')[0]
    } catch { /* an unknown codec string is just a no */ }
  }
  return undefined
}

/**
 * The encoder knobs a preset comes down to. `maxPixels` and `frameRate` are
 * what keep 4K60 from being quietly downscaled — left unset, the encoder sizes
 * itself off the track's constraints — and `maxBitrate` is always set, so
 * the encoder never sizes itself off the connection's estimate.
 */
async function encoderConfig(quality: ScreenQuality, source: MediaStreamTrack): Promise<Publish.Video.Config> {
  const settings = source.getSettings()
  // The surface is what is really being sent: a 720p tab under a 4K preset
  // gets 720p's bitrate, not 4K's, or a modest uplink would drown.
  const width = Math.min(quality.width ?? Infinity, settings.width ?? quality.width ?? 1920)
  const height = Math.min(quality.height ?? Infinity, settings.height ?? quality.height ?? 1080)
  const frameRate = quality.frameRate ?? settings.frameRate ?? 30
  const maxBitrate = quality.maxBitrate && quality.width && quality.height
    ? Math.max(MIN_BITRATE, Math.round(quality.maxBitrate * (width * height) / (quality.width * quality.height)))
    : Math.max(MIN_BITRATE, Math.round(AUTO_BITRATE_1080P30 * (width * height) / (1920 * 1080) * (frameRate > 30 ? 1.5 : 1)))
  return {
    codec: await preferredCodec(width, height, frameRate, maxBitrate),
    keyframeInterval: KEYFRAME_INTERVAL_MS,
    bitrateScale: BITRATE_SCALE,
    ...(quality.width && quality.height ? { maxPixels: width * height } : {}),
    ...(quality.frameRate ? { frameRate: quality.frameRate } : {}),
    maxBitrate,
  }
}

/** What is really going out right now, for the readout under the stage. */
export interface ScreenSendStats {
  width: number
  height: number
  /** Measured over the last sample, not the target. */
  frameRate: number
  /** Bits per second, measured over the last sample. */
  bitrate: number
}

export interface ScreenPublisher {
  status: Publish.Signals.Getter<Publish.Net.Connection.ReloadStatus>
  /**
   * Resolves once the broadcast is on the relay. Only then may the room be
   * told this member is live: a viewer that subscribes earlier finds no track.
   */
  ready: Promise<void>
  /** Re-sizes and re-rates a live share in place, surface and encoder both. */
  setQuality(id: ScreenQualityId): Promise<void>
  /**
   * Swaps what is being sent without leaving the relay: viewers keep their
   * subscription and see the new surface from its first keyframe. A browser
   * publisher takes a stream, a companion publisher an encoded source; the
   * other kind is refused.
   */
  switchStream(stream: MediaStream): Promise<void>
  switchSource(source: EncodedSource): Promise<void>
  /** Replaces the soundtrack, or silences the share when given nothing. */
  setAudio(track: MediaStreamTrack | undefined): void
  /** Samples what the encoder is actually producing; returns null until it has. */
  sample(): ScreenSendStats | null
  close(): void
}

/** How often the catalog goes out again for viewers who joined after it was sent. */
const CATALOG_REFRESH_MS = 1_000

/**
 * The relay hands a new subscriber only the groups written after it joined,
 * and the catalog is one group written once, so whoever joins while someone
 * else already holds the catalog could wait forever for it. A section of our
 * own that ticks makes the catalog a new group every second; the player only
 * looks at video and audio, so the tick changes nothing for anyone watching.
 */
function refreshCatalog(broadcast: { catalog: { mutate(fn: (catalog: Record<string, unknown>) => void): void } }): () => void {
  let tick = 0
  const timer = setInterval(() => { tick += 1; broadcast.catalog.mutate((catalog) => { catalog.juntos = { tick } }) }, CATALOG_REFRESH_MS)
  return () => clearInterval(timer)
}

/** Encodes the stream's tracks and publishes them under the relay path until closed. */
export async function publishScreen(relay: ScreenRelay, stream: MediaStream, qualityId: ScreenQualityId): Promise<ScreenPublisher> {
  const Publish = await import('@moq/publish')
  const { Net, Signals } = Publish
  let [videoTrack] = stream.getVideoTracks()
  const [audioTrack] = stream.getAudioTracks()
  if (!videoTrack) throw new Error('screen stream has no video track')

  const connection = relayConnection(Net, relay.url, relay.publishBridge, renewPublishBridge(relay))
  // Our own signals stand behind the encoders' inputs, so a switch mid-share is one `set`.
  const videoSource = new Signals.Signal<Publish.Video.Source | undefined>(videoTrack as Publish.Video.Source)
  const audioSource = new Signals.Signal<Publish.Audio.Source | undefined>(audioTrack ? { track: audioTrack as Publish.Audio.StreamTrack, kind: 'music' } : undefined)
  const audioEnabled = new Signals.Signal(audioTrack !== undefined)
  const capture = new Publish.Video.Capture({ source: videoSource })
  const broadcast = new Publish.Broadcast({
    connection: connection.established,
    enabled: true,
    name: Net.Path.from(relay.path),
    display: capture.out.display,
  })
  const stopRefresh = refreshCatalog(broadcast as unknown as Parameters<typeof refreshCatalog>[0])
  let quality = screenQuality(qualityId)
  const config = new Signals.Signal<Publish.Video.Config | undefined>(await encoderConfig(quality, videoTrack))
  // Switching to another window mid-share changes the surface's size; the
  // bitrate follows it.
  const onSurfaceChange = () => { void encoderConfig(quality, videoTrack).then((next) => config.set(next)).catch(() => undefined) }
  videoTrack.addEventListener('configurationchange', onSurfaceChange)
  const video = new Publish.Video.Encoder('video', { broadcast, capture, enabled: true, config })
  const audio = new Publish.Audio.Encoder('audio', {
    broadcast,
    enabled: audioEnabled,
    source: audioSource,
    codec: { mime: 'opus', bitrate: SCREEN_AUDIO_BITRATE },
  })

  const ready = whenPublished(broadcast)

  let last: { frames: number; bytes: number; at: number } | null = null

  return {
    status: connection.status,
    ready,
    async setQuality(id) {
      quality = screenQuality(id)
      // The surface has to grow before the encoder is told it may: a track
      // still handing over 1080p frames would only be re-encoded, not resized.
      await videoTrack.applyConstraints(displayConstraints(quality)).catch(() => undefined)
      config.set(await encoderConfig(quality, videoTrack))
      last = null
    },
    async switchStream(next) {
      const [nextVideo] = next.getVideoTracks()
      if (!nextVideo) throw new Error('screen stream has no video track')
      const previous = videoTrack
      previous.removeEventListener('configurationchange', onSurfaceChange)
      videoTrack = nextVideo
      videoTrack.addEventListener('configurationchange', onSurfaceChange)
      config.set(await encoderConfig(quality, videoTrack))
      videoSource.set(videoTrack as Publish.Video.Source)
      previous.stop()
      const [nextAudio] = next.getAudioTracks()
      audioSource.set(nextAudio ? { track: nextAudio as Publish.Audio.StreamTrack, kind: 'music' } : undefined)
      audioEnabled.set(nextAudio !== undefined)
      last = null
    },
    async switchSource() { throw new Error('a browser share cannot take encoded frames') },
    setAudio(track) {
      audioSource.set(track ? { track: track as Publish.Audio.StreamTrack, kind: 'music' } : undefined)
      audioEnabled.set(track !== undefined)
    },
    sample() {
      const resolved = video.out.resolved.peek()
      const stats = video.out.stats.peek()
      const at = performance.now()
      const previous = last
      last = { frames: stats.frames, bytes: stats.bytes, at }
      if (!resolved || !previous || at - previous.at < 250) return null
      const seconds = (at - previous.at) / 1000
      return {
        width: resolved.width,
        height: resolved.height,
        frameRate: (stats.frames - previous.frames) / seconds,
        bitrate: ((stats.bytes - previous.bytes) * 8) / seconds,
      }
    },
    close() {
      videoTrack.removeEventListener('configurationchange', onSurfaceChange)
      stopRefresh()
      audio.close()
      video.close()
      broadcast.close()
      capture.close()
      connection.close()
    },
  }
}

export type ScreenWatchStatus = 'offline' | 'loading' | 'live'

export interface ScreenWatcher {
  status: Watch.Signals.Getter<ScreenWatchStatus>
  muted: Watch.Signals.Signal<boolean>
  /** 0 to 1, applied on top of `muted`. */
  volume: Watch.Signals.Signal<number>
  /** Whether the publisher's catalog carries sound; undefined until the catalog arrives. */
  hasAudio: Watch.Signals.Getter<boolean | undefined>
  /** Drops what is buffered and starts over from the newest group, keeping the connection and the catalog. */
  jump(): void
  close(): void
}

/**
 * The jitter floor of a shared screen. 'real-time' sizes the buffer from the
 * RTT alone (~50 ms), thinner than one late 20 ms Opus group crossing the
 * relay, and the audio ring never rebuilds after running dry: every hiccup
 * was a gap and then a skip. Video and audio share the one clock, so they
 * stay in step at the cost of a quarter second more delay.
 */
const SCREEN_LATENCY_MS = 250
/** How long a jump waits between dropping the old subscriptions and opening new ones. */
const RESUBSCRIBE_GAP_MS = 1_500
/**
 * Sound that stops while the picture keeps going does not come back by
 * itself: an audio group lost on the relay can leave the decoder waiting for
 * good. Past this much picture without sound the audio alone is reopened,
 * and the picture never stops.
 */
const AUDIO_STALL_MS = 4_000
const AUDIO_BEHIND_MS = 3_000
/**
 * The other way round: the relay can end its own subscription to the
 * publisher's video and never take it again (seen with the Mac app), leaving
 * the sound going over a frozen picture. Past this long without a picture
 * while the sound plays, the video alone is opened again. A browser sharing a
 * still screen sends no frames either, so each try that brings nothing waits
 * twice as long as the last, up to the ceiling.
 */
const VIDEO_STALL_MS = 6_000
const VIDEO_STALL_MAX_MS = 60_000
/*
 * The relay can drop both of its subscriptions to the publisher too. Sound
 * that should play never stands still, silence included, so a broadcast still
 * live with neither moving for as long is opened again whole, on the same
 * doubling wait.
 */
const AUDIO_WATCH_EVERY_MS = 1_000
const AUDIO_RECOVERY_COOLDOWN_MS = 15_000

/**
 * Subscribes to one publisher's path and paints it on the canvas, with the
 * audio on the speakers, until closed.
 *
 * A publisher that switches surface or resizes rewrites its video entry in
 * the catalog, and the player resubscribes to the track; the decoder it hands
 * the frames to is patched (see `patches/`) to wait for the next keyframe
 * instead of dying on a delta that lands first.
 */
export async function watchScreen(relay: ScreenRelay, path: string, canvas: HTMLCanvasElement, muted = false, latency?: Watch.Latency, volume = 1): Promise<ScreenWatcher> {
  const Watch = await import('@moq/watch')
  const { Net, Signals } = Watch

  const connection = watchConnection(Net, relay)
  const broadcast = new Watch.Broadcast({ connection: connection.established, enabled: true, name: Net.Path.from(path) })
  const mutedSignal = new Signals.Signal(muted)
  const volumeSignal = new Signals.Signal(volume)
  const hasAudio = new Signals.Signal<boolean | undefined>(undefined)
  const catalogWatch = new Signals.Effect()
  catalogWatch.run((effect) => {
    const catalog = effect.get(broadcast.out.catalog)
    hasAudio.set(catalog === undefined ? undefined : catalog.audio !== undefined)
  })

  let media: {
    audio: () => Watch.Audio.Decoder | null
    video: () => Watch.Video.Decoder | null
    reopenAudio: () => void
    reopenVideo: () => void
  } | null = null

  const open = () => {
    const videoSource = new Watch.Video.Source({ broadcast, supported: Watch.Video.Decoder.supported })
    const audioSource = new Watch.Audio.Source({ broadcast, supported: Watch.Audio.Decoder.supported })
    const sync = new Watch.Sync({
      latency: latency ?? { min: SCREEN_LATENCY_MS as Watch.Net.Time.Milli },
      connection: connection.established,
      video: videoSource.out.jitter,
      audio: audioSource.out.jitter,
    })
    // The decoder holds the video subscription, so the picture can be taken
    // again with the sound left playing.
    let video: Watch.Video.Decoder | null = null
    const openVideo = () => {
      const decoder = new Watch.Video.Decoder(videoSource, sync, { enabled: true, paced: true })
      const renderer = new Watch.Video.Renderer(decoder, { canvas, visible: 'always' })
      video = decoder
      return () => {
        video = null
        // The renderer goes first, so the canvas keeps the last picture instead of going black.
        renderer.close()
        decoder.close()
      }
    }
    let closeVideo = openVideo()
    let reopenVideo: ReturnType<typeof setTimeout> | null = null

    // The decoder holds the subscription and the AudioContext, so sound can
    // start over on its own while the picture keeps going.
    let audio: Watch.Audio.Decoder | null = null
    const openAudio = () => {
      const audioEnabled = new Signals.Signal(false)
      const decoder = new Watch.Audio.Decoder(audioSource, sync, { enabled: audioEnabled })
      const emitter = new Watch.Audio.Emitter(decoder, { volume: volumeSignal, muted: mutedSignal, paused: false })
      // Audio is only downloaded while something can play it.
      const signals = new Signals.Effect()
      signals.proxy(audioEnabled, emitter.out.enabled)
      audio = decoder
      return () => {
        audio = null
        signals.close()
        emitter.close()
        decoder.close()
      }
    }
    let closeAudio = openAudio()
    let reopenAudio: ReturnType<typeof setTimeout> | null = null
    media = {
      audio: () => audio,
      video: () => video,
      reopenVideo: () => {
        if (reopenVideo !== null) return
        closeVideo()
        closeVideo = () => undefined
        reopenVideo = setTimeout(() => {
          reopenVideo = null
          closeVideo = openVideo()
        }, RESUBSCRIBE_GAP_MS)
      },
      reopenAudio: () => {
        if (reopenAudio !== null) return
        closeAudio()
        closeAudio = () => undefined
        reopenAudio = setTimeout(() => {
          reopenAudio = null
          closeAudio = openAudio()
        }, RESUBSCRIBE_GAP_MS)
      },
    }

    return () => {
      media = null
      if (reopenAudio !== null) clearTimeout(reopenAudio)
      if (reopenVideo !== null) clearTimeout(reopenVideo)
      closeAudio()
      closeVideo()
      sync.close()
      audioSource.close()
      videoSource.close()
    }
  }
  let closeMedia = open()
  let reopen: ReturnType<typeof setTimeout> | null = null
  const jump = () => {
    if (reopen !== null) return
    closeMedia()
    closeMedia = () => undefined
    // Resubscribing on the same connection while the relay is still tearing the old
    // subscriptions down left the new ones starved after a few groups.
    reopen = setTimeout(() => {
      reopen = null
      closeMedia = open()
    }, RESUBSCRIBE_GAP_MS)
  }

  let silentSince: { video: number; at: number } | null = null
  // The picture is judged by the wall clock: after a resubscription that the
  // relay leaves starved there is no picture timestamp to compare at all.
  let lastVideo: number | undefined
  let lastAudio: number | undefined
  let videoMovedAt = performance.now()
  let audioMovedAt = performance.now()
  let videoWait = VIDEO_STALL_MS
  let videoSince: number | null = null
  let recoveredAt = 0
  const audioWatch = setInterval(() => {
    const now = performance.now()
    const videoAt = media?.video()?.out.timestamp.peek()
    const audioAt = media?.audio()?.out.timestamp.peek()
    const expectsSound = hasAudio.peek() === true && !mutedSignal.peek() && volumeSignal.peek() > 0
    // Sound held back until a tap (iOS) is not stuck; reopening it would only make another held-back context.
    if (audioLocked()) { silentSince = null; return }
    if (videoAt === undefined) videoSince = null
    else if (videoAt !== lastVideo) {
      videoSince ??= now
      videoMovedAt = now
      // Only a picture that keeps moving well past being taken again counts as back: a
      // reopened still screen hands over its last few frames and stops.
      if (now - videoSince >= VIDEO_STALL_MS) videoWait = VIDEO_STALL_MS
    }
    lastVideo = videoAt
    if (audioAt !== lastAudio) { lastAudio = audioAt; audioMovedAt = now }
    const soundGoing = expectsSound && now - audioMovedAt < AUDIO_WATCH_EVERY_MS * 2
    if (soundGoing && now - videoMovedAt >= videoWait) {
      console.warn(`screen picture still for ${Math.round(now - videoMovedAt)} ms while the sound plays, reopening it`)
      videoMovedAt = now
      videoWait = Math.min(videoWait * 2, VIDEO_STALL_MAX_MS)
      media?.reopenVideo()
      return
    }
    const live = broadcast.out.status.peek() === 'live'
    if (live && media && expectsSound && now - videoMovedAt >= videoWait && now - audioMovedAt >= videoWait) {
      console.warn(`screen picture and sound still for ${Math.round(now - audioMovedAt)} ms, resubscribing`)
      videoMovedAt = now
      audioMovedAt = now
      videoWait = Math.min(videoWait * 2, VIDEO_STALL_MAX_MS)
      jump()
      return
    }
    if (!expectsSound || videoAt === undefined || audioAt === undefined) { silentSince = null; return }
    const behind = videoAt - audioAt
    if (behind < AUDIO_BEHIND_MS) { silentSince = null; return }
    silentSince ??= { video: videoAt, at: now }
    if (videoAt - silentSince.video < AUDIO_STALL_MS || now - recoveredAt < AUDIO_RECOVERY_COOLDOWN_MS) return
    console.warn(`screen audio ${Math.round(behind)} ms behind the picture, reopening it`)
    silentSince = null
    recoveredAt = now
    media?.reopenAudio()
  }, AUDIO_WATCH_EVERY_MS)

  return {
    status: broadcast.out.status,
    muted: mutedSignal,
    volume: volumeSignal,
    hasAudio,
    jump,
    close() {
      clearInterval(audioWatch)
      if (reopen !== null) clearTimeout(reopen)
      closeMedia()
      catalogWatch.close()
      broadcast.close()
      connection.close()
    },
  }
}

/** Frames already encoded elsewhere (the jlocal companion), with what the catalog needs to say about them. */
export interface EncodedSource {
  width: number
  height: number
  frameRate: number
  bitrate: number
  /** Starts delivering frames, the first one a keyframe; returns the closer. */
  open(onFrame: (frame: EncodedFrame) => void, onEnd: () => void): () => void
}

/** A companion that sends nothing for this long is published with a codec string every H.264 decoder accepts. */
const CODEC_PROBE_MS = 1_500
const DEFAULT_H264_CODEC = 'avc1.640028'

/**
 * Opens the source just long enough to read the codec out of its first
 * keyframe. A still screen can hold back that frame for a while, so this
 * gives up after a bit with the safe default rather than keeping viewers
 * waiting for a catalog.
 */
function probeCodec(source: EncodedSource): Promise<string> {
  return new Promise((resolve) => {
    let settled = false
    const finish = (codec: string) => {
      if (settled) return
      settled = true
      clearTimeout(timer)
      close()
      resolve(codec)
    }
    const timer = setTimeout(() => finish(DEFAULT_H264_CODEC), CODEC_PROBE_MS)
    const close = source.open((frame) => {
      if (frame.keyframe) finish(codecFromAnnexB(frame.data) ?? DEFAULT_H264_CODEC)
    }, () => finish(DEFAULT_H264_CODEC))
  })
}

/**
 * Publishes access units as they are, with no WebCodecs. The catalog entry is
 * written before anyone subscribes, since viewers only ask for tracks it names;
 * the source reopens for each new track or switch (each must start on a
 * keyframe) and timestamps keep climbing across reopenings.
 */
export async function publishEncodedScreen(relay: ScreenRelay, initial: EncodedSource, audioTrack?: MediaStreamTrack): Promise<ScreenPublisher> {
  const [Publish, Hang] = await Promise.all([import('@moq/publish'), import('@moq/hang/container')])
  const { Net, Signals } = Publish
  const connection = relayConnection(Net, relay.url, relay.publishBridge, renewPublishBridge(relay))
  const source = new Signals.Signal<EncodedSource>(initial)
  const display = new Signals.Signal<{ width: number; height: number } | undefined>({ width: initial.width, height: initial.height })
  const broadcast = new Publish.Broadcast({ connection: connection.established, enabled: true, name: Net.Path.from(relay.path), display })
  const stopRefresh = refreshCatalog(broadcast as unknown as Parameters<typeof refreshCatalog>[0])
  const rendition = broadcast.video('video')
  const audioSource = new Signals.Signal<Publish.Audio.Source | undefined>(audioTrack ? { track: audioTrack as Publish.Audio.StreamTrack, kind: 'music' } : undefined)
  const audioEnabled = new Signals.Signal(audioTrack !== undefined)
  const audio = new Publish.Audio.Encoder('audio', {
    broadcast,
    enabled: audioEnabled,
    source: audioSource,
    codec: { mime: 'opus', bitrate: SCREEN_AUDIO_BITRATE },
  })

  const codec = await probeCodec(initial)
  const setCatalog = (current: EncodedSource) => {
    rendition.config.set({
      codec,
      codedWidth: current.width,
      codedHeight: current.height,
      framerate: current.frameRate,
      bitrate: current.bitrate || undefined,
      optimizeForLatency: true,
      container: { kind: 'legacy' },
      jitter: Math.ceil(1000 / current.frameRate),
    } as Parameters<typeof rendition.config.set>[0])
  }
  setCatalog(initial)

  let frames = 0
  let bytes = 0
  // The last timestamp put on the wire; every reopened source continues from it.
  let lastTimestamp = -1
  const signals = new Signals.Effect()
  signals.run((effect) => {
    const track = effect.get(rendition.track)
    if (!track) return
    const producer = new Hang.Legacy.Producer(track)
    effect.cleanup(() => producer.close())
    effect.run((inner) => {
      const current = inner.get(source)
      const base = lastTimestamp < 0 ? 0 : lastTimestamp + Math.ceil(1_000_000 / current.frameRate)
      let started = false
      const close = current.open((frame) => {
        if (!started) {
          if (!frame.keyframe) return
          started = true
        }
        frames += 1
        bytes += frame.data.byteLength
        const timestamp = base + frame.timestamp
        lastTimestamp = timestamp
        try {
          producer.encode(frame.data, timestamp as Publish.Net.Time.Micro, frame.keyframe)
        } catch { /* the track closed under us; the effect cleans up */ }
      }, () => {
        // A feed that ends is either being switched out — the next one takes
        // over on this same track — or the companion is gone, and then the
        // share is stopped from above; the track outlives the feed either way.
      })
      inner.cleanup(close)
    })
  })

  const ready = whenPublished(broadcast)

  let last: { frames: number; bytes: number; at: number } | null = null
  return {
    status: connection.status,
    ready,
    async setQuality() { /* the companion owns its size; a new share picks another */ },
    async switchStream() { throw new Error('a companion share cannot take a browser stream') },
    async switchSource(next) {
      display.set({ width: next.width, height: next.height })
      setCatalog(next)
      source.set(next)
      last = null
    },
    setAudio(track) {
      audioSource.set(track ? { track: track as Publish.Audio.StreamTrack, kind: 'music' } : undefined)
      audioEnabled.set(track !== undefined)
    },
    sample() {
      const current = source.peek()
      const at = performance.now()
      const previous = last
      last = { frames, bytes, at }
      if (!previous || at - previous.at < 250) return null
      const seconds = (at - previous.at) / 1000
      return {
        width: current.width,
        height: current.height,
        frameRate: (frames - previous.frames) / seconds,
        bitrate: ((bytes - previous.bytes) * 8) / seconds,
      }
    },
    close() {
      stopRefresh()
      signals.close()
      audio.close()
      rendition.close()
      broadcast.close()
      connection.close()
    },
  }
}
