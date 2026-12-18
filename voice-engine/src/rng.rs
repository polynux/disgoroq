//! The noise the flow head starts from: Gaussian with standard deviation `sqrt(temperature)`,
//! truncated to `[-noise_clamp, noise_clamp]` when a clamp is set (`torch.nn.init.trunc_normal_`
//! in the Python package).

use rand::SeedableRng;
use rand_distr::{Distribution, Normal};

/// Like PyTorch's default generator, the seed is fixed, so a given command gives the same audio
/// every time it is run. `POCKET_TTS_SEED` picks another one.
const SEED: u64 = 42;

fn seed() -> u64 {
    std::env::var("POCKET_TTS_SEED")
        .ok()
        .and_then(|s| s.parse().ok())
        .unwrap_or(SEED)
}

/// The variance of the noise, from 0 to `Temperature::MAX`: higher speech is livelier, lower
/// flatter.
#[derive(Clone, Copy, Debug, PartialEq)]
pub struct Temperature(f32);

impl Temperature {
    pub const MAX: f32 = 2.0;

    pub fn new(value: f32) -> Result<Self, String> {
        if (0.0..=Self::MAX).contains(&value) {
            Ok(Self(value))
        } else {
            Err(format!(
                "temperature {value} is not from 0 to {}",
                Self::MAX
            ))
        }
    }

    pub fn get(self) -> f32 {
        self.0
    }

    fn normal(self) -> Normal<f32> {
        Normal::new(0.0, self.0.sqrt()).expect("a temperature is finite and not negative")
    }
}

impl<'de> serde::Deserialize<'de> for Temperature {
    fn deserialize<D: serde::Deserializer<'de>>(deserializer: D) -> Result<Self, D::Error> {
        Self::new(f32::deserialize(deserializer)?).map_err(serde::de::Error::custom)
    }
}

pub struct NoiseRng {
    rng: rand::rngs::StdRng,
    clamp: Option<f32>,
}

/// The generator drawing at one temperature, for one generation step.
pub struct Noise<'a> {
    rng: &'a mut NoiseRng,
    normal: Normal<f32>,
}

impl NoiseRng {
    pub fn new(noise_clamp: Option<f32>) -> Self {
        Self {
            rng: rand::rngs::StdRng::seed_from_u64(seed()),
            clamp: noise_clamp,
        }
    }

    pub fn at(&mut self, temperature: Temperature) -> Noise<'_> {
        Noise {
            rng: self,
            normal: temperature.normal(),
        }
    }

    fn draw(&mut self, normal: &Normal<f32>) -> f32 {
        let Some(clamp) = self.clamp else {
            return normal.sample(&mut self.rng);
        };
        if clamp <= 0.0 || normal.std_dev() == 0.0 {
            return 0.0;
        }
        // Rejection sampling: exact for a truncated normal, and fast unless the clamp is a tiny
        // fraction of the standard deviation, where a bounded number of tries falls back to a
        // uniform draw, which a normal truncated that tightly is close to.
        for _ in 0..10_000 {
            let value = normal.sample(&mut self.rng);
            if value.abs() <= clamp {
                return value;
            }
        }
        rand::Rng::random_range(&mut self.rng, -clamp..=clamp)
    }
}

impl ptts::flow_lm::Rng for Noise<'_> {
    fn sample(&mut self) -> f32 {
        self.rng.draw(&self.normal)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use ptts::flow_lm::Rng as _;

    #[test]
    fn clamped_noise_stays_in_range() {
        let mut rng = NoiseRng::new(Some(0.5));
        let mut noise = rng.at(Temperature::new(1.0).unwrap());
        let values: Vec<f32> = (0..1000).map(|_| noise.sample()).collect();
        assert!(values.iter().all(|v| v.abs() <= 0.5));
    }

    #[test]
    fn std_is_the_square_root_of_the_temperature() {
        let mut rng = NoiseRng::new(None);
        for t in [0.25, 0.6] {
            let mut noise = rng.at(Temperature::new(t).unwrap());
            let n = 20000;
            let var = (0..n).map(|_| noise.sample().powi(2)).sum::<f32>() / n as f32;
            assert!((var - t).abs() < 0.03, "{t}: {var}");
        }
    }

    #[test]
    fn a_temperature_is_from_0_to_2() {
        for ok in [0.0, 0.6, 2.0] {
            assert_eq!(Temperature::new(ok).map(Temperature::get), Ok(ok));
        }
        for bad in [-0.1, 2.01, f32::NAN, f32::INFINITY] {
            assert!(Temperature::new(bad).is_err(), "{bad}");
        }
        assert!(serde_json::from_str::<Temperature>("3").is_err());
        assert_eq!(
            serde_json::from_str::<Temperature>("0.6").unwrap().get(),
            0.6
        );
    }
}
