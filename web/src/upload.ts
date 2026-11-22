/**
 * Getting a source into a room. A picked file or a url this browser remuxes
 * itself and publishes straight into the bucket (see pipeline/clientMedia);
 * the server signs the writes and never sees a video byte. A torrent goes
 * the other way: the fleet's worker remuxes it, and this browser only walks
 * the file for subtitles. A source neither can take is a room that does not
 * open, and the host is told why.
 */
import { formatSeekTrace, type SeekTrace } from './pipeline/seekTrace'
import { mockCreateRoom, mocksEnabled } from './mocks'
import { ensureHuman, forgetHuman } from './human'
import type { TorrentSession, TorrentStats, TorrentVideoFile } from './torrent'
import type { LocalCopy } from './types'
import type { ClientRemuxHandle } from './pipeline/clientMedia'
// From the leaf module, never from remuxJob: a value import of remuxJob here
// pulls mediabunny into the first-paint chunk and defeats the dynamic import.
import { producerProofFor } from './pipeline/producerProof'
import { jobIsCloneable, sourceSize, type RemuxJob, type RemuxSideFile, type RemuxSource } from './pipeline/remuxTypes'
import { FILE_UNREADABLE, REMUX_UNAVAILABLE, SOURCE_UNREACHABLE, UNSUPPORTED_MEDIA, isUnreadableFile, readFailureCode } from './uploadErrors'
import { backendFor, type YoutubeSession } from './youtube'
import { openRemoteTorrent } from './remoteTorrent'
import { probeSize } from './pipeline/probeSize'
import type { HlsPlan, HlsRenew, MediaRelay } from './pipeline/hlsInput'
import { needsApp, urlAllowed, type ExtUrlSource } from './extensions/protocol'

export { FILE_UNREADABLE, REMUX_UNAVAILABLE, SOURCE_UNREACHABLE, UNSUPPORTED_MEDIA, WORKER_UNREACHABLE, isUnreadableFile } from './uploadErrors'

const REGISTRY_TTL_MS = 30_000

interface CreateRoomResponse {
  id: string
  nickname: string
  ownerToken?: string
}

// The room creator's proof of ownership: a reload joins as a brand new member,
// and this is what hands the controls back. localStorage, not sessionStorage,
// because reopening the link in a new tab is half the real cases.
const ownerKey = (roomID: string) => `ss.owner.${roomID}`

export function ownerTokenFor(roomID: string): string {
  try {
    return localStorage.getItem(ownerKey(roomID)) || ''
  } catch {
    return ''
  }
}

function rememberOwnerToken(room: CreateRoomResponse): void {
  if (!room.ownerToken) return
  try { localStorage.setItem(ownerKey(room.id), room.ownerToken) } catch {}
}

export interface UploadResult {
  roomID: string
  nickname: string
}

export interface UploadProgress {
  phase: 'converting' | 'uploading'
  pct: number
}

export interface RoomUploadProgress {
  pct: number
  bytesUploaded: number
  bytesTotal: number
}

interface UploadEntry {
  progress: RoomUploadProgress
  done: boolean
  error: string | null
  progressListeners: Set<(progress: RoomUploadProgress) => void>
  doneListeners: Set<(err: string | null) => void>
}

interface TorrentUploadSource {
  file: TorrentVideoFile
  session: TorrentSession
}

const uploads = new Map<string, UploadEntry>()

const remuxHandles = new Map<string, ClientRemuxHandle>()

// A production this tab orchestrates but does not run (the companion app's):
// its handle answers follows like the pipeline's, and it is stopped the
// moment another source takes the room.
const externalStops = new Map<string, () => void>()

/** The running remux pipeline for this room, when this tab is its host. */
export function remuxHandleFor(roomID: string): ClientRemuxHandle | undefined {
  return remuxHandles.get(roomID)
}

/** Hands the room's follow to an external production; `stop` runs when the room moves on. */
export function registerRemuxHandle(roomID: string, handle: ClientRemuxHandle, stop: () => void): void {
  releaseExternal(roomID)
  remuxHandles.set(roomID, handle)
  externalStops.set(roomID, stop)
}

export function unregisterRemuxHandle(roomID: string, handle: ClientRemuxHandle): void {
  if (remuxHandles.get(roomID) === handle) remuxHandles.delete(roomID)
  externalStops.delete(roomID)
}

