#!/usr/bin/env bash
# Clone a voice from an audio clip into voice-engine/voices/<name>.safetensors. Uses the engine
# built here (cargo build --release) when there is one, else its Docker image. Only clone a voice
# whose speaker agreed to it.
#
#   voice-engine/make-voice.sh <clip> <name>      (or: make voice CLIP=<clip> NAME=<name>)
#
# The clip: 10 to 30 seconds of one person speaking clearly, no music. Any format ffmpeg reads
# (opus, m4a, a video...): it is converted to 24 kHz mono WAV first, and only its first 30
# seconds are used. Its quality is cloned too, noise included.
# Cloning uses the gated weights of https://huggingface.co/kyutai/pocket-tts: accept their terms
# once, then log in with `hf auth login` (or set HF_TOKEN). The Hugging Face cache of this
# machine is reused, so the model downloads once.
set -euo pipefail
export LC_ALL=C # printf and awk read and write decimals with a point

# Shorter clips give a voice that sounds little like the speaker.
MIN_SECONDS=5
ADVISED_SECONDS=10

usage() { echo "usage: $0 <clip> <name>   (name: letters, digits, - and _)" >&2; exit 2; }
[[ $# -eq 2 ]] || usage
clip=$1
name=$2
[[ -f "$clip" ]] || { echo "error: no file $clip" >&2; exit 1; }
[[ "$name" =~ ^[A-Za-z0-9_-]+$ ]] || usage
for tool in ffmpeg ffprobe; do
  command -v "$tool" >/dev/null || { echo "error: $tool is needed to read the clip" >&2; exit 1; }
done

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
voices="$here/voices"
image="${VOICE_ENGINE_IMAGE:-git.grossebeut.eu/polynux/disgoroq-voice-engine:latest}"
hf_home="${HF_HOME:-$HOME/.cache/huggingface}"
language="${VOICE_ENGINE_LANGUAGE:-french}"

if [[ -z "${HF_TOKEN:-}" && ! -f "$hf_home/token" ]]; then
  echo "error: no Hugging Face login: accept https://huggingface.co/kyutai/pocket-tts, then run 'hf auth login'" >&2
  exit 1
fi
mkdir -p "$voices" "$hf_home"
if [[ -e "$voices/$name.safetensors" ]]; then
  echo "error: $voices/$name.safetensors exists; remove it or pick another name" >&2
  exit 1
fi

seconds=$(ffprobe -v error -show_entries format=duration -of default=noprint_wrappers=1:nokey=1 "$clip" || true)
if [[ ! "$seconds" =~ ^[0-9.]+$ ]]; then
  echo "error: ffprobe cannot read the duration of $clip: is it an audio file?" >&2
  exit 1
fi
if awk "BEGIN { exit !($seconds < $MIN_SECONDS) }"; then
  printf 'error: %s lasts %.1f s; give %d to 30 s of speech\n' "$clip" "$seconds" "$ADVISED_SECONDS" >&2
  exit 1
fi
if awk "BEGIN { exit !($seconds < $ADVISED_SECONDS) }"; then
  printf 'warning: %.1f s of speech; %d to 30 s clone the voice better\n' "$seconds" "$ADVISED_SECONDS" >&2
fi

# The engine reads WAV, MP3, FLAC and Vorbis, not Opus: ffmpeg converts whatever the clip is.
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
ffmpeg -hide_banner -loglevel error -i "$clip" -vn -ac 1 -ar 24000 -t 30 "$work/clip.wav"

binary="$here/target/release/voice-engine"
if [[ -x "$binary" && -z "${VOICE_ENGINE_DOCKER:-}" ]]; then
  HF_HOME="$hf_home" "$binary" export-voice --language "$language" "$work/clip.wav" "$voices/$name.safetensors"
else
  chmod 755 "$work" && chmod 644 "$work/clip.wav"
  # As the calling user, so the voice file is theirs; HOME is a scratch folder in the container.
  docker run --rm \
    --user "$(id -u):$(id -g)" \
    -e HOME=/tmp \
    -e HF_HOME=/hf \
    ${HF_TOKEN:+-e HF_TOKEN} \
    -v "$hf_home:/hf" \
    -v "$work:/clip:ro" \
    -v "$voices:/voices" \
    "$image" export-voice --language "$language" /clip/clip.wav "/voices/$name.safetensors"
fi

# The engine container runs as uid 10001 and reads the voices mounted read-only.
chmod 644 "$voices/$name.safetensors"
echo "voice written: $voices/$name.safetensors"
echo "restart the engine to load it: docker compose --profile voice restart voice-engine"
