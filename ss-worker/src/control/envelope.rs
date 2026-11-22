use std::collections::HashMap;
use std::path::PathBuf;
use parking_lot::Mutex;

use anyhow::{bail, Context};
use base64::engine::general_purpose::URL_SAFE_NO_PAD as B64;
use base64::Engine;
use ed25519_dalek::{Signature, VerifyingKey};
use serde::{Deserialize, Serialize};

use crate::ticket::now_secs;

#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Job {
    pub kind: String,
    pub job_id: String,
    pub worker_id: String,
    pub nonce: String,
    pub exp: u64,
    #[serde(default)]
    pub infohash: Option<String>,
    #[serde(default)]
    pub file_index: Option<usize>,
    #[serde(default)]
    pub room_id: Option<String>,
    #[serde(default)]
    pub lease_id: Option<String>,
    #[serde(default)]
    pub trackers: Vec<String>,
    #[serde(default)]
    pub jti: Option<String>,
    #[serde(default)]
    pub limits: Option<Limits>,
    #[serde(default)]
    pub remux: Option<serde_json::Value>,
    #[serde(default)]
    pub youtube: Option<YoutubeJob>,
    #[serde(default)]
    pub live: Option<LiveJob>,
}

#[derive(Clone, Debug, Serialize, Deserialize)]
pub struct YoutubeJob {
    pub url: String,
}
/// Where a live goes: the relay URL carrying the publish token and the
/// broadcast name under it.
#[derive(Clone, Debug, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct LiveJob {
    pub relay: String,
    pub broadcast: String,
}

#[derive(Clone, Debug, Serialize, Deserialize, Default)]
#[serde(rename_all = "camelCase")]
pub struct Limits {
    pub upload_bps: Option<u32>,
    pub download_bps: Option<u32>,
}

#[derive(Deserialize)]
pub struct Envelope {
    pub payload: String,
    pub sig: String,
}

pub struct NonceStore {
    path: PathBuf,
    seen: Mutex<HashMap<String, u64>>,
}

const NONCE_TTL_CAP: u64 = 6 * 3600;

impl NonceStore {
    pub fn open(path: PathBuf) -> Self {
        let seen = match std::fs::read_to_string(&path) {
            Ok(raw) => match serde_json::from_str::<HashMap<String, u64>>(&raw) {
                Ok(seen) => seen,
                Err(e) => {
                    tracing::error!(error = %e, path = %path.display(), "nonce store unreadable; starting empty");
                    let _ = std::fs::rename(&path, path.with_extension("corrupt"));
                    HashMap::new()
                }
            },
            Err(_) => HashMap::new(),
        };
        Self { path, seen: Mutex::new(seen) }
    }

    /// Records a nonce; false when it was already seen.
    pub fn insert(&self, nonce: &str, exp: u64) -> bool {
        let mut seen = self.seen.lock();
        let now = now_secs();
        seen.retain(|_, e| *e > now);
        if seen.contains_key(nonce) {
            return false;
        }
        seen.insert(nonce.to_string(), exp.min(now + NONCE_TTL_CAP));
        if let Ok(raw) = serde_json::to_string(&*seen) {
            if let Err(e) = write_atomic(&self.path, raw.as_bytes()) {
                tracing::warn!(error = %e, "nonce store not persisted");
            }
        }
        true
    }
}

/// Writes owner-only: the identity holds the worker's private key.
pub fn write_atomic(path: &std::path::Path, data: &[u8]) -> std::io::Result<()> {
    use std::io::Write;
    let tmp = path.with_extension("tmp");
    let mut options = std::fs::OpenOptions::new();
    options.write(true).create(true).truncate(true);
    #[cfg(unix)]
    std::os::unix::fs::OpenOptionsExt::mode(&mut options, 0o600);
    let mut file = options.open(&tmp)?;
    #[cfg(unix)]
    std::fs::set_permissions(&tmp, std::os::unix::fs::PermissionsExt::from_mode(0o600))?;
    file.write_all(data)?;
    file.sync_all()?;
    std::fs::rename(&tmp, path)
}

pub const JOB_DOMAIN: &[u8] = b"juntos-job-v1\n";

