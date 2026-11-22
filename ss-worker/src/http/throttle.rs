use parking_lot::Mutex;
use std::collections::HashMap;
use std::time::{Duration, Instant};

/// A token bucket over the data plane's egress, plus one per ticket so a
/// single ticket gets at most a fair share of it. The pump asks before every
/// chunk it sends; past the ceiling it waits. Burst is a quarter second of
/// the rate, so short reads stay snappy and sustained ones average out.
pub struct Throttle {
    cap_bps: f64,
    global: Mutex<Bucket>,
    tickets: Mutex<HashMap<String, Bucket>>,
}

struct Bucket {
    tokens: f64,
    last: Instant,
}

impl Bucket {
    fn new(rate: f64) -> Self {
        Self { tokens: rate / 4.0, last: Instant::now() }
    }

    fn take(&mut self, need: f64, rate: f64) -> Option<Duration> {
        let now = Instant::now();
        self.tokens = (self.tokens + now.duration_since(self.last).as_secs_f64() * rate).min(rate / 4.0);
        self.last = now;
        if self.tokens >= need {
            self.tokens -= need;
            None
        } else {
            Some(Duration::from_secs_f64(((need - self.tokens) / rate).min(0.5)))
        }
    }
}

const IDLE: Duration = Duration::from_secs(5);
const MIN_SHARE: f64 = 1.0 / 8.0;

impl Throttle {
    pub fn new(cap_bps: u64) -> Self {
        let cap_bps = cap_bps as f64;
        Self { cap_bps, global: Mutex::new(Bucket::new(cap_bps)), tickets: Mutex::new(HashMap::new()) }
    }

    pub fn cap_bps(&self) -> u64 {
        self.cap_bps as u64
    }

    /// A ticket's rate: the cap split among the tickets sending lately, never
    /// below an eighth of it.
    fn share(&self, active: usize) -> f64 {
        self.cap_bps * (1.0 / active.max(1) as f64).max(MIN_SHARE)
    }

    pub async fn acquire(&self, ticket: &str, bytes: usize) {
        if self.cap_bps <= 0.0 {
            return;
        }
        let need = bytes as f64;
        loop {
            let wait = {
                let mut tickets = self.tickets.lock();
                let now = Instant::now();
                tickets.retain(|_, b| now.duration_since(b.last) < IDLE);
                let rate = self.share(tickets.len() + usize::from(!tickets.contains_key(ticket)));
                let bucket = tickets.entry(ticket.to_string()).or_insert_with(|| Bucket::new(rate));
                bucket.take(need.min(rate / 4.0), rate)
            };
            match wait {
                None => break,
                Some(d) => tokio::time::sleep(d).await,
            }
        }
        loop {
            let wait = self.global.lock().take(need.min(self.cap_bps / 4.0), self.cap_bps);
            match wait {
                None => return,
                Some(d) => tokio::time::sleep(d).await,
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[tokio::test(start_paused = true)]
    async fn caps_sustained_throughput() {
        let throttle = Throttle::new(1_000_000);
        let started = tokio::time::Instant::now();
        for _ in 0..8 {
            throttle.acquire("t1", 250_000).await;
        }
        assert!(started.elapsed() >= Duration::from_millis(1_600), "took {:?}", started.elapsed());
    }

    #[tokio::test]
    async fn uncapped_never_waits() {
        let throttle = Throttle::new(0);
        throttle.acquire("t1", usize::MAX / 2).await;
    }

    #[tokio::test(start_paused = true)]
    async fn tickets_split_the_cap() {
        let throttle = std::sync::Arc::new(Throttle::new(1_000_000));
        throttle.acquire("t2", 1).await;
        let started = tokio::time::Instant::now();
        for _ in 0..8 {
            throttle.acquire("t1", 125_000).await;
        }
        assert!(started.elapsed() >= Duration::from_millis(1_600), "half the cap took {:?}", started.elapsed());
    }
}
