//! Speech to text: the CTC head of LINAGORA's French FastConformer (115M), exported to ONNX by
//! stt-export/export_linagora_ctc.py and run with sherpa-onnx on the CPU.
//!
//! The model is not a streaming one; `Utterance` makes it look like one by transcribing the
//! growing audio again every `PARTIAL_EVERY`, which is cheap for a model this size on
//! utterances of a few seconds, and once more at the end for the final text.

use anyhow::{Context, Result, bail};
use sherpa_onnx::{OfflineNemoEncDecCtcModelConfig, OfflineRecognizer, OfflineRecognizerConfig};
use std::path::Path;
use std::time::{Duration, Instant};

/// The model's input rate.
pub const SAMPLE_RATE: usize = 16_000;
/// New audio before another partial transcription.
pub const PARTIAL_EVERY: Duration = Duration::from_millis(400);
/// An utterance is cut there: longer audio makes every partial slower.
pub const MAX_UTTERANCE: Duration = Duration::from_secs(30);
/// One 25 ms feature frame. Shorter audio gives the model an empty input, on which ONNX Runtime
/// throws an exception that aborts the whole process.
const MIN_SAMPLES: usize = SAMPLE_RATE / 40;

pub struct Stt {
    recognizer: OfflineRecognizer,
}

impl Stt {
    /// Loads `<dir>/model.int8.onnx` (or `model.onnx`) and `<dir>/tokens.txt`.
    pub fn load(dir: &Path, num_threads: i32) -> Result<Self> {
        let model = ["model.int8.onnx", "model.onnx"]
            .iter()
            .map(|name| dir.join(name))
            .find(|path| path.is_file())
            .with_context(|| {
                format!(
                    "no model.int8.onnx or model.onnx in {}: export it with `make stt-model`",
                    dir.display()
                )
            })?;
        let tokens = dir.join("tokens.txt");
        if !tokens.is_file() {
            bail!("no tokens.txt in {}", dir.display())
        }
        let mut config = OfflineRecognizerConfig::default();
        config.model_config.nemo_ctc = OfflineNemoEncDecCtcModelConfig {
            model: Some(model.to_string_lossy().into_owned()),
        };
        config.model_config.tokens = Some(tokens.to_string_lossy().into_owned());
        config.model_config.num_threads = num_threads;
        config.model_config.provider = Some("cpu".into());
        let recognizer = OfflineRecognizer::create(&config)
            .with_context(|| format!("cannot load the STT model {}", model.display()))?;
        log::info!("Loaded STT model {}", model.display());
        Ok(Self { recognizer })
    }

    /// Transcribes mono samples at `SAMPLE_RATE`, in [-1, 1].
    pub fn transcribe(&self, samples: &[f32]) -> String {
        if samples.len() < MIN_SAMPLES {
            return String::new();
        }
        let stream = self.recognizer.create_stream();
        stream.accept_waveform(SAMPLE_RATE as i32, samples);
        self.recognizer.decode(&stream);
        stream
            .get_result()
            .map(|result| result.text.trim().to_string())
            .unwrap_or_default()
    }
}

/// The audio of one utterance as it arrives, and when it was last transcribed.
#[derive(Default)]
pub struct Utterance {
    samples: Vec<f32>,
    transcribed: usize,
    /// The first byte of a sample that the next message completes.
    odd: Option<u8>,
}

impl Utterance {
    /// Appends s16le PCM at `SAMPLE_RATE`. A message may end in the middle of a sample: its last
    /// byte waits for the next message.
    pub fn push_pcm(&mut self, bytes: &[u8]) {
        let mut bytes = bytes;
        if let (Some(low), Some((&high, rest))) = (self.odd, bytes.split_first()) {
            self.samples.push(sample([low, high]));
            self.odd = None;
            bytes = rest;
        }
        let (pairs, rest) = bytes.as_chunks::<2>();
        self.samples.extend(pairs.iter().map(|&b| sample(b)));
        if let Some(&byte) = rest.first() {
            self.odd = Some(byte);
        }
    }

    pub fn duration(&self) -> Duration {
        Duration::from_secs_f64(self.samples.len() as f64 / SAMPLE_RATE as f64)
    }

    pub fn is_full(&self) -> bool {
        self.duration() >= MAX_UTTERANCE
    }

