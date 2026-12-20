# Voice engine: architecture decision

Status: frozen on 2026-12-16. Change it only with a new dated section at the end.

## Goal

Talk to the bot in a Discord voice channel the way one talks to Gemini Live or
ChatGPT voice: speech in, speech out, low latency, on msi (GTX 1060 6 GB,
i7-8750H, 15 GB RAM). Typed messages must also be answerable in speech.
Retraining the text model (Luciole, new DPO rounds) must not force retraining
the voice parts.

## Decision

An "omni stack" in one Rust process, the voice engine, next to the Go bot.
It is not an end-to-end omni model (Qwen-Omni, Moshi): those tie the voice
parts to one set of LLM weights, so every change of the text model retrains them.

```
user speech (per-user Discord stream)
  -> speech encoder + projector  --\
                                    >-> Luciole (frozen, GGUF, llama.cpp) -> text tokens -> Pocket TTS fr -> PCM
typed message --------------------/                                           \-> text reply in the channel
```

| Part | Choice | Runs on | Coupled to Luciole? |
|---|---|---|---|
| Discord I/O, DAVE, per-user streams | the Go bot, unchanged | msi CPU | no |
| Text model | Luciole 1B (Nemotron arch) as GGUF via llama.cpp, used as a library (`llama-cpp-2` crate) | msi GPU | it is Luciole |
| Speech in | audio encoder + small projector into Luciole's input embeddings; trained in `discord-ia-waldo` against the base Luciole, LLM frozen | msi GPU or CPU | input embedding space only |
| Speech out | Kyutai Pocket TTS, `french` (6 layers), through the Rust runtime (`xn-ptts`, which the official `pocket-tts` binary is built on) | msi CPU | no: it reads text |
| Voices | Pocket TTS voice files from `export-voice` (`.safetensors`, about 7 MB), registered at start, chosen per request | msi CPU | no |

The Go bot keeps Discord. The engine replaces, in order, the Qwen TTS service
(`tts-service/`), Ollama for the voice path, and the Whisper sidecar (`whisper/`).
Its boundary is the one `voice/stt_client.go` and `voice/tts_client.go` use today.

### Rejected

- End-to-end omni or full-duplex models (Moshi, PersonaPlex, Qwen-Omni): 7B or
  more, two-party only (a voice channel has many speakers), and retrained with
  every text-model change.
