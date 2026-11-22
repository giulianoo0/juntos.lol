/**
 * What every broadcast of a room shares, screens and cameras alike: how a
 * browser reaches the Cloudflare relay (or, for WebKit, the bridge that
 * stands in for it) and how a publisher knows the relay took its broadcast.
 */
import type * as Publish from '@moq/publish'

/** The reconnect loop never gives up on its own; leaving the room is what stops it. */
const RELAY_RETRY = { initial: 1000, multiplier: 2, max: 5000, timeout: 0 }
/** How long a publisher may take to get its broadcast onto the relay before it counts as failed. */
const PUBLISH_READY_MS = 15_000
/** QUIC's head start on the bridge: a reachable relay answers well inside it, so the VPS only carries viewers whose UDP is gone. */
const BRIDGE_HEADSTART_MS = 2000

type Net = typeof Publish.Net

/**
 * Whether this engine is WebKit: Safari, and every browser on iOS. Its
 * WebTransport stalls long sessions, so it watches through the bridge, which
 * only carries broadcasts one way.
 */
export function isWebKit(userAgent = typeof navigator === 'undefined' ? '' : navigator.userAgent): boolean {
  if (/iPhone|iPad|iPod/.test(userAgent)) return true
  return /AppleWebKit\//.test(userAgent) && !/(Chrome|Chromium|Edg)\//.test(userAgent)
}

/** Whether this browser can publish to the relay: QUIC and both directions of WebCodecs. */
export function relayPublishSupported(): boolean {
  return typeof WebTransport !== 'undefined'
    && typeof VideoEncoder !== 'undefined'
    && typeof VideoDecoder !== 'undefined'
    && !isWebKit()
}

/**
 * The relay over QUIC, raced against the bridge over TCP when the server
 * names one. The relay itself never answers a WebSocket, so without a bridge
 * there is nothing to race.
 */
export function relayConnection(net: Net, url: string, bridge?: string, renew?: RenewBridge): Publish.Net.Connection.Reload {
  const websocket = bridge
    ? { enabled: true, url: new URL(bridge, location.href), delay: BRIDGE_HEADSTART_MS }
    : { enabled: false }
  const connection = new net.Connection.Reload({ url: new URL(url), enabled: true, websocket, delay: RELAY_RETRY })
  if (bridge) keepBridgeTicket(connection, websocket, renew)
  return connection
}

/** Asks the server again for the bridge URL this connection uses. */
export type RenewBridge = () => Promise<string | undefined>

/** A bridge ticket lasts an hour and the bridge closes the session when it ends: a new one is asked for this long before. */
const BRIDGE_RENEW_AHEAD_MS = 10 * 60_000
const BRIDGE_RENEW_RETRY_MS = 60_000

/** When the ticket in a bridge URL stops opening sessions, in ms; null when it says nothing readable. */
export function bridgeTicketExpiry(bridge: URL): number | null {
  const [payload] = (bridge.searchParams.get('t') ?? '').split('.')
  try {
    const json = atob(payload.replace(/-/g, '+').replace(/_/g, '/'))
    const expiry = (JSON.parse(json) as { e?: unknown }).e
    return typeof expiry === 'number' ? expiry * 1000 : null
  } catch {
    return null
  }
}

function renewIn(bridge: URL | undefined): number {
  const expiry = bridge ? bridgeTicketExpiry(bridge) : null
  return expiry === null ? BRIDGE_RENEW_RETRY_MS : Math.max(0, expiry - Date.now() - BRIDGE_RENEW_AHEAD_MS)
}

/**
 * Keeps a fresh ticket in the bridge URL the next reconnect will dial. The
 * session on the old one runs on until the bridge ends it at the ticket's
 * expiry, and the reconnect that follows already carries the new ticket.
 */
function keepBridgeTicket(connection: Publish.Net.Connection.Reload, websocket: { url?: URL }, renew?: RenewBridge): void {
  if (!renew) return
  let stopped = false
  let timer: ReturnType<typeof setTimeout> | null = null
  const tick = (wait: number) => {
    timer = setTimeout(() => {
      renew().then((next) => {
        if (stopped) return
        if (next) websocket.url = new URL(next, location.href)
        tick(Math.max(renewIn(websocket.url), BRIDGE_RENEW_RETRY_MS))
      }, () => { if (!stopped) tick(BRIDGE_RENEW_RETRY_MS) })
    }, wait)
  }
  tick(renewIn(websocket.url))
  void connection.closed.catch(() => undefined).finally(() => {
    stopped = true
    if (timer !== null) clearTimeout(timer)
  })
}