function releaseExternal(roomID: string): void {
  const stop = externalStops.get(roomID)
  if (!stop) return
  externalStops.delete(roomID)
  remuxHandles.delete(roomID)
  stop()
}

const torrentSessions = new Map<string, TorrentSession>()

const origins = new Map<string, SourceOrigin>()

// Only the host learns this: the 202 accepting the handoff is theirs.
const remoteProductions = new Set<string>()

/** Whether this room's preparo was handed to the fleet ("R" in the chip). */
export function isRemoteProduction(roomID: string): boolean {
  return remoteProductions.has(roomID)
}
export type SourceOrigin = 'file' | 'torrent' | 'url' | 'youtube'

/** What this tab's pipeline for the room feeds from, when this tab runs one. */
export function sourceOriginFor(roomID: string): SourceOrigin | null {
  return origins.get(roomID) ?? null
}

/** The swarm behind this room's upload, when this tab is fetching it. */
export function torrentStatsFor(roomID: string): TorrentStats | null {
  return torrentSessions.get(roomID)?.stats() ?? null
}

/** Whether this tab still has a transfer running (or freshly failed) for the room. */
export function uploadActive(roomID: string): boolean {
  const entry = uploads.get(roomID)
  return entry !== undefined && !entry.done
}

// The pipeline lives in the host's tab, so a reload kills the room's preparo.
// The magnet or the URL is remembered — never the bytes — so re-entering the
// room can pick the preparo back up. A picked File has no way back.

export interface ResumableSource {
  kind: 'torrent' | 'url' | 'youtube' | 'live' | 'extension'
  fileName: string
  magnet?: string
  filePath?: string
  url?: string
  size?: number
  /** An extension's source is never kept: its urls expire, so the extension is asked for `ref` again. */
  extensionId?: string
  sub?: string
  ref?: string
  title?: string
  savedAt: number
}

const RESUME_TTL_MS = 5 * 60 * 60 * 1000
const resumeKey = (roomID: string) => `ss.resume.${roomID}`

function saveResumableSource(roomID: string, source: Omit<ResumableSource, 'savedAt'>): void {
  try {
    localStorage.setItem(resumeKey(roomID), JSON.stringify({ ...source, savedAt: Date.now() }))
  } catch {}
}

export function resumableSourceFor(roomID: string): ResumableSource | null {
  try {
    const raw = localStorage.getItem(resumeKey(roomID))
    if (!raw) return null
    const source = JSON.parse(raw) as ResumableSource
    if (!source || typeof source.savedAt !== 'number' || Date.now() - source.savedAt > RESUME_TTL_MS) {
      localStorage.removeItem(resumeKey(roomID))
      return null
    }
    return source
  } catch {
    return null
  }
}

export function clearResumableSource(roomID: string): void {
  try { localStorage.removeItem(resumeKey(roomID)) } catch {}
}

// A room is born empty: what it plays is opened in it afterwards.
async function createRoom(nickname: string, name?: string, password?: string): Promise<CreateRoomResponse> {
  const post = async () => {
    await ensureHuman()
    return fetch('/api/rooms', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ nickname, ...(name ? { name } : {}), ...(password ? { joinMode: 'password', password } : {}) }),
    })
  }
  let response = await post()
  if (response.status === 403) {
    forgetHuman()
    response = await post()
  }
  if (!response.ok) {
    const body = await response.json().catch(() => null) as { error?: string } | null
    throw new Error(body?.error === 'password_too_short' || body?.error === 'busy' ? body.error : 'create room failed')
  }
  const created = await response.json() as CreateRoomResponse
  rememberOwnerToken(created)
  return created
}

/** A room with nothing on yet: screens, a live or a media are opened from inside it. */
export async function createEmptyRoom(nickname: string, name?: string, password?: string): Promise<UploadResult> {
  if (mocksEnabled) return mockCreateRoom(nickname)
  const room = await createRoom(nickname, name, password)
  return { roomID: room.id, nickname: room.nickname }
}

export interface RoomSource {
  status: string
  fileName: string
  mediaGeneration: number
}

/** `local`: the desktop app plays it from its cache and uploads only for browser guests. */
export type MediaSourceKind = 'upload' | 'youtube' | 'local'

