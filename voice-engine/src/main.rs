//! disgoroq's voice engine: Kyutai Pocket TTS on the CPU, served over HTTP to the Go bot.
//! See docs/voice-engine.md for the architecture and VENDORED.md for the vendored model code.

mod api;
mod bench;
mod llm;
mod loudness;
mod normalize;
mod omnivoice;
mod pcm;
mod stt;
mod voices;

// Vendored from kyutai-labs/pocket-tts rust/ (MIT); parts the engine does not call stay as they
// are, so that the files can be refreshed from upstream as a whole.
#[allow(dead_code)]
mod audio;
#[allow(dead_code)]
mod config;
#[allow(dead_code)]
mod defaults;
#[allow(dead_code)]
mod download;
#[allow(dead_code)]
mod logging;
#[allow(dead_code)]
mod model;
#[allow(dead_code)]
mod rng;
#[allow(dead_code)]
mod text;
#[allow(dead_code)]
mod tokenizer;
#[allow(dead_code)]
mod weights;

use anyhow::Result;
use clap::{Args, Parser, Subcommand};
use config::Config;
use model::{LoadOptions, TtsModel};
use rng::Temperature;
use std::path::PathBuf;
use std::process::ExitCode;
use std::sync::Arc;

/// f32 weights on the CPU: int8 was not measured to help on msi.
pub type Backend = xn::Unquantized<f32, xn::CpuDevice>;

/// Threads for the tensor operations unless `RAYON_NUM_THREADS` says otherwise; upstream found
/// four fastest, ahead of two and eight.
const DEFAULT_NUM_THREADS: usize = 4;

#[derive(Parser)]
#[command(
    name = "voice-engine",
    version,
    about = "disgoroq's voice engine (Pocket TTS)"
)]
struct Cli {
    #[command(subcommand)]
    command: Command,
}

#[derive(Subcommand)]
enum Command {
    /// Serve the HTTP API to the bot.
    Serve(Box<ServeArgs>),
    /// Time to first audio and real-time factor on fixed French sentences.
    Bench(BenchArgs),
    /// Clone a voice from an audio clip into a .safetensors voice file (needs the gated
    /// kyutai/pocket-tts weights and the speaker's consent).
    ExportVoice(ExportVoiceArgs),
}

#[derive(Args)]
struct ModelArgs {
    /// Pocket TTS language model, one of the vendored configs.
    #[arg(long, env = "VOICE_ENGINE_LANGUAGE", default_value = "french")]
    language: String,
    /// Variance of the noise each speech frame is drawn from, 0 to 2: higher sounds livelier,
    /// lower flatter. The model's own default when not set (or empty).
    #[arg(long, env = "VOICE_ENGINE_TTS_TEMPERATURE", value_parser = optional_temperature,
          default_value = "", hide_default_value = true)]
    tts_temperature: OptionalTemperature,
    /// Flow steps per speech frame: more may sound cleaner, each one costs time.
    #[arg(long, env = "VOICE_ENGINE_TTS_DECODE_STEPS", default_value_t = defaults::DEFAULT_SAMPLER_DECODE_STEPS as u16,
          value_parser = clap::value_parser!(u16).range(1..=64))]
    tts_decode_steps: u16,
    /// Bound on each noise value, which trims rare extreme draws; none when not set.
    #[arg(long, env = "VOICE_ENGINE_TTS_NOISE_CLAMP", value_parser = positive_number)]
    tts_noise_clamp: Option<f32>,
    /// End-of-speech threshold; the model config's when not set.
    #[arg(
        long,
        env = "VOICE_ENGINE_TTS_EOS_THRESHOLD",
        allow_negative_numbers = true,
        value_parser = finite_number
    )]
    tts_eos_threshold: Option<f32>,
}