- Gradium Phonon for speech out: its Mimi and speaker encoders are not released
  ("there is no public training code, and the Mimi and speaker encoders are not
  released", xn-ptts README), so new voices need Gradium's paid API. French
  weights are CC BY-NC 4.0.
- `french_24l` Pocket TTS: about real time on msi, too slow.
- Python or Go+cgo for the engine: PyTorch is dropping Pascal; Mimi and the TTS
  have no Go implementation.
- Fallback TTS if Pocket TTS stops fitting: NeuTTS Nano French (GGUF via llama.cpp,
  clones from 3 to 15 s), then Qwen3-TTS 0.6B Base.

## Measurements (2026-12-16)

Pocket TTS `french`, a voice cloned locally from a 12.7 s clip of the owner,
then exported and reloaded:

| Machine | Runtime | Real-time factor | Step per 80 ms frame | Text prompt |
|---|---|---|---|---|
| msi (i7-8750H) | Rust binary 3.3.0 | 4.43-4.83x | 14-16 ms | 43-69 ms |
| msi | Python (CPU torch) | 2.96-3.24x | 22-24 ms | about 70 ms |
| msi | Python, `french_24l` | 0.98-1.01x | about 70 ms | about 265 ms |
| dev PC | Rust binary 3.3.0 | 6.88x | 10 ms | 33 ms |

Time to first audio in streaming mode is not measured yet. Whisper `small`
read every generated sentence back correctly.

## Constraints

- msi GPU is Pascal (compute capability 6.1) on driver 580. CUDA 13 dropped
  Pascal: build llama.cpp against CUDA 12.x. No bf16; fp16 is slow on this card.
  Training happens on the dev PC (RTX 4070) or Colab, never on msi.
- Pocket TTS weights are CC BY 4.0: credit Kyutai. Its terms forbid cloning a
  voice without the speaker's consent. Voice files are private: keep them out of git.
- The voice-cloning checkpoint is gated on Hugging Face (`kyutai/pocket-tts`);
  the account that runs `export-voice` must have accepted its terms. Playing an
  exported voice works without that.
- The projector stays valid across Luciole fine-tunes only if those fine-tunes
  leave Luciole's input embeddings unchanged. The fine-tune and DPO scripts in
  `discord-ia-waldo` must freeze them, and an audio eval set must run on each new
  Luciole version; retrain the projector only when its score drops.

## Milestones

1. **Speech out.** A `voice-engine/` Rust crate in this repo serving Pocket TTS
   `french` with the registered voices, streaming 24 kHz PCM; a Go client behind
   the `TTSClient` interface; the Qwen `tts-service` retired once it matches.
   Measure time to first audio on msi.
2. **Text in the engine.** Luciole loaded once through llama.cpp, tokens streamed
   straight into the TTS, typed messages answered in speech.
3. **Speech in.** Encoder and projector trained in `discord-ia-waldo` against the
   frozen base Luciole, loaded by the engine; the Whisper sidecar retired.
   First encoder: Whisper encoder (simplest); streaming alternative: Mimi.
4. **Streaming listen.** Feed audio embeddings to Luciole while the user speaks,
   then let the model detect the end of a turn instead of a fixed silence timeout.

## Milestone 1 tasks (2026-12-16)

Done when every box is ticked; the last one needs the owner.

- [x] `voice-engine/` Rust crate (edition 2024, CPU only). The Pocket TTS model
      code is vendored from `kyutai-labs/pocket-tts` `rust/` at v4.0.1 (MIT); see
      `voice-engine/VENDORED.md`.
- [x] Voices: `--voices-dir` holds `<name>.safetensors` files from `export-voice`
      (also a `voice-engine` command), all loaded at start; `--default-voice` names
      one. `voices/` is git-ignored.
- [x] HTTP API on localhost, one generation at a time:
      - `GET /health` returns `{"sample_rate", "voices", "default_voice"}`.
      - `POST /v1/tts` with `{"text", "voice"}` streams raw PCM (s16le, mono,
        24 kHz, rate also in `X-Sample-Rate`) as it is generated; 400 with
        `{"error"}` on empty or over-long text or an unknown voice; a client that
        disconnects stops the generation.
- [x] French normalization before synthesis (added): numbers, times, ordinals and
      symbols in words. A digit made the model loop ("3 pizzas" became "pizza"
      repeated). Golden and property tests in `voice-engine/src/normalize.rs`.
- [x] `voice-engine bench`: time to first audio and real-time factor for a fixed
      set of French sentences.
- [x] Go: `EngineTTSClient` behind `TTSClient`, which shrinks to streaming,
      whole-reply and close; the Qwen client, load/unload/VRAM logic, `vram:` and
      `tts.model` config and `tts-service/` are deleted. Streaming is the default.
- [x] Tests: Go client against an `httptest` server (`voice/tts_engine_test.go`) and
      against a running engine (`VOICE_ENGINE_URL=... go test -run Live ./voice/`);
      Rust API tests against the real model (`VOICE_ENGINE_MODEL_TESTS=1 cargo test
      --release`).
- [x] Measure on msi (below).
- [ ] Owner: deploy on msi (service unit), then a voice session on a test guild.

### Milestone 1 measurements (2026-12-16)

`voice-engine bench --voice <owner voice> --runs 3`, 4 sentences, medians of 12:

| Machine | First audio | Real-time factor |
|---|---|---|
| msi (i7-8750H, built on msi) | 69 ms | 4.69x |
| dev PC | 68 ms | 5.95x |

The Go client against the engine on the dev PC: first audio after 64 ms, 3.2 s
of speech in 0.59 s.

### Building on msi

A binary built on the dev PC (Arch) needs glibc 2.43 and does not run on msi:
build on msi. The SentencePiece tokenizer needs CMake, which msi lacks; a CMake
from pip in a virtualenv is enough (`pip install cmake`). The build takes about
4 minutes with `-j 6`.

## Speech to text before milestone 3 (2026-12-16)

The Whisper sidecar is dropped now instead of at milestone 3: the engine transcribes speech
itself with LINAGORA's French FastConformer (`linagora/linto_stt_fr_fastconformer`, 115M,
CC BY 4.0, trained on 9,500 h including conversations), CTC head exported to ONNX int8 (126 MB,
`make stt-model`) and run with sherpa-onnx on the CPU.

