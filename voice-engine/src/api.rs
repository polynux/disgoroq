//! The HTTP API the Go bot calls.
//!
//! - `GET /health`: `{"sample_rate", "voices", "default_voice", "stt"}`. The voices follow the
//!   voices directory: see `Engine::watch_voices`.
//! - `POST /v1/tts` with `{"text", "voice"?}`: raw PCM (s16le, mono, at `sample_rate`),
//!   streamed as it is generated, at the same loudness for every voice (see `calibrate`); the
//!   text is normalized first (numbers in words). 400 with
//!   `{"error"}` on a bad request. Generations run one at a time; a client that disconnects
//!   stops its generation.
//! - `POST /v1/stt` with raw PCM (s16le, mono, 16 kHz, at most 30 s): `{"text", "audio_ms",
//!   "decode_ms"}`. 503 when the engine runs without a speech-to-text model.
//! - `POST /api/generate`: the subset of Ollama's API the bot uses for Luciole in completion
//!   mode (raw prompt, not streamed; options num_predict, temperature, top_k, top_p,
//!   repeat_penalty, repeat_last_n, stop, seed), answered by `llm.rs`. 503 without a model.
//! - `GET /v1/stt/stream`, a WebSocket: binary messages carry PCM as above; the engine answers
//!   `{"type": "partial", "text"}` as the audio grows, and `{"type": "final", "text",
//!   "audio_ms", "decode_ms"}` after the client sends `{"type": "end"}` (or after 30 s of
//!   audio). The socket then takes the next utterance.

use crate::Backend;
use crate::llm::{DoneReason, GenerateRequest, Llm, Sampling};
use crate::loudness::{Limiter, gain_for, speech_level_db};
use crate::model::{SpeechOptions, TtsModel, VoiceState};
use crate::pcm::f32_to_s16le;
use crate::rng::Temperature;
use crate::stt::{Stt, Utterance};
use crate::voices::{VoiceDir, Voices};
use axum::body::{Body, Bytes};
use axum::extract::State;
use axum::extract::rejection::JsonRejection;
use axum::extract::ws::{Message, WebSocket, WebSocketUpgrade};
use axum::http::{StatusCode, header};
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post};
use axum::{Json, Router};
use serde::{Deserialize, Serialize};
use std::path::Path;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex, RwLock};
use std::time::{Duration, SystemTime};

/// Longer texts are refused: the bot caps its replies well below this.
pub const MAX_TEXT_CHARS: usize = 4000;

/// A voice and the gain that brings it to the engine's loudness target.
pub struct Voice {
    pub state: VoiceState<Backend>,
    pub gain: f32,
}

/// Spoken once per voice at load time to measure how loud it is (about 10 s). A single sentence
/// varied by 2 to 3 dB from reply to reply: three kinds of sentences average that out.
pub(crate) const CALIBRATION_TEXT: &str = "Bonjour à tous, ceci est une phrase pour régler le volume de cette voix. \
     Tu viens jouer ce soir avec nous, ou tu as encore du travail ? \
     Franchement, c'était la meilleure partie de la semaine, on recommence demain !";

/// Measures how loud a voice speaks and the gain that brings it to `target_lufs`.
pub fn calibrate(
    model: &TtsModel<Backend>,
    state: VoiceState<Backend>,
    target_lufs: f32,
) -> anyhow::Result<Voice> {
    let mut samples = Vec::new();
    model.generate_audio_stream(
        &state,
        CALIBRATION_TEXT,
        SpeechOptions::default(),
        &AtomicBool::new(false),
        &mut |pcm: &[f32]| {
            samples.extend_from_slice(pcm);
            Ok(())
        },
    )?;
    let level = speech_level_db(&samples, model.sample_rate())
        .ok_or_else(|| anyhow::anyhow!("the voice said nothing on the calibration sentence"))?;
    let gain = gain_for(level, target_lufs);
    log::info!(
        "Voice level {level:.1} dB, gain {:+.1} dB to reach {target_lufs} LUFS",
        20.0 * gain.log10()
    );
    Ok(Voice { state, gain })
}

/// Reads a voice file written by `export-voice` and calibrates it.
pub fn load_voice(
    model: &TtsModel<Backend>,
    path: &Path,
    target_lufs: f32,
) -> anyhow::Result<Voice> {
    let state = model.get_state_for_audio_prompt(&path.to_string_lossy(), false)?;
    calibrate(model, state, target_lufs)
}

type EngineVoices = Voices<Voice>;

pub struct Engine {
    model: TtsModel<Backend>,
    /// Swapped as a whole when the voices directory changes; a request keeps the voice it
    /// started with.
    voices: RwLock<Arc<EngineVoices>>,
    /// One generation at a time: they share the CPU threads.
    generation: Mutex<()>,
    stt: Option<Arc<Stt>>,
    /// The loudness every voice is brought to, in LUFS.
    target_lufs: f32,
    llm: Option<Llm>,
    /// OmniVoice voices, spoken by a child server that runs only while needed.
    omni: Option<Arc<crate::omnivoice::Omni>>,
}

impl Engine {
    pub fn new(
        model: TtsModel<Backend>,
        voices: EngineVoices,
        stt: Option<Stt>,
        target_lufs: f32,
        llm: Option<Llm>,
    ) -> Self {
        Self {
            model,
            voices: RwLock::new(Arc::new(voices)),
            generation: Mutex::new(()),
            stt: stt.map(Arc::new),
            target_lufs,
            llm,
            omni: None,
        }
    }

