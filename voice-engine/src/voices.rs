//! The voices the engine speaks with: `<name>.safetensors` states from `export-voice`, loaded
//! at start and kept in step with their directory, so that `make voice` needs no restart and a
//! request never waits for a voice to load.

use anyhow::{Context, Result, bail};
use std::collections::BTreeMap;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::time::{Duration, SystemTime};

/// A file younger than this may still be being written: it waits for the next refresh.
pub const SETTLE: Duration = Duration::from_secs(1);

/// A voice name is its file stem; kept to characters that are safe in a URL, a log line and
/// a YAML value.
pub fn is_valid_name(name: &str) -> bool {
    !name.is_empty()
        && name
            .chars()
            .all(|c| c.is_ascii_alphanumeric() || c == '-' || c == '_')
}

/// The voices at one moment, which a request holds while it speaks.
pub struct Voices<T> {
    by_name: BTreeMap<String, Arc<T>>,
    default: String,
}

impl<T> Voices<T> {
    /// Builds the set from voices already loaded. `default` must be one of them.
    #[cfg(test)]
    pub fn new(voices: Vec<(String, T)>, default: &str) -> Result<Self> {
        let mut by_name = BTreeMap::new();
        for (name, state) in voices {
            if !is_valid_name(&name) {
                bail!("invalid voice name {name:?}: use letters, digits, '-' and '_'")
            }
            if by_name.insert(name.clone(), Arc::new(state)).is_some() {
                bail!("voice {name:?} is defined twice")
            }
        }
        Self::from_arcs(by_name, default)
    }

    fn from_arcs(by_name: BTreeMap<String, Arc<T>>, default: &str) -> Result<Self> {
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

    /// The named voice, or the default one for `None`.
    pub fn get(&self, name: Option<&str>) -> Option<Arc<T>> {
        self.by_name.get(name.unwrap_or(&self.default)).cloned()
    }

    pub fn names(&self) -> Vec<&str> {
        self.by_name.keys().map(String::as_str).collect()
    }

    pub fn default_name(&self) -> &str {
        &self.default
    }
}

/// When a file last changed, to tell a changed file from an unchanged one.
#[derive(Clone, Copy, Debug, PartialEq)]
struct Stamp {
    modified: SystemTime,
    len: u64,
}

/// What a refresh changed.
#[derive(Debug, Default, PartialEq)]
pub struct Changes {
    pub added: Vec<String>,
    pub updated: Vec<String>,
    pub removed: Vec<String>,
    /// Files that did not load; tried again once they change.
    pub failed: Vec<String>,
}

impl Changes {
    /// Whether the voices served changed.
    pub fn changed(&self) -> bool {
        !(self.added.is_empty() && self.updated.is_empty() && self.removed.is_empty())
    }
}

/// A voices directory and what was loaded from it.
pub struct VoiceDir<T> {
    dir: PathBuf,
    default: String,
    loaded: BTreeMap<String, (Stamp, Arc<T>)>,
    /// Files that failed to load, with the stamp they failed at.
    failed: BTreeMap<String, Stamp>,
    /// Whether the default voice's file is gone (its loaded state is kept).
    default_missing: bool,
}

/// The voice files of `dir`: valid names only.
fn scan(dir: &Path) -> Result<BTreeMap<String, (PathBuf, Stamp)>> {
    let mut files = BTreeMap::new();
    let entries =
        std::fs::read_dir(dir).with_context(|| format!("cannot list {}", dir.display()))?;
    for entry in entries {
        let entry = entry?;
        let path = entry.path();
        if path.extension().is_none_or(|ext| ext != "safetensors") {
            continue;
        }
        let name = path
            .file_stem()
            .map(|s| s.to_string_lossy().into_owned())
            .unwrap_or_default();
        if !is_valid_name(&name) {
            log::warn!(
                "Ignored {}: use letters, digits, '-' and '_'",
                path.display()
            );
            continue;
        }
        let Ok(meta) = entry.metadata() else { continue };
        let stamp = Stamp {
            modified: meta.modified()?,
            len: meta.len(),
        };
        files.insert(name, (path, stamp));
    }
    Ok(files)
}

impl<T> VoiceDir<T> {
    /// Loads every voice of `dir`; at start, a voice that does not load is an error, and the
    /// default one must be there. Without a default, the first voice by name is the default.
    pub fn open(
        dir: &Path,
        default: Option<&str>,
        mut load: impl FnMut(&Path) -> Result<T>,
    ) -> Result<Self> {
        let mut loaded = BTreeMap::new();
        for (name, (path, stamp)) in scan(dir)? {
            let voice =
                load(&path).with_context(|| format!("cannot load voice {}", path.display()))?;
            log::info!("Loaded voice {name}");
            loaded.insert(name, (stamp, Arc::new(voice)));
        }
        let default = match default {
            Some(name) => name.to_string(),
            None => {
                let first = loaded.keys().next().cloned().unwrap_or_default();
                if !first.is_empty() {
                    log::info!(
                        "Default voice: {first} (the first by name; set --default-voice to choose)"
                    );
                }
                first
            }
        };
        let this = Self {
            dir: dir.to_path_buf(),
            default,
            loaded,
            failed: BTreeMap::new(),
            default_missing: false,
        };
        this.voices()
            .map(|_| this)
            .with_context(|| format!("voices of {}", dir.display()))
    }

