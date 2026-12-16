//! Loudness: a cloned voice speaks as loud as the clip it was cloned from (from -36 to -21 LUFS
//! on the first four voices), so each voice gets a gain at load time that brings it to a common
//! target, and a limiter keeps the amplified peaks under full scale.

/// The default target, in LUFS: the usual level for spoken content.
pub const DEFAULT_TARGET_LUFS: f32 = -16.0;
/// Gains are kept within this range: a near-silent clip would otherwise blow up its noise.
pub const MIN_GAIN_DB: f32 = -12.0;
pub const MAX_GAIN_DB: f32 = 24.0;
/// The limiter keeps peaks under -1 dBFS.
pub const CEILING: f32 = 0.891;
/// How fast the limiter lets go after a peak.
const RELEASE_SECONDS: f32 = 0.08;

/// Speech level in dB: the mean power of 100 ms blocks, without the blocks 20 dB under the mean
/// (pauses). It is a simplified BS.1770 loudness: no K-weighting, and a -20 dB relative gate
/// instead of its -10 LU one, which read closer to ffmpeg's LUFS on eight clips of the engine's
/// voices (-0.6 to +1.2 dB, against +0.9 to +1.9 dB with -10).
pub fn speech_level_db(samples: &[f32], sample_rate: usize) -> Option<f32> {
    let block = sample_rate / 10;
    let powers: Vec<f64> = samples
        .chunks_exact(block.max(1))
        .map(|b| b.iter().map(|&x| (x as f64).powi(2)).sum::<f64>() / b.len() as f64)
        .filter(|&p| p > 1e-7) // absolute gate, -70 dB
        .collect();
    if powers.is_empty() {
        return None;
    }
    let mean = powers.iter().sum::<f64>() / powers.len() as f64;
    let gate = mean * 0.01; // -20 dB
    let kept: Vec<f64> = powers.into_iter().filter(|&p| p > gate).collect();
    let level = kept.iter().sum::<f64>() / kept.len() as f64;
    Some(10.0 * level.log10() as f32)
}

/// The linear gain that brings speech at `level_db` to `target_db`, within the allowed range.
pub fn gain_for(level_db: f32, target_db: f32) -> f32 {
    let db = (target_db - level_db).clamp(MIN_GAIN_DB, MAX_GAIN_DB);
    10f32.powf(db / 20.0)
}

/// Applies a gain and keeps the result under `CEILING`. It reacts at once to a peak and lets
/// go over `RELEASE_SECONDS`, so the speech is not clipped; its state runs across the chunks of
/// one reply.
pub struct Limiter {
    gain: f32,
    envelope: f32,
    release: f32,
}

impl Limiter {
    pub fn new(gain: f32, sample_rate: usize) -> Self {
        Self {
            gain,
            envelope: 0.0,
            release: (-1.0 / (RELEASE_SECONDS * sample_rate as f32)).exp(),
        }
    }

    pub fn process(&mut self, samples: &[f32]) -> Vec<f32> {
        samples
            .iter()
            .map(|&x| {
                let y = x * self.gain;
                self.envelope = y.abs().max(self.envelope * self.release);
                if self.envelope > CEILING {
                    y * CEILING / self.envelope
                } else {
                    y
                }
            })
            .collect()
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use proptest::prelude::*;

    const RATE: usize = 24000;

    fn sine(amplitude: f32, seconds: f32) -> Vec<f32> {
        (0..(seconds * RATE as f32) as usize)
            .map(|i| {
                amplitude * (i as f32 * 2.0 * std::f32::consts::PI * 220.0 / RATE as f32).sin()
            })
            .collect()
    }

    #[test]
    fn measures_speech_and_ignores_pauses() {
        // A sine of amplitude 0.1 has an RMS of 0.0707, -23 dB.
        let tone = sine(0.1, 2.0);
        let level = speech_level_db(&tone, RATE).unwrap();
        assert!((level + 23.0).abs() < 0.1, "{level}");
        let mut with_pauses = vec![0.0; RATE];
        with_pauses.extend(&tone);
        with_pauses.extend(vec![0.0005; RATE]);
        let level_paused = speech_level_db(&with_pauses, RATE).unwrap();
        assert!((level_paused - level).abs() < 0.1, "{level_paused}");
        assert_eq!(speech_level_db(&[0.0; 4800], RATE), None);
    }

    #[test]
    fn gains_stay_in_range() {
        assert!((gain_for(-36.0, -16.0) - 10.0).abs() < 0.01);
        assert!((gain_for(-60.0, -16.0) - 10f32.powf(MAX_GAIN_DB / 20.0)).abs() < 0.01);
        assert!((gain_for(0.0, -16.0) - 10f32.powf(MIN_GAIN_DB / 20.0)).abs() < 0.01);
    }

    #[test]
    fn quiet_audio_passes_unchanged() {
        let tone = sine(0.2, 0.5);
        assert_eq!(Limiter::new(1.0, RATE).process(&tone), tone);
        let doubled: Vec<f32> = tone.iter().map(|x| x * 2.0).collect();
        assert_eq!(Limiter::new(2.0, RATE).process(&tone), doubled);
    }

    #[test]
    fn chunks_give_the_same_audio_as_one_piece() {
        let tone = sine(0.5, 1.0);
        let whole = Limiter::new(4.0, RATE).process(&tone);
        let mut limiter = Limiter::new(4.0, RATE);
        let pieces: Vec<f32> = tone.chunks(1000).flat_map(|c| limiter.process(c)).collect();
        assert_eq!(whole, pieces);
    }

    proptest! {
        #[test]
        fn never_exceeds_the_ceiling(
            samples in proptest::collection::vec(-1.0f32..1.0, 1..2000),
            gain_db in MIN_GAIN_DB..MAX_GAIN_DB,
        ) {
            let out = Limiter::new(10f32.powf(gain_db / 20.0), RATE).process(&samples);
            prop_assert!(out.iter().all(|y| y.abs() <= CEILING + 1e-6));
        }
    }
}