#[derive(Args)]
struct ServeArgs {
    #[command(flatten)]
    model: ModelArgs,
    /// Directory of <name>.safetensors voice files, all loaded at start, then followed: new,
    /// rewritten and removed files are picked up without a restart.
    #[arg(long, env = "VOICE_ENGINE_VOICES_DIR")]
    voices_dir: PathBuf,
    /// Loudness every voice is brought to, in LUFS (each voice gets a gain at load time).
    #[arg(long, env = "VOICE_ENGINE_LOUDNESS", default_value_t = loudness::DEFAULT_TARGET_LUFS, allow_negative_numbers = true)]
    loudness: f32,
    /// How often the voices directory is looked at, in milliseconds; 0 turns it off.
    #[arg(long, env = "VOICE_ENGINE_VOICES_POLL_MS", default_value_t = 2000)]
    voices_poll_ms: u64,
    /// Voice used when a request names none; the first voice by name when not set (or empty).
    #[arg(long, env = "VOICE_ENGINE_DEFAULT_VOICE")]
    default_voice: Option<String>,
    #[arg(long, env = "VOICE_ENGINE_HOST", default_value = "127.0.0.1")]
    host: String,
    #[arg(long, env = "VOICE_ENGINE_PORT", default_value_t = 8890)]
    port: u16,
    /// Speech-to-text model directory (model.int8.onnx and tokens.txt, from
    /// stt-export/export_linagora_ctc.py). Without it the engine only speaks.
    #[arg(long, env = "VOICE_ENGINE_STT_DIR", value_parser = optional_path, default_value = "", hide_default_value = true)]
    stt_dir: OptionalPath,
    /// The chat-log model (Luciole) as a GGUF file, served on the Ollama-compatible
    /// /api/generate. Without it the engine only speaks and listens.
    #[arg(long, env = "VOICE_ENGINE_LLM_MODEL", value_parser = optional_path, default_value = "", hide_default_value = true)]
    llm_model: OptionalPath,
    /// Model layers on the GPU (0: CPU only).
    #[arg(long, env = "VOICE_ENGINE_LLM_GPU_LAYERS", default_value_t = 99)]
    llm_gpu_layers: u32,
    /// Context size in tokens (Luciole's Modelfile: 1024); at least 64.
    #[arg(long, env = "VOICE_ENGINE_LLM_CTX", default_value_t = 1024,
          value_parser = clap::value_parser!(u32).range(64..))]
    llm_ctx: u32,
    /// CPU threads of the speech-to-text model.
    #[arg(long, env = "VOICE_ENGINE_STT_THREADS", default_value_t = 4)]
    stt_threads: i32,
    #[command(flatten)]
    omni: OmniArgs,
}

/// OmniVoice voices, spoken by omnivoice.cpp's tts-server run as a child process while needed.
#[derive(Args)]
struct OmniArgs {
    /// omnivoice.cpp's tts-server binary. Without it there are no OmniVoice voices.
    #[arg(long, env = "VOICE_ENGINE_OMNIVOICE_SERVER", value_parser = optional_path,
          default_value = "", hide_default_value = true)]
    omnivoice_server: OptionalPath,
    /// OmniVoice base model GGUF (Q8_0 suits a GTX 1060).
    #[arg(long, env = "VOICE_ENGINE_OMNIVOICE_MODEL", value_parser = optional_path,
          default_value = "", hide_default_value = true)]
    omnivoice_model: OptionalPath,
    /// OmniVoice codec GGUF (omnivoice-tokenizer-F32.gguf).
    #[arg(long, env = "VOICE_ENGINE_OMNIVOICE_CODEC", value_parser = optional_path,
          default_value = "", hide_default_value = true)]
    omnivoice_codec: OptionalPath,
    /// Directory of OmniVoice voices: <name>.wav (10 to 20 s of the speaker) and its
    /// transcript <name>.txt.
    #[arg(
        long = "omnivoice-voices-dir",
        env = "VOICE_ENGINE_OMNIVOICE_VOICES_DIR",
        default_value = "omnivoices"
    )]
    omnivoice_voices_dir: PathBuf,
    /// Loopback port of the server.
    #[arg(
        long = "omnivoice-port",
        env = "VOICE_ENGINE_OMNIVOICE_PORT",
        default_value_t = 8896
    )]
    omnivoice_port: u16,
    /// MaskGIT steps per piece of a reply (more is slower and a little cleaner).
    #[arg(long, env = "VOICE_ENGINE_OMNIVOICE_STEPS", default_value_t = 32,
          value_parser = clap::value_parser!(u8).range(1..=64))]
    omnivoice_steps: u8,
    /// MaskGIT steps of a reply's first piece, so that the voice starts sooner.
    #[arg(long, env = "VOICE_ENGINE_OMNIVOICE_FIRST_STEPS", default_value_t = 16,
          value_parser = clap::value_parser!(u8).range(1..=64))]
    omnivoice_first_steps: u8,
    /// The server stops after this many seconds without a prepare or speech, freeing the GPU.
    #[arg(
        long = "omnivoice-idle-secs",
        env = "VOICE_ENGINE_OMNIVOICE_IDLE_SECS",
        default_value_t = 900
    )]
    omnivoice_idle_secs: u64,
}

