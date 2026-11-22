use std::sync::Arc;
use std::time::Duration;

use axum::body::Body;
use axum::extract::{Path, State};
use axum::http::{HeaderMap, Method, StatusCode, Uri};
use axum::response::{IntoResponse, Response};

/// The fleet's front door. A worker on a private network never shows the
/// browser its address: the site points readers here instead, and this
/// worker forwards the exchange to the app, which routes it to the sibling.
pub struct Relay {
    pub upstream: String,
    client: reqwest::Client,
}

impl Relay {
    pub fn new(upstream: String) -> Self {
        Self {
            upstream: upstream.trim_end_matches('/').to_string(),
            client: reqwest::Client::builder()
                .connect_timeout(Duration::from_secs(5))
                .read_timeout(Duration::from_secs(30))
                .redirect(reqwest::redirect::Policy::none())
                .build()
                .expect("relay client"),
        }
    }
}

fn token(s: &str, extra: &[u8]) -> bool {
    !s.is_empty() && s.bytes().all(|b| b.is_ascii_alphanumeric() || b == b'_' || b == b'-' || extra.contains(&b))
}

/// The data-plane route a relayed path names, or None for anything else.
/// Shape: `{worker}/v1/{f|hint|file|probe}/{ticket}[/{index}]`.
fn data_plane_route(path: &str) -> Option<&str> {
    let parts: Vec<&str> = path.split('/').collect();
    let (worker, route, ticket, rest) = match parts.as_slice() {
        [w, "v1", r, t] => (*w, *r, *t, None),
        [w, "v1", r, t, i] => (*w, *r, *t, Some(*i)),
        _ => return None,
    };
    if !token(worker, b"") || !token(ticket, b".~") || ticket.bytes().all(|b| b == b'.') {
        return None;
    }
    match (route, rest) {
        ("f" | "hint" | "probe", None) => Some(route),
        ("file", Some(i)) if !i.is_empty() && i.bytes().all(|b| b.is_ascii_digit()) => Some(route),
        _ => None,
    }
}

/// The upstream URL for a relayed path, only when it is a data-plane route
/// the method may use and still resolves under the upstream's /relay/.
fn relay_url(upstream: &str, method: &Method, path: &str, query: Option<&str>) -> Option<String> {
    if path.contains('%') {
        return None;
    }
    let route = data_plane_route(path)?;
    let allowed = matches!(*method, Method::GET | Method::HEAD | Method::OPTIONS) || (*method == Method::POST && route == "hint");
    if !allowed {
        return None;
    }
    let query = query.map(|q| format!("?{q}")).unwrap_or_default();
    let url = format!("{upstream}/relay/{path}{query}");
    let parsed = url::Url::parse(&url).ok()?;
    let expected = format!("{}/relay/", url::Url::parse(upstream).ok()?.path().trim_end_matches('/'));
    parsed.path().starts_with(&expected).then_some(url)
}

const FORWARDED_RESPONSE_HEADERS: &[&str] = &[
    "content-type",
    "content-length",
    "content-range",
    "accept-ranges",
    "cache-control",
    "etag",
    "last-modified",
    "vary",
];

fn forwarded_response_header(name: &str) -> bool {
    FORWARDED_RESPONSE_HEADERS.contains(&name) || name.starts_with("access-control-")
}

const FORWARDED_REQUEST_HEADERS: &[&str] = &["range", "content-type", "origin", "accept"];

pub async fn any(
    State(state): State<Arc<super::AppState>>,
    Path(path): Path<String>,
    method: Method,
    uri: Uri,
    headers: HeaderMap,
    body: axum::body::Bytes,
) -> Response {
    let Some(relay) = &state.relay else {
        return (StatusCode::NOT_FOUND, "no relay here").into_response();
    };
    let Some(url) = relay_url(&relay.upstream, &method, &path, uri.query()) else {
        return (StatusCode::BAD_REQUEST, "bad relay path").into_response();
    };
    let mut request = relay.client.request(method, &url);
    for name in FORWARDED_REQUEST_HEADERS {
        if let Some(value) = headers.get(*name) {
            request = request.header(*name, value);
        }
    }
    if !body.is_empty() {
        request = request.body(body);
    }
    let upstream = match request.send().await {
        Ok(r) => r,
        Err(e) => {
            tracing::debug!(error = %e, "relay upstream unreachable");
            return (StatusCode::BAD_GATEWAY, "relay upstream unreachable").into_response();
        }
    };
    let status = StatusCode::from_u16(upstream.status().as_u16()).unwrap_or(StatusCode::BAD_GATEWAY);
    let mut response = Response::builder().status(status);
    if let Some(headers_mut) = response.headers_mut() {
        for (name, value) in upstream.headers() {
            if forwarded_response_header(name.as_str()) {
                headers_mut.append(name.clone(), value.clone());
            }
        }
    }
    response
        .body(Body::from_stream(upstream.bytes_stream()))
        .unwrap_or_else(|_| (StatusCode::BAD_GATEWAY, "relay body").into_response())
}

#[cfg(test)]
mod tests {
    use super::relay_url;
    use axum::http::Method;

    fn get(path: &str) -> Option<String> {
        relay_url("http://app", &Method::GET, path, None)
    }

    #[test]
    fn a_relayed_path_stays_under_the_upstream_relay() {
        assert_eq!(
            relay_url("http://app", &Method::GET, "w_1/v1/f/eyJ.a-b_c", Some("prio=head")).as_deref(),
            Some("http://app/relay/w_1/v1/f/eyJ.a-b_c?prio=head")
        );
        assert_eq!(get("w_1/v1/file/eyJ.sig/3").as_deref(), Some("http://app/relay/w_1/v1/file/eyJ.sig/3"));
        assert!(get("w_1/v1/probe/t.s").is_some());
        assert_eq!(get("../api/rooms"), None);
        assert_eq!(get("w1/../../api"), None);
        assert_eq!(get("w1/./v1"), None);
        assert_eq!(get("w1\\..\\api"), None);
        assert_eq!(get("x/%2e%2e/%2e%2e/api/rooms"), None);
        assert_eq!(get("w_1/v1/f/%2e%2e"), None);
        assert_eq!(get("w_1/v1/f/%252e%252e"), None);
        assert_eq!(get("w_1/v1/f/.."), None);
        assert_eq!(get("w_1/v1/f/."), None);
        assert_eq!(get("w_1/v1/file/t.s/../../api"), None);
    }

    #[test]
    fn only_data_plane_routes_and_methods_pass() {
        assert_eq!(get("w_1/api/rooms"), None);
        assert_eq!(get("w_1/v1/f/t.s/extra"), None);
        assert_eq!(get("w_1/v1/file/t.s"), None);
        assert_eq!(get("w_1/v1/file/t.s/x"), None);
        assert_eq!(get("w_1/v1/hint/t.s/1"), None);
        assert_eq!(get("w_1/v2/f/t.s"), None);
        assert_eq!(get("w_1/v1/f/t s"), None);
        assert!(relay_url("http://app", &Method::POST, "w_1/v1/hint/t.s", None).is_some());
        assert_eq!(relay_url("http://app", &Method::POST, "w_1/v1/f/t.s", None), None);
        assert_eq!(relay_url("http://app", &Method::DELETE, "w_1/v1/f/t.s", None), None);
        assert!(relay_url("http://app", &Method::OPTIONS, "w_1/v1/file/t.s/0", None).is_some());
    }
}
