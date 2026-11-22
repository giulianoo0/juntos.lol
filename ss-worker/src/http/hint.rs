use std::collections::HashMap;
use std::sync::{Arc, LazyLock};
use std::time::Instant;

use axum::extract::{Path, State};
use axum::http::StatusCode;
use axum::response::Response;
use parking_lot::Mutex;
use serde::Deserialize;

use super::{fail, ok_json, AppState};

#[derive(Deserialize)]
pub struct Hint {
    #[serde(rename = "readOffset")]
    pub read_offset: u64,
    #[serde(default)]
    pub gen: u64,
    #[serde(default)]
    pub seek: bool,
}

const HINTS_PER_SEC: f64 = 2.0;
const HINT_BURST: f64 = 4.0;

static PACE: LazyLock<Mutex<HashMap<String, (f64, Instant)>>> = LazyLock::new(Default::default);

/// A token bucket per ticket: a reader hints when it moves, not in a loop.
fn paced(jti: &str, now: Instant) -> bool {
    let mut pace = PACE.lock();
    if pace.len() > 4096 {
        pace.retain(|_, (_, last)| now.duration_since(*last).as_secs_f64() * HINTS_PER_SEC < HINT_BURST);
    }
    let (tokens, last) = pace.entry(jti.to_owned()).or_insert((HINT_BURST, now));
    *tokens = (*tokens + now.duration_since(*last).as_secs_f64() * HINTS_PER_SEC).min(HINT_BURST);
    *last = now;
    if *tokens < 1.0 {
        return false;
    }
    *tokens -= 1.0;
    true
}

/// POST /v1/hint/{ticket}: the remux's read offset moved. Carries the
/// reader's offset, not the playhead: the remux runs ahead of playback. The
/// body is text so the browser sends it without a preflight.
pub async fn post(State(state): State<Arc<AppState>>, Path(ticket): Path<String>, body: String) -> Response {
    let ticket = match state.verify(&ticket) {
        Ok(t) => t,
        Err(e) => return fail(StatusCode::UNAUTHORIZED, "*", &e.to_string()),
    };
    if !paced(&ticket.jti, Instant::now()) {
        return fail(StatusCode::TOO_MANY_REQUESTS, &ticket.audience, "hint rate");
    }
    let hint: Hint = match serde_json::from_str(&body) {
        Ok(h) => h,
        Err(_) => return fail(StatusCode::BAD_REQUEST, &ticket.audience, "hint body"),
    };
    match state.engine.hint(&ticket.infohash, &ticket.room_id, ticket.file_index, hint.read_offset, hint.gen, hint.seek).await {
        Ok(()) => ok_json(&ticket.audience, serde_json::json!({ "ok": true })),
        Err(e) => fail(StatusCode::NOT_FOUND, &ticket.audience, &format!("{e:#}")),
    }
}

#[cfg(test)]
mod tests {
    use std::time::Duration;

    use super::*;

    #[test]
    fn hints_are_paced_per_ticket() {
        let now = Instant::now();
        for _ in 0..4 {
            assert!(paced("pace-a", now));
        }
        assert!(!paced("pace-a", now), "past the burst");
        assert!(paced("pace-b", now), "another ticket has its own bucket");
        assert!(paced("pace-a", now + Duration::from_millis(500)), "a token back every half second");
    }
}