- Speed: about 19 ms per second of audio on msi (240 ms for 12.7 s), 12 ms on the dev PC.
- The model is not a streaming one. `/v1/stt/stream` re-transcribes the growing utterance every
  400 ms of new audio for partial texts, then once more for the final text: 44 ms after the end
  of speech in the test page.
- Rejected: multilingual streaming models (Nemotron 3.5 Streaming 0.6B, Parakeet v3 0.6B):
  their size is the shared encoder, so dropping languages would save about 3%; Moonshine has
  no French; Vosk small is far less accurate; Kyutai STT 1B is bf16 and GPU-only.
- Next (option B): train this FastConformer into a cache-aware streaming model on French data,
  LINAGORA as teacher. It also gives milestone 4 the streaming encoder it needs.
- The Discord path transcribes through the engine's `/v1/stt` too (`voice/stt_engine.go`,
  `voice.stt.endpoint`); the Whisper client and `whisper/` are deleted.

## Voices: live reload and loudness (2026-12-16)

- The engine follows `voices/` every 2 s (`--voices-poll-ms`): `make voice` needs no restart.
  New and rewritten files load once they have not changed for a second; a file that fails to
  load keeps the previous version; the default voice stays loaded if its file goes.
- A cloned voice speaks as loud as its clip (-36 to -21 LUFS on the first four). Each voice
  speaks three calibration sentences when it loads (about 2 s of CPU) and gets a gain towards
  `--loudness` (default -16 LUFS); replies go through a limiter under -1 dBFS. Measured on the
  four voices: -19.4 to -16.9 LUFS, against -35.7 to -21.5 before. A reply still varies by about
  1.5 dB from one generation to the next.

## Milestone 2, first slice: Luciole in the engine (2026-12-16)

- `--llm-model <file.gguf>` loads Luciole with llama.cpp (llama-cpp-2) on one thread and serves
  the raw, non-streamed `POST /api/generate` the bot already sends Ollama in completion mode. The
  bot needs no change: `ai.ollama.url` points at the engine. Prompt building stays in Go.
- Sampling follows Luciole's Modelfile (temperature 0.9, top_k 50, top_p 0.95, repeat penalty
  1.1 over 64 tokens, stop at a newline, 1024-token context); a request's options override it.
- Checked against Ollama on the same prompt: same prompt token count (30), replies of the same
  kind. On this PC's CPU, 0.3 to 0.7 s per reply; on the GPU it needs the `cuda` build.
- llama.cpp's `common` library is left out: its static `std::regex` objects crashed at start
  against the ones in sherpa-onnx's prebuilt libraries (two libstdc++ builds in one binary).
