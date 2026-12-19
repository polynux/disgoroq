//! OmniVoice voices: k2-fsa/OmniVoice through omnivoice.cpp's `tts-server`, a clone closer to
//! its speaker than Pocket TTS gives, on the GPU. The server runs as a child process, started
//! when a voice is prepared (the bot does it on `/voice join`) or first spoken, and stopped on
//! release or after `idle` without speech, so the GPU holds nothing between voice sessions.
//!
//! A voice is `<name>.wav` (10 to 20 s of its speaker) and its transcript `<name>.txt` in the
//! OmniVoice voices directory. Registering it with the server also calibrates its loudness,
//! which warms the GPU up.

use crate::loudness::{Limiter, gain_for, speech_level_db};
use crate::pcm::f32_to_s16le;
use anyhow::{Context, Result, bail};
use axum::body::Bytes;
use base64::Engine as _;
use std::collections::HashMap;
use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::sync::Mutex as StdMutex;
use std::time::{Duration, Instant};
use tokio::io::AsyncBufReadExt;
use tokio::sync::{Mutex, mpsc};

/// The server speaks 24 kHz mono, like Pocket TTS.
pub const SAMPLE_RATE: usize = 24_000;

/// How long the server may take to load its models and answer.
const START_TIMEOUT: Duration = Duration::from_secs(180);

/// A first sentence longer than this is cut at its first comma, so that the voice starts sooner.
const FIRST_PIECE_MAX_CHARS: usize = 60;

/// Pieces shorter than this are joined to the next one: OmniVoice says little well.
const MIN_PIECE_CHARS: usize = 12;

pub struct OmniConfig {
    /// omnivoice.cpp's `tts-server` binary.
    pub server: PathBuf,
    /// The base model GGUF (Q8_0 suits a GTX 1060) and the codec GGUF.
    pub model: PathBuf,
    pub codec: PathBuf,
    /// `<name>.wav` + `<name>.txt` voices.
    pub voices_dir: PathBuf,
    /// Loopback port of the server.
    pub port: u16,
    /// MaskGIT steps; the first piece of a reply takes `first_steps`, to start sooner.
    pub steps: u8,
    pub first_steps: u8,
    /// The server stops after this long without a prepare or speech.
    pub idle: Duration,
    /// The loudness every voice is brought to, in LUFS.
    pub target_lufs: f32,
}

struct Running {
    child: tokio::process::Child,
    /// Registered voices and the gain that brings each to the loudness target.
    gains: HashMap<String, f32>,
}

pub struct Omni {
    config: OmniConfig,
    http: reqwest::Client,
    /// The server while it runs. Held for a whole reply: the server speaks one at a time.
    running: Mutex<Option<Running>>,
    last_used: StdMutex<Instant>,
}

impl Omni {
    pub fn new(config: OmniConfig) -> Self {
        Self {
            config,
            http: reqwest::Client::new(),
            running: Mutex::new(None),
            last_used: StdMutex::new(Instant::now()),
        }
    }

    /// The voices of the directory: each `<name>.wav` with a `<name>.txt` beside it.
    pub fn voice_names(&self) -> Vec<String> {
        voice_names(&self.config.voices_dir)
    }

    pub fn has(&self, name: &str) -> bool {
        crate::voices::is_valid_name(name)
            && self.voice_files(name).0.is_file()
            && self.voice_files(name).1.is_file()
    }

    pub async fn is_running(&self) -> bool {
        self.running.lock().await.is_some()
    }

    fn voice_files(&self, name: &str) -> (PathBuf, PathBuf) {
        let dir = &self.config.voices_dir;
        (
            dir.join(format!("{name}.wav")),
            dir.join(format!("{name}.txt")),
        )
    }

    fn touch(&self) {
        *self.last_used.lock().unwrap_or_else(|e| e.into_inner()) = Instant::now();
    }

    fn url(&self, path: &str) -> String {
        format!("http://127.0.0.1:{}{path}", self.config.port)
    }

    /// Starts the server if needed and registers `name` with it, so that its first reply
    /// comes without the model load.
    pub async fn prepare(&self, name: &str) -> Result<()> {
        let mut running = self.running.lock().await;
        self.ready(&mut running, name).await?;
        Ok(())
    }

    /// Stops the server, which frees its GPU memory. Waits for a reply in progress.
    pub async fn release(&self) {
        let mut running = self.running.lock().await;
        if let Some(mut server) = running.take() {
            let _ = server.child.kill().await;
            log::info!("OmniVoice server stopped");
        }
    }