    /// Serves the OmniVoice voices too, by name, beside the Pocket TTS ones.
    pub fn with_omni(mut self, omni: Arc<crate::omnivoice::Omni>) -> Self {
        self.omni = Some(omni);
        self
    }

    /// The OmniVoice engine when `name` is one of its voices.
    fn omni_voice(&self, name: Option<&str>) -> Option<Arc<crate::omnivoice::Omni>> {
        let omni = self.omni.as_ref()?;
        name.filter(|n| omni.has(n)).map(|_| omni.clone())
    }

    fn voices(&self) -> Arc<EngineVoices> {
        self.voices
            .read()
            .unwrap_or_else(|e| e.into_inner())
            .clone()
    }

    /// Reads and calibrates a voice file, between two replies: calibrating speaks.
    pub fn load_voice(&self, path: &Path) -> anyhow::Result<Voice> {
        let _guard = self.generation.lock().unwrap_or_else(|e| e.into_inner());
        load_voice(&self.model, path, self.target_lufs)
    }

    /// Looks at the voices directory every `every` and serves what changed there: new and
    /// rewritten files are loaded, removed ones dropped. Runs until the engine stops.
    pub async fn watch_voices(self: Arc<Self>, mut dir: VoiceDir<Voice>, every: Duration) {
        let mut ticks = tokio::time::interval(every);
        ticks.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
        loop {
            ticks.tick().await;
            let engine = self.clone();
            let refreshed = tokio::task::spawn_blocking(move || {
                let changes = dir.refresh(SystemTime::now(), |path| engine.load_voice(path));
                (dir, changes)
            })
            .await;
            let Ok((returned, changes)) = refreshed else {
                log::error!("The voices watcher panicked; voices are no longer refreshed");
                return;
            };
            dir = returned;
            match changes {
                Ok(changes) if changes.changed() => match dir.voices() {
                    Ok(voices) => {
                        log::info!(
                            "Voices: added {:?}, updated {:?}, removed {:?}; now {:?}",
                            changes.added,
                            changes.updated,
                            changes.removed,
                            voices.names()
                        );
                        *self.voices.write().unwrap_or_else(|e| e.into_inner()) = Arc::new(voices);
                    }
                    Err(e) => log::error!("Voices not updated: {e:#}"),
                },
                Ok(_) => {}
                Err(e) => log::warn!("Cannot refresh the voices: {e:#}"),
            }
        }
    }
}

pub fn router(engine: Arc<Engine>) -> Router {
    Router::new()
        .route("/health", get(health))
        .route("/v1/tts", post(tts))
        .route("/v1/stt", post(stt_once))
        .route("/v1/stt/stream", get(stt_stream))
        .route("/api/generate", post(ollama_generate))
        .route("/v1/voice/prepare", post(voice_prepare))
        .route("/v1/voice/release", post(voice_release))
        .with_state(engine)
}

#[derive(Serialize, Deserialize, Debug)]
pub struct Health {
    pub sample_rate: usize,
    pub voices: Vec<String>,
    pub default_voice: String,
    pub stt: bool,
    /// OmniVoice voices, and whether their server runs (holds GPU memory) now.
    #[serde(default)]
    pub omni_voices: Vec<String>,
    #[serde(default)]
    pub omni_running: bool,
}

#[derive(Deserialize)]
struct TtsRequest {
    text: String,
    #[serde(default)]
    voice: Option<String>,
    /// From 0 to 2; the engine's `--tts-temperature` when not given.
    #[serde(default)]
    temperature: Option<Temperature>,
}

fn bad_request(message: impl Into<String>) -> Response {
    (
        StatusCode::BAD_REQUEST,
        Json(serde_json::json!({ "error": message.into() })),
    )
        .into_response()
}

async fn health(State(engine): State<Arc<Engine>>) -> Json<Health> {
    let voices = engine.voices();
    Json(Health {
        sample_rate: engine.model.sample_rate(),
        voices: voices.names().into_iter().map(String::from).collect(),
        default_voice: voices.default_name().to_string(),
        stt: engine.stt.is_some(),
        omni_voices: engine
            .omni
            .as_ref()
            .map(|o| o.voice_names())
            .unwrap_or_default(),
        omni_running: engine.omni.as_ref().is_some_and(|o| o.is_running()),
    })
}

#[derive(Deserialize)]
struct VoicePrepareRequest {
    voice: String,
}

