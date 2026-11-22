// ss-moq-bridge: the MoQ relay over WebSocket (qmux). Safari stalls long
// WebTransport sessions and a network that drops UDP never opens one, and the
// Cloudflare relay speaks nothing else, so those browsers connect here.
//
// Every room has a relay of its own, so the server signs each viewer a
// ticket naming the room's relay and broadcast base. One QUIC session per
// relay is shared by the viewers on it and closed when the last one leaves;
// a viewer sees only the broadcasts under its room's base. A ticket that
// also names a publish relay and a path lets its holder write that one
// broadcast, handed on through a QUIC session of its own.
//
// The WebSocket upgrade is read here first, under a deadline and a cap on
// connections per address, then handed to moq-native on loopback: its
// listener finishes one upgrade before it takes the next, so one peer that
// never finished its request held every other viewer at the door.

use std::collections::HashMap;
use std::net::{IpAddr, SocketAddr};
use std::sync::{Arc, Weak};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use anyhow::Context;
use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::Engine;
use parking_lot::Mutex;
use ring::hmac;
use serde::Deserialize;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::{TcpListener, TcpStream};
use tracing_subscriber::EnvFilter;

// A viewer can ask for a screen moments before the relay's announce reaches us.
const ANNOUNCE_WAIT: Duration = Duration::from_secs(8);
const HEAD_DEADLINE: Duration = Duration::from_secs(10);
const MAX_HEAD: usize = 16 * 1024;
// A household of iPhones behind one address, each with a screen, the call and a live.
const CONNECTIONS_PER_SOURCE: usize = 48;
const CONNECTIONS: usize = 4096;
const SESSIONS_PER_SOURCE: usize = 32;
// One member watches the screens, the call and the live, and briefly holds a
// second of each while reconnecting.
const SESSIONS_PER_HOLDER: usize = 8;

#[derive(Deserialize)]
struct Ticket {
    /// The room's broadcast base, `juntos/{room}/{secret}`.
    b: String,
    /// The room's relay with its subscribe token.
    u: String,
    /// Unix seconds after which the ticket opens nothing.
    e: u64,
    /// The room's relay with its publish token, for a member who writes.
    #[serde(default)]
    p: Option<String>,
    /// The one broadcast that member may write.
    #[serde(default)]
    w: Option<String>,
    /// The member the server signed it for.
    #[serde(default)]
    m: Option<String>,
}

impl Ticket {
    fn write(&self) -> Option<(url::Url, String)> {
        let path = self.w.as_ref()?;
        let inside = path.strip_prefix(self.b.as_str())?.strip_prefix('/')?;
        if inside.is_empty() {
            return None;
        }
        Some((self.p.as_ref()?.parse().ok()?, path.clone()))
    }
}

/// Counts what each key holds open, and refuses a key past its cap.
#[derive(Clone, Default)]
struct Seats(Arc<Mutex<HashMap<String, usize>>>);

struct Seat {
    seats: Seats,
    keys: Vec<String>,
}

impl Seats {
    fn take(&self, wanted: &[(String, usize)]) -> Option<Seat> {
        let mut held = self.0.lock();
        if wanted.iter().any(|(key, cap)| held.get(key).copied().unwrap_or(0) >= *cap) {
            return None;
        }
        for (key, _) in wanted {
            *held.entry(key.clone()).or_default() += 1;
        }
        Some(Seat { seats: self.clone(), keys: wanted.iter().map(|(key, _)| key.clone()).collect() })
    }
}

impl Drop for Seat {
    fn drop(&mut self) {
        let mut held = self.seats.0.lock();
        for key in &self.keys {
            if let Some(count) = held.get_mut(key) {
                *count -= 1;
                if *count == 0 {
                    held.remove(key);
                }
            }
        }
    }
}

/// An address as a source: IPv6 hands out whole /64s, so that is one.
fn source(ip: IpAddr) -> IpAddr {
    match ip.to_canonical() {
        IpAddr::V6(v6) => {
            let mut octets = v6.octets();
            octets[8..].fill(0);
            IpAddr::from(octets)
        }
        v4 => v4,
    }
}