/** The kind a session's room is opened as: the app's own sources are local. */
export function sourceKindFor(backend: string | undefined, otherwise: MediaSourceKind): MediaSourceKind {
  return backend === 'desktop' ? 'local' : otherwise
}

async function postRoomSource(roomID: string, body: Record<string, unknown>): Promise<RoomSource> {
  const response = await fetch(`/api/rooms/${encodeURIComponent(roomID)}/source`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })
  if (!response.ok) throw new Error(`change source failed (${response.status})`)
  return await response.json() as RoomSource
}

/**
 * Opens a source in the room's media stage, replacing the one there; the
 * screens, the live and everyone in the room stay. The host, whoever opened
 * the current media, or a guest the host let open one may.
 */
export async function changeRoomSource(
  roomID: string,
  memberId: string,
  capability: string,
  kind: MediaSourceKind,
  fileName?: string,
  durationMs?: number,
  localCopy?: LocalCopy,
): Promise<RoomSource> {
  return postRoomSource(roomID, { memberId, capability, kind, fileName, ...localFields(kind, fileName, durationMs, localCopy) })
}

function localFields(kind: MediaSourceKind, fileName?: string, durationMs?: number, localCopy?: LocalCopy): Record<string, unknown> {
  if (kind !== 'local') return {}
  return {
    title: fileName ?? '',
    ...(durationMs && durationMs > 0 ? { durationMs } : {}),
    ...(localCopy ? { localCopy } : {}),
  }
}

/** What another member's app opens to play its own copy of a torrent the app holds. */
export function torrentCopy(session: TorrentSession, file: TorrentVideoFile): LocalCopy | undefined {
  if (session.backend !== 'desktop' || !session.magnet?.startsWith('magnet:?')) return undefined
  return { kind: 'torrent', magnet: session.magnet, index: file.index }
}

/** The same for a video the app downloads. */
export function youtubeCopy(session: YoutubeSession): LocalCopy | undefined {
  if (session.backend !== 'desktop' || !session.videoId || !session.url.startsWith('https://')) return undefined
  return { kind: 'youtube', url: session.url, videoId: session.videoId }
}

// The creator opens the first media before the room has seated them.
async function createRoomWithMedia(nickname: string, kind: MediaSourceKind, fileName: string): Promise<{ room: CreateRoomResponse; mediaGeneration: number }> {
  const room = await createRoom(nickname)
  const opened = await postRoomSource(room.id, { ownerToken: room.ownerToken ?? '', kind, fileName })
  return { room, mediaGeneration: opened.mediaGeneration }
}

// A File is a snapshot of a path, invalidated the moment the bytes underneath
// change. Reading one byte up front answers that before a room exists.
export async function assertReadable(file: File): Promise<void> {
  const probe = file.size > 0 ? file.slice(file.size - 1, file.size) : file.slice(0, 1)
  try {
    await probe.arrayBuffer()
  } catch (error) {
    if (isUnreadableFile(error)) throw new Error(FILE_UNREADABLE)
    throw error
  }
}

function createEntry(bytesTotal: number): UploadEntry {
  return {
    progress: { pct: 0, bytesUploaded: 0, bytesTotal },
    done: false,
    error: null,
    progressListeners: new Set(),
    doneListeners: new Set(),
  }
}

function updateEntry(entry: UploadEntry, bytesUploaded: number) {
  const pct = entry.progress.bytesTotal > 0 ? Math.round((bytesUploaded / entry.progress.bytesTotal) * 100) : 0
  if (pct === entry.progress.pct && bytesUploaded === entry.progress.bytesUploaded) return
  entry.progress = { ...entry.progress, pct, bytesUploaded }
  for (const listener of entry.progressListeners) listener(entry.progress)
}

function finishEntry(roomID: string, entry: UploadEntry, error: string | null, cleanup: () => void) {
  if (entry.done) return
  entry.done = true
  entry.error = error
  for (const listener of entry.doneListeners) listener(error)
  cleanup()
  setTimeout(() => {
    if (uploads.get(roomID) === entry) uploads.delete(roomID)
  }, REGISTRY_TTL_MS)
}