/// Gets a voice ready to speak: for an OmniVoice voice, starts its server and registers the
/// voice, so that the first reply comes without the model load. Pocket TTS voices are always
/// ready. The bot calls it when it joins a voice channel.
async fn voice_prepare(
    State(engine): State<Arc<Engine>>,
    request: Result<Json<VoicePrepareRequest>, JsonRejection>,
) -> Response {
    let Json(request) = match request {
        Ok(request) => request,
        Err(rejection) => return bad_request(rejection.body_text()),
    };
    if let Some(omni) = engine.omni_voice(Some(&request.voice)) {
        // In a task of its own, so that a caller who gives up does not leave a half-started
        // server: the prepare finishes, or fails and cleans up, either way.
        let voice = request.voice.clone();
        let prepared = tokio::spawn(async move { omni.prepare(&voice).await })
            .await
            .unwrap_or_else(|e| Err(anyhow::anyhow!("prepare task failed: {e}")));
        return match prepared {
            Ok(()) => {
                Json(serde_json::json!({ "voice": request.voice, "ready": true })).into_response()
            }
            Err(e) => {
                log::error!("Preparing OmniVoice voice {}: {e:#}", request.voice);
                (
                    StatusCode::SERVICE_UNAVAILABLE,
                    Json(serde_json::json!({ "error": format!("{e:#}") })),
                )
                    .into_response()
            }
        };
    }
    if engine.voices().get(Some(&request.voice)).is_some() {
        return Json(serde_json::json!({ "voice": request.voice, "ready": true })).into_response();
    }
    bad_request(format!("unknown voice {:?}", request.voice))
}

/// Frees what the voices hold on the GPU (the OmniVoice server). The bot calls it when it
/// leaves its last voice channel; the next prepare or reply starts the server again.
async fn voice_release(State(engine): State<Arc<Engine>>) -> Response {
    if let Some(omni) = engine.omni.clone() {
        // In a task of its own, so that it still happens if the caller gives up waiting.
        let _ = tokio::spawn(async move { omni.release().await }).await;
    }
    Json(serde_json::json!({ "released": true })).into_response()
}

/// What the bot sends Ollama for a completion; other fields are ignored.
#[derive(Deserialize)]
struct OllamaGenerateRequest {
    #[serde(default)]
    model: String,
    prompt: String,
    #[serde(default)]
    raw: bool,
    #[serde(default)]
    stream: Option<bool>,
    #[serde(default)]
    options: OllamaOptions,
}

#[derive(Deserialize, Default)]
struct OllamaOptions {
    num_predict: Option<i64>,
    temperature: Option<f32>,
    top_k: Option<i32>,
    top_p: Option<f32>,
    repeat_penalty: Option<f32>,
    repeat_last_n: Option<i32>,
    stop: Option<Vec<String>>,
    seed: Option<i64>,
}

/// Ollama's default when a request sets no num_predict.
const OLLAMA_DEFAULT_PREDICT: usize = 128;

fn ollama_error(status: StatusCode, message: impl Into<String>) -> Response {
    (status, Json(serde_json::json!({ "error": message.into() }))).into_response()
}

async fn ollama_generate(
    State(engine): State<Arc<Engine>>,
    request: Result<Json<OllamaGenerateRequest>, JsonRejection>,
) -> Response {
    let Some(llm) = engine.llm.as_ref() else {
        return ollama_error(
            StatusCode::SERVICE_UNAVAILABLE,
            "no language model: start the engine with --llm-model",
        );
    };
    let Json(request) = match request {
        Ok(request) => request,
        Err(rejection) => return ollama_error(StatusCode::BAD_REQUEST, rejection.body_text()),
    };
    if request.stream == Some(true) {
        return ollama_error(
            StatusCode::BAD_REQUEST,
            "streaming is not supported: send \"stream\": false",
        );
    }
    if !request.raw {
        return ollama_error(
            StatusCode::BAD_REQUEST,
            "only raw prompts: the engine applies no template",
        );
    }
    let defaults = Sampling::default();
    let options = request.options;
    let generate = GenerateRequest {
        prompt: request.prompt,
        max_tokens: options
            .num_predict
            .filter(|&n| n > 0)
            .map_or(OLLAMA_DEFAULT_PREDICT, |n| n as usize),
        sampling: Sampling {
            temperature: options.temperature.unwrap_or(defaults.temperature),
            top_k: options.top_k.unwrap_or(defaults.top_k),
            top_p: options.top_p.unwrap_or(defaults.top_p),
            repeat_penalty: options.repeat_penalty.unwrap_or(defaults.repeat_penalty),
            repeat_last_n: options.repeat_last_n.unwrap_or(defaults.repeat_last_n),
            stop: options.stop.unwrap_or(defaults.stop),
        },
        seed: options.seed.map(|seed| seed as u32),
    };
    match llm.generate(generate).await {
        Ok(generated) => Json(serde_json::json!({
            "model": if request.model.is_empty() { llm.name.clone() } else { request.model },
            "response": generated.text,
            "done": true,
            "done_reason": match generated.done_reason {
                DoneReason::Stop => "stop",
                DoneReason::Length => "length",
            },
            "prompt_eval_count": generated.prompt_tokens,
            "eval_count": generated.completion_tokens,
        }))
        .into_response(),
        Err(e) => {
            log::error!("Generation failed: {e:#}");
            ollama_error(StatusCode::INTERNAL_SERVER_ERROR, format!("{e:#}"))
        }
    }
}

fn stt_unavailable() -> Response {
    (
        StatusCode::SERVICE_UNAVAILABLE,
        Json(serde_json::json!({ "error": "no speech-to-text model: start with --stt-dir" })),
    )
        .into_response()
}

/// What the speech-to-text endpoints answer.
#[derive(Serialize, Deserialize, Debug, PartialEq)]
#[serde(tag = "type", rename_all = "lowercase")]
pub enum SttEvent {
    Partial {
        text: String,
    },
    Final {
        text: String,
        audio_ms: u64,
        decode_ms: u64,
    },
    Error {
        error: String,
    },
}