impl OmniArgs {
    /// The OmniVoice config, or None without a server binary.
    fn config(&self, target_lufs: f32) -> Result<Option<omnivoice::OmniConfig>> {
        let Some(server) = self.omnivoice_server.0.clone() else {
            return Ok(None);
        };
        let (Some(model), Some(codec)) = (
            self.omnivoice_model.0.clone(),
            self.omnivoice_codec.0.clone(),
        ) else {
            anyhow::bail!("--omnivoice-server needs --omnivoice-model and --omnivoice-codec")
        };
        Ok(Some(omnivoice::OmniConfig {
            server,
            model,
            codec,
            voices_dir: self.omnivoice_voices_dir.clone(),
            port: self.omnivoice_port,
            steps: self.omnivoice_steps,
            first_steps: self.omnivoice_first_steps,
            idle: std::time::Duration::from_secs(self.omnivoice_idle_secs),
            target_lufs,
        }))
    }
}

#[derive(Args)]
struct BenchArgs {
    #[command(flatten)]
    model: ModelArgs,
    /// A .safetensors voice file, or a Pocket TTS catalog voice.
    #[arg(long, default_value = "estelle")]
    voice: String,
    #[arg(long, default_value_t = 3)]
    runs: usize,
    /// Write the first run's audio there, to listen to it.
    #[arg(long)]
    out_dir: Option<PathBuf>,
}

#[derive(Args)]
struct ExportVoiceArgs {
    #[command(flatten)]
    model: ModelArgs,
    /// Audio clip of the voice (10 to 30 seconds of clean speech).
    audio_path: String,
    /// The .safetensors file to write.
    export_path: PathBuf,
}

/// A path option that an empty value leaves unset, as Compose's `${VAR:-}` passes one. (Clap's
/// own path parser refuses an empty value, so the engine would not start.)
#[derive(Clone)]
struct OptionalPath(Option<PathBuf>);

fn optional_path(value: &str) -> Result<OptionalPath, std::convert::Infallible> {
    Ok(OptionalPath(
        (!value.is_empty()).then(|| PathBuf::from(value)),
    ))
}

/// A TTS temperature, or none for the model's default; Compose passes `${VAR:-}` as "".
#[derive(Clone, Copy)]
struct OptionalTemperature(Option<Temperature>);

fn optional_temperature(value: &str) -> Result<OptionalTemperature, String> {
    if value.is_empty() {
        return Ok(OptionalTemperature(None));
    }
    let number = value
        .parse::<f32>()
        .map_err(|_| format!("{value:?} is not a number"))?;
    Temperature::new(number).map(|t| OptionalTemperature(Some(t)))
}

fn finite_number(value: &str) -> Result<f32, String> {
    match value.parse::<f32>() {
        Ok(number) if number.is_finite() => Ok(number),
        _ => Err(format!("{value:?} is not a finite number")),
    }
}

fn positive_number(value: &str) -> Result<f32, String> {
    match value.parse::<f32>() {
        Ok(number) if number.is_finite() && number > 0.0 => Ok(number),
        _ => Err(format!("{value:?} is not a positive number")),
    }
}

fn load_model(args: &ModelArgs) -> Result<TtsModel<Backend>> {
    let (config, origin) = Config::load(Some(&args.language), None)?;
    let options = LoadOptions {
        temperature: args.tts_temperature.0,
        sampler_decode_steps: args.tts_decode_steps.into(),
        noise_clamp: args.tts_noise_clamp,
        eos_threshold: args.tts_eos_threshold,
    };
    let model = TtsModel::load(config, origin, &options)?;
    log::info!(
        "Pocket TTS {}, default temperature {}",
        args.language,
        model.default_temperature.get()
    );
    Ok(model)
}