    /// Applies what changed in the directory since the last refresh. Only an unreadable
    /// directory is an error: a voice that fails to load keeps its previous version.
    pub fn refresh(
        &mut self,
        now: SystemTime,
        mut load: impl FnMut(&Path) -> Result<T>,
    ) -> Result<Changes> {
        let files = scan(&self.dir)?;
        let mut changes = Changes::default();
        for (name, (path, stamp)) in &files {
            if self.loaded.get(name).is_some_and(|(seen, _)| seen == stamp)
                || self.failed.get(name) == Some(stamp)
                || now.duration_since(stamp.modified).unwrap_or_default() < SETTLE
            {
                continue;
            }
            match load(path) {
                Ok(voice) => {
                    self.failed.remove(name);
                    let previous = self.loaded.insert(name.clone(), (*stamp, Arc::new(voice)));
                    if previous.is_some() {
                        changes.updated.push(name.clone());
                    } else {
                        changes.added.push(name.clone());
                    }
                }
                Err(e) => {
                    log::warn!("Cannot load voice {}: {e:#}", path.display());
                    self.failed.insert(name.clone(), *stamp);
                    changes.failed.push(name.clone());
                }
            }
        }
        self.failed.retain(|name, _| files.contains_key(name));
        let gone: Vec<String> = self
            .loaded
            .keys()
            .filter(|name| !files.contains_key(*name))
            .cloned()
            .collect();
        for name in gone {
            if name == self.default {
                if !self.default_missing {
                    log::warn!("The default voice {name} was removed; keeping the loaded one");
                }
                self.default_missing = true;
                continue;
            }
            self.loaded.remove(&name);
            changes.removed.push(name);
        }
        if files.contains_key(&self.default) {
            self.default_missing = false;
        }
        Ok(changes)
    }