    /// Whether enough new audio came in since the last transcription for a new partial.
    pub fn wants_partial(&self) -> bool {
        let new = self.samples.len() - self.transcribed;
        new as f64 >= PARTIAL_EVERY.as_secs_f64() * SAMPLE_RATE as f64
    }

    /// The audio so far, marked as transcribed.
    pub fn snapshot(&mut self) -> Vec<f32> {
        self.transcribed = self.samples.len();
        self.samples.clone()
    }

    /// The audio so far, cut there while the stream goes on (the 30 s limit): a byte waiting for
    /// the rest of its sample stays for the next message.
    pub fn take(&mut self) -> Vec<f32> {
        self.transcribed = 0;
        std::mem::take(&mut self.samples)
    }

    /// The whole utterance at its end: nothing carries over to the next one.
    pub fn finish(&mut self) -> Vec<f32> {
        self.odd = None;
        self.take()
    }
}

fn sample(bytes: [u8; 2]) -> f32 {
    i16::from_le_bytes(bytes) as f32 / 32768.0
}

/// A transcription and the time it took.
pub fn timed(stt: &Stt, samples: &[f32]) -> (String, Duration) {
    let start = Instant::now();
    let text = stt.transcribe(samples);
    (text, start.elapsed())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn partials_come_every_400_ms_of_new_audio() {
        let mut utterance = Utterance::default();
        let chunk = vec![0u8; SAMPLE_RATE / 10 * 2]; // 100 ms
        for _ in 0..3 {
            utterance.push_pcm(&chunk);
        }
        assert!(!utterance.wants_partial());
        utterance.push_pcm(&chunk);
        assert!(utterance.wants_partial());
        assert_eq!(utterance.snapshot().len(), SAMPLE_RATE * 4 / 10);
        assert!(!utterance.wants_partial());
        assert_eq!(utterance.take().len(), SAMPLE_RATE * 4 / 10);
        assert_eq!(utterance.duration(), Duration::ZERO);
    }

    #[test]
    fn pcm_is_scaled_to_unit_range() {
        let mut utterance = Utterance::default();
        utterance.push_pcm(&[0x00, 0x80, 0xff, 0x7f]);
        assert_eq!(utterance.finish(), vec![-1.0, 32767.0 / 32768.0]);
    }

    #[test]
    fn a_sample_split_across_messages_is_kept() {
        let mut utterance = Utterance::default();
        utterance.push_pcm(&[0x00, 0x80, 0xff]);
        utterance.push_pcm(&[0x7f, 0x00]);
        utterance.push_pcm(&[0x40]);
        assert_eq!(utterance.finish(), vec![-1.0, 32767.0 / 32768.0, 0.5]);
        // A byte left over from a finished utterance does not leak into the next.
        utterance.push_pcm(&[0x01]);
        utterance.finish();
        utterance.push_pcm(&[0x00, 0x40]);
        assert_eq!(utterance.finish(), vec![0.5]);
        // A cut in the middle of the stream keeps it: the next message completes the sample.
        utterance.push_pcm(&[0x00, 0x80, 0x00]);
        assert_eq!(utterance.take(), vec![-1.0]);
        utterance.push_pcm(&[0x40]);
        assert_eq!(utterance.finish(), vec![0.5]);
    }
}

#[cfg(test)]
mod model_tests {
    use super::*;

    // A request of a few samples aborted the whole engine (ONNX Runtime throws on an input of
    // no frames, and the exception ends the process). Needs the model: VOICE_ENGINE_STT_DIR.
    #[test]
    fn audio_too_short_for_a_frame_gives_no_text() {
        let Some(dir) = std::env::var_os("VOICE_ENGINE_STT_DIR") else {
            eprintln!("skipped: set VOICE_ENGINE_STT_DIR");
            return;
        };
        let stt = Stt::load(Path::new(&dir), 1).unwrap();
        for len in [1, 100, MIN_SAMPLES - 1] {
            assert_eq!(stt.transcribe(&vec![0.0; len]), "", "{len} samples");
        }
        // From one frame on, the model runs (and may hear a word in silence): it must not abort.
        for len in [MIN_SAMPLES, MIN_SAMPLES + 1, 640, 800, 1600] {
            stt.transcribe(&vec![0.0; len]);
        }
    }
}