- The CUDA image (`docker build --target cuda`, compose service `voice-engine-gpu`) is built
  with CUDA 12 for sm_61 (msi's GTX 1060) and sm_89. The CUDA runtime and cuBLAS are linked into
  the binary (0.85 GB), so the image is plain Ubuntu 22.04 (1.6 GB instead of 7.9 GB on the CUDA
  runtime image) and takes only the driver from the host through the NVIDIA container runtime.
- On this PC's RTX 4070 (all layers on the GPU): 17 to 110 ms per reply of 2 to 30 tokens, about
  3.3 ms per token, against 0.3 to 0.7 s on the CPU. The live Go tests (speech, hearing itself,
  a reply in completion mode) pass against the container.
- On msi's GTX 1060, same Q4_K_S file as Ollama's, same prompt, ten replies each: the engine
  12.9 ms per token and 153 ms per reply (median), Ollama 14.4 ms per token and 252 ms (replies of
  different lengths). The engine with Luciole, both voice models and one voice takes 1.2 GB of
  VRAM. From the prompt to the first 100 ms of speech, text then `/v1/tts`: 159 to 385 ms,
  median 206 ms; the text is 73 to 249 ms of it, which is all that streaming tokens into the
  voice could save.
- An empty `VOICE_ENGINE_STT_DIR` or `VOICE_ENGINE_LLM_MODEL` leaves that model off (clap refused
  an empty path before). In Compose, `VOICE_ENGINE_STT_DIR` defaults to `/stt/linagora-ctc` and
  `VOICE_ENGINE_LLM_MODEL` to empty. Luciole's GGUF goes in
  `voice-engine/llm-models/`, mounted at `/llm`, and is ignored by git and Docker.
- Tokens streamed straight into the voice: postponed (decision 2026-12-16). Pocket TTS needs a
  whole sentence before it speaks and Luciole replies in one short line, so streaming could only
  save the text time (73 to 249 ms on msi). The bot asks for the whole reply, then streams its
  audio from `/v1/tts`.

## Milestone 2, second slice: typed messages answered in speech (2026-12-16)

- While the bot is in a voice channel, each AI reply it types in the session's text channel, or
  in the voice channel's own chat, is said aloud too (`Orchestrator.SpeakReply`, called by the
  message handler). The text is already in the channel: nothing is posted again, not even as a
  fallback when speech fails. A voice turn in progress goes first; the typed reply then stays
  text only.
- Every reply, spoken or typed, goes through `SpeechText` before the TTS: links, Discord
  mentions and custom emojis, emoji shortcodes, emojis and markdown marks are dropped (a reply
  that is only a GIF link says nothing).
- Compose describes the GPU with `deploy.resources.reservations.devices`: msi runs Compose 2.5,
  which predates `gpus:`.
- Deployed on msi (2026-12-16): `voice-engine-gpu` from the registry's `:cuda` image, Luciole's
  GGUF copied from Ollama's blob into `voice-engine/llm-models/`, the bot's `ai.ollama.url` on
  the engine (embeddings stay on Ollama), voice turned on with `me-french`.

## Speech temperature (2026-12-18)

The voice sounded robotic in Discord. Pocket TTS draws each speech frame from noise whose variance
is the temperature, and the vendored configs leave it at the model's 0.3. Pitch variation of the
four bench sentences with `me-french` (librosa pYIN, 5th to 95th percentile), against the clip the
voice was cloned from:

| Model | Temperature | Pitch range | Pitch spread (std) |
|---|---|---|---|
| french (6 layers) | 0.3 | 3.9 semitones | 1.46 |
| french | 0.6 | 7.0 | 2.36 |
| french | 0.9 | 5.4 | 2.11 |
| french_24l | 0.3 | 3.8 | 1.36 |
| french_24l | 0.6 | 5.7 | 1.94 |
| french_24l | 0.9 | 6.3 | 2.27 |
| the real clip (`ref.wav`) | | 7.6 | 2.62 |

At 0.3 the speech uses half the melody of a real voice. LINAGORA's transcripts of the samples
are as good at 0.6 as at 0.3; at 0.9 a few more words slur. The 24-layer model adds no melody,
needs its own voice files (a voice state belongs to one model), and runs at 1.7x real time on
this PC's CPU against 5.3x for the 6-layer one.

The bot sends `voice.tts.temperature` (default 0.6, from 0 to 2) with each `/v1/tts` request, so a
change in the web admin applies to the next reply, with no restart of the bot or the engine.
`VOICE_ENGINE_TTS_TEMPERATURE` (`--tts-temperature`) is only the engine's default for requests
without one, such as `cmd/voicetest`.

## OmniVoice voices (2026-12-19)

Pocket TTS clones a speaker loosely: against held-out clips of one speaker, ECAPA similarity
stays at 0.50-0.63 (two halves of her own clip: 0.82), and it flattens a lively voice into a
calmer, lower one (157 Hz against her 196 Hz, 6 semitones of range against 6-11). No setting
(temperature, flow steps, noise clamp) changes that. `docs/tts-models-research.md` compares the
alternatives; OmniVoice (k2-fsa, a 0.6B Qwen3 backbone over the Higgs Audio v2 codec, weights
CC BY-NC 4.0) came first and clones closest.

**How it runs.** The engine keeps Pocket TTS and adds OmniVoice voices, spoken by
omnivoice.cpp's `tts-server` as a child process (`voice-engine/src/omnivoice.rs`):

