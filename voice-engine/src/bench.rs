//! `voice-engine bench`: time to first audio and real-time factor on a fixed set of French
//! sentences, so that runs on the same machine can be compared.

use crate::Backend;
use crate::defaults::MAX_TOKEN_PER_CHUNK;
use crate::model::{TtsModel, VoiceState};
use anyhow::Result;
use std::path::Path;
use std::sync::atomic::AtomicBool;
use std::time::{Duration, Instant};

/// Short replies as the bot gives them, with digits on purpose: they go through the same French
/// normalization as the API's text.
pub const SENTENCES: &[&str] = &[
    "Salut tout le monde !",
    "Bon, j'ai lu vos histoires de croque-monsieur, et franchement, je ne suis pas convaincu.",
    "Rendez-vous ce soir à 21 h, et ne soyez pas en retard cette fois.",
    "Attends, tu veux dire que t'as mangé 3 pizzas et 12 nuggets à 2 heures du matin ?",
];

pub struct Measure {
    pub first_audio: Duration,
    pub total: Duration,
    pub audio_seconds: f64,
}

impl Measure {
    pub fn real_time_factor(&self) -> f64 {
        self.audio_seconds / self.total.as_secs_f64()
    }
}

/// Normalizes and generates `text` as the API does, and times it; the samples are returned
/// for listening.
pub fn measure(
    model: &TtsModel<Backend>,
    voice: &VoiceState<Backend>,
    text: &str,
) -> Result<(Measure, Vec<f32>)> {
    let start = Instant::now();
    let text = crate::normalize::normalize(text);
    let mut first_audio = None;
    let mut samples = Vec::new();
    let mut on_chunk = |pcm: &[f32]| -> Result<()> {
        if first_audio.is_none() && !pcm.is_empty() {
            first_audio = Some(start.elapsed());
        }
        samples.extend_from_slice(pcm);
        Ok(())
    };
    model.generate_audio_stream(
        voice,
        &text,
        MAX_TOKEN_PER_CHUNK,
        None,
        &AtomicBool::new(false),
        &mut on_chunk,
    )?;
    let total = start.elapsed();
    let measure = Measure {
        first_audio: first_audio.unwrap_or(total),
        total,
        audio_seconds: samples.len() as f64 / model.sample_rate() as f64,
    };
    Ok((measure, samples))
}

fn median(mut values: Vec<f64>) -> f64 {
    values.sort_by(|a, b| a.total_cmp(b));
    values[values.len() / 2]
}

pub fn run(
    model: &TtsModel<Backend>,
    voice: &VoiceState<Backend>,
    runs: usize,
    out_dir: Option<&Path>,
) -> Result<()> {
    // A first generation warms the caches and is not counted.
    measure(model, voice, SENTENCES[0])?;
    let mut first_audio_ms = Vec::new();
    let mut factors = Vec::new();
    println!("run  sentence  first_audio_ms  audio_s  total_s  rtf");
    for run in 1..=runs {
        for (i, text) in SENTENCES.iter().enumerate() {
            let (m, samples) = measure(model, voice, text)?;
            println!(
                "{run:>3}  {:>8}  {:>14}  {:>7.2}  {:>7.2}  {:.2}",
                i + 1,
                m.first_audio.as_millis(),
                m.audio_seconds,
                m.total.as_secs_f64(),
                m.real_time_factor()
            );
            first_audio_ms.push(m.first_audio.as_secs_f64() * 1000.0);
            factors.push(m.real_time_factor());
            if let Some(dir) = out_dir
                && run == 1
            {
                std::fs::create_dir_all(dir)?;
                let path = dir.join(format!("bench-{}.wav", i + 1));
                let (sink, seekable) = crate::audio::open_output(&path.to_string_lossy())?;
                let mut writer = crate::audio::StreamingWavWriter::new(
                    sink,
                    model.sample_rate() as u32,
                    seekable,
                );
                writer.write_header_initial()?;
                writer.write_pcm(&samples)?;
                writer.finalize()?;
            }
        }
    }
    println!(
        "median: first audio {:.0} ms, real-time factor {:.2}x",
        median(first_audio_ms),
        median(factors)
    );
    Ok(())
}
