import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { openRoomInApp } from '../openInApp'
import { ensureHuman } from '../human'
import { NotFoundPage, OpenedInAppPage } from '../components/LostPage'
import { useMessageChime } from '../chat/useMessageChime'
import { ChaptersPanel } from '../player/ChaptersPanel'
import { CopyErrorReport } from '../components/CopyErrorReport'
import { StillThere } from '../components/StillThere'
import { caretToEndOnFocus } from '../ui/caret'
import { UploadAvailability, type OpeningWait } from '../components/UploadAvailability'
import { X } from 'lucide-react'
import { useT, type Translator } from '../i18n/useT'
import { Player } from '../player/Player'
import { regionHolds } from '../player/regions'
import { useSync } from '../player/useSync'
import { displayCaptureAvailable, screenShareSupported } from '../screenshare'
import { ScreenStage, screenStartedNotice, useScreenShareNotices } from '../screen/ScreenStage'
import { useScreenShare } from '../screen/useScreenShare'
import { JlocalPicker } from '../screen/JlocalPicker'
import { AppScreenPicker } from '../screen/AppScreenPicker'
import { encodedPicker } from '../screen/encodedOrigin'
import { appCanCapture } from '../desktop/screen'
import { closeLocalCopy, followLocalCopy, localMediaFor, openLocalCopy, setLocalRenditions, useLocalRoomMedia } from '../desktop/localRoom'
import { openDownloadApp } from '../components/DownloadApp'
import { isDesktop } from '../platform'
import { localStatus, playableRoom } from '../desktop/localView'
import { canDriveMedia, canOpenStage, currentSpotlight, hasMedia, stagesOf } from '../room/stages'
import { useStageHosts } from '../room/stageHosts'
import { emptyRoom, fetchRoomInfo, useLiveRoom } from '../room/useLiveRoom'
import { EntryScreen, EntrySkeleton, RoomView, WaitingRoom } from '../room/ui'
import { useRoomStrings } from '../room/ui/strings'
import { useRoomTv } from '../tvlink/useRoomTv'
import type { ChatMessage as ViewChatMessage, EntryViewModel, Person, RoomViewModel, ShareSource, Stage as ViewStage } from '../room/model'
import { claimOwnerFromHash, fetchRoomPreview, noteLeft, rememberForReload, requestJoinTicket, setRoomAccess, takeLeft, takeReload, type JoinMode, type LeftReason, type RoomPreview } from '../join'
import { useLocalMedia } from '../call/useLocalMedia'
import { localLevel } from '../call/media'
import { voiceLevel } from '../call/speaking'
import { discordLoginUrl, profilePath, updateMe, useMe } from '../account'
import { serializeAvatar } from '../mascot'
import { avatarOf, loadPickedAvatar, savePickedAvatar } from '../room/avatar'
import { useCall, type CallMessage } from '../call/useCall'
import { CallProvider, CallVideo } from '../call/CallVideo'
import { Button } from '../ui/Button'
import { MorphPanel } from '../ui/MorphPanel'
import { useMorphingStep } from '../ui/useMorphingStep'
import { Dialog, DialogContent } from '../ui/Dialog'
import { useToast } from '../ui/toastContext'
import { playEnteredChime, playJoinChime, playKnockChime, playLeaveChime, playRequestChime, preloadChimes } from '../ui/chime'
import type { ChatEntry, LocalCopy, Member, PresenceEvent, RoomInfo, RoomWaiting } from '../types'
const ExtensionsPanel = lazy(() => import('../extensions/ExtensionsPanel').then((module) => ({ default: module.ExtensionsPanel })))
import { refreshSource, type LoadedExtension } from '../extensions/bridge'
import { freshInstalled, installedExtension } from '../extensions/installed'
import { needsApp, torrentMagnet, type ExtPlay, type ExtensionPlace } from '../extensions/protocol'
import { appReads, appRelay, relayFor } from '../extensions/relay'
import { importExtensionSubtitles } from '../extensions/subtitles'
import { extensionDefaults, extensionPlace, loadPublicConfig, usePublicConfig } from '../publicConfig'
import { UnsupportedMediaError } from '../pipeline/unsupported'
import { WorkerProbes } from '../components/WorkerProbes'
import { TorrentPicker } from '../components/TorrentPicker'
import { DrivePicker, drivePlaybackUrls } from '../components/DrivePicker'
import { YoutubePicker } from '../components/YoutubePicker'
import { LiveStage } from '../components/LiveStage'
import { moveLive, startYoutubeLive, stopLive } from '../live'
import { YoutubeError, isYoutubeError, openYoutube, youtubeErrorKey, youtubeErrorRetryable, type YoutubeSession } from '../youtube'
import { PipelineChip } from '../components/PipelineChip'
import { openTorrent, type TorrentSession, type TorrentVideoFile, type WorkerProbe } from '../torrent'
import { isTorrentError, torrentErrorKey, torrentErrorRetryable } from '../torrentErrors'
import { MAX_UPLOAD_BYTES } from '../limits'
import {
  FILE_UNREADABLE,
  SOURCE_UNREACHABLE,
  UNSUPPORTED_MEDIA,
  WORKER_UNREACHABLE,
  REMUX_UNAVAILABLE,
  assertReadable,
  changeRoomSource,
  torrentCopy,
  youtubeCopy,
  lastUploadFailureDetail,
  subscribeUploadDone,
  subscribeUploadProgress,
  startFileUpload,
  isRemoteProduction,
  startTorrentUpload,
  startUrlUpload,
  startYoutubeUpload,
  startExtensionUpload,
  ExtensionNeedsAppError,
  openExtensionSource,
  extensionHlsRenewer,
  sourceKindFor,
  youtubeFileName,
  type MediaSourceKind,
  type RoomUploadProgress,
  remuxHandleFor,
  torrentStatsFor,
  uploadActive,
  resumableSourceFor,
  clearResumableSource,
  ownerTokenFor,
  sourceOriginFor,
} from '../upload'
import { rememberSeat } from '../pipeline/producerProof'
import { expectedPositionMs } from '../player/position'
import { isReaction, splitReactions } from '../room/reactions'
import type { TorrentStats } from '../torrent'

const PREPARING_POLL_MS = 3_000
/** How long a guest's own copy has to show its first frame before the bucket takes over. */
const LOCAL_COPY_START_MS = 30_000
// How long a pipeline may go quiet before the room counts as unproduced: long
// enough to outlast a cold seek, well short of the server's claim sweep.
const PRODUCER_ALIVE_MS = 90_000

/** A room, mounted above the routes: full screen on its own route, and
    once you are in the call, waiting in the corner while you browse. */