export async function createRoomAndUpload(
  file: File,
  nickname: string,
  onProgress?: (progress: UploadProgress) => void,
): Promise<UploadResult> {
  if (mocksEnabled) return mockCreateRoom(nickname)
  await assertReadable(file)
  const { room, mediaGeneration } = await createRoomWithMedia(nickname, 'upload', file.name)
  startFileUpload(room.id, mediaGeneration, file, onProgress)
  return { roomID: room.id, nickname: room.nickname }
}

export async function createRoomAndUploadTorrent(
  source: TorrentUploadSource,
  nickname: string,
  onProgress?: (progress: UploadProgress) => void,
): Promise<UploadResult> {
  if (mocksEnabled) return mockCreateRoom(nickname)
  const { room: created, mediaGeneration } = await createRoomWithMedia(nickname, 'upload', source.file.name)
  startTorrentUpload(created.id, mediaGeneration, source, onProgress)
  return { roomID: created.id, nickname: created.nickname }
}

/** The room's file name for a video: its title, or the id when there is none. */
export function youtubeFileName(session: YoutubeSession): string {
  const title = session.summary.title.trim()
  return (title || session.videoId).slice(0, 200)
}

/**
 * Hands the link to its backend. The backend produces the video or nobody
 * does; progress and readiness then arrive through the room like any
 * guest's, and a refusal is the room's failure.
 */
export function startYoutubeUpload(
  roomID: string,
  mediaGeneration: number,
  session: YoutubeSession,
  auth?: TorrentAuth,
): void {
  releaseExternal(roomID)
  saveResumableSource(roomID, { kind: 'youtube', fileName: youtubeFileName(session), url: session.url })
  remoteProductions.delete(roomID)
  origins.set(roomID, 'youtube')
  const entry = createEntry(0)
  uploads.set(roomID, entry)
  const ownerToken = ownerTokenFor(roomID)
  const start = mocksEnabled
    ? Promise.resolve<string | null>(null)
    : backendFor(session).start(session, { roomId: roomID, mediaGeneration, ownerToken: ownerToken || undefined, auth })
  void start.then((refusal) => {
    if (refusal !== null) {
      lastFailureDetail = refusal
      finishEntry(roomID, entry, REMUX_UNAVAILABLE, () => session.destroy())
      return
    }
    remoteProductions.add(roomID)
    lastFailureDetail = null
    finishEntry(roomID, entry, null, () => undefined)
  })
}

export function startFileUpload(
  roomID: string,
  mediaGeneration: number,
  file: File,
  onProgress?: (progress: UploadProgress) => void,
): void {
  startRoomUpload(roomID, mediaGeneration, { kind: 'file', file }, [], { onProgress })
}

export interface TorrentAuth {
  memberId: string
  capability: string
}

/**
 * Hands the torrent to whoever holds its swarm: the companion app when the
 * magnet was opened there, the fleet otherwise. An app that refuses to start
 * hands the file to the fleet; a fleet refusal is the room's failure, never
 * remuxed here. Progress and readiness then arrive through the room like
 * any guest's.
 */
export function startTorrentUpload(
  roomID: string,
  mediaGeneration: number,
  { file, session }: TorrentUploadSource,
  onProgress?: (progress: UploadProgress) => void,
  auth?: TorrentAuth,
): void {
  releaseExternal(roomID)
  torrentSessions.set(roomID, session)
  if (session.magnet) {
    saveResumableSource(roomID, { kind: 'torrent', fileName: file.name, magnet: session.magnet, filePath: file.path })
  }
  remoteProductions.delete(roomID)
  origins.set(roomID, 'torrent')
  const entry = createEntry(file.size)
  uploads.set(roomID, entry)
  if (onProgress) entry.progressListeners.add((progress) => onProgress({ phase: 'uploading', pct: progress.pct }))
  let current = session
  const release = () => {
    if (torrentSessions.get(roomID) === current) torrentSessions.delete(roomID)
  }
  void (async () => {
    let refusal = current.startRemux
      ? await current.startRemux(file, { roomId: roomID, mediaGeneration, auth })
      : await startRemoteRemux(roomID, mediaGeneration, current, auth)
    if (refusal !== null && current.backend === 'jlocal' && current.magnet && !mocksEnabled) {
      console.warn('jlocal refused the torrent; handing it to the fleet', refusal)
      try {
        const fleet = await openRemoteTorrent(current.magnet)
        const same = fleet.files.find((candidate) => candidate.index === file.index)
        if (!same) {
          fleet.destroy()
        } else {
          await fleet.select(same.path)
          release()
          current = fleet
          torrentSessions.set(roomID, fleet)
          refusal = await startRemoteRemux(roomID, mediaGeneration, fleet, auth)
        }
      } catch (error) {
        refusal = `${refusal}; fleet: ${error instanceof Error ? error.message : String(error)}`
      }
    }
    if (refusal !== null) {
      lastFailureDetail = refusal
      finishEntry(roomID, entry, REMUX_UNAVAILABLE, () => { release(); current.destroy() })
      return
    }
    remoteProductions.add(roomID)
    lastFailureDetail = null
    finishEntry(roomID, entry, null, () => { release(); current.detach?.() })
  })()
}

