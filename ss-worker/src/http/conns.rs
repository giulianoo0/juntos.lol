use std::collections::HashMap;
use std::future::{ready, Ready};
use std::io;
use std::net::IpAddr;
use std::pin::Pin;
use std::sync::Arc;
use std::task::{Context, Poll};
use std::time::Duration;

use axum_server::accept::Accept;
use hyper_util::rt::{TokioExecutor, TokioTimer};
use hyper_util::server::conn::auto::Builder;
use parking_lot::Mutex;
use tokio::io::{AsyncRead, AsyncWrite, ReadBuf};
use tokio::net::TcpStream;

const HEADER_READ: Duration = Duration::from_secs(10);
const PING_EVERY: Duration = Duration::from_secs(20);
const PING_TIMEOUT: Duration = Duration::from_secs(20);

/// Closes a connection that dawdles over its headers or stops answering
/// pings; hyper does neither without a timer.
pub fn harden(builder: &mut Builder<TokioExecutor>) {
    builder.http1().timer(TokioTimer::new()).header_read_timeout(HEADER_READ);
    builder
        .http2()
        .timer(TokioTimer::new())
        .keep_alive_interval(PING_EVERY)
        .keep_alive_timeout(PING_TIMEOUT);
}

/// Caps open connections in total and per address (per /64 on IPv6) at
/// accept, before TLS spends anything on them.
#[derive(Clone)]
pub struct Limit {
    open: Arc<Mutex<Open>>,
    per_ip: Option<usize>,
    total: usize,
}

#[derive(Default)]
struct Open {
    total: usize,
    by_ip: HashMap<IpAddr, usize>,
}

impl Limit {
    pub fn new(per_ip: Option<usize>, total: usize) -> Self {
        Self { open: Arc::default(), per_ip, total }
    }

    fn admit(&self, ip: IpAddr) -> Option<Guard> {
        let key = source(ip);
        let mut open = self.open.lock();
        let held = open.by_ip.get(&key).copied().unwrap_or(0);
        if open.total >= self.total || self.per_ip.is_some_and(|cap| held >= cap) {
            return None;
        }
        open.total += 1;
        *open.by_ip.entry(key).or_default() += 1;
        Some(Guard { open: self.open.clone(), key })
    }
}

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

struct Guard {
    open: Arc<Mutex<Open>>,
    key: IpAddr,
}

impl Drop for Guard {
    fn drop(&mut self) {
        let mut open = self.open.lock();
        open.total -= 1;
        if let Some(held) = open.by_ip.get_mut(&self.key) {
            *held -= 1;
            if *held == 0 {
                open.by_ip.remove(&self.key);
            }
        }
    }
}

pub struct Limited<S> {
    inner: S,
    _guard: Guard,
}

impl<S> Accept<TcpStream, S> for Limit {
    type Stream = Limited<TcpStream>;
    type Service = S;
    type Future = Ready<io::Result<(Self::Stream, S)>>;

    fn accept(&self, stream: TcpStream, service: S) -> Self::Future {
        let admitted = stream.peer_addr().ok().and_then(|peer| self.admit(peer.ip()));
        ready(match admitted {
            Some(guard) => Ok((Limited { inner: stream, _guard: guard }, service)),
            None => Err(io::Error::new(io::ErrorKind::ConnectionRefused, "too many connections")),
        })
    }
}

impl<S: AsyncRead + Unpin> AsyncRead for Limited<S> {
    fn poll_read(mut self: Pin<&mut Self>, cx: &mut Context<'_>, buf: &mut ReadBuf<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.inner).poll_read(cx, buf)
    }
}

impl<S: AsyncWrite + Unpin> AsyncWrite for Limited<S> {
    fn poll_write(mut self: Pin<&mut Self>, cx: &mut Context<'_>, buf: &[u8]) -> Poll<io::Result<usize>> {
        Pin::new(&mut self.inner).poll_write(cx, buf)
    }

    fn poll_write_vectored(
        mut self: Pin<&mut Self>,
        cx: &mut Context<'_>,
        bufs: &[io::IoSlice<'_>],
    ) -> Poll<io::Result<usize>> {
        Pin::new(&mut self.inner).poll_write_vectored(cx, bufs)
    }

    fn is_write_vectored(&self) -> bool {
        self.inner.is_write_vectored()
    }

    fn poll_flush(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.inner).poll_flush(cx)
    }

    fn poll_shutdown(mut self: Pin<&mut Self>, cx: &mut Context<'_>) -> Poll<io::Result<()>> {
        Pin::new(&mut self.inner).poll_shutdown(cx)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn caps_each_source_and_the_total() {
        let limit = Limit::new(Some(2), 3);
        let a: IpAddr = "10.0.0.1".parse().unwrap();
        let b: IpAddr = "2001:db8::1".parse().unwrap();
        let b_same_64: IpAddr = "2001:db8::ffff".parse().unwrap();
        let first = limit.admit(a).unwrap();
        let _second = limit.admit(a).unwrap();
        assert!(limit.admit(a).is_none(), "third from one address");
        let _v6 = limit.admit(b).unwrap();
        assert!(limit.admit(b_same_64).is_none(), "total reached");
        drop(first);
        let _again = limit.admit(b_same_64).expect("a closed connection frees its place");
        drop(_second);
        assert!(limit.admit(b).is_none(), "one /64 counts as one source");
    }
}