fn serve(args: ServeArgs) -> Result<()> {
    let model = load_model(&args.model)?;
    let default_voice = args
        .default_voice
        .as_deref()
        .filter(|name| !name.is_empty());
    let voice_dir = voices::VoiceDir::open(&args.voices_dir, default_voice, |path| {
        api::load_voice(&model, path, args.loudness)
    })?;
    let voices = voice_dir.voices()?;
    let stt = args
        .stt_dir
        .0
        .as_deref()
        .map(|dir| stt::Stt::load(dir, args.stt_threads))
        .transpose()?;
    let llm = args
        .llm_model
        .0
        .clone()
        .map(|model_path| {
            llm::Llm::start(llm::LlmConfig {
                model_path,
                n_ctx: args.llm_ctx,
                gpu_layers: args.llm_gpu_layers,
                threads: DEFAULT_NUM_THREADS as i32,
            })
        })
        .transpose()?;
    let omni = args.omni.config(args.loudness)?.map(|config| {
        let omni = Arc::new(omnivoice::Omni::new(config));
        log::info!("OmniVoice voices: {:?}", omni.voice_names());
        omni
    });
    let mut engine = api::Engine::new(model, voices, stt, args.loudness, llm);
    if let Some(omni) = &omni {
        engine = engine.with_omni(omni.clone());
    }
    let engine = Arc::new(engine);
    let runtime = tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .build()?;
    runtime.block_on(async move {
        let listener = tokio::net::TcpListener::bind((args.host.as_str(), args.port)).await?;
        log::info!("Serving on http://{}", listener.local_addr()?);
        if let Some(omni) = omni {
            tokio::spawn(omni.watch_idle());
        }
        if args.voices_poll_ms > 0 {
            let every = std::time::Duration::from_millis(args.voices_poll_ms);
            tokio::spawn(engine.clone().watch_voices(voice_dir, every));
        }
        axum::serve(listener, api::router(engine))
            .with_graceful_shutdown(async {
                let _ = tokio::signal::ctrl_c().await;
            })
            .await?;
        Ok(())
    })
}

fn bench(args: BenchArgs) -> Result<()> {
    let model = load_model(&args.model)?;
    let voice = model.get_state_for_audio_prompt(&args.voice, false)?;
    bench::run(&model, &voice, args.runs.max(1), args.out_dir.as_deref())
}

fn export_voice(args: ExportVoiceArgs) -> Result<()> {
    let model = load_model(&args.model)?;
    let voice = model.get_state_for_audio_prompt(&args.audio_path, true)?;
    voice.export(&args.export_path)?;
    log::info!("Voice written to {}", args.export_path.display());
    Ok(())
}