/// The request head with the peer's source added to its query, the last
/// `peer` the bridge reads, so one the browser sent changes nothing.
fn tag_peer(head: &[u8], peer: IpAddr) -> Option<Vec<u8>> {
    let end = head.windows(2).position(|w| w == b"\r\n")?;
    let line = std::str::from_utf8(&head[..end]).ok()?;
    let mut parts = line.splitn(3, ' ');
    let (method, target, version) = (parts.next()?, parts.next()?, parts.next()?);
    let joint = if target.contains('?') { '&' } else { '?' };
    let mut out = format!("{method} {target}{joint}peer={peer} {version}").into_bytes();
    out.extend_from_slice(&head[end..]);
    Some(out)
}

/// Cloudflare's published ranges (https://www.cloudflare.com/ips/), the only
/// peers whose CF-Connecting-IP is believed, as in the app.
const CLOUDFLARE: &[&str] = &[
    "173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22", "141.101.64.0/18",
    "108.162.192.0/18", "190.93.240.0/20", "188.114.96.0/20", "197.234.240.0/22", "198.41.128.0/17",
    "162.158.0.0/15", "104.16.0.0/13", "104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
    "2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32", "2405:8100::/32",
    "2a06:98c0::/29", "2c0f:f248::/32",
];

fn in_prefix(ip: IpAddr, prefix: &str) -> bool {
    let Some((net, bits)) = prefix.split_once('/') else { return false };
    let (Ok(net), Ok(bits)) = (net.parse::<IpAddr>(), bits.parse::<u32>()) else { return false };
    match (ip.to_canonical(), net) {
        (IpAddr::V4(a), IpAddr::V4(b)) => bits <= 32 && (u32::from(a) ^ u32::from(b)).checked_shr(32 - bits).unwrap_or(0) == 0,
        (IpAddr::V6(a), IpAddr::V6(b)) => bits <= 128 && (u128::from(a) ^ u128::from(b)).checked_shr(128 - bits).unwrap_or(0) == 0,
        _ => false,
    }
}

fn from_cloudflare(ip: IpAddr) -> bool {
    CLOUDFLARE.iter().any(|prefix| in_prefix(ip, prefix))
}

/// A peer on this machine or its private network is the reverse proxy.
fn is_proxy(ip: IpAddr) -> bool {
    match ip.to_canonical() {
        IpAddr::V4(v4) => v4.is_loopback() || v4.is_private(),
        IpAddr::V6(v6) => v6.is_loopback() || (v6.segments()[0] & 0xfe00) == 0xfc00,
    }
}

fn header(head: &[u8], name: &str) -> Option<IpAddr> {
    let text = std::str::from_utf8(head).ok()?;
    text.split("\r\n").skip(1).find_map(|line| {
        let (key, value) = line.split_once(':')?;
        key.trim().eq_ignore_ascii_case(name).then(|| value.trim().parse().ok()).flatten()
    })
}

/// Who is on the other end: the TCP peer, or behind the proxy the address it
/// saw, and behind Cloudflare the one the edge vouches for.
fn client(peer: IpAddr, head: &[u8]) -> IpAddr {
    if !is_proxy(peer) {
        return peer;
    }
    let Some(seen) = header(head, "x-real-ip") else { return peer };
    if from_cloudflare(seen) {
        return header(head, "cf-connecting-ip").unwrap_or(seen);
    }
    seen
}

async fn front(public: TcpListener, inner: SocketAddr) {
    let seats = Seats::default();
    loop {
        let (client, peer) = match public.accept().await {
            Ok(accepted) => accepted,
            Err(err) => {
                tracing::warn!(%err, "accept failed");
                tokio::time::sleep(Duration::from_millis(100)).await;
                continue;
            }
        };
        let Some(total) = seats.take(&[(String::new(), CONNECTIONS)]) else {
            tracing::debug!("too many connections");
            continue;
        };
        let seats = seats.clone();
        tokio::spawn(async move {
            let _total = total;
            if let Err(err) = splice(client, peer.ip(), inner, seats).await {
                tracing::debug!(%err, "connection dropped at the door");
            }
        });
    }
}