    /// Stops the server once it has been idle for `idle`. Runs until the engine stops.
    pub async fn watch_idle(self: std::sync::Arc<Self>) {
        let mut ticks = tokio::time::interval(Duration::from_secs(15));
        loop {
            ticks.tick().await;
            let idle_for = self
                .last_used
                .lock()
                .unwrap_or_else(|e| e.into_inner())
                .elapsed();
            if idle_for >= self.config.idle && self.is_running().await {
                log::info!("OmniVoice idle for {} s", idle_for.as_secs());
                self.release().await;
            }
        }
    }

    /// The server, started and holding `name`; returns the voice's gain.
    async fn ready(&self, running: &mut Option<Running>, name: &str) -> Result<f32> {
        self.touch();
        if let Some(server) = running.as_mut()
            && server.child.try_wait()?.is_some()
        {
            log::warn!("OmniVoice server had exited; starting it again");
            *running = None;
        }
        if running.is_none() {
            *running = Some(self.start().await?);
        }
        let server = running.as_mut().expect("started above");
        if let Some(gain) = server.gains.get(name) {
            return Ok(*gain);
        }
        let gain = self.register(name).await?;
        server.gains.insert(name.to_string(), gain);
        Ok(gain)
    }

    async fn start(&self) -> Result<Running> {
        let c = &self.config;
        let started = Instant::now();
        let mut child = tokio::process::Command::new(&c.server)
            .arg("--model")
            .arg(&c.model)
            .arg("--codec")
            .arg(&c.codec)
            .args(["--host", "127.0.0.1", "--port", &c.port.to_string()])
            .args(["--lang", "French", "--steps", &c.steps.to_string()])
            // Each step computes the target only; see the fork's OV_REF_CACHE.
            .env("OV_REF_CACHE", "prefix")
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(Stdio::piped())
            .kill_on_drop(true)
            .spawn()
            .with_context(|| format!("cannot start {}", c.server.display()))?;
        if let Some(stderr) = child.stderr.take() {
            tokio::spawn(forward_log(stderr));
        }
        loop {
            if let Some(status) = child.try_wait()? {
                bail!("the OmniVoice server exited while starting: {status}")
            }
            if self
                .http
                .get(self.url("/health"))
                .send()
                .await
                .is_ok_and(|r| r.status().is_success())
            {
                break;
            }
            if started.elapsed() > START_TIMEOUT {
                let _ = child.kill().await;
                bail!(
                    "the OmniVoice server did not answer within {} s",
                    START_TIMEOUT.as_secs()
                )
            }
            tokio::time::sleep(Duration::from_millis(200)).await;
        }
        log::info!(
            "OmniVoice server ready in {:.1} s",
            started.elapsed().as_secs_f32()
        );
        Ok(Running {
            child,
            gains: HashMap::new(),
        })
    }

    /// Registers a voice and measures how loud it speaks.
    async fn register(&self, name: &str) -> Result<f32> {
        let (wav, txt) = self.voice_files(name);
        let ref_text = std::fs::read_to_string(&txt)
            .with_context(|| format!("cannot read {}", txt.display()))?;
        let audio =
            std::fs::read(&wav).with_context(|| format!("cannot read {}", wav.display()))?;
        let body = serde_json::json!({
            "name": name,
            "ref_text": ref_text.trim(),
            "wav_b64": base64::engine::general_purpose::STANDARD.encode(audio),
        });
        let response = self
            .http
            .post(self.url("/v1/audio/voices"))
            .json(&body)
            .send()
            .await?;
        if !response.status().is_success() {
            bail!(
                "registering voice {name}: {}",
                response.text().await.unwrap_or_default()
            )
        }
        let mut response = self
            .speech(name, crate::api::CALIBRATION_TEXT, self.config.steps)
            .await?;
        let (mut decoder, mut samples) = (S16Decoder::default(), Vec::new());
        while let Some(chunk) = response.chunk().await? {
            samples.extend(decoder.push(&chunk));
        }
        let level = speech_level_db(&samples, SAMPLE_RATE).ok_or_else(|| {
            anyhow::anyhow!("voice {name} said nothing on the calibration sentence")
        })?;
        let gain = gain_for(level, self.config.target_lufs);
        log::info!(
            "OmniVoice voice {name}: level {level:.1} dB, gain {:+.1} dB",
            20.0 * gain.log10()
        );
        Ok(gain)
    }