export function RoomPage({ id, onInCall }: { id: string; onInCall: (inCall: boolean) => void }) {
  const t = useT()
  // The app took the room: this tab waits instead of joining it a second time.
  const [inApp, setInApp] = useState(false)
  useEffect(() => {
    let live = true
    void openRoomInApp(id).then((handed) => { if (live && handed) setInApp(true) })
    return () => { live = false }
  }, [id])
  const [room, setRoom] = useState<RoomInfo | null>(null)
  const [preview, setPreview] = useState<RoomPreview | null>(null)
  const [missing, setMissing] = useState(false)
  // Put out of the room a moment ago: this page says so and nothing more.
  const [left, setLeft] = useState<LeftReason | null>(() => takeLeft(id))
  // A reload walks straight back in: the seat is still being held. Not after
  // leaving, though: that reload was the room letting the tab go.
  const [entered, setEntered] = useState<{ nickname: string; mic: boolean; cam: boolean } | null>(() => {
    const nickname = takeReload(id)
    return nickname && !left ? { nickname, mic: false, cam: false } : null
  })
  useEffect(() => {
    onInCall(entered !== null)
    return () => onInCall(false)
  }, [entered, onInCall])
  useEffect(() => {
    if (!entered) return
    const remember = () => rememberForReload(id, entered.nickname)
    window.addEventListener('pagehide', remember)
    return () => window.removeEventListener('pagehide', remember)
  }, [entered, id])
  const [entryError, setEntryError] = useState<string | undefined>()
  const [busy, setBusy] = useState(false)
  const owner = useMemo(() => claimOwnerFromHash(id) || ownerTokenFor(id) !== '', [id])
  const local = useLocalMedia()
  const { me, loading: meLoading } = useMe()
  const [picked, setPicked] = useState(loadPickedAvatar)
  // The microphone's level at the door, for the mascot to talk with.
  const meterRef = useRef<{ level(): number; close(): void } | null>(null)
  useEffect(() => {
    if (!local.micTrack) return
    const meter = localLevel(local.micTrack)
    meterRef.current = meter
    return () => {
      meter.close()
      if (meterRef.current === meter) meterRef.current = null
    }
  }, [local.micTrack])
  const micLevel = useCallback(() => voiceLevel(meterRef.current?.level() ?? 0), [])

  useEffect(() => {
    if (window.location.search) window.history.replaceState(null, '', `${window.location.pathname}${window.location.hash}`)
  }, [])

  useEffect(() => {
    const controller = new AbortController()
    void fetch(`/api/rooms/${encodeURIComponent(id)}`, { signal: controller.signal }).then(async (response) => {
      if (response.status === 404) { setMissing(true); return }
      if (response.status === 403) return
      if (!response.ok) throw new Error('room request failed')
      setRoom(await response.json() as RoomInfo)
    }).catch((error: unknown) => {
      if (!(error instanceof DOMException && error.name === 'AbortError')) setMissing(true)
    })
    void fetchRoomPreview(id).then((found) => {
      if (found) setPreview(found)
      else setMissing(true)
    }).catch(() => undefined)
    return () => controller.abort()
  }, [id])

  if (missing || left === 'gone') return <NotFoundPage title={t('room.expired')} />
  if (left) return <LeftRoom reason={left} onRejoin={() => setLeft(null)} />
  if (!preview || meLoading) return <EntrySkeleton />
  if (inApp && !entered) return <OpenedInAppPage onStay={() => setInApp(false)} />

  const joinMode: JoinMode = owner ? 'open' : preview.joinMode
  if (!entered) {
    const storedNickname = (() => { try { return localStorage.getItem('ss.nickname') || '' } catch { return '' } })()
    const entryAvatar = me?.avatar || picked || serializeAvatar(avatarOf(undefined, storedNickname || id))
    const vm: EntryViewModel = {
      name: preview.name || room?.fileName || '',
      joinMode,
      present: preview.nicknames,
      presentCount: preview.memberCount,
      nickname: storedNickname,
      mic: local.mic,
      cam: local.cam,
      level: micLevel,
      avatar: entryAvatar,
      setAvatar: (next) => {
        savePickedAvatar(next)
        setPicked(next)
        if (me) void updateMe({ avatar: next }).catch(() => undefined)
      },
      account: me ? { id: me.id } : null,
      loginUrl: discordLoginUrl(`/room/${id}`),
      busy,
      error: entryError,
      setMic: (on) => { void local.setMic(on) },
      setCam: (on) => { void local.setCam(on) },
      renderPreview: () => <PreviewVideo stream={local.previewStream} />,
      join: ({ nickname: typed, password }) => {
        setEntryError(undefined)
        const nickname = me?.nickname || typed || guestName()
        const go = () => {
          try { localStorage.setItem('ss.nickname', nickname) } catch {}
          // The face shown at the door is the one the room sees.
          if (!picked) savePickedAvatar(entryAvatar)
          // An account without a face keeps the one it walked in with.
          if (me && !me.avatar) void updateMe({ avatar: entryAvatar }).catch(() => undefined)
          const choice = { nickname, mic: local.mic, cam: local.cam }
          void local.setMic(false)
          void local.setCam(false)
          setEntered(choice)
        }
        setBusy(true)
        const ticket = async () => { if (joinMode === 'password') await requestJoinTicket(id, password) }
        void ensureHuman().then(ticket).then(go).catch((error: unknown) => {
          const code = error instanceof Error ? error.message : 'failed'
          setEntryError(t(code === 'bad_password' ? 'room.badPassword' : code === 'too_many_attempts' ? 'room.tooManyAttempts' : code === 'busy' ? 'room.busy' : code === 'human_failed' ? 'human.failed' : 'room.error'))
        }).finally(() => setBusy(false))
      },
    }
    return <EntryScreen vm={vm} />
  }
  return (
    <ConnectedRoom
      roomId={id}
      initialRoom={room}
      roomName={preview.name ?? ''}
      nickname={entered.nickname}
      initialMedia={{ mic: entered.mic, cam: entered.cam }}
      onPasswordAgain={(bad) => {
        setEntryError(bad ? t('room.badPassword') : undefined)
        setPreview((current) => current ? { ...current, joinMode: 'password' } : current)
        setEntered(null)
      }}
    />
  )
}

/**
 * The page a tab lands on once the room let it go. Nothing of the room is
 * mounted: the tab reloaded into this, so no player, call, screen or upload
 * of the room it was in is left running. Someone put out has no way back from
 * here; only the host lets them in again.
 */
function LeftRoom({ reason, onRejoin }: { reason: Exclude<LeftReason, 'gone'>; onRejoin: () => void }) {
  const t = useT()
  const title = reason === 'kicked' ? 'room.kickedTitle' : reason === 'replaced' ? 'room.replacedTitle' : 'room.closedIdleTitle'
  return (
    <main className="center-state">
      <Dialog open onOpenChange={() => undefined}>
        <DialogContent
          className="still-there-dialog"
          closeLabel={t('room.closedIdleHome')}
          title={t(title)}
          onCloseClick={() => { window.location.assign('/') }}
        >
          <div className="closed-idle-actions">
            {reason === 'kicked' ? null : (
              <button type="button" className="primary-button" autoFocus onClick={onRejoin}>
                {t(reason === 'replaced' ? 'room.replacedRejoin' : 'room.closedIdleRejoin')}
              </button>
            )}
            <Link className={reason === 'kicked' ? 'primary-button' : 'secondary-button'} to="/">{t('room.closedIdleHome')}</Link>
          </div>
        </DialogContent>
      </Dialog>
    </main>
  )
}

function PreviewVideo({ stream }: { stream: MediaStream | null }) {
  const ref = useRef<HTMLVideoElement>(null)
  useEffect(() => {
    if (ref.current) ref.current.srcObject = stream
  }, [stream])
  return <video ref={ref} autoPlay muted playsInline style={{ width: '100%', height: '100%', objectFit: 'cover', transform: 'scaleX(-1)' }} />
}

type GateStep = 'join' | 'expired' | 'denied' | 'preparing' | 'buffering' | 'failed' | 'error' | null

