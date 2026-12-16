//! The engine's audio wire format: signed 16-bit little-endian mono PCM at the model's rate.

/// Converts samples in [-1, 1] to s16le bytes, clamping what lies outside, as the vendored WAV
/// writer does.
pub fn f32_to_s16le(samples: &[f32]) -> Vec<u8> {
    samples
        .iter()
        .flat_map(|&v| ((v.clamp(-1.0, 1.0) * 32767.0) as i16).to_le_bytes())
        .collect()
}

#[cfg(test)]
mod tests {
    use super::f32_to_s16le;

    #[test]
    fn converts_and_clamps() {
        let bytes = f32_to_s16le(&[0.0, 1.0, -1.0, 2.0, -2.0, 0.5]);
        let (pairs, rest) = bytes.as_chunks::<2>();
        assert!(rest.is_empty());
        let samples: Vec<i16> = pairs.iter().map(|&b| i16::from_le_bytes(b)).collect();
        assert_eq!(samples, vec![0, 32767, -32767, 32767, -32767, 16383]);
    }
}
