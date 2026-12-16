//! Luciole inside the engine (milestone 2 of docs/voice-engine.md): a GGUF chat-log model run
//! with llama.cpp, answering the raw `/api/generate` requests the bot already sends Ollama, so
//! that `ai.ollama.url` can point here and the bot keeps building its prompts as it does.
//!
//! One thread owns the model and its context; requests take turns, each from an empty context.
//! Sampling follows Ollama's order (repeat penalties, top_k, top_p, temperature, then a random
//! draw), with Luciole's Modelfile values as defaults.

use anyhow::{Context, Result, bail};
use llama_cpp_2::context::params::LlamaContextParams;
use llama_cpp_2::llama_backend::LlamaBackend;
use llama_cpp_2::llama_batch::LlamaBatch;
use llama_cpp_2::model::LlamaModel;
use llama_cpp_2::model::params::LlamaModelParams;
use llama_cpp_2::sampling::LlamaSampler;
use std::num::NonZeroU32;
use std::path::PathBuf;
use std::sync::mpsc;
use std::time::Instant;

/// Luciole's Modelfile parameters, which a request may override.
#[derive(Clone, Debug)]
pub struct Sampling {
    pub temperature: f32,
    pub top_k: i32,
    pub top_p: f32,
    pub repeat_penalty: f32,
    /// Tokens the repeat penalty looks back on (Ollama's repeat_last_n default).
    pub repeat_last_n: i32,
    pub stop: Vec<String>,
}

impl Default for Sampling {
    fn default() -> Self {
        Self {
            temperature: 0.9,
            top_k: 50,
            top_p: 0.95,
            repeat_penalty: 1.1,
            repeat_last_n: 64,
            stop: vec!["\n".to_string()],
        }
    }
}

#[derive(Clone, Debug)]
pub struct GenerateRequest {
    pub prompt: String,
    pub max_tokens: usize,
    pub sampling: Sampling,
    pub seed: Option<u32>,
}

#[derive(Debug, PartialEq)]
pub enum DoneReason {
    /// The model ended its turn, or a stop sequence came.
    Stop,
    /// `max_tokens` were generated.
    Length,
}

#[derive(Debug)]
pub struct Generated {
    pub text: String,
    pub done_reason: DoneReason,
    pub prompt_tokens: usize,
    pub completion_tokens: usize,
}

pub struct LlmConfig {
    pub model_path: PathBuf,
    /// Context size in tokens (Luciole's Modelfile: 1024).
    pub n_ctx: u32,
    /// Layers on the GPU; 0 runs on the CPU.
    pub gpu_layers: u32,
    pub threads: i32,
}

struct Job {
    request: GenerateRequest,
    reply: tokio::sync::oneshot::Sender<Result<Generated>>,
}

/// A handle on the model's thread.
pub struct Llm {
    jobs: mpsc::Sender<Job>,
    pub name: String,
}

impl Llm {
    /// Loads the model on its own thread; returns once it is ready, or with the load error.
    pub fn start(config: LlmConfig) -> Result<Self> {
        let name = config
            .model_path
            .file_stem()
            .map(|s| s.to_string_lossy().into_owned())
            .unwrap_or_default();
        let (jobs, receiver) = mpsc::channel::<Job>();
        let (ready_tx, ready_rx) = mpsc::channel::<Result<()>>();
        std::thread::Builder::new()
            .name("llm".into())
            .spawn(move || worker(config, receiver, ready_tx))?;
        ready_rx
            .recv()
            .context("the model thread stopped while loading")??;
        Ok(Self { jobs, name })
    }

    pub async fn generate(&self, request: GenerateRequest) -> Result<Generated> {
        let (reply, answer) = tokio::sync::oneshot::channel();
        self.jobs
            .send(Job { request, reply })
            .map_err(|_| anyhow::anyhow!("the model thread is gone"))?;
        answer
            .await
            .context("the model thread dropped the request")?
    }
}

fn worker(config: LlmConfig, jobs: mpsc::Receiver<Job>, ready: mpsc::Sender<Result<()>>) {
    let loaded = (|| -> Result<_> {
        let backend = LlamaBackend::init()?;
        let params = LlamaModelParams::default().with_n_gpu_layers(config.gpu_layers);
        let model = LlamaModel::load_from_file(&backend, &config.model_path, &params)
            .with_context(|| format!("cannot load {}", config.model_path.display()))?;
        Ok((backend, model))
    })();
    let (backend, model) = match loaded {
        Ok(loaded) => loaded,
        Err(e) => {
            let _ = ready.send(Err(e));
            return;
        }
    };
    let context_params = LlamaContextParams::default()
        .with_n_ctx(NonZeroU32::new(config.n_ctx))
        // The prompt is decoded in one batch of up to the whole context (llama.cpp's default
        // batch stops at 2048 tokens).
        .with_n_batch(config.n_ctx)
        .with_n_threads(config.threads)
        .with_n_threads_batch(config.threads);
    let mut context = match model.new_context(&backend, context_params) {
        Ok(context) => context,
        Err(e) => {
            let _ = ready.send(Err(anyhow::anyhow!("cannot create the model context: {e}")));
            return;
        }
    };
    log::info!(
        "Loaded LLM {} ({} context tokens, {} GPU layers)",
        config.model_path.display(),
        config.n_ctx,
        config.gpu_layers
    );
    let _ = ready.send(Ok(()));
    for job in jobs {
        let result = run(&model, &mut context, config.n_ctx as usize, &job.request);
        let _ = job.reply.send(result);
    }
}

