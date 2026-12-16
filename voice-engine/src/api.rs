//! The HTTP API the Go bot calls.
//!
//! - `GET /health`: `{"sample_rate", "voices", "default_voice"}`.
//! - `POST /v1/tts` with `{"text", "voice"?}`: raw PCM (s16le, mono, at `sample_rate`),
//!   streamed as it is generated; the text is normalized first (numbers in words). 400 with `{"error"}` on a bad request. Generations run one at
//!   a time; a client that disconnects stops its generation.

use crate::Backend;
use crate::defaults::MAX_TOKEN_PER_CHUNK;
use crate::model::TtsModel;
use crate::pcm::f32_to_s16le;
use crate::voices::Voices;
use axum::body::{Body, Bytes};
use axum::extract::State;
use axum::extract::rejection::JsonRejection;
use axum::http::{StatusCode, header};
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post};
use axum::{Json, Router};
use serde::{Deserialize, Serialize};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};

/// Longer texts are refused: the bot caps its replies well below this.
pub const MAX_TEXT_CHARS: usize = 4000;

pub struct Engine {
    model: TtsModel<Backend>,
    voices: Voices<Backend>,
    /// One generation at a time: they share the CPU threads.
    generation: Mutex<()>,
}

impl Engine {
    pub fn new(model: TtsModel<Backend>, voices: Voices<Backend>) -> Self {
        Self {
            model,
            voices,
            generation: Mutex::new(()),
        }
    }
}

pub fn router(engine: Arc<Engine>) -> Router {
    Router::new()
        .route("/health", get(health))
        .route("/v1/tts", post(tts))
        .with_state(engine)
}

#[derive(Serialize, Deserialize, Debug)]
pub struct Health {
    pub sample_rate: usize,
    pub voices: Vec<String>,
    pub default_voice: String,
}

#[derive(Deserialize)]
struct TtsRequest {
    text: String,
    #[serde(default)]
    voice: Option<String>,
}

fn bad_request(message: impl Into<String>) -> Response {
    (
        StatusCode::BAD_REQUEST,
        Json(serde_json::json!({ "error": message.into() })),
    )
        .into_response()
}

async fn health(State(engine): State<Arc<Engine>>) -> Json<Health> {
    Json(Health {
        sample_rate: engine.model.sample_rate(),
        voices: engine
            .voices
            .names()
            .into_iter()
            .map(String::from)
            .collect(),
        default_voice: engine.voices.default_name().to_string(),
    })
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
    let Some(voice) = engine.voices.get(request.voice.as_deref()) else {
        return bad_request(format!(
            "unknown voice {:?}, available: {:?}",
            request.voice.unwrap_or_default(),
            engine.voices.names()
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
        let mut on_chunk = |pcm: &[f32]| -> anyhow::Result<()> {
            if tx
                .blocking_send(Ok(Bytes::from(f32_to_s16le(pcm))))
                .is_err()
            {
                stop.store(true, Ordering::Relaxed);
                anyhow::bail!("client disconnected")
            }
            Ok(())
        };
        let result = engine.model.generate_audio_stream(
            &voice,
            &text,
            MAX_TOKEN_PER_CHUNK,
            None,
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

    fn enabled() -> bool {
        std::env::var_os("VOICE_ENGINE_MODEL_TESTS").is_some()
    }

    async fn start() -> String {
        let engine = tokio::task::spawn_blocking(|| {
            let (config, origin) = crate::config::Config::load(Some("french"), None).unwrap();
            let model =
                TtsModel::load(config, origin, &crate::model::LoadOptions::default()).unwrap();
            let voice = model.get_state_for_audio_prompt("estelle", false).unwrap();
            let voices = Voices::new(vec![("estelle".to_string(), voice)], "estelle").unwrap();
            Arc::new(Engine::new(model, voices))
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
}
