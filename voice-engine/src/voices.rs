//! The voices the engine speaks with: `<name>.safetensors` states from `export-voice`, all
//! loaded at start, so a request never waits for a voice to load.

use crate::model::{CpuBackend, TtsModel, VoiceState};
use anyhow::{Context, Result, bail};
use std::collections::BTreeMap;
use std::path::Path;
use std::sync::Arc;

pub struct Voices<Q: CpuBackend> {
    by_name: BTreeMap<String, Arc<VoiceState<Q>>>,
    default: String,
}

/// A voice name is its file stem; kept to characters that are safe in a URL, a log line and
/// a YAML value.
pub fn is_valid_name(name: &str) -> bool {
    !name.is_empty()
        && name
            .chars()
            .all(|c| c.is_ascii_alphanumeric() || c == '-' || c == '_')
}

impl<Q: CpuBackend> Voices<Q> {
    /// Builds the set from voices already loaded. `default` must be one of them.
    pub fn new(voices: Vec<(String, VoiceState<Q>)>, default: &str) -> Result<Self> {
        let mut by_name = BTreeMap::new();
        for (name, state) in voices {
            if !is_valid_name(&name) {
                bail!("invalid voice name {name:?}: use letters, digits, '-' and '_'")
            }
            if by_name.insert(name.clone(), Arc::new(state)).is_some() {
                bail!("voice {name:?} is defined twice")
            }
        }
        if by_name.is_empty() {
            bail!("no voice loaded")
        }
        if !by_name.contains_key(default) {
            bail!(
                "default voice {default:?} is not among the loaded voices {:?}",
                by_name.keys().collect::<Vec<_>>()
            )
        }
        Ok(Self {
            by_name,
            default: default.to_string(),
        })
    }

    /// Loads every `*.safetensors` file of `dir`, named by its file stem.
    pub fn load_dir(model: &TtsModel<Q>, dir: &Path, default: &str) -> Result<Self> {
        let mut voices = Vec::new();
        let entries =
            std::fs::read_dir(dir).with_context(|| format!("cannot list {}", dir.display()))?;
        for entry in entries {
            let path = entry?.path();
            if path.extension().is_none_or(|ext| ext != "safetensors") {
                continue;
            }
            let name = path
                .file_stem()
                .map(|s| s.to_string_lossy().into_owned())
                .unwrap_or_default();
            let source = path.to_string_lossy().into_owned();
            let state = model
                .get_state_for_audio_prompt(&source, false)
                .with_context(|| format!("cannot load voice {}", path.display()))?;
            log::info!("Loaded voice {name}");
            voices.push((name, state));
        }
        Self::new(voices, default).with_context(|| format!("voices of {}", dir.display()))
    }

    /// The named voice, or the default one for `None`.
    pub fn get(&self, name: Option<&str>) -> Option<Arc<VoiceState<Q>>> {
        self.by_name.get(name.unwrap_or(&self.default)).cloned()
    }

    pub fn names(&self) -> Vec<&str> {
        self.by_name.keys().map(String::as_str).collect()
    }

    pub fn default_name(&self) -> &str {
        &self.default
    }
}

#[cfg(test)]
mod tests {
    use super::is_valid_name;

    #[test]
    fn names_are_restricted_to_safe_characters() {
        assert!(is_valid_name("me-french"));
        assert!(is_valid_name("estelle_2"));
        assert!(!is_valid_name(""));
        assert!(!is_valid_name("../etc"));
        assert!(!is_valid_name("voix é"));
    }
}