/** One panel that changes what it asks for, rather than swapping screens. */
function RoomGate({ step, room, onJoin, progress, preparation, swarm, wait, overlay = false, inline = false, leaving = false, failure, errorMessage }: {
  step: GateStep
  room?: RoomInfo
  onJoin?: (nickname: string) => void
  progress?: RoomUploadProgress | null
  preparation?: RoomInfo['preparation']
  swarm?: TorrentStats | null
  wait?: OpeningWait | null
  /** Laid over the room rather than in place of it. */
  overlay?: boolean
  /** In the media's stage, beside the others, rather than in place of the room. */
  inline?: boolean
  leaving?: boolean
  failure?: string | null
  errorMessage?: string
}) {
  const t = useT()
  const [draft, setDraft] = useState('')
  const { shown, morphing } = useMorphingStep(step)
  const Shell = inline ? 'div' : 'main'
  return (
    <Shell
      className={inline ? 'player-wrap' : `center-state${overlay ? ' gate-overlay' : ''}${leaving ? ' is-leaving' : ''}`}
      style={inline ? { display: 'grid', placeItems: 'center', padding: 16, overflow: 'auto' } : undefined}
    >
      <MorphPanel className="gate-panel raised" sizeKey={shown} morphing={morphing}>
        {shown === 'join' ? (
          <form className="join-card" onSubmit={(event) => {
            event.preventDefault()
            onJoin?.(draft.trim() || guestName())
          }}>
            <h1>{t('room.joinTitle')}</h1>
            <p>{t('room.joinGuide')}</p>
            <label htmlFor="join-nickname">{t('home.nickname')}</label>
            <input
              id="join-nickname"
              className="sunken text-field"
              autoFocus
              value={draft}
              maxLength={64}
              placeholder={t('home.nicknamePlaceholder')}
              onFocus={caretToEndOnFocus}
              onChange={(event) => setDraft(event.target.value)}
            />
            <button type="submit" className="primary-button">{t('room.join')}</button>
          </form>
        ) : null}

        {shown === 'preparing' || shown === 'buffering' ? (
          <UploadAvailability progress={progress ?? null} preparation={preparation} swarm={swarm} wait={shown === 'buffering' ? wait ?? { secondsLeft: null, cold: false } : null} t={t} />
        ) : null}

        {shown === 'denied' ? (
          <div className="gate-centered">
            <h1>{t('room.denied')}</h1>
            <Link className="primary-button" to="/">{t('room.new')}</Link>
          </div>
        ) : null}

        {shown === 'expired' ? (
          <div className="gate-centered">
            <h1>{t('room.expired')}</h1>
            <Link className="primary-button" to="/">{t('room.new')}</Link>
          </div>
        ) : null}

        {shown === 'failed' ? (
          <div className="gate-centered gate-bad">
            <h1>{t('room.uploadFailed')}</h1>
            {failure === FILE_UNREADABLE ? <p>{t('error.fileChanged')}</p> : null}
            {failure === UNSUPPORTED_MEDIA ? <p>{t('error.unsupportedMedia')}</p> : null}
            {failure === SOURCE_UNREACHABLE ? <p>{t('error.sourceUnreachable')}</p> : null}
            {failure === WORKER_UNREACHABLE ? <p>{t('error.workerUnreachable')}</p> : null}
            {failure === REMUX_UNAVAILABLE ? <p>{t('error.remuxUnavailable')}</p> : null}
            <Link className="primary-button" to="/">{t('room.new')}</Link>
            {room ? <CopyErrorReport room={room} failure={failure ?? null} detail={lastUploadFailureDetail()} t={t} /> : null}
          </div>
        ) : null}

        {shown === 'error' ? (
          <div className="gate-centered gate-bad">
            <h1>{t('room.error')}</h1>
            {errorMessage ? <p>{errorMessage}</p> : null}
            <Link className="primary-button" to="/">{t('room.new')}</Link>
            {room ? <CopyErrorReport room={room} failure={errorMessage ?? 'server'} detail={lastUploadFailureDetail()} t={t} /> : null}
          </div>
        ) : null}
      </MorphPanel>
    </Shell>
  )
}

/** Signs an extension's HLS again by asking the extension, out of sight, for the same `ref`. */
function extensionRenewer(extension: LoadedExtension, place: ExtensionPlace | undefined, ref: string, locale: string) {
  return extensionHlsRenewer(async () => {
    const source = await refreshSource(extension, place, ref, locale)
    return source && (source.kind === 'hls' || source.kind === 'file') ? source : null
  }, { relay: (source) => appRelay(source.headers) ?? relayFor(extension, place), hosts: extension.manifest.hosts.media })
}

// Mirrors the guest name the server hands out, so a blank field is valid.
function guestName(): string {
  const alphabet = 'abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789'
  const random = crypto.getRandomValues(new Uint8Array(6))
  return `Guest-${Array.from(random, (value) => alphabet[value % alphabet.length]).join('')}`
}