/// Transcribes a whole utterance off the async threads.
async fn transcribe_final(stt: Arc<Stt>, samples: Vec<f32>) -> SttEvent {
    let audio_ms = (samples.len() * 1000 / crate::stt::SAMPLE_RATE) as u64;
    match tokio::task::spawn_blocking(move || crate::stt::timed(&stt, &samples)).await {
        Ok((text, took)) => SttEvent::Final {
            text,
            audio_ms,
            decode_ms: took.as_millis() as u64,
        },
        Err(e) => SttEvent::Error {
            error: format!("transcription failed: {e}"),
        },
    }
}

async fn stt_once(State(engine): State<Arc<Engine>>, body: Bytes) -> Response {
    let Some(stt) = engine.stt.clone() else {
        return stt_unavailable();
    };
    let mut utterance = Utterance::default();
    utterance.push_pcm(&body);
    if utterance.duration() > crate::stt::MAX_UTTERANCE {
        return bad_request("audio is longer than 30 s");
    }
    match transcribe_final(stt, utterance.finish()).await {
        SttEvent::Final {
            text,
            audio_ms,
            decode_ms,
        } => {
            Json(serde_json::json!({ "text": text, "audio_ms": audio_ms, "decode_ms": decode_ms }))
                .into_response()
        }
        other => (StatusCode::INTERNAL_SERVER_ERROR, Json(other)).into_response(),
    }
}

async fn stt_stream(State(engine): State<Arc<Engine>>, ws: WebSocketUpgrade) -> Response {
    let Some(stt) = engine.stt.clone() else {
        return stt_unavailable();
    };
    ws.on_upgrade(move |socket| stt_session(stt, socket))
}

async fn send_event(socket: &mut WebSocket, event: &SttEvent) -> bool {
    let json = serde_json::to_string(event).expect("events serialize");
    socket.send(Message::Text(json.into())).await.is_ok()
}

/// The partial transcription in flight, if any; pending forever otherwise.
async fn partial_done(
    partial: &mut Option<tokio::task::JoinHandle<String>>,
) -> Result<String, tokio::task::JoinError> {
    match partial {
        Some(handle) => handle.await,
        None => std::future::pending().await,
    }
}

/// How an utterance ends: cut at the 30 s limit while the audio goes on, or ended by the client.
#[derive(PartialEq)]
enum Ending {
    None,
    Cut,
    End,
}

async fn stt_session(stt: Arc<Stt>, mut socket: WebSocket) {
    let mut utterance = Utterance::default();
    let mut partial: Option<tokio::task::JoinHandle<String>> = None;
    loop {
        let ending = tokio::select! {
            message = socket.recv() => match message {
                Some(Ok(Message::Binary(bytes))) => {
                    utterance.push_pcm(&bytes);
                    if !utterance.is_full() && partial.is_none() && utterance.wants_partial() {
                        let samples = utterance.snapshot();
                        let stt = stt.clone();
                        partial = Some(tokio::task::spawn_blocking(move || stt.transcribe(&samples)));
                    }
                    if utterance.is_full() { Ending::Cut } else { Ending::None }
                }
                Some(Ok(Message::Text(text))) => {
                    if serde_json::from_str::<serde_json::Value>(&text)
                        .is_ok_and(|v| v["type"] == "end")
                    {
                        Ending::End
                    } else {
                        let error = SttEvent::Error { error: format!("unexpected message {text}") };
                        if !send_event(&mut socket, &error).await {
                            return;
                        }
                        Ending::None
                    }
                }
                Some(Ok(Message::Close(_))) | Some(Err(_)) | None => return,
                Some(Ok(_)) => Ending::None,
            },
            result = partial_done(&mut partial) => {
                partial = None;
                if let Ok(text) = result
                    && !send_event(&mut socket, &SttEvent::Partial { text }).await
                {
                    return;
                }
                Ending::None
            }
        };
        if ending != Ending::None {
            // A partial still running is outdated by the final text: its result is dropped.
            partial = None;
            let samples = if ending == Ending::Cut {
                utterance.take()
            } else {
                utterance.finish()
            };
            let event = transcribe_final(stt.clone(), samples).await;
            if !send_event(&mut socket, &event).await {
                return;
            }
        }
    }
}