// Resolves null on an accepted handoff, or with the reason the fleet said no.
async function startRemoteRemux(
  roomID: string,
  mediaGeneration: number,
  session: TorrentSession,
  auth?: TorrentAuth,
): Promise<string | null> {
  if (mocksEnabled) return null
  if (!session.jobId) return 'torrent session has no fleet job'
  const ownerToken = ownerTokenFor(roomID)
  if (!ownerToken && !auth) return 'no proof of ownership for the room'
  try {
    const response = await fetch(`/api/torrents/${encodeURIComponent(session.jobId)}/remux`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        roomId: roomID,
        mediaGeneration,
        requestId: crypto.randomUUID(),
        startMs: 0,
        auth: ownerToken ? { ownerToken } : auth,
      }),
    })
    if (response.status === 202) return null
    const body = await response.json().catch(() => ({})) as { error?: string }
    return `remux refused (${response.status}${body.error ? ` ${body.error}` : ''})`
  } catch (error) {
    return `remux request failed: ${error instanceof Error ? error.message : String(error)}`
  }
}

export function startUrlUpload(
  roomID: string,
  mediaGeneration: number,
  url: string,
  fileName: string,
  size: number,
  sideFiles: RemuxSideFile[] = [],
): void {
  saveResumableSource(roomID, { kind: 'url', fileName, url, size })
  startRoomUpload(roomID, mediaGeneration, { kind: 'url', url, name: fileName, size }, sideFiles)
}

/** The source plays only through the desktop app: plain http, a port, or headers. */
export class ExtensionNeedsAppError extends Error {
  constructor() {
    super('this source plays only in the desktop app')
    this.name = 'ExtensionNeedsAppError'
  }
}

/** What an extension asked the room to play. */
export interface ExtensionPick {
  extensionId: string
  sub: string
  ref: string
  title: string
  source: ExtUrlSource
}

/** An extension's source, opened while its signed url still holds. */
export type OpenedExtensionSource =
  | { kind: 'hls'; url: string; plan: HlsPlan }
  | { kind: 'file'; url: string; size: number }

/**
 * Opens what an extension handed over: the playlist and every segment's
 * size for HLS, the size for a file. Done the moment the extension asks, not
 * after the room switches over, because its urls are signed for seconds. A
 * CDN that sends no CORS is read through `relay`.
 *
 * `hosts` are the extension's media hosts: its playlist may lead only there,
 * or to the relay.
 */
export async function openExtensionSource(
  source: ExtUrlSource,
  opts: { fetch?: typeof fetch; relay?: MediaRelay; hosts: readonly string[] },
): Promise<OpenedExtensionSource> {
  const { relay } = opts
  // What only the app reads goes through it from the first request.
  const through = needsApp(source)
  if (through && !relay) throw new ExtensionNeedsAppError()
  if (source.kind === 'hls') {
    const { openHls } = await import('./pipeline/hlsInput')
    const { start, hls } = await extensionHls(source, opts)
    try {
      return { kind: 'hls', url: start, plan: await openHls(start, hls) }
    } catch (error) {
      throw error instanceof TypeError && !relay ? new ExtensionNeedsAppError() : error
    }
  }
  const get = opts.fetch ?? fetch
  const strict: typeof fetch = (input, init) => get(input, { ...init, redirect: 'error' })
  if (through) {
    const url = await relay!.via(source.url)
    return { kind: 'file', url, size: (await probeSize(url, { fetch: strict })).size }
  }
  try {
    return { kind: 'file', url: source.url, size: (await probeSize(source.url, { fetch: strict })).size }
  } catch (error) {
    // No CORS, or a redirect: the relay follows it hop by hop within the extension's hosts.
    if (!(error instanceof TypeError)) throw error
    if (!relay) throw new ExtensionNeedsAppError()
    const url = await relay.via(source.url)
    return { kind: 'file', url, size: (await probeSize(url, { fetch: strict })).size }
  }
}