fn run(
    model: &LlamaModel,
    context: &mut llama_cpp_2::context::LlamaContext<'_>,
    n_ctx: usize,
    request: &GenerateRequest,
) -> Result<Generated> {
    let start = Instant::now();
    context.clear_kv_cache();
    let vocab = model.vocab();
    let mut tokens = vocab.tokenize(request.prompt.as_bytes(), vocab.should_add_bos(), false);
    let max_tokens = request.max_tokens.clamp(1, n_ctx / 2);
    // A prompt too long for the context keeps its end, as the chat log's newest lines matter.
    let room = n_ctx - max_tokens;
    if tokens.len() > room {
        let keep_bos = vocab.should_add_bos() as usize;
        let cut = tokens.len() - room + keep_bos;
        tokens.drain(keep_bos..cut);
    }
    if tokens.is_empty() {
        bail!("empty prompt")
    }
    let prompt_tokens = tokens.len();

    let mut batch = LlamaBatch::new(n_ctx, 1);
    for (i, &token) in tokens.iter().enumerate() {
        batch.add(token, i as i32, &[0], i == tokens.len() - 1)?;
    }
    context
        .decode(&mut batch)
        .context("prompt decoding failed")?;

    let sampling = &request.sampling;
    let mut sampler = LlamaSampler::chain_simple([
        LlamaSampler::penalties(
            vocab.n_tokens(),
            sampling.repeat_last_n,
            sampling.repeat_penalty,
            0.0,
            0.0,
        ),
        LlamaSampler::top_k(sampling.top_k),
        LlamaSampler::top_p(sampling.top_p, 1),
        LlamaSampler::temp(sampling.temperature),
        LlamaSampler::dist(request.seed.unwrap_or_else(clock_seed)),
    ]);
    sampler.accept_many(&tokens);

    let mut bytes = Vec::new();
    let mut position = tokens.len() as i32;
    let mut completion_tokens = 0;
    let mut done_reason = DoneReason::Length;
    while completion_tokens < max_tokens {
        let token = sampler.sample(context, batch.n_tokens() - 1);
        sampler.accept(token);
        if vocab.is_eog(token) {
            done_reason = DoneReason::Stop;
            break;
        }
        completion_tokens += 1;
        bytes.extend(vocab.token_to_piece(token, false, None));
        if let Some(end) = stop_index(&bytes, &sampling.stop) {
            bytes.truncate(end);
            done_reason = DoneReason::Stop;
            break;
        }
        batch.clear();
        batch.add(token, position, &[0], true)?;
        position += 1;
        context.decode(&mut batch).context("decoding failed")?;
    }
    let text = String::from_utf8_lossy(&bytes).into_owned();
    log::info!(
        "Generated {completion_tokens} tokens after a {prompt_tokens}-token prompt in {} ms",
        start.elapsed().as_millis()
    );
    Ok(Generated {
        text,
        done_reason,
        prompt_tokens,
        completion_tokens,
    })
}

/// A seed for a request that gives none, as Ollama draws a new one each time.
fn clock_seed() -> u32 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|d| d.subsec_nanos() ^ d.as_secs() as u32)
        .unwrap_or(0)
}

/// Where the generated bytes should end for the first stop sequence they contain. It searches
/// the raw bytes: a piece can end inside a character, and a lossy decoding would widen it and
/// shift every offset after it.
fn stop_index(bytes: &[u8], stops: &[String]) -> Option<usize> {
    stops
        .iter()
        .map(|stop| stop.as_bytes())
        .filter(|stop| !stop.is_empty())
        .filter_map(|stop| bytes.windows(stop.len()).position(|window| window == stop))
        .min()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn stops_at_the_first_stop_sequence() {
        let stops = vec!["\n".to_string(), "juja:".to_string()];
        assert_eq!(stop_index("salut ça va".as_bytes(), &stops), None);
        assert_eq!(stop_index("salut\nça va".as_bytes(), &stops), Some(5));
        assert_eq!(stop_index(b"ok juja: non\n", &stops), Some(3));
        assert_eq!(stop_index(b"rien", &[String::new()]), None);
    }

    // A piece can end inside a character (byte-fallback tokens): the offset must still be the
    // stop's own byte offset, not one in a lossy decoding that widened the partial character.
    #[test]
    fn stops_at_the_raw_byte_offset_after_a_partial_character() {
        let stops = vec!["\n".to_string()];
        assert_eq!(stop_index(b"a\xC3\nsuite", &stops), Some(2));
        assert_eq!(
            stop_index(b"\xE2\x82 juja:", &["juja:".to_string()]),
            Some(3)
        );
    }
}