async fn tts(
    State(engine): State<Arc<Engine>>,
    request: Result<Json<TtsRequest>, JsonRejection>,
) -> Response {
    let Json(request) = match request {
        Ok(request) => request,
        Err(rejection) => return bad_request(rejection.body_text()),
    };
    if request.text.trim().is_empty() {
        return bad_request("text is empty");
    }
    if request.text.chars().count() > MAX_TEXT_CHARS {
        return bad_request(format!("text is longer than {MAX_TEXT_CHARS} characters"));
    }
    let voice_name = request.voice.as_deref().filter(|v| !v.is_empty());
    if let Some(omni) = engine.omni_voice(voice_name) {
        let text = crate::normalize::normalize(&request.text);
        if text.is_empty() {
            return bad_request("nothing to say once normalized");
        }
        let name = voice_name.expect("an OmniVoice voice is named").to_string();
        let (tx, rx) = tokio::sync::mpsc::channel::<Result<Bytes, std::io::Error>>(64);
        tokio::spawn(async move { omni.speak(&name, &text, tx).await });
        return pcm_response(crate::omnivoice::SAMPLE_RATE, rx);
    }
    let voices = engine.voices();
    // An empty voice name asks for the default voice, as no name does.
    let Some(voice) = voices.get(voice_name) else {
        return bad_request(format!(
            "unknown voice {:?}, available: {:?}",
            request.voice.unwrap_or_default(),
            voices.names()
        ));
    };

    let text = crate::normalize::normalize(&request.text);
    if text.is_empty() {
        return bad_request("nothing to say once normalized");
    }

    let sample_rate = engine.model.sample_rate();
    let (tx, rx) = tokio::sync::mpsc::channel::<Result<Bytes, std::io::Error>>(64);
    std::thread::spawn(move || {
        let _guard = engine.generation.lock().unwrap_or_else(|e| e.into_inner());
        let stop = AtomicBool::new(false);
        let mut limiter = Limiter::new(voice.gain, sample_rate);
        let mut on_chunk = |pcm: &[f32]| -> anyhow::Result<()> {
            if tx
                .blocking_send(Ok(Bytes::from(f32_to_s16le(&limiter.process(pcm)))))
                .is_err()
            {
                stop.store(true, Ordering::Relaxed);
                anyhow::bail!("client disconnected")
            }
            Ok(())
        };
        let result = engine.model.generate_audio_stream(
            &voice.state,
            &text,
            SpeechOptions {
                temperature: request.temperature,
                ..SpeechOptions::default()
            },
            &stop,
            &mut on_chunk,
        );
        match result {
            Err(_) if stop.load(Ordering::Relaxed) => log::info!("Client left, generation stopped"),
            Err(e) => {
                log::error!("Generation failed: {e:#}");
                let _ = tx.blocking_send(Err(std::io::Error::other(format!("{e:#}"))));
            }
            Ok(()) => {}
        }
    });

    pcm_response(sample_rate, rx)
}

/// A streamed reply of raw s16le mono PCM at `sample_rate`.
fn pcm_response(
    sample_rate: usize,
    rx: tokio::sync::mpsc::Receiver<Result<Bytes, std::io::Error>>,
) -> Response {
    Response::builder()
        .header(
            header::CONTENT_TYPE,
            format!("audio/L16; rate={sample_rate}; channels=1"),
        )
        .header("X-Sample-Rate", sample_rate.to_string())
        .body(Body::from_stream(
            tokio_stream::wrappers::ReceiverStream::new(rx),
        ))
        .expect("static headers are valid")
}

/// Against the real French model and the catalog voice "estelle" (downloaded on first use):
/// run with `VOICE_ENGINE_MODEL_TESTS=1 cargo test --release`.
#[cfg(test)]
mod tests {
    use super::*;
    use std::time::Duration;

    /// A loudness target different from the default, to see it applied.
    const TARGET: f32 = -18.0;

    fn enabled() -> bool {
        std::env::var_os("VOICE_ENGINE_MODEL_TESTS").is_some()
    }

    /// The speech-to-text model directory for the tests that need one.
    fn stt_dir() -> Option<std::path::PathBuf> {
        std::env::var_os("VOICE_ENGINE_STT_DIR").map(Into::into)
    }

    async fn start() -> String {
        start_with(None).await
    }

    async fn start_with(stt_dir: Option<std::path::PathBuf>) -> String {
        let engine = tokio::task::spawn_blocking(move || {
            let (config, origin) = crate::config::Config::load(Some("french"), None).unwrap();
            let model =
                TtsModel::load(config, origin, &crate::model::LoadOptions::default()).unwrap();
            let state = model.get_state_for_audio_prompt("estelle", false).unwrap();
            let voice = calibrate(&model, state, TARGET).unwrap();
            let voices = Voices::new(vec![("estelle".to_string(), voice)], "estelle").unwrap();
            let stt = stt_dir.map(|dir| Stt::load(&dir, 2).unwrap());
            Arc::new(Engine::new(model, voices, stt, TARGET, None))
        })
        .await
        .unwrap();
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let url = format!("http://{}", listener.local_addr().unwrap());
        tokio::spawn(async move { axum::serve(listener, router(engine)).await.unwrap() });
        url
    }