/** Where an extension's playlist is read from, and what it may lead to. */
async function extensionHls(source: ExtUrlSource, opts: { fetch?: typeof fetch; relay?: MediaRelay; hosts: readonly string[] }) {
  const { relay } = opts
  const through = needsApp(source)
  const allow = (url: string) => urlAllowed(url, opts.hosts) || (relay?.owns(url) ?? false)
  const start = through ? await relay!.via(source.url) : source.url
  return { start, hls: { fetch: opts.fetch, relay: through ? undefined : relay, allow } }
}

const RENEW_ATTEMPTS = 3
const RENEW_BACKOFF_MS = 1_000

/**
 * Signs an extension's HLS again: the extension hands a fresh playlist for
 * the same episode, and its segment urls replace the expired ones. A service
 * that fails now and then gets a few tries before the preparo gives up.
 */
export function extensionHlsRenewer(
  fresh: () => Promise<ExtUrlSource | null>,
  opts: { fetch?: typeof fetch; relay: (source: ExtUrlSource) => MediaRelay | undefined; hosts: readonly string[] },
): HlsRenew {
  return async () => {
    for (let attempt = 0; attempt < RENEW_ATTEMPTS; attempt += 1) {
      if (attempt > 0) await new Promise((resolve) => setTimeout(resolve, RENEW_BACKOFF_MS * 2 ** (attempt - 1)))
      try {
        const source = await fresh()
        if (!source || source.kind !== 'hls') continue
        const relay = opts.relay(source)
        if (needsApp(source) && !relay) return null
        const { reopenHls } = await import('./pipeline/hlsInput')
        const { start, hls } = await extensionHls(source, { fetch: opts.fetch, relay, hosts: opts.hosts })
        return await reopenHls(start, hls)
      } catch {
      }
    }
    return null
  }
}

export function startExtensionUpload(roomID: string, mediaGeneration: number, pick: ExtensionPick, opened: OpenedExtensionSource, renewHls?: HlsRenew): void {
  saveResumableSource(roomID, { kind: 'extension', fileName: pick.title, title: pick.title, extensionId: pick.extensionId, sub: pick.sub, ref: pick.ref })
  startRoomUpload(roomID, mediaGeneration, opened.kind === 'hls'
    ? { kind: 'hls', url: opened.url, name: pick.title, plan: opened.plan }
    : { kind: 'url', url: opened.url, name: pick.title, size: opened.size, external: true }, [], { renewHls })
}

interface RoomUploadOptions {
  onProgress?: (progress: UploadProgress) => void
  cleanup?: () => void
  renewHls?: HlsRenew
}

/**
 * Remuxes the source here and publishes it into the bucket. Returns at once:
 * whatever goes wrong is reported by name through the registry.
 */