function ConnectedRoom({ roomId, initialRoom, roomName, nickname, initialMedia, onPasswordAgain }: {
  roomId: string
  initialRoom: RoomInfo | null
  roomName: string
  nickname: string
  initialMedia: { mic: boolean; cam: boolean }
  onPasswordAgain: (bad: boolean) => void
}) {
  const room = useMemo(() => initialRoom ?? emptyRoom(roomId), [initialRoom, roomId])
  const t = useT()
  const navigate = useNavigate()
  const videoRef = useRef<HTMLVideoElement>(null)
  const mediaOffsetMsRef = useRef(0)
  const playerSeekRef = useRef<((seconds: number) => void) | null>(null)
  const coldWaitRef = useRef(false)
  const coldForRef = useRef<((ms: number) => boolean) | null>(null)
  const remoteSteerAtRef = useRef(0)
  const sync = useSync(room.id, nickname, videoRef, mediaOffsetMsRef, coldWaitRef, remoteSteerAtRef, coldForRef)
  const { leave } = sync
  useEffect(() => {
    rememberSeat(room.id, sync.memberId && sync.capability ? { memberId: sync.memberId, capability: sync.capability } : null)
    return () => rememberSeat(room.id, null)
  }, [room.id, sync.memberId, sync.capability])
  const leaveIdle = useCallback(() => {
    videoRef.current?.pause()
    leave()
  }, [leave])
  // Put out, replaced by another tab, closed for idling or gone: the tab
  // drops the room at once. A full reload is the one way out that also ends
  // what runs outside React (an upload, the app's producer, a relay
  // session); the reloaded page shows why and never walks back in by itself.
  const leftReason: LeftReason | null = sync.kicked ? 'kicked' : sync.replaced ? 'replaced' : sync.gone ? 'gone' : sync.left ? 'idle' : null
  useEffect(() => {
    if (!leftReason) return
    videoRef.current?.pause()
    noteLeft(room.id, leftReason)
    window.location.replace(`/room/${encodeURIComponent(room.id)}`)
  }, [leftReason, room.id])
  const { toast } = useToast()
  const [liveRoom, setLiveRoom] = useLiveRoom(room, sync)
  const liveRoomRef = useRef(liveRoom)
  liveRoomRef.current = liveRoom
  useEffect(() => {
    if (!sync.errorSeq) return
    if (sync.lastError === 'not_controller') toast(t('room.notController'))
    else if (sync.lastError === 'rate_limited') toast(t('room.rateLimited'))
    else if (sync.lastError === 'producer_left') toast(t('room.producerLeft'))
    else if (sync.lastError === 'room_full') toast(t('room.full'))
    else if (sync.lastError === 'lobby_full') toast(t('room.lobbyFull'))
    else if (sync.lastError === 'too_many_connections') toast(t('room.tooManyConnections'))
  }, [sync.errorSeq, sync.lastError, t, toast])
  const [localSwarm, setLocalSwarm] = useState<TorrentStats | null>(null)
  useEffect(() => {
    const read = () => setLocalSwarm(torrentStatsFor(room.id))
    read()
    const timer = window.setInterval(read, 1_000)
    return () => window.clearInterval(timer)
  }, [room.id])
  const reported = liveRoom.preparation?.swarm
  const swarmStats: TorrentStats | null = useMemo(() => localSwarm ?? (reported ? {
    peers: reported.peers,
    downloadSpeed: reported.downSpeed,
    downloaded: reported.haveBytes,
    diskBytes: reported.diskBytes,
    progress: reported.selectedBytes > 0 ? Math.min(reported.haveBytes / reported.selectedBytes, 1) : 0,
  } : null), [localSwarm, reported])
  const resumeWanted = sync.state ? expectedPositionMs(sync.state, Date.now() + sync.serverOffsetMs) : null
  const liveRegions = liveRoom.mediaRegions ?? []
  const producing = liveRoom.producerHeartbeatMs !== undefined
    && (Date.now() + sync.serverOffsetMs) - liveRoom.producerHeartbeatMs < PRODUCER_ALIVE_MS
  const needsPreparo = !producing
    && (liveRoom.status !== 'ready'
      || (resumeWanted !== null && liveRegions.length > 0
        && resumeWanted < (liveRoom.durationMs || Number.POSITIVE_INFINITY)
        && !liveRegions.some((region) => regionHolds(region, resumeWanted))))
  const resumeTried = useRef(false)
  useEffect(() => {
    if (resumeTried.current || !sync.memberId || !sync.capability) return
    if (!needsPreparo) return
    // The fleet's first heartbeat lands seconds after the handoff; the tab that
    // made it must not read that silence as a preparo to resume.
    if (uploadActive(room.id) || remuxHandleFor(room.id) || isRemoteProduction(room.id)) return
    const source = resumableSourceFor(room.id)
    if (!source) { resumeTried.current = true; return }
    resumeTried.current = true
    toast(t('room.resuming'))
    void (async () => {
      try {
        if (source.kind === 'url') {
          const next = await changeRoomSource(room.id, sync.memberId, sync.capability, 'upload', source.fileName)
          startUrlUpload(room.id, next.mediaGeneration, source.url ?? '', source.fileName, source.size ?? 0)
          return
        }
        if (source.kind === 'extension') {
          const installed = installedExtension(source.extensionId ?? '')
          if (!installed || !source.ref) throw new Error('the extension is no longer installed here')
          const place = extensionPlace(await loadPublicConfig().catch(() => null))
          const extension = await freshInstalled(installed, place?.raw)
          if (!extension) throw new Error('the extension changed what it reaches and waits for approval in Extensões')
          const fresh = await refreshSource(extension, place, source.ref, t.language)
          if (!fresh) throw new Error('the extension gave no source back')
          if (fresh.kind !== 'hls' && fresh.kind !== 'file') throw new Error('the extension answered with another kind of source')
          const title = source.title ?? source.fileName
          const opened = await openExtensionSource(fresh, { relay: appRelay(fresh.headers) ?? relayFor(extension, place), hosts: extension.manifest.hosts.media })
          const next = await changeRoomSource(room.id, sync.memberId, sync.capability, 'upload', title)
          startExtensionUpload(room.id, next.mediaGeneration, { extensionId: extension.id, sub: extension.sub, ref: source.ref, title, source: fresh }, opened, extensionRenewer(extension, place, source.ref, t.language))
          return
        }
        if (source.kind === 'live') {
          if (liveRoomRef.current.live) return
          await startYoutubeLive(room.id, { url: source.url ?? '', title: source.fileName }, { memberId: sync.memberId, capability: sync.capability })
          return
        }
        if (source.kind === 'youtube') {
          const session = await openYoutube(source.url ?? '')
          try {
            const next = await changeRoomSource(room.id, sync.memberId, sync.capability, sourceKindFor(session.backend, 'youtube'), youtubeFileName(session), session.summary.durationMs, youtubeCopy(session))
            startYoutubeUpload(room.id, next.mediaGeneration, session, { memberId: sync.memberId, capability: sync.capability })
          } catch (error) {
            session.destroy()
            throw error
          }
          return
        }
        const session = await openTorrent(source.magnet ?? '')
        const file = session.files.find((candidate) => candidate.path === source.filePath) ?? session.files[0]
        if (!file) {
          session.destroy()
          throw new Error('resumable file missing from torrent')
        }
        await session.select(file.path)
        try {
          const next = await changeRoomSource(room.id, sync.memberId, sync.capability, sourceKindFor(session.backend, 'upload'), file.name, undefined, torrentCopy(session, file))
          startTorrentUpload(room.id, next.mediaGeneration, { file, session }, undefined, { memberId: sync.memberId, capability: sync.capability })
        } catch (error) {
          session.destroy()
          throw error
        }
      } catch (error) {
        console.error('resume preparation failed', error)
        toast(t('room.resumeFailed'))
        if (!torrentErrorRetryable(error) || !youtubeErrorRetryable(error)) clearResumableSource(room.id)
      }
    })()
  }, [needsPreparo, room.id, sync.memberId, sync.capability, t, toast])
  const [sidePanel, setSidePanel] = useState<'chapters' | null>(null)
  const [uploadProgress, setUploadProgress] = useState<RoomUploadProgress | null>(null)
  const [uploadFailed, setUploadFailed] = useState<string | null>(null)
  // The desktop host plays its own cache; anyone else waits on the bucket.
  const localMedia = useLocalRoomMedia(room.id)
  const mediaStatus = localStatus(sync.roomStatus === 'ready' || sync.roomStatus === 'error' ? sync.roomStatus : liveRoom.status, localMedia, liveRoom.mediaGeneration)
  const played = useMemo(() => playableRoom(liveRoom, localMedia), [liveRoom, localMedia])
  // With regions the player sets the offset of the one it loaded; the app's
  // regions live in the played room, never in the server's.
  if (!played.room.mediaRegions || played.room.mediaRegions.length === 0) {
    mediaOffsetMsRef.current = played.room.mediaOffsetMs ?? 0
  }
  // A guest on the app opens the source the host's app shared and plays its
  // own copy; one that cannot tells the room, which has the host upload.
  const copySource = isDesktop() && liveRoom.localSource && liveRoom.status !== 'empty' && liveRoom.status !== 'error'
    && !!sync.memberId && liveRoom.sourceMemberId !== sync.memberId
  const copyKey = copySource ? JSON.stringify(liveRoom.localCopy ?? null) : ''
  const copyFailed = useRef<number | null>(null)
  const { send: sendSync } = sync
  useEffect(() => {
    if (!copyKey) return
    const generation = liveRoom.mediaGeneration
    const copy = JSON.parse(copyKey) as LocalCopy | null
    let gone = false
    const fail = (why: string) => {
      if (gone) return
      console.warn('local copy unavailable, playing the bucket', why)
      copyFailed.current = generation
      sendSync('localCopyFailed', { generation })
    }
    copyFailed.current = null
    // A swarm with no one to give it the file never says no; past this long
    // without a frame of its own, the copy is given up.
    const deadline = window.setTimeout(() => {
      if (localMediaFor(room.id)?.regions.some((region) => region.producedMs > 0)) return
      closeLocalCopy(room.id, generation)
      fail('the copy did not start in time')
    }, LOCAL_COPY_START_MS)
    if (!copy) fail('the host shared no copy')
    else {
      void openLocalCopy(room.id, generation, copy, liveRoom.fileName).then((refusal) => {
        if (refusal !== null) fail(refusal)
        // Opened after the room gave up on it, or moved on: let it go.
        else if (gone || copyFailed.current === generation) closeLocalCopy(room.id, generation)
      })
    }
    return () => {
      gone = true
      window.clearTimeout(deadline)
      closeLocalCopy(room.id, generation)
    }
    // The title is only the cache's label; a new one is no new source.
  }, [copyKey, liveRoom.mediaGeneration, room.id, sendSync])
  // A socket that came back is a new seat to the room, which has forgotten.
  useEffect(() => {
    if (sync.connected && copyFailed.current === liveRoom.mediaGeneration) sendSync('localCopyFailed', { generation: copyFailed.current })
  }, [sync.connected, liveRoom.mediaGeneration, sendSync])
  const renditions = liveRoom.renditions?.join(',') ?? ''
  const producesLocally = localMedia !== null && liveRoom.sourceMemberId === sync.memberId
  useEffect(() => {
    if (producesLocally) void setLocalRenditions(room.id, renditions ? renditions.split(',') : [])
  }, [producesLocally, renditions, room.id])
  usePresenceNotices(sync.presence, t)
  useRoomSounds(sync.connected, sync.isController ? sync.knocks.length : 0, sync.isController ? sync.stages.requests.length : 0)
  // A reaction floats over a tile; it does not ring like a message.
  const chimeMessages = useMemo(() => sync.messages.filter((message) => !isReaction(message.text)), [sync.messages])
  useMessageChime(chimeMessages, sync.connected, nickname)
  // The torrent the room is playing now, when this browser is the one that
  // opened it: the picker lists it again as a playlist instead of asking.
  const playlist = useMemo(() => {
    if (liveRoom.sourceOrigin !== 'torrent') return null
    const source = resumableSourceFor(room.id)
    if (!source || source.kind !== 'torrent' || !source.magnet || source.fileName !== liveRoom.fileName) return null
    return { magnet: source.magnet, filePath: source.filePath }
  }, [liveRoom.sourceOrigin, liveRoom.fileName, room.id])
  const [sourceError, setSourceError] = useState<string>('')
  const [swapProbes, setSwapProbes] = useState<WorkerProbe[]>([])
  const fileInputRef = useRef<HTMLInputElement>(null)
  // The media, the live and the screens play side by side; the socket knows
  // who the host is before a refetch does.
  const stageRoom = useMemo(() => ({ ...liveRoom, controllerId: sync.controllerId || liveRoom.controllerId }), [liveRoom, sync.controllerId])
  const roomHasMedia = hasMedia(liveRoom)
  const canDrive = canDriveMedia(stageRoom, sync.memberId)
  const mayOpenMedia = canOpenStage(stageRoom, sync.stages, sync.memberId, 'media')
  const mayOpenLive = canOpenStage(stageRoom, sync.stages, sync.memberId, 'live')
  const mayShareScreen = canOpenStage(stageRoom, sync.stages, sync.memberId, 'screen')
  const screens = liveRoom.screens ?? []
  // A kick moves the room to a new relay; a live this tab's companion runs follows it there.
  const relayEpochRef = useRef(liveRoom.relayEpoch ?? 0)
  useEffect(() => {
    const epoch = liveRoom.relayEpoch ?? 0
    if (epoch === relayEpochRef.current) return
    relayEpochRef.current = epoch
    moveLive(room.id).catch((error: unknown) => console.warn('live did not follow the room to its new relay', error))
  }, [liveRoom.relayEpoch, room.id])
  const { stageUsed } = sync
  useEffect(() => {
    const answer = sync.stages.answer
    if (!answer) return
    toast(t(answer.allow ? 'stage.granted' : 'stage.denied'))
  }, [sync.stages.answer, t, toast])
  useEffect(() => {
    if (sync.stages.closed) toast(t('stage.closed'))
  }, [sync.stages.closed, t, toast])
  // Starting the screen spends the grant on the server; a screen of ours in
  // the list is what keeps us publishing from then on.
  const sharingOwnScreen = screens.some((screen) => screen.memberId === sync.memberId)
  useEffect(() => {
    if (sharingOwnScreen) stageUsed('screen')
  }, [sharingOwnScreen, stageUsed])
  // A live of ours the companion app produces stops with the stage.
  useEffect(() => {
    if (!liveRoom.live) stopLive(room.id)
  }, [liveRoom.live, room.id])
  const selfNickname = sync.members.find((member) => member.id === sync.memberId)?.nickname ?? ''
  const [extensionsOpen, setExtensionsOpen] = useState(false)
  // Mounted from the first open on, so closing can play its way out.
  const [extensionsMounted, setExtensionsMounted] = useState(false)
  const publicConfig = usePublicConfig()
  const place = useMemo(() => extensionPlace(publicConfig), [publicConfig])
  const defaults = useMemo(() => extensionDefaults(publicConfig), [publicConfig])
  useEffect(() => {
    if (!sync.memberId || !sync.connected) return
    const origin = sourceOriginFor(room.id)
    if (!origin || !(uploadActive(room.id) || remuxHandleFor(room.id))) return
    sync.send('source', { origin })
  }, [room.id, sync.memberId, sync.connected, sync.send, liveRoom.mediaGeneration])
  const [dismissedRequests, setDismissedRequests] = useState<number[]>([])
  // What an extension asked for takes seconds to open before the room switches
  // over; the stage answers now and the room's own preparing takes it from there.
  const [pickedSource, setPickedSource] = useState<{ title: string; generation: number } | null>(null)
  const opensPicked = pickedSource !== null && pickedSource.generation === liveRoom.mediaGeneration
  const gate: GateStep = opensPicked ? 'preparing'
    : uploadFailed !== null ? 'failed'
    : mediaStatus === 'processing' || mediaStatus === 'uploading' ? 'preparing'
    : mediaStatus === 'error' ? 'error'
    : null
  const { shown: shownGate } = useMorphingStep(gate)
  const [opening, setOpening] = useState(true)
  const [openingWait, setOpeningWait] = useState<OpeningWait | null>(null)
  useEffect(() => {
    if (gate === 'preparing') { setOpening(true); setOpeningWait(null) }
  }, [gate])
  const onWait = useCallback((wait: OpeningWait) => {
    setOpeningWait(wait)
    if (wait.secondsLeft === null && !wait.cold) setOpening(false)
  }, [])
  const openingGate: GateStep = opening && roomHasMedia && mediaStatus === 'ready' ? 'buffering' : null
  const { shown: shownOpening } = useMorphingStep(openingGate)

  // Opening media spends a guest's grant; the host and the media's owner have none to spend.
  const openMedia = async (kind: MediaSourceKind, fileName: string, durationMs?: number, localCopy?: LocalCopy) => {
    const next = await changeRoomSource(room.id, sync.memberId, sync.capability, kind, fileName, durationMs, localCopy)
    stageUsed('media')
    return next
  }

  const swapSource = async (run: () => Promise<void>) => {
    setSourceError('')
    setSwapProbes([])
    try {
      await run()
    } catch (error) {
      console.error('change source failed', error)
      setPickedSource(null)
      setSourceError(isTorrentError(error) ? torrentErrorKey(error)
        : isYoutubeError(error) ? youtubeErrorKey(error)
        : error instanceof UnsupportedMediaError && error.reason === 'encrypted' ? 'extensions.error.encrypted'
        : error instanceof ExtensionNeedsAppError ? 'extensions.needsApp'
        : 'room.changeFailed')
    }
  }

  const chooseFile = (file?: File) => {
    if (!file) return
    void swapSource(async () => {
      await assertReadable(file)
      const next = await openMedia('upload', file.name)
      startFileUpload(room.id, next.mediaGeneration, file)
    })
  }

  const chooseDrive = (file: TorrentVideoFile, session: TorrentSession) => {
    void swapSource(async () => {
      try {
        const playback = await drivePlaybackUrls(file, session)
        const next = await openMedia('upload', file.name)
        startUrlUpload(room.id, next.mediaGeneration, playback.url, file.name, file.size, playback.sideFiles)
      } catch (error) {
        session.destroy()
        throw error
      }
    })
  }

  const chooseTorrent = (file: TorrentVideoFile, session: TorrentSession, opened?: (mediaGeneration: number) => void) => {
    void swapSource(async () => {
      let next
      try {
        next = await openMedia(sourceKindFor(session.backend, 'upload'), file.name, undefined, torrentCopy(session, file))
      } catch (error) {
        session.destroy()
        throw error
      }
      startTorrentUpload(room.id, next.mediaGeneration, { file, session }, undefined, { memberId: sync.memberId, capability: sync.capability })
      opened?.(next.mediaGeneration)
    })
  }

  const chooseYoutube = (session: YoutubeSession) => {
    void swapSource(async () => {
      if (session.summary.live) {
        try {
          await startYoutubeLive(room.id, { url: session.url, title: youtubeFileName(session), thumbnail: session.summary.thumbnail }, { memberId: sync.memberId, capability: sync.capability })
          stageUsed('live')
        } finally {
          session.destroy()
          setPickedSource(null)
        }
        return
      }
      let next
      try {
        next = await openMedia(sourceKindFor(session.backend, 'youtube'), youtubeFileName(session), session.summary.durationMs, youtubeCopy(session))
      } catch (error) {
        session.destroy()
        throw error
      }
      startYoutubeUpload(room.id, next.mediaGeneration, session, { memberId: sync.memberId, capability: sync.capability })
    })
  }

  // The extension's url is signed for seconds: the playlist is opened before
  // anything else, the room's switch included.
  const playFromExtension = (extension: LoadedExtension, play: ExtPlay) => {
    const { source } = play
    const title = play.subtitle ? `${play.title} · ${play.subtitle}` : play.title
    const onlyInApp = source.kind === 'youtube' ? !isDesktop() : (source.kind === 'hls' || source.kind === 'file') && needsApp(source) && !appReads()
    setExtensionsOpen(false)
    if (onlyInApp) {
      toast(t('extensions.needsApp'))
      openDownloadApp()
      return
    }
    setPickedSource({ title, generation: liveRoom.mediaGeneration })
    if (source.kind === 'youtube') {
      void swapSource(async () => {
        const session = await openYoutube(`https://www.youtube.com/watch?v=${source.id}`)
        chooseYoutube(session)
      })
      return
    }
    if (source.kind === 'torrent') {
      void swapSource(async () => {
        const session = await openTorrent(torrentMagnet(source, play.title))
        const file = (source.fileIdx !== undefined ? session.files.find((each) => each.index === source.fileIdx) : undefined)
          ?? [...session.files].sort((a, b) => b.size - a.size)[0]
        if (!file) {
          session.destroy()
          throw new Error('the torrent has no video')
        }
        await session.select(file.path)
        const { subtitles } = play
        chooseTorrent(file, session, subtitles ? (generation) => void importExtensionSubtitles(room.id, sync.memberId, sync.capability, generation, subtitles) : undefined)
      })
      return
    }
    void swapSource(async () => {
      const opened = await openExtensionSource(source, { relay: appRelay(source.headers) ?? relayFor(extension, place), hosts: extension.manifest.hosts.media })
      const next = await openMedia('upload', title)
      startExtensionUpload(room.id, next.mediaGeneration, { extensionId: extension.id, sub: extension.sub, ref: play.ref, title, source }, opened, extensionRenewer(extension, place, play.ref, t.language))
      if (play.subtitles) void importExtensionSubtitles(room.id, sync.memberId, sync.capability, next.mediaGeneration, play.subtitles)
    })
  }
  const closeExtensions = useCallback(() => setExtensionsOpen(false), [])
  const toastText = useCallback((text: string) => toast(text), [toast])

  const chatEntries = useMemo((): ChatEntry[] => [
    ...sync.messages,
    ...sync.presence.map((event) => ({
      author: event.nickname,
      text: t(event.kind === 'join' ? 'presence.joined' : 'presence.left'),
      at: event.at,
      system: true,
    })),
  ].sort((left, right) => Date.parse(left.at) - Date.parse(right.at)), [sync.messages, sync.presence, t])

  const preparing = mediaStatus === 'uploading' || mediaStatus === 'processing'
  useEffect(() => {
    if (!preparing || sync.connected) return
    const controller = new AbortController()
    const timer = window.setInterval(() => {
      void fetchRoomInfo(room.id, sync.memberId, sync.capability, controller.signal)
        .then(async (response) => { if (response.ok) setLiveRoom(await response.json() as RoomInfo) })
        .catch(() => undefined)
    }, PREPARING_POLL_MS)
    return () => { window.clearInterval(timer); controller.abort() }
  }, [preparing, sync.connected, room.id, sync.memberId, sync.capability, setLiveRoom])

  useEffect(() => {
    const positionMs = expectedPositionMs(sync.state, Date.now() + sync.serverOffsetMs)
    remuxHandleFor(room.id)?.follow(positionMs)
    followLocalCopy(room.id, positionMs)
  }, [room.id, sync.state, sync.serverOffsetMs])

  useEffect(() => subscribeUploadProgress(room.id, setUploadProgress), [room.id, liveRoom.mediaGeneration])
  useEffect(() => {
    setUploadFailed(null)
    return subscribeUploadDone(room.id, (error) => {
      setUploadProgress(null)
      if (error) setUploadFailed(error)
    })
  }, [room.id, liveRoom.mediaGeneration])

  const send = sync.send
  const sendChat = useCallback((text: string) => send('chat', { text }), [send])

  const copyLink = async () => {
    try {
      await navigator.clipboard.writeText(`${window.location.origin}/room/${room.id}`)
    } catch (error) {
      console.error('copy room link failed', error)
      return
    }
    toast(t('room.copiedToast'))
  }

  // The media getting ready, or failing, holds its own stage; the screens and
  // the live beside it play on.
  const mediaGate = shownGate !== null ? (
    <RoomGate
      inline
      step={gate}
      room={liveRoom}
      progress={opensPicked ? null : uploadProgress}
      preparation={opensPicked ? undefined : liveRoom.preparation}
      swarm={opensPicked ? null : swarmStats}
      failure={uploadFailed}
      errorMessage={liveErrorText(liveRoom.errorMessage, t)}
    />
  ) : null

  const visibleRequests = sync.titleRequests.filter((request) => !dismissedRequests.includes(request.id)).slice(-3)

  const strings = useRoomStrings()
  const { me: account } = useMe()
  const tv = useRoomTv({ roomId: room.id, signedIn: Boolean(account), loginUrl: discordLoginUrl(`/room/${room.id}`) })
  const hosts = useStageHosts()
  const callSend = useCallback((message: CallMessage) => {
    const { type, ...payload } = message
    sync.send(type, payload)
  }, [sync.send])
  const call = useCall({
    roomId: room.id,
    memberId: sync.memberId,
    capability: sync.capability,
    send: callSend,
    members: sync.members,
    initial: initialMedia,
    relayEpoch: liveRoom.relayEpoch,
  })
  const { receive } = call
  useEffect(() => {
    if (sync.forced) receive({ type: 'forceMedia', ...sync.forced })
  }, [sync.forced, receive])
  const screenShare = useScreenShare({
    roomId: room.id,
    memberId: sync.memberId,
    nickname: selfNickname,
    capability: sync.capability,
    isController: sync.isController,
    shareOpen: mayShareScreen,
    screens,
    relayEpoch: liveRoom.relayEpoch,
    onScreenStarted: screenStartedNotice(toast, t),
  })
  useScreenShareNotices(screenShare, t)
  const [jlocalPickError, setJlocalPickError] = useState<string | null>(null)

  const people: Person[] = sync.members.map((member) => ({
    id: member.id,
    name: member.nickname,
    host: member.id === sync.controllerId,
    mic: member.id === sync.memberId ? call.mic : Boolean(member.mic),
    cam: member.id === sync.memberId ? call.cam : Boolean(member.cam),
    speaking: Boolean(call.speaking[member.id]),
    hostMuted: Boolean(member.hostMuted),
    hostCamOff: Boolean(member.hostCamOff),
    accountId: member.accountId || undefined,
    avatar: member.avatar || undefined,
    app: member.client === 'desktop',
    tv: member.tv || undefined,
  }))
  const roomStages = stagesOf(opensPicked && !roomHasMedia ? { ...stageRoom, status: 'uploading', sourceMemberId: sync.memberId } : stageRoom)
  const viewStages: ViewStage[] = roomStages.map((stage) => ({
    id: stage.id,
    kind: stage.kind,
    title: stage.kind === 'screen' ? strings.screenOf.replace('{name}', stage.title) : stage.kind === 'live' ? stage.title || t('stage.kind.live') : (opensPicked ? pickedSource.title : liveRoom.fileName) || t('stage.kind.media'),
    ownerId: stage.ownerId ?? '',
  }))
  const spotlight = currentSpotlight(stageRoom, sync.stages)
  const sources: ShareSource[] = [
    ...(screenShareSupported() && (appCanCapture() || displayCaptureAvailable()) ? ['screen' as const] : []),
    'file', 'torrent', 'youtube', 'drive', 'extensions',
  ]
  const memberIdByName = new Map(sync.members.map((member) => [member.nickname, member.id]))
  const { chat, reactions: serverReactions } = splitReactions(chatEntries.map((entry, index): ViewChatMessage => ({
    id: `${entry.at}:${index}`,
    authorId: entry.system ? '' : memberIdByName.get(entry.author) ?? entry.author,
    author: entry.author,
    text: entry.text,
    at: Date.parse(entry.at),
    system: entry.system,
  })))
  // The server stamps them; the tiles compare against this browser's clock.
  const reactions = serverReactions.map((reaction) => ({ ...reaction, at: reaction.at - sync.serverOffsetMs }))
  const mayOpen = (source: ShareSource) => source === 'screen' ? mayShareScreen : source === 'youtube' ? (mayOpenMedia || mayOpenLive) : mayOpenMedia

  const vm: RoomViewModel = {
    name: liveRoom.name || roomName || liveRoom.fileName || t('room.screenLabel'),
    link: `${window.location.host}/room/${room.id}`,
    startedAt: liveRoom.createdAt ? Date.parse(liveRoom.createdAt) : Date.now(),
    joinMode: (liveRoom.joinMode ?? 'open') as JoinMode,
    selfId: sync.memberId,
    isHost: sync.isController,
    people,
    stages: viewStages,
    spotlight: spotlight as RoomViewModel['spotlight'],
    requests: sync.isController ? sync.stages.requests.map((request) => ({ id: request.requestId, memberId: request.memberId, name: request.nickname, kind: request.kind })) : [],
    knocks: sync.isController ? sync.knocks.map((knock) => ({ id: knock.requestId, name: knock.nickname })) : [],
    removed: sync.isController ? sync.bans.map((ban) => ({ id: ban.id, name: ban.nickname, avatar: ban.avatar })) : [],
    chat,
    reactions,
    sources,
    // YouTube is opened from the app; a browser still watches it.
    appOnly: isDesktop() ? [] : ['youtube'],
    levelOf: call.levelOf,
    tv,
    actions: {
      setMic: call.setMic,
      setCam: call.setCam,
      share: (source) => {
        setSourceError('')
        if (!mayOpen(source)) {
          if (!sync.stages.asked.includes(source === 'screen' ? 'screen' : 'media')) sync.requestStage(source === 'screen' ? 'screen' : 'media')
          toast(t('stage.waiting'))
          return
        }
        if (source === 'extensions') { setExtensionsMounted(true); setExtensionsOpen(true) }
        if (source === 'file') fileInputRef.current?.click()
        if (source === 'screen') {
          if (!screenShareSupported()) { setSourceError('error.screenUnsupported'); return }
          if (!encodedPicker()) screenShare.start()
        }
      },
      react: (emoji) => { sendChat(emoji) },
      sendChat,
      // Leaving on purpose goes home at once, without the idle room's dialog.
      leave: () => { videoRef.current?.pause(); sync.sayGoodbye(); window.location.assign('/') },
      copyLink: () => { void copyLink() },
      spotlight: (next) => { sync.setSpotlight(next as Parameters<typeof sync.setSpotlight>[0]) },
      answerRequest: (requestId, allow) => { sync.answerStage(requestId, allow) },
      admit: (knockId) => { sync.admit(knockId) },
      deny: (knockId) => { sync.deny(knockId) },
      hostMute: call.hostMute,
      hostCamOff: call.hostCamOff,
      kick: (memberId) => { sync.send('kick', { targetId: memberId }) },
      unban: (removedId) => { sync.send('unban', { targetId: removedId }) },
      makeHost: (memberId) => { sync.send('transfer', { targetId: memberId }) },
      setAccess: (mode, password) => {
        void setRoomAccess(room.id, sync.memberId, sync.capability, mode, password)
          .then(() => sync.refreshRoom())
          .catch((error: unknown) => {
            const reason = error instanceof Error ? error.message : ''
            toast(t(reason === 'password_too_short' ? 'landing.passwordShort' : reason === 'busy' ? 'room.busy' : 'room.changeFailed'))
          })
      },
      closeStage: (stage) => {
        if (stage.kind === 'screen' && stage.ownerId === sync.memberId) { screenShare.stop(); return }
        sync.closeStage(stage.kind, stage.kind === 'screen' ? stage.ownerId : undefined)
      },
      openProfile: (accountId) => navigate(profilePath(accountId)),
      getApp: openDownloadApp,
    },
    slots: {
      renderVideo: (memberId) => <CallVideo memberId={memberId} />,
      renderStage: (stage) => hosts.slot(stage.id),
      renderStageTag: (stage) => stage.kind === 'media' && (uploadProgress !== null || swarmStats !== null || mediaStatus === 'ready')
        ? <PipelineChip swarm={swarmStats} progress={uploadProgress} remote={isRemoteProduction(room.id)} videoRef={videoRef} t={t} />
        : null,
      renderShare: (source, close) => {
        if (!mayOpen(source)) return null
        if (source === 'torrent') {
          return (
            <TorrentPicker
              maxFileBytes={MAX_UPLOAD_BYTES}
              t={t}
              onExit={close}
              onYoutubeLink={isDesktop() ? close : () => { close(); openDownloadApp() }}
              onPicked={(file, session) => { close(); chooseTorrent(file, session) }}
              initialMagnet={playlist?.magnet}
              autoLoad={playlist !== null}
              currentPath={playlist?.filePath}
            />
          )
        }
        if (source === 'drive') {
          return (
            <DrivePicker
              maxFileBytes={MAX_UPLOAD_BYTES}
              t={t}
              onPicked={(file, session) => { close(); chooseDrive(file, session) }}
            />
          )
        }
        if (source === 'youtube') {
          return <YoutubePicker t={t} onExit={close} onPicked={(session) => { close(); chooseYoutube(session) }} />
        }
        const picker = source === 'screen' ? encodedPicker() : null
        if (picker === 'app') {
          return (
            <AppScreenPicker
              t={t}
              busy={screenShare.state === 'starting'}
              error={jlocalPickError}
              mode="start"
              onPick={(pick) => {
                setJlocalPickError(null)
                screenShare.startWithJlocal(pick).then(close).catch((failure: unknown) => {
                  const message = failure instanceof Error ? failure.message : ''
                  setJlocalPickError(t(message.includes('permission') ? 'appScreen.permission' : 'appScreen.failed'))
                })
              }}
              onExit={close}
            />
          )
        }
        if (picker === 'jlocal') {
          return (
            <JlocalPicker
              t={t}
              busy={screenShare.state === 'starting'}
              error={jlocalPickError}
              mode="start"
              onPick={(pick) => {
                setJlocalPickError(null)
                screenShare.startWithJlocal(pick).then(close).catch((failure: unknown) => {
                  const message = failure instanceof Error ? failure.message : ''
                  setJlocalPickError(t(message.includes('permission') ? 'jlocal.permission' : 'jlocal.failed'))
                })
              }}
              onExit={close}
            />
          )
        }
        return null
      },
    },
  }

  const mediaStage = roomStages.find((stage) => stage.kind === 'media')
  const mediaContent = mediaStage ? (
    <div className="stage-media">
      {mediaGate ?? (
        <Player
          room={played.room}
          mediaRoot={played.mediaRoot}
          isController={canDrive}
          memberId={sync.memberId}
          capability={sync.capability}
          hostSubtitles={sync.hostSubtitles}
          videoRef={videoRef}
          send={sync.send}
          t={t}
          syncState={sync.state}
          serverOffsetMs={sync.serverOffsetMs}
          swarm={swarmStats}
          mediaOffsetMsRef={mediaOffsetMsRef}
          seekRef={playerSeekRef}
          coldWaitRef={coldWaitRef}
          coldForRef={coldForRef}
          remoteSteerAtRef={remoteSteerAtRef}
          autoplayBlocked={sync.autoplayBlocked}
          gatedStart={sync.waiting !== null}
          onBuffering={sync.reportBuffering}
          onWait={onWait}
          onChapters={() => setSidePanel((panel) => panel === 'chapters' ? null : 'chapters')}
          overlay={
            <>
              {sync.waiting !== null ? (
                <WaitingPanel
                  waiting={sync.waiting}
                  members={sync.members}
                  isController={sync.isController}
                  selfId={sync.memberId}
                  onIgnore={(memberId) => sync.send('ignore', { targetId: memberId })}
                  t={t}
                />
              ) : null}
            </>
          }
        />
      )}
      {shownOpening !== null ? (
        <div className="stage-gate" data-leaving={openingGate === null || undefined}>
          <RoomGate
            inline
            step={openingGate ?? shownOpening}
            room={liveRoom}
            preparation={liveRoom.preparation}
            swarm={swarmStats}
            wait={openingWait}
          />
        </div>
      ) : null}
      {sidePanel === 'chapters' ? (
        <div className="stage-chapters">
          <ChaptersPanel
            chapters={liveRoom.chapters ?? []}
            open
            onClose={() => setSidePanel(null)}
            onSeek={canDrive ? (seconds) => {
              const throughPlayer = playerSeekRef.current
              if (throughPlayer) throughPlayer(seconds)
              else sync.send('seek', { positionMs: Math.round(seconds * 1000) })
            } : undefined}
            videoRef={videoRef}
            t={t}
          />
        </div>
      ) : null}
    </div>
  ) : null

  // Nothing of a room this tab left stays mounted, and the reload that
  // follows takes what lives outside React with it (see the effect above).
  if (leftReason === 'gone') return <NotFoundPage title={t('room.expired')} />
  if (leftReason) return <EntrySkeleton />
  if (sync.door === 'password' || sync.door === 'badPassword') {
    return <PasswordAgain bad={sync.door === 'badPassword'} onAgain={onPasswordAgain} />
  }
  if (sync.door === 'denied') return <RoomGate step="denied" />
  if (sync.door === 'lobby') {
    return <WaitingRoom vm={{ name: vm.name, nickname, avatar: loadPickedAvatar() ?? undefined, cancel: () => { sync.sayGoodbye(); window.location.assign('/') } }} />
  }

  return (
    <CallProvider call={call}>
    <RoomView vm={vm} />
    {mediaStage ? hosts.portal('media', mediaContent) : null}
    {liveRoom.live ? hosts.portal('live', liveRoom.live.status === 'error' ? (
      <div className="player-wrap" style={{ display: 'grid', placeItems: 'center', padding: 16 }} role="alert">
        <p>{liveErrorText(liveRoom.live.error, t)}</p>
      </div>
    ) : (
      <LiveStage
        roomId={room.id}
        memberId={sync.memberId}
        capability={sync.capability}
        broadcast={liveRoom.live.broadcast}
        relayEpoch={liveRoom.relayEpoch}
        title={liveRoom.live.title}
        t={t}
      />
    )) : null}
    {roomStages.filter((stage) => stage.kind === 'screen').map((stage) => hosts.portal(stage.id, (
      <ScreenStage
        share={screenShare}
        only={stage.ownerId ?? ''}
        memberId={sync.memberId}
        viewers={sync.members.filter((member) => member.id !== sync.memberId).length}
        t={t}
      />
    )))}
    <input
      ref={fileInputRef}
      hidden
      type="file"
      accept="video/*,.mkv"
      onChange={(event) => chooseFile(event.target.files?.[0])}
    />
    {swapProbes.length > 0 && shownGate === 'preparing' ? <div className="swap-probes"><WorkerProbes probes={swapProbes} t={t} /></div> : null}
    {sourceError ? <div className="error-card compact" role="alert">{t(sourceError)}</div> : null}
    {visibleRequests.length > 0 ? (
      <div className="request-stack" aria-live="polite">
        {visibleRequests.map((request) => (
          <div key={request.id} className="request-card raised">
            {request.poster ? <img src={request.poster} alt="" /> : null}
            <div className="request-copy">
              <p><strong>{request.from}</strong> {t('request.asked')} <strong>{request.name}</strong>
                {request.season != null && request.episode != null && (request.season > 0 || request.episode > 0)
                  ? ` · S${String(request.season).padStart(2, '0')}E${String(request.episode).padStart(2, '0')}`
                  : ''}
              </p>
            </div>
            <button
              type="button"
              className="dialog-close request-dismiss"
              aria-label={t('request.dismiss')}
              onClick={() => setDismissedRequests((current) => [...current, request.id])}
            >
              <X size={13} aria-hidden="true" />
            </button>
          </div>
        ))}
      </div>
    ) : null}
    <Suspense fallback={null}>
      {extensionsMounted ? (
        <ExtensionsPanel
          open={extensionsOpen && mayOpenMedia}
          canPlay={mayOpenMedia}
          canPublish={account?.canPublishExtensions === true}
          place={place}
          defaults={defaults}
          onClose={closeExtensions}
          onPlay={playFromExtension}
          onToast={toastText}
        />
      ) : null}
    </Suspense>
    <StillThere
      deadlineMs={sync.stillThereDeadlineMs}
      serverOffsetMs={sync.serverOffsetMs}
      onStay={() => sync.send('stillHere')}
      onExpired={leaveIdle}
      t={t}
    />
    </CallProvider>
  )
}