async fn splice(mut client: TcpStream, peer: IpAddr, inner: SocketAddr, seats: Seats) -> anyhow::Result<()> {
    let mut head = Vec::with_capacity(2048);
    tokio::time::timeout(HEAD_DEADLINE, async {
        let mut buf = [0u8; 2048];
        loop {
            let n = client.read(&mut buf).await?;
            anyhow::ensure!(n > 0, "closed before its request");
            head.extend_from_slice(&buf[..n]);
            if head.windows(4).any(|w| w == b"\r\n\r\n") {
                return Ok(());
            }
            anyhow::ensure!(head.len() <= MAX_HEAD, "request head too large");
        }
    })
    .await
    .context("request head deadline")??;
    let from = source(self::client(peer, &head));
    let _seat = seats
        .take(&[(from.to_string(), CONNECTIONS_PER_SOURCE)])
        .context("too many connections from one source")?;
    let head = tag_peer(&head, from).context("malformed request line")?;
    let mut upstream = TcpStream::connect(inner).await?;
    client.set_nodelay(true)?;
    upstream.set_nodelay(true)?;
    upstream.write_all(&head).await?;
    tokio::io::copy_bidirectional(&mut client, &mut upstream).await?;
    Ok(())
}

fn now_secs() -> u64 {
    SystemTime::now().duration_since(UNIX_EPOCH).map(|d| d.as_secs()).unwrap_or(0)
}

fn verify(key: &hmac::Key, ticket: &str) -> Option<Ticket> {
    let (payload, sig) = ticket.split_once('.')?;
    let sig = URL_SAFE_NO_PAD.decode(sig).ok()?;
    hmac::verify(key, payload.as_bytes(), &sig).ok()?;
    let ticket: Ticket = serde_json::from_slice(&URL_SAFE_NO_PAD.decode(payload).ok()?).ok()?;
    (ticket.e > now_secs() && !ticket.b.is_empty()).then_some(ticket)
}

struct Upstream {
    origin: moq_net::origin::Producer,
    _session: moq_native::Reconnect,
    announces: tokio::task::AbortHandle,
}

impl Drop for Upstream {
    fn drop(&mut self) {
        self.announces.abort();
    }
}

type Upstreams = Arc<Mutex<HashMap<String, Weak<Upstream>>>>;

fn upstream(client: &moq_native::Client, upstreams: &Upstreams, url: &url::Url) -> Arc<Upstream> {
    let mut map = upstreams.lock();
    map.retain(|_, held| held.strong_count() > 0);
    if let Some(found) = map.get(url.as_str()).and_then(Weak::upgrade) {
        return found;
    }
    let origin = moq_net::Origin::random().produce();
    let session = client.clone().with_subscriber(origin.clone()).reconnect(url.clone());

    let mut dynamic = origin.dynamic();
    let announced = origin.consume();
    let announces = tokio::spawn(async move {
        while let Ok(request) = dynamic.requested_broadcast().await {
            let announced = announced.clone();
            tokio::spawn(async move {
                let path = request.path().to_owned();
                match tokio::time::timeout(ANNOUNCE_WAIT, announced.announced_broadcast(&path)).await {
                    Ok(Some(broadcast)) => request.accept(broadcast),
                    _ => {
                        tracing::debug!(%path, "never announced");
                        request.reject(moq_net::Error::NotFound);
                    }
                }
            });
        }
    });

    let found = Arc::new(Upstream { origin, _session: session, announces: announces.abort_handle() });
    map.insert(url.as_str().to_owned(), Arc::downgrade(&found));
    found
}