    /// Asks the server to speak one piece; its audio streams in the response body as s16le.
    /// Dropping the response closes the connection, which stops the server's generation.
    async fn speech(&self, name: &str, text: &str, steps: u8) -> Result<reqwest::Response> {
        let body = serde_json::json!({
            "input": text,
            "voice": name,
            "language": "French",
            "response_format": "pcm",
            "steps": steps,
        });
        let response = self
            .http
            .post(self.url("/v1/audio/speech"))
            .json(&body)
            .send()
            .await?;
        if !response.status().is_success() {
            bail!("OmniVoice: {}", response.text().await.unwrap_or_default())
        }
        Ok(response)
    }

    /// Speaks `text` in voice `name`, piece by piece, as s16le chunks on `tx`.
    pub async fn speak(
        &self,
        name: &str,
        text: &str,
        tx: mpsc::Sender<Result<Bytes, std::io::Error>>,
    ) {
        let mut running = self.running.lock().await;
        let result = async {
            let gain = self.ready(&mut running, name).await?;
            let mut limiter = Limiter::new(gain, SAMPLE_RATE);
            for (i, piece) in pieces(text).iter().enumerate() {
                let steps = if i == 0 {
                    self.config.first_steps
                } else {
                    self.config.steps
                };
                let mut response = self.speech(name, piece, steps).await?;
                let mut decoder = S16Decoder::default();
                let mut any = false;
                while let Some(chunk) = response.chunk().await? {
                    let pcm = decoder.push(&chunk);
                    if pcm.is_empty() {
                        continue;
                    }
                    any = true;
                    if tx
                        .send(Ok(Bytes::from(f32_to_s16le(&limiter.process(&pcm)))))
                        .await
                        .is_err()
                    {
                        log::info!("Client left, OmniVoice reply stopped");
                        return Ok(());
                    }
                }
                // The server answers 200 with no audio when synthesis fails mid-stream.
                if !any {
                    bail!("OmniVoice returned no audio for {piece:?}")
                }
                self.touch();
            }
            anyhow::Ok(())
        }
        .await;
        if let Err(e) = result {
            log::error!("OmniVoice reply failed: {e:#}");
            let _ = tx.send(Err(std::io::Error::other(format!("{e:#}")))).await;
        }
    }
}

/// The voices of `dir`: each `<name>.wav` with a `<name>.txt` beside it, by name.
fn voice_names(dir: &Path) -> Vec<String> {
    let mut names: Vec<String> = std::fs::read_dir(dir)
        .into_iter()
        .flatten()
        .flatten()
        .filter_map(|entry| {
            let path = entry.path();
            let name = path.file_stem()?.to_str()?.to_string();
            (path.extension()? == "wav"
                && crate::voices::is_valid_name(&name)
                && path.with_extension("txt").is_file())
            .then_some(name)
        })
        .collect();
    names.sort();
    names
}

/// s16le bytes to samples, keeping a byte that a chunk split from its sample.
#[derive(Default)]
struct S16Decoder {
    odd: Option<u8>,
}

impl S16Decoder {
    fn push(&mut self, bytes: &[u8]) -> Vec<f32> {
        let mut data = Vec::with_capacity(bytes.len() + 1);
        data.extend(self.odd.take());
        data.extend_from_slice(bytes);
        if data.len() % 2 == 1 {
            self.odd = data.pop();
        }
        data.as_chunks::<2>()
            .0
            .iter()
            .map(|b| i16::from_le_bytes(*b) as f32 / 32768.0)
            .collect()
    }
}