fn main() -> ExitCode {
    let cli = Cli::parse();
    logging::init(matches!(cli.command, Command::Bench(_)));
    if std::env::var_os("RAYON_NUM_THREADS").is_none() {
        let cpus = std::thread::available_parallelism().map_or(1, |n| n.get());
        xn::set_num_threads(DEFAULT_NUM_THREADS.min(cpus));
    }
    let result = match cli.command {
        Command::Serve(args) => serve(*args),
        Command::Bench(args) => bench(args),
        Command::ExportVoice(args) => export_voice(args),
    };
    match result {
        Ok(()) => ExitCode::SUCCESS,
        Err(e) => {
            log::error!("{e:#}");
            ExitCode::FAILURE
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn serve_args(extra: &[&str]) -> ServeArgs {
        let argv = ["voice-engine", "serve", "--voices-dir", "voices"];
        let cli = Cli::try_parse_from(argv.iter().chain(extra)).expect("arguments parse");
        match cli.command {
            Command::Serve(args) => *args,
            _ => unreachable!("parsed a serve command"),
        }
    }

    // Compose passes `${VAR:-}` as an empty value: the model stays off instead of failing to start.
    #[test]
    fn omnivoice_is_off_without_a_server_and_needs_its_models() {
        assert!(serve_args(&[]).omni.config(-16.0).unwrap().is_none());
        assert!(
            serve_args(&["--omnivoice-server", ""])
                .omni
                .config(-16.0)
                .unwrap()
                .is_none()
        );
        assert!(
            serve_args(&["--omnivoice-server", "tts-server"])
                .omni
                .config(-16.0)
                .is_err()
        );
        let config = serve_args(&[
            "--omnivoice-server",
            "tts-server",
            "--omnivoice-model",
            "m.gguf",
            "--omnivoice-codec",
            "c.gguf",
        ])
        .omni
        .config(-16.0)
        .unwrap()
        .expect("configured");
        assert_eq!(
            (config.steps, config.first_steps, config.port),
            (32, 16, 8896)
        );
        // Its options sit beside the engine's own --voices-dir and --port.
        let args = serve_args(&[
            "--port",
            "9000",
            "--omnivoice-server",
            "s",
            "--omnivoice-model",
            "m",
            "--omnivoice-codec",
            "c",
            "--omnivoice-voices-dir",
            "omni",
            "--omnivoice-port",
            "9001",
        ]);
        let config = args.omni.config(-16.0).unwrap().expect("configured");
        assert_eq!((args.port, config.port), (9000, 9001));
        assert_eq!(args.voices_dir, std::path::PathBuf::from("voices"));
        assert_eq!(config.voices_dir, std::path::PathBuf::from("omni"));
        let argv = [
            "voice-engine",
            "serve",
            "--voices-dir",
            "v",
            "--omnivoice-first-steps",
        ];
        for bad in ["0", "65"] {
            assert!(
                Cli::try_parse_from(argv.iter().chain(&[bad])).is_err(),
                "{bad} steps accepted"
            );
        }
    }

    #[test]
    fn empty_model_paths_leave_the_models_off() {
        let args = serve_args(&["--stt-dir", "", "--llm-model", ""]);
        assert!(args.stt_dir.0.is_none());
        assert!(args.llm_model.0.is_none());
    }

    // A context under two tokens crashed the model thread on the first request.
    #[test]
    fn a_tiny_context_is_refused_at_start() {
        let argv = ["voice-engine", "serve", "--voices-dir", "v", "--llm-ctx"];
        assert!(Cli::try_parse_from(argv.iter().chain(&["1"])).is_err());
        assert!(Cli::try_parse_from(argv.iter().chain(&["1024"])).is_ok());
    }

    #[test]
    fn the_sampler_settings_are_bounded() {
        let model = serve_args(&[]).model;
        assert_eq!(model.tts_decode_steps, 1);
        assert_eq!(
            (model.tts_noise_clamp, model.tts_eos_threshold),
            (None, None)
        );
        let model = serve_args(&[
            "--tts-decode-steps",
            "4",
            "--tts-noise-clamp",
            "2",
            "--tts-eos-threshold",
            "-3",
        ])
        .model;
        assert_eq!(model.tts_decode_steps, 4);
        assert_eq!(
            (model.tts_noise_clamp, model.tts_eos_threshold),
            (Some(2.0), Some(-3.0))
        );
        let argv = ["voice-engine", "serve", "--voices-dir", "v"];
        for bad in [
            ["--tts-decode-steps", "0"],
            ["--tts-decode-steps", "65"],
            ["--tts-noise-clamp", "0"],
            ["--tts-noise-clamp", "-1"],
            ["--tts-noise-clamp", "inf"],
            ["--tts-eos-threshold", "NaN"],
        ] {
            assert!(
                Cli::try_parse_from(argv.iter().chain(&bad)).is_err(),
                "{bad:?} was accepted"
            );
        }
    }

    #[test]
    fn the_tts_temperature_is_optional_and_bounded() {
        assert_eq!(serve_args(&[]).model.tts_temperature.0, None);
        assert_eq!(
            serve_args(&["--tts-temperature", ""])
                .model
                .tts_temperature
                .0,
            None
        );
        assert_eq!(
            serve_args(&["--tts-temperature", "0.7"])
                .model
                .tts_temperature
                .0,
            Temperature::new(0.7).ok()
        );
        let argv = [
            "voice-engine",
            "serve",
            "--voices-dir",
            "v",
            "--tts-temperature",
        ];
        for bad in ["-0.1", "2.5", "NaN", "chaud"] {
            assert!(
                Cli::try_parse_from(argv.iter().chain(&[bad])).is_err(),
                "{bad}"
            );
        }
    }

    #[test]
    fn model_paths_are_kept() {
        let args = serve_args(&["--stt-dir", "/stt/a", "--llm-model", "/llm/b.gguf"]);
        assert_eq!(args.stt_dir.0, Some(PathBuf::from("/stt/a")));
        assert_eq!(args.llm_model.0, Some(PathBuf::from("/llm/b.gguf")));
    }
}