/**
 * A viewer's way in: the relay itself, or the bridge for every WebKit when the
 * server names one. WebKit never hands receive credit back (bug 319818: no
 * MAX_DATA or MAX_STREAMS after the first ~16 MiB), so a viewer on it stalls
 * within seconds. The MoQ client only spots Safari by its version: the Mac
 * app's WKWebView, which names none, has to be caught here. The bridge
 * speaks WebSocket only.
 *
 * Everyone else races the relay over QUIC against the bridge over TCP, the
 * bridge starting late: a network that drops UDP never answers QUIC, and
 * without the bridge that viewer would sit on "connecting" in every browser.
 */
export function watchConnection(net: Net, relay: { url: string; bridge?: string; refresh?: () => Promise<{ bridge?: string }> }): Publish.Net.Connection.Reload {
  const refresh = relay.refresh
  const renew = refresh ? () => refresh().then((next) => next.bridge) : undefined
  if (relay.bridge && (isWebKit() || !net.Connection.isWebTransportSupported())) {
    const bridge = new URL(relay.bridge, location.href)
    const websocket = { enabled: true, delay: 0, url: bridge }
    const connection = new net.Connection.Reload({ url: bridge, enabled: true, websocket, delay: RELAY_RETRY })
    keepBridgeTicket(connection, websocket, renew)
    return connection
  }
  return relayConnection(net, relay.url, relay.bridge, renew)
}

/**
 * Resolves once the broadcast is on the relay. Only then may the room be told
 * it exists: a viewer that subscribes earlier finds no track.
 */
export function whenPublished(broadcast: Publish.Broadcast): Promise<void> {
  return new Promise<void>((resolve, reject) => {
    if (broadcast.net.peek()) { resolve(); return }
    const timer = setTimeout(() => {
      stop()
      reject(new Error('relay did not accept the broadcast in time'))
    }, PUBLISH_READY_MS)
    const stop = broadcast.net.subscribe((producer) => {
      if (!producer) return
      clearTimeout(timer)
      stop()
      resolve()
    })
  })
}

/**
 * What a relay handout's failure says: `disabled` when the server has no
 * relay at all, `relay_unavailable` when the room's own relay could not be
 * made just now and asking again may get it.
 */
export async function relayRefusal(response: Response, disabled: string): Promise<Error> {
  if (response.status !== 503) return new Error(`relay handout ${response.status}`)
  const body = await response.json().catch(() => ({})) as { error?: string }
  return new Error(body.error === 'relay_unavailable' ? 'relay_unavailable' : disabled)
}

const RELAY_RETRY_FIRST_MS = 2_000
const RELAY_RETRY_MAX_MS = 30_000

/**
 * Asks for the room's relay until it comes: a refusal is a moment, not an
 * answer, and a server with no relay at all is the one answer that ends it.
 * A room nobody publishes in has no relay yet and answers with an empty url:
 * that answer is handed on too, and asked again until the relay is there.
 * Returns the canceller.
 */
export function keepAskingForRelay<T extends { url: string }>(ask: () => Promise<T>, got: (relay: T) => void, disabled: string): () => void {
  let cancelled = false
  let timer: ReturnType<typeof setTimeout> | null = null
  const attempt = (wait: number) => {
    ask().then((relay) => {
      if (cancelled) return
      got(relay)
      if (!relay.url) timer = setTimeout(() => attempt(Math.min(wait * 2, RELAY_RETRY_MAX_MS)), wait)
    }, (error: unknown) => {
      if (cancelled || (error instanceof Error && error.message === disabled)) return
      timer = setTimeout(() => attempt(Math.min(wait * 2, RELAY_RETRY_MAX_MS)), wait)
    })
  }
  attempt(RELAY_RETRY_FIRST_MS)
  return () => {
    cancelled = true
    if (timer !== null) clearTimeout(timer)
  }
}