/// The pieces a reply is spoken in: its sentences, a long first one cut at its first comma so
/// that the voice starts sooner, and pieces under `MIN_PIECE_CHARS` joined to the next.
pub fn pieces(text: &str) -> Vec<String> {
    let mut sentences = Vec::new();
    let mut current = String::new();
    let mut chars = text.chars().peekable();
    while let Some(c) = chars.next() {
        current.push(c);
        if matches!(c, '.' | '!' | '?' | '…') && chars.peek().is_none_or(|n| n.is_whitespace()) {
            sentences.push(std::mem::take(&mut current));
        }
    }
    sentences.push(current);

    let mut merged: Vec<String> = Vec::new();
    let mut carry = String::new();
    for sentence in sentences {
        let sentence = sentence.trim();
        if sentence.is_empty() {
            continue;
        }
        if !carry.is_empty() {
            carry.push(' ');
        }
        carry.push_str(sentence);
        if carry.chars().count() >= MIN_PIECE_CHARS {
            merged.push(std::mem::take(&mut carry));
        }
    }
    if !carry.is_empty() {
        match merged.last_mut() {
            Some(last) => {
                last.push(' ');
                last.push_str(&carry);
            }
            None => merged.push(carry),
        }
    }

    if let Some(first) = merged.first().cloned()
        && first.chars().count() > FIRST_PIECE_MAX_CHARS
        && let Some(cut) = first_comma_cut(&first)
    {
        let (head, tail) = first.split_at(cut);
        merged.splice(0..1, [head.trim().to_string(), tail.trim().to_string()]);
    }
    merged
}

/// Where to cut a long first sentence: after its first comma that leaves at least
/// `MIN_PIECE_CHARS` characters on each side.
fn first_comma_cut(sentence: &str) -> Option<usize> {
    let total = sentence.chars().count();
    sentence
        .char_indices()
        .enumerate()
        .find(|(n, (_, c))| *c == ',' && *n + 1 >= MIN_PIECE_CHARS && total - n > MIN_PIECE_CHARS)
        .map(|(_, (i, _))| i + 1)
}

/// The server's log, without its per-step lines.
async fn forward_log(stderr: tokio::process::ChildStderr) {
    let mut lines = tokio::io::BufReader::new(stderr).lines();
    while let Ok(Some(line)) = lines.next_line().await {
        if line.starts_with("[MaskGIT-Step]") {
            continue;
        }
        if line.contains("ERROR") || line.contains("FATAL") {
            log::error!("omnivoice: {line}");
        } else {
            log::debug!("omnivoice: {line}");
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_reply_is_spoken_sentence_by_sentence() {
        assert_eq!(
            pieces("Salut tout le monde ! Ça va bien ? Moi je suis fatiguée."),
            [
                "Salut tout le monde !",
                "Ça va bien ?",
                "Moi je suis fatiguée."
            ]
        );
    }

    #[test]
    fn short_sentences_join_the_next_one() {
        assert_eq!(
            pieces("Ah. Non. Mais attends, quoi ?"),
            ["Ah. Non. Mais attends, quoi ?"]
        );
        assert_eq!(
            pieces("Bon ben voilà quoi. Ok."),
            ["Bon ben voilà quoi. Ok."]
        );
        assert_eq!(pieces("Oui."), ["Oui."]);
    }

    #[test]
    fn a_long_first_sentence_is_cut_at_its_first_comma() {
        let text = "Alors aujourd'hui, je vais vous parler d'un truc vraiment incroyable que j'ai vu hier soir.";
        assert_eq!(
            pieces(text),
            [
                "Alors aujourd'hui,",
                "je vais vous parler d'un truc vraiment incroyable que j'ai vu hier soir."
            ]
        );
        // Only the first sentence: the others play while it is already speaking.
        let later = format!("Salut tout le monde ! {text}");
        assert_eq!(pieces(&later)[1], text);
    }

    #[test]
    fn decimals_and_trailing_text_stay_whole() {
        assert_eq!(
            pieces("Ça coûte 3.5 euros, pas plus"),
            ["Ça coûte 3.5 euros, pas plus"]
        );
        assert!(pieces("   ").is_empty());
    }

    #[test]
    fn samples_split_across_chunks_are_rebuilt() {
        let mut d = S16Decoder::default();
        let bytes = [0x00u8, 0x40, 0x00, 0xc0]; // 0.5, -0.5
        let mut out = d.push(&bytes[..1]);
        out.extend(d.push(&bytes[1..3]));
        out.extend(d.push(&bytes[3..]));
        assert_eq!(out, [0.5, -0.5]);
    }

    #[test]
    fn a_voice_needs_its_transcript() {
        let dir = tempfile::tempdir().unwrap();
        for f in [
            "mia.wav",
            "mia.txt",
            "solo.wav",
            "notes.txt",
            "bad name.wav",
            "bad name.txt",
        ] {
            std::fs::write(dir.path().join(f), b"x").unwrap();
        }
        assert_eq!(voice_names(dir.path()), ["mia"]);
        assert!(voice_names(&dir.path().join("missing")).is_empty());
    }
}