/** A password room turned the hello away: back to the entrance for it. */
function PasswordAgain({ bad, onAgain }: { bad: boolean; onAgain: (bad: boolean) => void }) {
  useEffect(() => { onAgain(bad) }, [bad, onAgain])
  return <EntrySkeleton />
}

function WaitingPanel({ waiting, members, isController, selfId, onIgnore, t }: {
  waiting: RoomWaiting
  members: Member[]
  isController: boolean
  selfId: string
  onIgnore: (memberId: string) => void
  t: Translator
}) {
  const names = new Map(members.map((member) => [member.id, member.nickname]))
  return (
    <div className="waiting-panel raised" role="status">
      <strong>{t('room.waitingStart')}</strong>
      {waiting.readiness.map((member) => (
        <span key={member.memberId} className={`waiting-row ${member.ready ? 'is-ready' : ''} ${member.ignored ? 'is-ignored' : ''}`}>
          {names.get(member.memberId) ?? member.memberId}
          <span className="waiting-state">
            {member.ignored
              ? t('room.waitingIgnored')
              : member.ready ? t('room.waitingReady') : t('room.waitingBuffering')}
            {isController && !member.ignored && !member.ready && member.memberId !== selfId ? (
              <Button variant="ghost" size="small" onClick={() => onIgnore(member.memberId)}>
                {t('room.ignore')}
              </Button>
            ) : null}
          </span>
        </span>
      ))}
    </div>
  )
}