/// `domain` is the server's word in the welcome that it signs jobs under
/// [`JOB_DOMAIN`]; then a bare signature is refused.
pub fn verify(envelope: &Envelope, key: &VerifyingKey, worker_id: &str, nonces: &NonceStore, domain: bool) -> anyhow::Result<Job> {
    let payload = B64.decode(&envelope.payload).context("envelope payload")?;
    let sig = B64.decode(&envelope.sig).context("envelope signature")?;
    let signature = Signature::from_slice(&sig).context("signature length")?;
    if domain {
        key.verify_strict(&[JOB_DOMAIN, &payload].concat(), &signature).context("envelope signature")?;
    } else {
        key.verify_strict(&payload, &signature).context("envelope signature")?;
    }
    let job: Job = serde_json::from_slice(&payload).context("job payload")?;
    if job.worker_id != worker_id {
        bail!("job is for another worker");
    }
    if job.exp <= now_secs() {
        bail!("job expired");
    }
    if let Some(ih) = &job.infohash {
        if ih.len() != 40 || !ih.bytes().all(|b| b.is_ascii_hexdigit()) {
            bail!("job carries something other than an infohash");
        }
    }
    if !nonces.insert(&job.nonce, job.exp) {
        bail!("job replayed");
    }
    Ok(job)
}

#[cfg(test)]
mod tests {
    use super::*;
    use ed25519_dalek::{Signer, SigningKey};

    fn envelope(job: &Job, key: &SigningKey) -> Envelope {
        let payload = serde_json::to_vec(job).unwrap();
        Envelope { payload: B64.encode(&payload), sig: B64.encode(key.sign(&payload).to_bytes()) }
    }

    fn domain_envelope(job: &Job, key: &SigningKey, domain: &[u8]) -> Envelope {
        let payload = serde_json::to_vec(job).unwrap();
        Envelope { payload: B64.encode(&payload), sig: B64.encode(key.sign(&[domain, &payload].concat()).to_bytes()) }
    }

    fn job(worker: &str, nonce: &str) -> Job {
        Job {
            kind: "lease".into(),
            job_id: "j1".into(),
            worker_id: worker.into(),
            nonce: nonce.into(),
            exp: now_secs() + 60,
            infohash: Some("b".repeat(40)),
            file_index: None,
            room_id: Some("r".into()),
            lease_id: None,
            trackers: vec![],
            jti: None,
            limits: None,
            remux: None,
            youtube: None,
            live: None,
        }
    }

    #[test]
    fn verifies_binds_and_refuses_replay() {
        let dir = std::env::temp_dir().join(format!("ssw-nonce-{}", std::process::id()));
        let _ = std::fs::remove_file(&dir);
        let nonces = NonceStore::open(dir.clone());
        let key = SigningKey::generate(&mut rand::thread_rng());
        let vk = key.verifying_key();
        let e = envelope(&job("w1", "n1"), &key);
        assert!(verify(&e, &vk, "w1", &nonces, false).is_ok());
        assert!(verify(&e, &vk, "w1", &nonces, false).is_err(), "replay");
        assert!(verify(&envelope(&job("w2", "n2"), &key), &vk, "w1", &nonces, false).is_err(), "other worker");
        let mut url = job("w1", "n3");
        url.infohash = Some("http://evil".into());
        assert!(verify(&envelope(&url, &key), &vk, "w1", &nonces, false).is_err(), "url instead of hash");
        let reopened = NonceStore::open(dir.clone());
        assert!(verify(&envelope(&job("w1", "n1"), &key), &vk, "w1", &reopened, false).is_err(), "replay after restart");
        let _ = std::fs::remove_file(&dir);
    }

    #[test]
    fn under_the_domain_only_a_job_signature_passes() {
        let dir = std::env::temp_dir().join(format!("ssw-nonce-domain-{}", std::process::id()));
        let _ = std::fs::remove_file(&dir);
        let nonces = NonceStore::open(dir.clone());
        let key = SigningKey::generate(&mut rand::thread_rng());
        let vk = key.verifying_key();
        assert!(verify(&envelope(&job("w1", "d1"), &key), &vk, "w1", &nonces, true).is_err(), "bare");
        assert!(verify(&domain_envelope(&job("w1", "d2"), &key, crate::ticket::TICKET_DOMAIN), &vk, "w1", &nonces, true).is_err(), "ticket domain");
        assert!(verify(&domain_envelope(&job("w1", "d3"), &key, JOB_DOMAIN), &vk, "w1", &nonces, true).is_ok());
        let _ = std::fs::remove_file(&dir);
    }

    #[cfg(unix)]
    #[test]
    fn writes_owner_only() {
        use std::os::unix::fs::PermissionsExt;
        let path = std::env::temp_dir().join(format!("ssw-perm-{}.json", std::process::id()));
        write_atomic(&path, b"{}").unwrap();
        assert_eq!(std::fs::metadata(&path).unwrap().permissions().mode() & 0o777, 0o600);
        let _ = std::fs::remove_file(&path);
    }
}
