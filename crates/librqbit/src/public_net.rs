//! For a session on a server: trackers and peers named by strangers must not
//! turn it into a way into the machine's own network.

use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};

use url::{Host, Url};

pub fn is_public_ip(ip: IpAddr) -> bool {
    match ip {
        IpAddr::V4(v4) => is_public_v4(v4),
        IpAddr::V6(v6) => is_public_v6(v6),
    }
}

fn is_public_v4(ip: Ipv4Addr) -> bool {
    let o = ip.octets();
    !(ip.is_private()
        || ip.is_loopback()
        || ip.is_link_local()
        || ip.is_broadcast()
        || ip.is_documentation()
        || ip.is_unspecified()
        || ip.is_multicast()
        || o[0] == 0
        || o[0] >= 240
        || (o[0] == 100 && (o[1] & 0xc0) == 64)
        || (o[0] == 192 && o[1] == 0 && o[2] == 0)
        || (o[0] == 198 && (o[1] & 0xfe) == 18))
}

fn is_public_v6(ip: Ipv6Addr) -> bool {
    if let Some(v4) = ip.to_ipv4_mapped() {
        return is_public_v4(v4);
    }
    let s = ip.segments();
    let embedded = |hi: u16, lo: u16| Ipv4Addr::new((hi >> 8) as u8, hi as u8, (lo >> 8) as u8, lo as u8);
    if s[0] == 0x64 && s[1] == 0xff9b && s[2..6] == [0, 0, 0, 0] {
        return is_public_v4(embedded(s[6], s[7]));
    }
    if s[0] == 0x2002 {
        return is_public_v4(embedded(s[1], s[2]));
    }
    !(ip.is_loopback()
        || ip.is_unspecified()
        || ip.is_multicast()
        || (s[0] & 0xfe00) == 0xfc00
        || (s[0] & 0xffc0) == 0xfe80
        || (s[0] & 0xffc0) == 0xfec0
        || (s[0] == 0x2001 && s[1] == 0x0db8)
        || s[..6] == [0, 0, 0, 0, 0, 0])
}

/// A tracker URL worth contacting: a public IP literal, or a dotted name that
/// is not one of the local suffixes. Names are checked again when they resolve.
pub(crate) fn tracker_allowed(url: &Url) -> bool {
    if !matches!(url.scheme(), "http" | "https" | "udp") {
        return false;
    }
    match url.host() {
        Some(Host::Ipv4(ip)) => is_public_v4(ip),
        Some(Host::Ipv6(ip)) => is_public_v6(ip),
        Some(Host::Domain(name)) => {
            let name = name.trim_end_matches('.').to_ascii_lowercase();
            name.contains('.')
                && !name.bytes().all(|b| b.is_ascii_digit() || b == b'.')
                && ![".localhost", ".local", ".internal", ".lan", ".home", ".arpa"]
                    .iter()
                    .any(|suffix| name.ends_with(suffix))
        }
        None => false,
    }
}

/// A UDP tracker pinned to the public address its name resolves to, so a
/// later lookup cannot swap in a private one.
pub(crate) async fn pin_udp_tracker(mut url: Url) -> Option<Url> {
    let Some(Host::Domain(name)) = url.host() else {
        return Some(url);
    };
    let port = url.port()?;
    let ip = tokio::net::lookup_host((name.to_owned(), port))
        .await
        .ok()?
        .map(|a| a.ip())
        .find(|ip| is_public_ip(*ip))?;
    url.set_ip_host(ip).ok()?;
    Some(url)
}

/// Resolves names for the tracker client and drops every non-public address.
pub(crate) struct PublicResolver;

impl reqwest::dns::Resolve for PublicResolver {
    fn resolve(&self, name: reqwest::dns::Name) -> reqwest::dns::Resolving {
        let host = name.as_str().to_owned();
        Box::pin(async move {
            let addrs: Vec<SocketAddr> = tokio::net::lookup_host((host.as_str(), 0))
                .await?
                .filter(|a| is_public_ip(a.ip()))
                .collect();
            if addrs.is_empty() {
                return Err(format!("{host} has no public address").into());
            }
            Ok(Box::new(addrs.into_iter()) as reqwest::dns::Addrs)
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn private_and_special_addresses_are_not_public() {
        for ip in [
            "127.0.0.1", "10.1.2.3", "172.18.0.2", "192.168.1.1", "169.254.169.254", "100.64.0.1",
            "0.0.0.0", "255.255.255.255", "224.0.0.1", "198.18.0.1", "::1", "::", "fc00::1",
            "fd12::1", "fe80::1", "::ffff:127.0.0.1", "64:ff9b::a9fe:a9fe", "2002:7f00:1::1",
        ] {
            assert!(!is_public_ip(ip.parse().unwrap()), "{ip}");
        }
        for ip in ["8.8.8.8", "93.184.216.34", "2606:4700::1111", "::ffff:1.1.1.1"] {
            assert!(is_public_ip(ip.parse().unwrap()), "{ip}");
        }
    }

    #[test]
    fn only_public_looking_trackers_pass() {
        let ok = |u: &str| tracker_allowed(&Url::parse(u).unwrap());
        assert!(ok("udp://tracker.opentrackr.org:1337/announce"));
        assert!(ok("https://tracker.example.com/announce"));
        assert!(ok("http://1.1.1.1:80/announce"));
        for bad in [
            "http://app:8080/api", "udp://redis:6379", "http://127.0.0.1/", "http://127.1/",
            "http://2130706433/", "http://0x7f.1/", "http://[::1]/", "http://169.254.169.254/",
            "http://foo.localhost/", "http://printer.local/", "ftp://tracker.example.com/",
            "http://10.0.0.1/",
        ] {
            assert!(!ok(bad), "{bad}");
        }
    }
}