- `POST /v1/voice/prepare {"voice"}`: the bot calls it on `/voice join`. The engine starts the
  server (models loaded on the GPU), registers the voice and measures its loudness, so the first
  reply comes without a model load.
- `/v1/tts` with an OmniVoice voice streams the reply piece by piece (sentences, a long first one
  cut at its first comma), the first piece at `--omnivoice-first-steps` (16) MaskGIT steps, the
  rest at `--omnivoice-steps` (32), through the same limiter as Pocket TTS voices.
- `POST /v1/voice/release`: the bot calls it when it leaves its last voice channel; the server
  stops and frees its ~2 GB of VRAM. It also stops after `--omnivoice-idle-secs` (900) without
  speech. Nothing of OmniVoice stays on the GPU between voice sessions.

A voice is `voice-engine/omnivoices/<name>.wav` (10 to 20 s, the speaker's natural voice) and
its transcript `<name>.txt`. A name that is both an OmniVoice and a Pocket TTS voice is spoken by
OmniVoice. Picking the parts: cut silences, keep natural and lively speech, leave out laughter,
put-on voices and acted lines, enhance phone recordings (resemble-enhance restores the band above
8 kHz that Discord voice messages lose), then normalise each part before joining them.

**The fork.** `tts-server` comes from a disgoroq fork of ServeurpersoCom/omnivoice.cpp
(`~/dev/omnivoice.cpp`, branch `msi-perf`), built into the CUDA image from the named build
context `omnivoice`:

| Change | Output | GTX 1060 |
|---|---|---|
| CFG + log_softmax of the MaskGIT steps on 8 threads | byte-identical | -0.6 s per sentence |
| audio heads on the audio window only | byte-identical | small |
| unpadded CFG (`OV_UNPAD_UNCOND=1`) | same quality | -35 % per step |
| prefix K/V cache (`OV_REF_CACHE=prefix`, set by the engine): one forward per request keeps the K/V of every position before the target, each step computes the target only | same quality (ECAPA 0.737/0.601 against 0.748/0.555, WER 3 % against 5 %) | -50 % per step |
| `tts-server --steps` and a per-request `steps` | | |

A cache computed once per voice, from a prompt holding only the reference, was tried and
dropped: the reference then reads as if the end of its transcript were not spoken yet, and the
reply often starts with those words (WER 14 %).

**Measured on msi** (GTX 1060, 18 s reference, Q8_0; the card runs at 90-94 °C and throttles):

| | upstream | fork |
|---|---|---|
| full sentences, 32 steps (time / audio) | 1.8-2.6 | 0.56-0.62 |
| a short first clause, 16 steps | 1.8-2.4 s | 0.75-1.27 s |

Q8_0 suits the card: its quantized matmuls run on DP4A, Q5_K_M is 3x slower there, and
disabling flash attention halves the speed. Q4_K_M loses quality (WER 11-17 %).

**Setup on msi**: put `omnivoice-base-Q8_0.gguf` and `omnivoice-tokenizer-F32.gguf`
(Hugging Face `Serveurperso/OmniVoice-GGUF`) in `voice-engine/omnivoice-models/`, the voice in
`voice-engine/omnivoices/`, and in `.env`:

```
VOICE_ENGINE_OMNIVOICE_SERVER=/usr/local/bin/tts-server
VOICE_ENGINE_OMNIVOICE_MODEL=/omnivoice/omnivoice-base-Q8_0.gguf
VOICE_ENGINE_OMNIVOICE_CODEC=/omnivoice/omnivoice-tokenizer-F32.gguf
```

then set `voice.tts.default_voice` to the voice's name, or choose it for one server with
`/voice voix`. Building the image:
`docker build --target cuda --build-context omnivoice=../omnivoice.cpp -t git.grossebeut.eu/polynux/disgoroq-voice-engine:cuda voice-engine`
(the tag Compose runs), with the
fork (`github.com/polynux/omnivoice.cpp`, private, branch `msi-perf`) cloned beside this
repository. Compose doesn't build it: `additional_contexts` needs a newer Compose than msi's 2.5.