    async fn post(url: &str, body: serde_json::Value) -> reqwest::Response {
        reqwest::Client::new()
            .post(format!("{url}/v1/tts"))
            .json(&body)
            .send()
            .await
            .unwrap()
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn serves_health_speech_and_errors() {
        if !enabled() {
            eprintln!("skipped: set VOICE_ENGINE_MODEL_TESTS=1");
            return;
        }
        let url = start().await;

        let health: Health = reqwest::get(format!("{url}/health"))
            .await
            .unwrap()
            .json()
            .await
            .unwrap();
        assert_eq!(health.sample_rate, 24000);
        assert_eq!(health.voices, vec!["estelle"]);
        assert_eq!(health.default_voice, "estelle");

        let response = post(&url, serde_json::json!({"text": "Bonjour, 3 pizzas."})).await;
        assert_eq!(response.status(), 200);
        assert_eq!(
            response.headers()[header::CONTENT_TYPE],
            "audio/L16; rate=24000; channels=1"
        );
        let pcm = response.bytes().await.unwrap();
        // At least half a second of 16-bit samples, and whole samples.
        assert!(pcm.len() > 24000, "{} bytes", pcm.len());
        assert_eq!(pcm.len() % 2, 0);

        for (body, needle) in [
            (serde_json::json!({"text": "  "}), "empty"),
            (
                serde_json::json!({"text": "salut", "voice": "nobody"}),
                "unknown voice",
            ),
            (serde_json::json!({"voice": "estelle"}), "text"),
            (serde_json::json!({"text": "%%"}), "nothing to say"),
            (
                serde_json::json!({"text": "salut", "temperature": 2.5}),
                "temperature",
            ),
        ] {
            let response = post(&url, body.clone()).await;
            assert_eq!(response.status(), 400, "{body}");
            let error: serde_json::Value = response.json().await.unwrap();
            assert!(
                error["error"].as_str().unwrap().contains(needle),
                "{body}: {error}"
            );
        }
    }

    // The bot sends its temperature with each request, so it changes without a restart.
    #[tokio::test(flavor = "multi_thread")]
    async fn each_request_speaks_at_its_own_temperature() {
        if !enabled() {
            eprintln!("skipped: set VOICE_ENGINE_MODEL_TESTS=1");
            return;
        }
        let url = start().await;
        let speak = |temperature: f32| {
            let url = url.clone();
            async move {
                let body =
                    serde_json::json!({"text": "On se voit ce soir ?", "temperature": temperature});
                let response = post(&url, body).await;
                assert_eq!(response.status(), 200);
                response.bytes().await.unwrap()
            }
        };
        // Without noise the speech is the same every time, though the generator moved on (up to
        // a rounding step or two: the CPU decoder does not add in a fixed order).
        let same = |a: &[u8], b: &[u8]| {
            let samples = |pcm: &[u8]| -> Vec<i16> {
                pcm.as_chunks::<2>()
                    .0
                    .iter()
                    .map(|&b| i16::from_le_bytes(b))
                    .collect()
            };
            let (a, b) = (samples(a), samples(b));
            a.len() == b.len() && a.iter().zip(&b).all(|(x, y)| (x - y).abs() <= 2)
        };
        let flat = speak(0.0).await;
        assert!(same(&flat, &speak(0.0).await));
        assert!(!same(&flat, &speak(1.0).await));
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn a_client_that_leaves_frees_the_engine() {
        if !enabled() {
            eprintln!("skipped: set VOICE_ENGINE_MODEL_TESTS=1");
            return;
        }
        let url = start().await;
        let long = "Une phrase assez longue pour durer plusieurs secondes, et encore une autre. "
            .repeat(50);
        assert!(long.chars().count() <= MAX_TEXT_CHARS);
        let mut response = post(&url, serde_json::json!({"text": long})).await;
        assert_eq!(response.status(), 200);
        assert!(response.chunk().await.unwrap().is_some());
        drop(response);

        // The long generation stops, so a short one finishes well before it would have.
        let (status, pcm) = tokio::time::timeout(Duration::from_secs(8), async {
            let short = post(&url, serde_json::json!({"text": "Me voilà."})).await;
            (short.status(), short.bytes().await.unwrap())
        })
        .await
        .expect("the engine is still busy with the abandoned request");
        assert_eq!(status, 200);
        assert!(!pcm.is_empty());
    }

    /// Speaks `text` with the engine and returns it as 16 kHz s16le PCM, ready to be heard.
    async fn spoken(url: &str, text: &str) -> Vec<u8> {
        let response = post(url, serde_json::json!({ "text": text })).await;
        assert_eq!(response.status(), 200);
        let pcm = response.bytes().await.unwrap();
        let samples: Vec<f32> = pcm
            .as_chunks::<2>()
            .0
            .iter()
            .map(|&b| i16::from_le_bytes(b) as f32 / 32768.0)
            .collect();
        let resampled = ptts::audio::resample(samples, 24000, crate::stt::SAMPLE_RATE).unwrap();
        f32_to_s16le(&resampled)
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn speech_to_text_is_unavailable_without_a_model() {
        if !enabled() {
            eprintln!("skipped: set VOICE_ENGINE_MODEL_TESTS=1");
            return;
        }
        let url = start().await;
        let health: Health = reqwest::get(format!("{url}/health"))
            .await
            .unwrap()
            .json()
            .await
            .unwrap();
        assert!(!health.stt);
        let response = reqwest::Client::new()
            .post(format!("{url}/v1/stt"))
            .body(vec![0u8; 3200])
            .send()
            .await
            .unwrap();
        assert_eq!(response.status(), 503);
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn hears_what_it_says() {
        let Some(dir) = stt_dir().filter(|_| enabled()) else {
            eprintln!("skipped: set VOICE_ENGINE_MODEL_TESTS=1 and VOICE_ENGINE_STT_DIR");
            return;
        };
        let url = start_with(Some(dir)).await;
        let pcm = spoken(&url, "Bonjour, j'ai mangé trois pizzas hier soir.").await;

        let heard: serde_json::Value = reqwest::Client::new()
            .post(format!("{url}/v1/stt"))
            .body(pcm.clone())
            .send()
            .await
            .unwrap()
            .json()
            .await
            .unwrap();
        let text = heard["text"].as_str().unwrap();
        // The model writes numbers in words and may misspell "pizzas" ("pizas").
        assert!(
            text.contains("trois") && text.contains("hier soir"),
            "{heard}"
        );
        assert!(heard["audio_ms"].as_u64().unwrap() > 1000, "{heard}");

        let long = vec![0u8; 31 * crate::stt::SAMPLE_RATE * 2];
        let response = reqwest::Client::new()
            .post(format!("{url}/v1/stt"))
            .body(long)
            .send()
            .await
            .unwrap();
        assert_eq!(response.status(), 400);
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn streams_partials_then_a_final_text_per_utterance() {
        use futures_util::{SinkExt, StreamExt};
        use tokio_tungstenite::tungstenite::Message as WsMessage;

        let Some(dir) = stt_dir().filter(|_| enabled()) else {
            eprintln!("skipped: set VOICE_ENGINE_MODEL_TESTS=1 and VOICE_ENGINE_STT_DIR");
            return;
        };
        let url = start_with(Some(dir)).await;
        let pcm = spoken(&url, "Salut, tu viens jouer ce soir avec nous ?").await;
        let ws_url = format!("{}/v1/stt/stream", url.replacen("http", "ws", 1));
        let (mut socket, _) = tokio_tungstenite::connect_async(ws_url).await.unwrap();

        for utterance in 0..2 {
            // 100 ms frames, a bit faster than real time.
            for frame in pcm.chunks(crate::stt::SAMPLE_RATE / 10 * 2) {
                socket
                    .send(WsMessage::binary(frame.to_vec()))
                    .await
                    .unwrap();
                tokio::time::sleep(Duration::from_millis(30)).await;
            }
            socket
                .send(WsMessage::text(r#"{"type":"end"}"#))
                .await
                .unwrap();
            let mut partials = 0;
            let text = loop {
                let message = tokio::time::timeout(Duration::from_secs(20), socket.next())
                    .await
                    .expect("no answer")
                    .unwrap()
                    .unwrap();
                let event: SttEvent = serde_json::from_str(message.to_text().unwrap()).unwrap();
                match event {
                    SttEvent::Partial { .. } => partials += 1,
                    SttEvent::Final { text, .. } => break text,
                    SttEvent::Error { error } => panic!("{error}"),
                }
            };
            assert!(partials >= 1, "utterance {utterance}: no partial");
            assert!(text.contains("soir"), "utterance {utterance}: {text}");
        }
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn follows_the_voices_directory() {
        if !enabled() {
            eprintln!("skipped: set VOICE_ENGINE_MODEL_TESTS=1");
            return;
        }
        let dir = tempfile::tempdir().unwrap();
        let voices_dir = dir.path().to_path_buf();
        let engine = tokio::task::spawn_blocking(move || {
            let (config, origin) = crate::config::Config::load(Some("french"), None).unwrap();
            let model =
                TtsModel::load(config, origin, &crate::model::LoadOptions::default()).unwrap();
            let estelle = model.get_state_for_audio_prompt("estelle", false).unwrap();
            estelle
                .export(&voices_dir.join("first.safetensors"))
                .unwrap();
            let voice_dir = VoiceDir::open(&voices_dir, Some("first"), |path| {
                load_voice(&model, path, TARGET)
            })
            .unwrap();
            let voices = voice_dir.voices().unwrap();
            (
                Arc::new(Engine::new(model, voices, None, TARGET, None)),
                voice_dir,
            )
        })
        .await
        .unwrap();
        let (engine, voice_dir) = engine;
        tokio::spawn(
            engine
                .clone()
                .watch_voices(voice_dir, Duration::from_millis(100)),
        );
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let url = format!("http://{}", listener.local_addr().unwrap());
        tokio::spawn(async move { axum::serve(listener, router(engine)).await.unwrap() });

        let voices_now = || async {
            let health: Health = reqwest::get(format!("{url}/health"))
                .await
                .unwrap()
                .json()
                .await
                .unwrap();
            health.voices
        };
        let wait_for = |want: Vec<&'static str>| async move {
            for _ in 0..50 {
                if voices_now().await == want {
                    return;
                }
                tokio::time::sleep(Duration::from_millis(100)).await;
            }
            panic!(
                "voices never became {want:?}, still {:?}",
                voices_now().await
            );
        };
        assert_eq!(voices_now().await, vec!["first"]);

        // A voice copied in as `make voice` writes it, dated a while ago so that it has settled.
        let second = dir.path().join("second.safetensors");
        std::fs::copy(dir.path().join("first.safetensors"), &second).unwrap();
        std::fs::File::options()
            .write(true)
            .open(&second)
            .unwrap()
            .set_modified(SystemTime::now() - Duration::from_secs(10))
            .unwrap();
        wait_for(vec!["first", "second"]).await;
        let response = post(
            &url,
            serde_json::json!({"text": "Salut.", "voice": "second"}),
        )
        .await;
        assert_eq!(response.status(), 200);
        assert!(!response.bytes().await.unwrap().is_empty());

        std::fs::remove_file(&second).unwrap();
        wait_for(vec!["first"]).await;
        let response = post(
            &url,
            serde_json::json!({"text": "Salut.", "voice": "second"}),
        )
        .await;
        assert_eq!(response.status(), 400);
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn speaks_at_the_target_loudness() {
        if !enabled() {
            eprintln!("skipped: set VOICE_ENGINE_MODEL_TESTS=1");
            return;
        }
        let url = start().await;
        let text = "Alors, on se retrouve ce soir pour la partie ? Il faudra être à l'heure, hein.";
        let pcm = post(&url, serde_json::json!({ "text": text }))
            .await
            .bytes()
            .await
            .unwrap();
        let samples: Vec<f32> = pcm
            .as_chunks::<2>()
            .0
            .iter()
            .map(|&b| i16::from_le_bytes(b) as f32 / 32768.0)
            .collect();
        let level = speech_level_db(&samples, 24000).unwrap();
        // Replies vary by about 1.5 dB from one generation to the next.
        assert!(
            (level - TARGET).abs() < 2.5,
            "level {level:.1} dB, target {TARGET}"
        );
        let peak = samples.iter().fold(0f32, |m, x| m.max(x.abs()));
        assert!(peak <= crate::loudness::CEILING + 1e-3, "peak {peak}");
    }

    /// The language model for the tests that need one (a GGUF path).
    fn llm_model() -> Option<std::path::PathBuf> {
        std::env::var_os("VOICE_ENGINE_LLM_MODEL").map(Into::into)
    }

    async fn start_with_llm(model_path: Option<std::path::PathBuf>) -> String {
        let engine = tokio::task::spawn_blocking(move || {
            let (config, origin) = crate::config::Config::load(Some("french"), None).unwrap();
            let model =
                TtsModel::load(config, origin, &crate::model::LoadOptions::default()).unwrap();
            let state = model.get_state_for_audio_prompt("estelle", false).unwrap();
            let voice = calibrate(&model, state, TARGET).unwrap();
            let voices = Voices::new(vec![("estelle".to_string(), voice)], "estelle").unwrap();
            let llm = model_path.map(|model_path| {
                Llm::start(crate::llm::LlmConfig {
                    model_path,
                    n_ctx: 1024,
                    gpu_layers: 0,
                    threads: 4,
                })
                .unwrap()
            });
            Arc::new(Engine::new(model, voices, None, TARGET, llm))
        })
        .await
        .unwrap();
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let url = format!("http://{}", listener.local_addr().unwrap());
        tokio::spawn(async move { axum::serve(listener, router(engine)).await.unwrap() });
        url
    }

    async fn generate(url: &str, body: serde_json::Value) -> (u16, serde_json::Value) {
        let response = reqwest::Client::new()
            .post(format!("{url}/api/generate"))
            .json(&body)
            .send()
            .await
            .unwrap();
        (response.status().as_u16(), response.json().await.unwrap())
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn generate_needs_a_model() {
        if !enabled() {
            eprintln!("skipped: set VOICE_ENGINE_MODEL_TESTS=1");
            return;
        }
        let url = start_with_llm(None).await;
        let (status, body) = generate(&url, serde_json::json!({"prompt": "a:", "raw": true})).await;
        assert_eq!(status, 503, "{body}");
        assert!(body["error"].as_str().unwrap().contains("--llm-model"));
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn answers_ollama_raw_generate_requests() {
        let Some(model_path) = llm_model().filter(|_| enabled()) else {
            eprintln!("skipped: set VOICE_ENGINE_MODEL_TESTS=1 and VOICE_ENGINE_LLM_MODEL");
            return;
        };
        let url = start_with_llm(Some(model_path)).await;
        let prompt = "juja: yo tout le monde\njuja: vous faites quoi ce soir ?\nfeunboy:";
        let request = |options: serde_json::Value| serde_json::json!({"model": "luciole", "prompt": prompt, "raw": true, "stream": false, "options": options});

        // As the bot asks: one line, at most 64 tokens.
        let (status, body) = generate(
            &url,
            request(serde_json::json!({"num_predict": 64, "stop": ["\n"], "seed": 7})),
        )
        .await;
        assert_eq!(status, 200, "{body}");
        assert_eq!(body["model"], "luciole");
        assert_eq!(body["done"], true);
        let text = body["response"].as_str().unwrap();
        assert!(!text.contains('\n'), "{text:?}");
        assert!(body["prompt_eval_count"].as_u64().unwrap() > 5, "{body}");
        let reason = body["done_reason"].as_str().unwrap();
        assert!(reason == "stop" || reason == "length", "{body}");

        // A seed gives the same reply again.
        let (_, again) = generate(
            &url,
            request(serde_json::json!({"num_predict": 64, "stop": ["\n"], "seed": 7})),
        )
        .await;
        assert_eq!(again["response"], body["response"]);

        // num_predict caps the reply and says so.
        let (_, short) = generate(
            &url,
            request(serde_json::json!({"num_predict": 2, "stop": [], "seed": 7})),
        )
        .await;
        assert!(short["eval_count"].as_u64().unwrap() <= 2, "{short}");
        if short["eval_count"] == 2 {
            assert_eq!(short["done_reason"], "length", "{short}");
        }

        for (body, needle) in [
            (
                serde_json::json!({"prompt": prompt, "raw": true, "stream": true}),
                "streaming",
            ),
            (serde_json::json!({"prompt": prompt}), "raw"),
        ] {
            let (status, answer) = generate(&url, body).await;
            assert_eq!(status, 400, "{answer}");
            assert!(
                answer["error"].as_str().unwrap().contains(needle),
                "{answer}"
            );
        }
    }
}