#[tokio::main]
async fn main() -> anyhow::Result<()> {
    tracing_subscriber::fmt()
        .with_env_filter(EnvFilter::try_from_default_env().unwrap_or_else(|_| EnvFilter::new("info,moq_native=warn")))
        .init();

    let secret = std::env::var("SS_MOQ_BRIDGE_SECRET").context("SS_MOQ_BRIDGE_SECRET")?;
    anyhow::ensure!(secret.len() >= 32, "SS_MOQ_BRIDGE_SECRET is too short");
    let key = hmac::Key::new(hmac::HMAC_SHA256, secret.as_bytes());
    let addr: SocketAddr = std::env::var("SS_MOQ_BRIDGE_ADDR")
        .unwrap_or_else(|_| "[::]:4450".into())
        .parse()
        .context("SS_MOQ_BRIDGE_ADDR")?;

    let mut config = moq_native::ClientConfig::default();
    config.backoff.timeout = Duration::ZERO;
    let client = config.init().context("moq client")?;
    let upstreams: Upstreams = Arc::default();

    // The server only hands out request URLs alongside a listener of its own:
    // a loopback qmux port nobody dials keeps it from opening QUIC on 443.
    let mut server_config = moq_native::ServerConfig::default();
    server_config.tcp.bind = Some("127.0.0.1:0".parse().expect("loopback address"));
    let listener = moq_native::websocket::Listener::bind("127.0.0.1:0".parse().expect("loopback address"))
        .await
        .context("bind loopback")?;
    let inner = listener.local_addr().context("loopback address")?;
    let public = TcpListener::bind(addr).await.context("bind")?;
    tokio::spawn(front(public, inner));
    let mut server = server_config.init().context("moq server")?.with_websocket(listener);
    tracing::info!(%addr, "bridge listening");
    let sessions = Seats::default();

    while let Some(request) = server.accept().await {
        let query = |wanted: &str| {
            request.url().and_then(|url| url.query_pairs().filter(|(name, _)| name == wanted).last().map(|(_, value)| value.into_owned()))
        };
        let raw = query("t");
        let peer = query("peer").unwrap_or_default();
        let ticket = raw.as_deref().and_then(|ticket| verify(&key, ticket));
        let Some((ticket, relay)) = ticket.and_then(|ticket| ticket.u.parse::<url::Url>().ok().map(|relay| (ticket, relay))) else {
            tracing::debug!("viewer without a valid ticket");
            tokio::spawn(request.close(403));
            continue;
        };
        let holder = match &ticket.m {
            Some(member) => format!("{}/{member}", ticket.b),
            None => raw.unwrap_or_default(),
        };
        let Some(seat) = sessions.take(&[(peer, SESSIONS_PER_SOURCE), (holder, SESSIONS_PER_HOLDER)]) else {
            tracing::debug!("too many sessions");
            tokio::spawn(request.close(429));
            continue;
        };
        let held = upstream(&client, &upstreams, &relay);
        let Some(scoped) = held.origin.consume().scope(&[moq_net::Path::new(&ticket.b).to_owned()]) else {
            tokio::spawn(request.close(403));
            continue;
        };
        let mut request = request.with_publisher(scoped);
        let mut forward = None;
        if let Some((relay, path)) = ticket.write() {
            let local = moq_net::Origin::random().produce();
            let Some(ingress) = local.scope(&[moq_net::Path::new(&path).to_owned()]) else {
                tokio::spawn(request.close(403));
                continue;
            };
            request = request.with_subscriber(ingress);
            forward = Some((client.clone().with_publisher(local.consume()).reconnect(relay), path));
        }
        tokio::spawn(async move {
            let _seat = seat;
            let room = ticket.b.split('/').nth(1).unwrap_or("").to_owned();
            match request.ok().await {
                Ok(session) => {
                    match &forward {
                        Some((_, path)) => tracing::info!(%room, broadcast = path.rsplit('/').next().unwrap_or(""), "publisher connected"),
                        None => tracing::info!(%room, "viewer connected"),
                    }
                    // The ticket opens a session only while it lasts: the
                    // client fetches a new one and reconnects with it.
                    let left = Duration::from_secs(ticket.e.saturating_sub(now_secs()));
                    tokio::select! {
                        reason = session.closed() => tracing::info!(%reason, "viewer left"),
                        _ = tokio::time::sleep(left) => {
                            session.abort(moq_net::Error::Cancel);
                            tracing::info!(%room, "ticket expired");
                        }
                    }
                }
                Err(err) => tracing::debug!(%err, "handshake failed"),
            }
            drop(forward);
            drop(held);
        });
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn sign(key: &[u8], payload: &str) -> String {
        let payload = URL_SAFE_NO_PAD.encode(payload);
        let sig = hmac::sign(&hmac::Key::new(hmac::HMAC_SHA256, key), payload.as_bytes());
        format!("{payload}.{}", URL_SAFE_NO_PAD.encode(sig.as_ref()))
    }

    #[test]
    fn a_signed_ticket_opens_its_room() {
        let key = b"0123456789abcdef0123456789abcdef";
        let ticket = sign(key, r#"{"b":"juntos/ROOM/secret","u":"https://relay/token","e":99999999999}"#);
        let opened = verify(&hmac::Key::new(hmac::HMAC_SHA256, key), &ticket).expect("valid ticket");
        assert_eq!(opened.b, "juntos/ROOM/secret");
        assert_eq!(opened.u, "https://relay/token");
    }

    #[test]
    fn a_publish_ticket_writes_only_its_own_path_inside_the_room() {
        let key = b"0123456789abcdef0123456789abcdef";
        let open = |payload: &str| verify(&hmac::Key::new(hmac::HMAC_SHA256, key), &sign(key, payload)).expect("valid ticket");
        let mine = open(r#"{"b":"juntos/ROOM/secret","u":"https://relay/sub","e":99999999999,"p":"https://relay/pub","w":"juntos/ROOM/secret/m2.hang"}"#);
        let (relay, path) = mine.write().expect("a publish grant");
        assert_eq!(relay.as_str(), "https://relay/pub");
        assert_eq!(path, "juntos/ROOM/secret/m2.hang");
        let elsewhere = open(r#"{"b":"juntos/ROOM/secret","u":"https://relay/sub","e":99999999999,"p":"https://relay/pub","w":"juntos/OTHER/secret/m2.hang"}"#);
        assert!(elsewhere.write().is_none());
        let watching = open(r#"{"b":"juntos/ROOM/secret","u":"https://relay/sub","e":99999999999}"#);
        assert!(watching.write().is_none());
    }

    #[test]
    fn behind_the_proxy_the_client_is_who_the_edge_vouches_for() {
        let head = b"GET /?t=a HTTP/1.1\r\nHost: b\r\nX-Real-IP: 173.245.48.9\r\nCF-Connecting-IP: 203.0.113.5\r\n\r\n";
        let proxy: IpAddr = "172.18.0.1".parse().unwrap();
        assert_eq!(client(proxy, head), "203.0.113.5".parse::<IpAddr>().unwrap());
        let forged = b"GET / HTTP/1.1\r\nX-Real-IP: 198.51.100.4\r\nCF-Connecting-IP: 203.0.113.5\r\n\r\n";
        assert_eq!(client(proxy, forged), "198.51.100.4".parse::<IpAddr>().unwrap());
        let direct: IpAddr = "198.51.100.8".parse().unwrap();
        assert_eq!(client(direct, head), direct);
        assert_eq!(client(proxy, b"GET / HTTP/1.1\r\n\r\n"), proxy);
    }

    #[test]
    fn the_door_tags_the_request_with_its_source() {
        let head = b"GET /?t=abc&peer=9.9.9.9 HTTP/1.1\r\nHost: b\r\n\r\n";
        let tagged = tag_peer(head, "10.0.0.1".parse().unwrap()).unwrap();
        assert!(tagged.starts_with(b"GET /?t=abc&peer=9.9.9.9&peer=10.0.0.1 HTTP/1.1\r\nHost: b"));
        let bare = tag_peer(b"GET / HTTP/1.1\r\n\r\n", source("2001:db8::7".parse().unwrap())).unwrap();
        assert!(bare.starts_with(b"GET /?peer=2001:db8:: HTTP/1.1"));
    }

    #[test]
    fn seats_cap_every_key_they_take() {
        let seats = Seats::default();
        let first = seats.take(&[("ip".into(), 2), ("m1".into(), 1)]).unwrap();
        assert!(seats.take(&[("ip".into(), 2), ("m1".into(), 1)]).is_none());
        let _other = seats.take(&[("ip".into(), 2), ("m2".into(), 1)]).unwrap();
        assert!(seats.take(&[("ip".into(), 2), ("m3".into(), 1)]).is_none());
        drop(first);
        assert!(seats.take(&[("ip".into(), 2), ("m1".into(), 1)]).is_some());
    }

    #[test]
    fn a_ticket_from_another_key_or_past_its_time_opens_nothing() {
        let key = hmac::Key::new(hmac::HMAC_SHA256, b"0123456789abcdef0123456789abcdef");
        let forged = sign(b"another key, just as long as it.", r#"{"b":"juntos/ROOM/secret","u":"https://relay/t","e":99999999999}"#);
        assert!(verify(&key, &forged).is_none());
        let stale = sign(b"0123456789abcdef0123456789abcdef", r#"{"b":"juntos/ROOM/secret","u":"https://relay/t","e":1}"#);
        assert!(verify(&key, &stale).is_none());
        assert!(verify(&key, "no-dot").is_none());
    }
}