/** The room's sounds besides chat and presence: walking in once, and the host hearing someone at the door or asking for the stage. */
function useRoomSounds(connected: boolean, knocks: number, requests: number): void {
  const entered = useRef(false)
  const knocksRef = useRef(knocks)
  const requestsRef = useRef(requests)

  useEffect(() => { preloadChimes() }, [])

  useEffect(() => {
    // A reconnect is not walking in again.
    if (!connected || entered.current) return
    entered.current = true
    playEnteredChime()
  }, [connected])

  useEffect(() => {
    if (knocks > knocksRef.current) playKnockChime()
    knocksRef.current = knocks
  }, [knocks])

  useEffect(() => {
    if (requests > requestsRef.current) playRequestChime()
    requestsRef.current = requests
  }, [requests])
}

/** An arrival or a departure, seen and heard. */
function usePresenceNotices(presence: PresenceEvent[], t: Translator): void {
  const { toast } = useToast()
  const lastSeenRef = useRef(0)

  useEffect(() => {
    const fresh = presence.filter((event) => event.id > lastSeenRef.current)
    if (fresh.length === 0) return
    lastSeenRef.current = fresh[fresh.length - 1].id
    for (const event of fresh) {
      toast(
        <span className={event.kind === 'leave' ? 'is-leave' : ''}>
          <strong>{event.nickname}</strong> {t(event.kind === 'join' ? 'presence.joined' : 'presence.left')}
        </span>,
      )
      if (event.kind === 'join') playJoinChime()
      else playLeaveChime()
    }
  }, [presence, t, toast])
}


/** A live's failure comes as a code; the page says it in words. */
function liveErrorText(message: string | undefined, t: Translator): string | undefined {
  if (!message) return message
  if (message === 'live_ended' || message.startsWith('youtube_')) return t(youtubeErrorKey(new YoutubeError(message)))
  return message
}