    /// The voices loaded now.
    pub fn voices(&self) -> Result<Voices<T>> {
        let by_name = self
            .loaded
            .iter()
            .map(|(name, (_, voice))| (name.clone(), voice.clone()))
            .collect();
        Voices::from_arcs(by_name, &self.default)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fs::File;

    #[test]
    fn names_are_restricted_to_safe_characters() {
        assert!(is_valid_name("me-french"));
        assert!(is_valid_name("estelle_2"));
        assert!(!is_valid_name(""));
        assert!(!is_valid_name("../etc"));
        assert!(!is_valid_name("voix é"));
    }

    /// A test directory whose "voices" are the files' text, with a clock under control.
    struct Dir {
        dir: tempfile::TempDir,
        clock: SystemTime,
    }

    impl Dir {
        fn new() -> Self {
            Self {
                dir: tempfile::tempdir().unwrap(),
                clock: SystemTime::now(),
            }
        }

        /// Writes a voice file dated `age` before the clock.
        fn write(&self, name: &str, text: &str, age: Duration) {
            let path = self.dir.path().join(format!("{name}.safetensors"));
            std::fs::write(&path, text).unwrap();
            File::options()
                .write(true)
                .open(&path)
                .unwrap()
                .set_modified(self.clock - age)
                .unwrap();
        }

        fn remove(&self, name: &str) {
            std::fs::remove_file(self.dir.path().join(format!("{name}.safetensors"))).unwrap();
        }

        fn open(&self, default: &str) -> Result<VoiceDir<String>> {
            VoiceDir::open(self.dir.path(), Some(default), load)
        }
    }

    fn load(path: &Path) -> Result<String> {
        let text = std::fs::read_to_string(path)?;
        if text == "broken" {
            bail!("not a voice")
        }
        Ok(text)
    }

    fn served(voices: &VoiceDir<String>, name: &str) -> Option<String> {
        voices
            .voices()
            .unwrap()
            .get(Some(name))
            .map(|v| (*v).clone())
    }

    const OLD: Duration = Duration::from_secs(60);

    #[test]
    fn opening_needs_the_default_voice_and_loadable_files() {
        let dir = Dir::new();
        assert!(dir.open("me").is_err(), "an empty directory");
        dir.write("me", "v1", OLD);
        dir.write("other", "o1", OLD);
        let voices = dir.open("me").unwrap();
        assert_eq!(voices.voices().unwrap().names(), vec!["me", "other"]);
        assert!(dir.open("nobody").is_err());
        let auto = VoiceDir::open(dir.dir.path(), None, load).unwrap();
        assert_eq!(
            auto.voices().unwrap().default_name(),
            "me",
            "the first voice by name"
        );
        dir.write("bad", "broken", OLD);
        assert!(
            dir.open("me").is_err(),
            "a voice that does not load at start"
        );
    }

    #[test]
    fn follows_added_changed_and_removed_files() {
        let mut dir = Dir::new();
        dir.write("me", "v1", OLD);
        let mut voices = dir.open("me").unwrap();
        assert!(!voices.refresh(dir.clock, load).unwrap().changed());

        dir.write("new", "n1", OLD);
        let changes = voices.refresh(dir.clock, load).unwrap();
        assert_eq!(changes.added, vec!["new"]);
        assert_eq!(served(&voices, "new").as_deref(), Some("n1"));

        dir.write("new", "n2", Duration::from_secs(30));
        let changes = voices.refresh(dir.clock, load).unwrap();
        assert_eq!(changes.updated, vec!["new"]);
        assert_eq!(served(&voices, "new").as_deref(), Some("n2"));

        dir.remove("new");
        assert_eq!(
            voices.refresh(dir.clock, load).unwrap().removed,
            vec!["new"]
        );
        assert_eq!(served(&voices, "new"), None);

        // A file still being written waits until it has settled.
        dir.write("fresh", "f1", Duration::ZERO);
        assert!(!voices.refresh(dir.clock, load).unwrap().changed());
        dir.clock += SETTLE;
        assert_eq!(
            voices.refresh(dir.clock, load).unwrap().added,
            vec!["fresh"]
        );
    }

    #[test]
    fn a_broken_file_keeps_the_previous_voice_until_it_is_fixed() {
        let dir = Dir::new();
        dir.write("me", "v1", OLD);
        dir.write("other", "o1", OLD);
        let mut voices = dir.open("me").unwrap();

        dir.write("other", "broken", Duration::from_secs(30));
        let changes = voices.refresh(dir.clock, load).unwrap();
        assert_eq!(changes.failed, vec!["other"]);
        assert!(!changes.changed());
        assert_eq!(served(&voices, "other").as_deref(), Some("o1"));
        // Not retried while the file stays the same.
        assert_eq!(voices.refresh(dir.clock, load).unwrap(), Changes::default());

        dir.write("other", "o2", Duration::from_secs(20));
        assert_eq!(
            voices.refresh(dir.clock, load).unwrap().updated,
            vec!["other"]
        );
        assert_eq!(served(&voices, "other").as_deref(), Some("o2"));
    }

    #[test]
    fn the_default_voice_stays_when_its_file_goes() {
        let dir = Dir::new();
        dir.write("me", "v1", OLD);
        let mut voices = dir.open("me").unwrap();
        dir.remove("me");
        assert!(!voices.refresh(dir.clock, load).unwrap().changed());
        assert_eq!(served(&voices, "me").as_deref(), Some("v1"));
        dir.write("me", "v2", Duration::from_secs(30));
        assert_eq!(voices.refresh(dir.clock, load).unwrap().updated, vec!["me"]);
        assert_eq!(served(&voices, "me").as_deref(), Some("v2"));
    }
}