export function startRoomUpload(
  roomID: string,
  mediaGeneration: number,
  source: RemuxSource,
  sideFiles: RemuxSideFile[],
  { onProgress, cleanup = () => {}, renewHls }: RoomUploadOptions = {},
): void {
  const job: RemuxJob = { roomID, mediaGeneration, source, sideFiles, proof: producerProofFor(roomID) }
  releaseExternal(roomID)
  remoteProductions.delete(roomID)
  origins.set(roomID, source.kind === 'file' ? 'file' : 'url')
  const size = sourceSize(source)
  const entry = createEntry(size)
  uploads.set(roomID, entry)
  if (onProgress) entry.progressListeners.add((progress) => onProgress({ phase: 'uploading', pct: progress.pct }))
  let ownHandle: ClientRemuxHandle | null = null
  const dropHandle = () => {
    if (ownHandle && remuxHandles.get(roomID) === ownHandle) remuxHandles.delete(roomID)
  }
  const finish = (error: string | null, detail?: string) => {
    dropHandle()
    lastFailureDetail = error === null ? null : detail ?? null
    finishEntry(roomID, entry, error, cleanup)
  }
  const movedOn = () => {
    if (uploads.get(roomID) === entry) uploads.delete(roomID)
    dropHandle()
    cleanup()
  }
  const onProgressPct = (pct: number) => updateEntry(entry, Math.round((pct / 100) * size))

  if (typeof Worker !== 'undefined' && jobIsCloneable(job)) {
    const worker = new Worker(new URL('./pipeline/remuxWorker.ts', import.meta.url), { type: 'module' })
    ownHandle = { follow: (absoluteMs) => worker.postMessage({ type: 'follow', absoluteMs }) }
    const settle = (fn: () => void) => { fn(); worker.terminate() }
    worker.onmessage = (event: MessageEvent<{ type: string; pct?: number; code?: string; detail?: string; trace?: SeekTrace; id?: number }>) => {
      const message = event.data
      if (message.type === 'renew') {
        const id = message.id
        void (renewHls ? renewHls().catch(() => null) : Promise.resolve(null))
          .then((urls) => worker.postMessage({ type: 'renewed', id, urls }))
      } else if (message.type === 'trouble') console.error('[remux-worker]', message.detail)
      else if (message.type === 'trace' && message.trace) console.info(formatSeekTrace('host', message.trace))
      else if (message.type === 'progress') onProgressPct(message.pct ?? 0)
      else if (message.type === 'handle' && ownHandle) remuxHandles.set(roomID, ownHandle)
      else if (message.type === 'done') settle(() => finish(null))
      else if (message.type === 'moved-on') settle(movedOn)
      else if (message.type === 'failed') settle(() => finish(message.code ?? 'upload failed', message.detail))
    }
    worker.onerror = (event) => settle(() => finish(event.message || 'upload failed'))
    worker.postMessage({ type: 'start', job })
    return
  }

  void (async () => {
    const [{ runRemuxJob, PlanFailedError, UnsupportedMediaError }, pipeline] = await Promise.all([
      import('./pipeline/remuxJob'),
      import('./pipeline/clientMedia'),
    ])
    try {
      await runRemuxJob(job, {
        onProgress: onProgressPct,
        renewHls,
        onHandle: (handle) => {
          ownHandle = handle
          remuxHandles.set(roomID, handle)
        },
      })
      finish(null)
    } catch (error) {
      if (error instanceof pipeline.RoomMovedOnError) { movedOn(); return }
      const detail = error instanceof Error ? `${error.name}: ${error.message}` : String(error)
      if (error instanceof UnsupportedMediaError) { finish(UNSUPPORTED_MEDIA, error.reason ?? detail); return }
      if (error instanceof PlanFailedError) {
        const cause = error.failure
        const why = cause instanceof Error ? `plan failed: ${cause.name}: ${cause.message}` : `plan failed: ${String(cause)}`
        finish(readFailureCode(cause, source.kind)
          ?? (source.kind === 'url' || source.kind === 'hls' ? SOURCE_UNREACHABLE : UNSUPPORTED_MEDIA), why)
        return
      }
      console.error('client media pipeline failed', error)
      finish(readFailureCode(error, source.kind) ?? (error instanceof Error ? error.message : 'upload failed'), detail)
    }
  })()
}

// One room prepares at a time in a tab, and only the failure screen asks.
let lastFailureDetail: string | null = null

export function lastUploadFailureDetail(): string | null {
  return lastFailureDetail
}

export function subscribeUploadProgress(roomID: string, callback: (progress: RoomUploadProgress) => void): () => void {
  const entry = uploads.get(roomID)
  if (!entry) return () => undefined
  entry.progressListeners.add(callback)
  callback(entry.progress)
  return () => { entry.progressListeners.delete(callback) }
}

export function subscribeUploadDone(roomID: string, callback: (err: string | null) => void): () => void {
  const entry = uploads.get(roomID)
  if (!entry) return () => undefined
  if (entry.done) {
    callback(entry.error)
    return () => undefined
  }
  entry.doneListeners.add(callback)
  return () => { entry.doneListeners.delete(callback) }
}
