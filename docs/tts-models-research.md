# TTS models and voice conversion for disgoroq

Research date: 2026-12-19. Sources are primary model cards, repositories, papers,
release notes and two independent benchmark write-ups, linked inline. No models
were downloaded or installed.

## Problem and machine constraints

Current state (from `docs/voice-engine.md`):

- Pocket TTS `french` (6 layers, ~100M) runs at 4.4-4.8x real time on msi CPU,
  first audio around 69 ms, streaming 24 kHz PCM.
- Cloning from ~30 s of clean phone audio gives ECAPA cosine 0.50-0.63 against
  held-out clips of the real speaker; the speaker's own two halves score 0.82.
- Target: French, zero-shot clone from 10-30 s (likely 8 kHz phone band), first
  audio in ~0.5 s, streaming or sentence-by-sentence at >= 1.5x real time, open
  weights licensed for private non-commercial use, preferably Rust (GGUF/llama.cpp,
  ONNX, candle) rather than Python.

Target hardware: GTX 1060 6 GB (Pascal, sm_61, CUDA 12.x, no bf16, slow fp16),
~3 GB VRAM already used by Luciole 1B; i7-8750H CPU, 16 GB RAM. PyTorch has
dropped Pascal, so a deployment path must be ONNX Runtime, GGML/C++ or another
non-PyTorch runtime, or CPU-only.

Metric warning: "speaker similarity" in papers mixes different encoders. A
WavLM-large cosine of 0.70 is not an ECAPA cosine of 0.70. The comparisons below
name the encoder used. Thresholds for this project should be re-measured with the
project's own ECAPA setup.

## Short answer

No open model under ~600M has published evidence of ECAPA similarity near the
real-speaker ceiling in French with fast CPU/6 GB-Pascal streaming. The best
zero-shot French cloning evidence so far is **OmniVoice** (ECAPA-TDNN 0.753 on the
IWSLT FR blindset, 0.801 SIM-o on MiniMax FR), but it is a non-autoregressive
diffusion model with sentence-level output and unproven speed on the GTX 1060.
The safest route to near-real timbre on this machine is **Pocket TTS + a trained
RVC v2 voice-conversion stage**, which keeps the current streaming TTS and adds a
small ONNX converter; it needs a few minutes of data rather than 30 s.
**Sopro V2 Turbo** is the best small Apache-2.0 French option to test against
Pocket TTS, but its French is secondary in training and it still needs on-device
measurement.

Ranked routes and the measurement plan are in the last two sections.

---

## 1. TTS models

### Summary table

| Model | Params | French support | Cloning | Streaming / TTFA | Runtime for Rust/ONNX | License | Fit for msi |
|---|---:|---|---|---|---|---|---|
| **OmniVoice** | 0.6-0.8B | 646 langs; strong FR evals | 3-20 s ref + transcript (optional ASR) | NAR; sentence-level | GGUF via `omnivoice.cpp` (C ABI) | weights CC-BY-NC 4.0; code Apache-2.0 | Best quality; speed on 1060 unproven |
| **Sopro V2 Turbo** | 120M | fr listed; FR WER/SIM published | 5-20 s ref | streaming, ~300 ms claim; audio.cpp ~0.4-1.8 s | PyTorch; GGUF via `audio.cpp`; ONNX WebGPU/WASM | Apache-2.0 | Best small French candidate; verify latency |
| **Qwen3-TTS 0.6B Base** | 0.6B talker | 10 langs incl. fr | ~3 s ref + transcript | streaming; 97 ms claim on good GPU | PyTorch; GGUF via `qwentts.cpp` | Apache-2.0 | Quality reference; user measured too slow on 1060 |
| **Chatterbox Multilingual V3** | 500M | 23-25 langs incl. fr; FR CER 6-8% | short clip; no transcript needed | non-streaming in OSS; H100 TTFB <300 ms | Python; `chatterbox-rs` Rust/ONNX only Turbo (EN) | MIT (retired archive) | Too slow on 1060; French not priority |
| **NeuTTS Nano French** | 117M active (229M total) | French-only model | ~3 s ref + transcript | GGUF streaming only | GGUF/llama.cpp; ONNX decoder | NeuTTS Open License 1.0 | Rust-friendly, but weak French similarity |
| **CosyVoice 3** | 0.5B | 9 langs incl. fr; no FR metrics found | zero-shot prompt | bi-streaming; 150 ms claim | PyTorch/vLLM/TRT; community ONNX | Apache-2.0 | Too heavy for Pascal without an ONNX port |
| **Fish/OpenAudio S1-mini** | 0.5B class | 13 langs incl. fr; card gated | zero-shot prompt | yes | Python; Rust Metal engine (Apple) | CC-BY-NC-SA-4.0, gated | Not verified; newer Fish models too big |
| **IndexTTS2** | ~1.5B | en/zh only | yes | not suited | Python | bilibili license (conditions) | No French |
| **VoxCPM2** | 2B | 30 langs incl. fr | short clip; ref+transcript mode | streaming | Python, Nano-vLLM | Apache-2.0 | Needs bf16/8 GB VRAM; too big/slow |
| **Kyutai TTS 1.6B** | 1.8B | en/fr | precomputed voice embeddings only | streaming, 1.28 s text delay | Python (Moshi) | CC-BY-4.0 | No arbitrary zero-shot cloning; too big |
| **Voxtral TTS** | 4B | 9 langs incl. fr | paper says 3 s ref; release ambiguity | streaming | vLLM-Omni, >=16 GB GPU | CC-BY-NC-4.0 | Not fit |
| **F5-TTS French** | 336M | community French finetune | ref + transcript | non-streaming (32 steps) | Python/PyTorch | weights CC-BY-NC-4.0 | Too slow on Pascal; no French metrics |
| **Kokoro-82M** | 82M | 1 French preset voice | **no** (no encoder released) | streaming/ONNX fast | ONNX, Rust crates exist | Apache-2.0 | Cannot clone |
| **Phonon 40m-fr** | 40M | French model | **preset voices only** in open release | streaming | GGUF, Rust `ptts`, C ABI | CC-BY-NC-4.0 | Not a cloning option locally |

### OmniVoice (k2-fsa/Xiaomi)

- Sources: [HF model card](https://huggingface.co/k2-fsa/OmniVoice),
  [GitHub](https://github.com/k2-fsa/OmniVoice),
  [arXiv 2604.00688](https://arxiv.org/abs/2604.00688),
  [GGUF card](https://huggingface.co/Serveurperso/OmniVoice-GGUF),
  [omnivoice.cpp](https://github.com/ServeurpersoCom/omnivoice.cpp).
- Size: 0.8B total in the paper's table including tokenizer; Qwen3-0.6B (612M)
  bidirectional backbone; Higgs Audio v2 tokenizer (8 RVQ codebooks). GGUF Q8_0
  is 656 MB base + 289 MB tokenizer (Q4_K_M 407 MB + 252 MB; F32 2.46 GB + 734 MB).
- French: listed among 646 languages. Evaluated directly:
  - MiniMax-Multilingual-24 French: WER 3.347, SIM-o 0.801 (WavLM-based
    ECAPA-TDNN), versus MiniMax 0.628 and ElevenLabs 0.535 SIM-o
    ([paper, Table 3](https://arxiv.org/html/2604.00688v3)).
  - FLEURS-Multilingual-102 French CER 1.95 vs ground truth 2.13
    (paper, Appendix C).
  - IWSLT 2026 FR blindset (ECAPA-TDNN): OmniVoice baseline WER 0.079, CER
    0.020, SIM 0.753; comparisons on the 4-speaker subset: Chatterbox WER
    0.111/SIM 0.619, Qwen3-TTS (1.7B Base) WER 0.050/SIM 0.533, VoxCPM2 WER
    0.128/SIM 0.575, XTTS-v2 WER 0.082/SIM 0.445
    ([IWSLT paper, Tables 2-3](https://arxiv.org/html/2604.26136v2)).
- Cloning: reference audio + optional reference transcript; if `ref_text` is
  omitted the Python API runs Whisper locally to transcribe it. Paper speed test
  uses a 3 s prompt; benchmarks use 10-20 s. A `<|denoise|>` prompt instruction
  handles noisy references; it raised UTMOS 4.23->4.32 but lowered SIM-o
  0.697->0.668 on LibriSpeech-PC, so test both on phone-band audio. Longer prompt
  improved ECAPA in a third-party test: 0.81 (7-12 s) vs 0.88 (19 s) raw, at the
  cost of ~3 GB more VRAM ([mimvox benchmark](https://github.com/tarpetos/mimvox/blob/master/docs/performance.md)).
- Speed:
  - Paper, H20 + PyTorch: RTF 0.0319 at 16 steps, 0.0598 at 32 steps, batch 1
    (Table 8).
  - 4090 + C++ `audio.cpp`/OmniVoice runtime, voice cloning, 16 steps, f16:
    106 ms for a 5-word sentence (2.4 s audio) to 270 ms for 30 words; gives
    2.3 GB GPU memory ([concurrency benchmark](https://github.com/0xShug0/audio.cpp/blob/main/docs/reports/omnivoice_concurrency_benchmark.md)).
  - RTX 4070, Python: RTF 0.13 at 16 steps / 0.28 at 32 steps; first audio ~1.5 s
    / ~2.6 s; a patched packed-attention loop reached first chunk 0.45-0.53 s and
    RTF 0.06-0.10 for English after the voice was warm (mimvox).
  - CPU is not viable for interactive use: 16-core Strix Halo CPU measured RTF
    1.52 at 8 steps and 5.48 at 32 steps with a 10 s reference
    ([third-party](https://sleepingrobots.com/dreams/omnivoice-strix-halo));
    an 8-core Ryzen took 37-49 s for 2.6 s of speech at 16 steps (mimvox).
- Runtime: Python/PyTorch; GGUF via `omnivoice.cpp`, a C++17/GGML port with a
  plain C ABI (`ov_*`, shared library option) for Rust bindgen, server with PCM
  streaming and a resident cloned-voice registry. The model is a diffusion
  language model (iterative unmasking, 32 steps default; 8/16/32 evaluated), so
  audio for one text segment is produced as a whole. "Streaming" is sentence/
  segment level, not frame level.
- License: weights CC-BY-NC 4.0, code Apache-2.0, codec Higgs Audio v2 Apache-2.0,
  `omnivoice.cpp` MIT. Private non-commercial use is allowed by the weights license.
- Quality: strongest published French zero-shot cloning of this survey. Step
  reduction is cheap: on LibriSpeech-PC/Seed-TTS, 16 steps kept SIM-o 0.728/0.735
  and WER 1.50/1.72 vs 32 steps 0.729/0.741 and 1.30/1.60 (paper Appendix B).
- Not verified: speed on GTX 1060/Pascal and on i7-8750H; real first-audio latency
  for one short French sentence on msi.

### Sopro V2 Turbo (samuel-vitorino / HALO Research)

- Sources: [HF card](https://huggingface.co/samuel-vitorino/sopro-v2-turbo),
  [GitHub](https://github.com/samuel-vitorino/sopro),
  [blog](https://research.haloneuro.ai/posts/sopro-v2),
  [audio.cpp model guide](https://raw.githubusercontent.com/0xShug0/audio.cpp/main/docs/models/sopro_tts.md),
  [ONNX web README](https://github.com/samuel-vitorino/sopro/blob/main/web/README.md).
- Size: 120M parameters; 24 kHz mono; f16 GGUF is 318 MB in a single file;
  safetensors checkpoint ~486 MB model plus encoders/vocoder (~633 MB total).
- Language: English, European Portuguese, French, German. French numbers from the
  release blog (WavLM speaker-verification similarity, Whisper large-v3 WER):
  - MiniMax multilingual FR: Sopro V2 Turbo (2 steps) WER 4.60 / SIM 0.702;
    streaming WER 4.93 / SIM 0.692; for reference MiniMax-Speech 4.10/0.628,
    ElevenLabs Multilingual v2 5.22/0.535, and Sopro 0.5B teacher 4.29/0.729.
  - Seed-TTS test-en: WER 1.63 / SIM 0.655 (2 steps), streaming 1.44/0.649;
    LibriSpeech-PC: 1.79/0.654, streaming 1.88/0.646.
  - French audio samples are on the blog (two read sentences).
- Training data: Emilia YODAS, LibriTTS-R, FalAR; focus on English and European
  Portuguese, French and German kept supported. No French-specific benchmark
  beyond the multilingual table was found.
- Cloning: zero-shot from 5-20 s reference audio; no transcript of the reference
  required ([GitHub README](https://github.com/samuel-vitorino/sopro)). The
  `audio.cpp` implementation crops the reference at a pause, resamples to 24 kHz
  and level-normalises it.
- Streaming and latency:
  - Release claims ~300 ms time-to-first-audio and 0.21 RTF streaming on an M3
    laptop CPU (0.24 offline, 0.07 RTF on H100).
  - `audio.cpp` measured on 6 threads of an 8-core Apple M-series CPU: first chunk
    arrives 1.6-1.8 s after request without a voice cache (0.3-0.45 s reference
    encoding + 0.8-0.95 s prompt solve + 0.4-0.5 s first chunk for a 10 s
    reference), about 0.2 s per later 0.68 s chunk. With `voice_cache_slots`
    (prompt pre-solved), first chunk drops to ~0.4-0.5 s. Streaming output is not
    bit-identical to offline (chunk-limited attention and its own noise draws).
- Runtime: PyTorch; official ONNX export used by the browser runtime (WebGPU/WASM)
  and an npm package; GGUF f16 and a C++ CLI with streaming and voice cache via
  `audio.cpp`. No official native ONNX Runtime server or Rust crate was found.
- License: Apache-2.0; training code is not planned for release. No watermark.
- Caveats: deliberately minimal text frontend (numbers/symbols and mixed-language
  sentences are weak; a French normalizer in front is required), and the streaming
  path trades some quality (SIM 0.702 -> 0.692 in French).

### Qwen3-TTS 0.6B Base (quality reference)

- Sources: [HF 12Hz 0.6B Base](https://huggingface.co/Qwen/Qwen3-TTS-12Hz-0.6B-Base),
  [GitHub](https://github.com/QwenLM/Qwen3-TTS),
  [technical report](https://arxiv.org/html/2601.15621),
  [GGUF card](https://huggingface.co/Serveurperso/Qwen3-TTS-GGUF),
  [third-party benchmark](https://oinf.org/tts/qwen3-tts-0-6b-base).
- Size: 0.6B talker (vendor benchmark lists 0.91B total); 12 Hz tokenizer; 24 kHz
  output; Apache-2.0; 10 languages including French; 3 s voice cloning; 97 ms
  end-to-end streaming latency claim on the HF card (on suitable hardware).
- Quality: OmniVoice's comparison table lists Qwen3-TTS (1.1B variant) at
  LibriSpeech-PC WER 1.60 / SIM-o 0.704 and Seed-TTS-en 1.54 / 0.708. The IWSLT
  FR blindset used the **1.7B** Base checkpoint: lowest FR WER (0.050) but SIM
  0.533 (ECAPA-TDNN), below OmniVoice 0.753 and Chatterbox 0.619
  ([IWSLT](https://arxiv.org/html/2604.26136v2)). The user's own earlier test of
  the 0.6B Base was reported as "very good cloning" but too slow on the 1060;
  that is the relevant quality reference.
- Speed: third-party vLLM-Omni BF16 measurements: RTX 3090 median TTFA 73 ms,
  RTF 0.149; L4 TTFA 133 ms, RTF 0.258; L40S TTFA 60 ms, RTF 0.113
  ([OINF](https://oinf.org/tts/qwen3-tts-0-6b-base)). No Pascal/1060 numbers.
- Runtime: PyTorch; GGUF via `qwentts.cpp` (C++17/GGML, CPU/CUDA/Metal/Vulkan):
  0.6B Q8_0 talker 993 MB + tokenizer 291 MB, Q4_K_M 629 MB + 255 MB. The GGUF
  card claims first place for TTFA in the HF Open TTS leaderboard streaming
  benchmark as of 2026-09-09 (hardware not stated on that page). Also used with
  `faster-qwen3-tts`, which has an experimental GGML (qwentts.cpp) backend and
  CUDA-graph Torch backend.
- Verdict: keep as the quality target, not as the msi runtime until a 1060
  measurement with `qwentts.cpp` (Q8_0/Q4_K_M, 12 Hz streaming chunks) contradicts
  the user's earlier slowness result.

### Chatterbox (Resemble AI)

- Sources: [HF card](https://huggingface.co/ResembleAI/chatterbox),
  [GitHub](https://github.com/resemble-ai/chatterbox),
  [V3 release post](https://www.resemble.ai/resources/chatterbox-multilingual-v3-tts-with-embedded-watermarking-for-25-languages),
  [Flash card](https://huggingface.co/ResembleAI/chatterbox-flash).
- Multilingual V3: 0.5B Llama-based backbone, 23-25 languages including French,
  MIT, cloning from a short `audio_prompt_path` reference clip (no transcript
  needed), Perth watermark embedded by default. Trained on 36.7k h multilingual
  data in V3 (up from 25.6k). The repo is an archived research release since
  August 2026 (no support or updates).
- French evidence: V3 blog puts French in the 6-8% CER band (with Hindi, Polish,
  Arabic), well behind Italian/German (<0.2%) and English (0.65%). IWSLT FR
  blindset: WER 0.111, CER 0.045, ECAPA-TDNN SIM 0.619. There is no French
  single-language pack (packs are zh, es-MX, es-ES, pt-BR, pt-PT, hi).
- Speed: V3 blog reports TTFB under 300 ms and RTF ~0.2 (about 5x real time) on a
  single H100 with unoptimized PyTorch. Third-party OINF lists median TTFA 3250 ms
  and RTF 0.87 on an L4 in FP32 (vLLM-Omni, generic "chatterbox" listing:
  [OINF](https://oinf.org/tts/chatterbox)). On a 1060, expect slower than real time;
  Pascal also blocks the PyTorch route.
- Runtime: Python/PyTorch; community multilingual ONNX export (v2) exists;
  `chatterbox-rs` 0.2.0 is a Rust ONNX Runtime port but its documented pipeline is
  Chatterbox-Turbo (350M, English only). `chatterbox.cpp`/QVAC ports are
  community Turbo-oriented. Official open-source streaming for Multilingual V3
  was not verified; TTFB numbers come from the vendor and NVIDIA NIM, and
  community vLLM streaming servers exist.
- Other 2026 variants: Chatterbox-Turbo (350M, English), Chatterbox-Nano (110M,
  English, 3x real time on 8 CPU cores per repo README), Chatterbox-Flash (0.5B,
  English, block-diffusion streaming, TTFP 103-118 ms, RTF 0.076-0.107 at default
  config, MLX M4 RTF 0.665-0.778, Seed-TTS-en SIM-o 0.704 / WER 1.96). None of
  those cover French.
- Verdict: not a good French route for msi.

### NeuTTS Air / Nano / French (Neuphonic)

- Sources: [GitHub](https://github.com/neuphonic/neutts),
  [Nano French card](https://huggingface.co/neuphonic/neutts-nano-french),
  [Q8 GGUF](https://huggingface.co/neuphonic/neutts-nano-french-q8-gguf),
  [model overview](https://www.neuphonic.com/models/tts),
  [NeuTTS vs Pocket TTS](https://www.neuphonic.com/blog/neutts-vs-pocket-tts),
  [Gradium vendor benchmark](https://gradium.ai/blog/phonon-multilingual-smaller-clearer-better).
- Air: ~360M active / 552M total, English only, Apache-2.0, 3 s reference.
- Nano: ~116.8M active / ~228.7M total; separate English, French, German, Spanish
  models; 24 kHz output; NeuCodec 50 Hz single-codebook codec; cloning from "a few
  seconds" with both reference audio and reference text; GGUF Q4/Q8 and streaming
  only when using GGUF; outputs carry Perth watermark; license NeuTTS Open License
  1.0 (Neuphonic's comparison says free for research and commercial below
  $5M annual revenue—license text itself was not read, gated).
- French support: dedicated `neuphonic/neutts-nano-french` model; requires
  `espeak-ng` (v1.52.0 recommended) for phonemization, which is an extra native
  dependency for a Rust engine. French reference sample `samples/juliette.wav` is
  in the repo. No French metrics on the model card.
- Measured French quality (third-party vendor Gradium, WavLM-large similarity and
  Whisper-large-v3 WER): NeuTTS Nano WER 4.11%, similarity 64.70%; Pocket TTS
  2.87% / 77.65%; Phonon 2.18% / 78.98%. On English Seed-TTS, Gradium measured
  Nano WER 1.71% and WavLM speaker similarity 40.15% vs Air 47.51%
  ([Gradium on-device benchmark](https://gradium.ai/content/on-device-tts-benchmark-2026)).
  This is the opposite of a cloning-fidelity fix versus Pocket TTS.
- Speed: llama-bench on Q4_0 backbone only (codec excluded): Nano 221 tok/s on
  Ryzen 9 HX 370 (16 threads), 195 tok/s on M4, 45 tok/s on Galaxy A25. No full
  pipeline RTF published by Neuphonic.
- Newer: NeuTTS-2M enterprise (62.4M active, 7 languages including French, 0.55
  RTF on one Xeon thread, 610 MB peak) is not an open license; NeuTTS-2E (125M)
  is English only; NeuTTS-Max is cloud. None is a drop-in open French upgrade.
- Verdict: Rust/GGUF-friendly and already named as a fallback in
  `docs/voice-engine.md`, but no evidence it would improve speaker similarity over
  Pocket TTS, and it adds `espeak-ng` and watermarking/licensing constraints.

### CosyVoice 3 (FunAudioLLM)

- Source: [HF Fun-CosyVoice3-0.5B-2512](https://huggingface.co/FunAudioLLM/Fun-CosyVoice3-0.5B-2512).
- 0.5B open checkpoint (RL variant also released), Apache-2.0, 9 languages
  including French, cross-lingual zero-shot cloning, bi-streaming with a claimed
  150 ms latency, text normalization built in. Seed-TTS-en WER 2.24 (1.68 RL),
  speaker similarity 71.8% (69.5% RL); test-zh CER 1.21. No French evaluation is
  published in the card.
- Runtime: Python/PyTorch, vLLM/TensorRT paths; No official ONNX/Rust; a
  community ONNX engine exists for older CosyVoice-300M (`voiceclonnx`), and its
  int8 path failed on a one-sentence test.
- Speed: third-party listing reports 732 ms median first audio and RTF 0.31 on L4
  BF16 with vLLM-Omni ([OINF listing](https://oinf.org/tts/cosyvoice3-0-5b),
  secondary). Without an ONNX/GGML port it is not deployable on Pascal.
- Verdict: good multilingual architecture and license, wrong runtime/hardware for
  6 GB Pascal; French quality unverified.

### Fish Speech / OpenAudio S1-mini (Fish Audio)

- Sources: [HF S1-mini](https://huggingface.co/fishaudio/s1-mini),
  [fish-speech repo](https://github.com/fishaudio/fish-speech).
- S1-mini: 0.5B-class Dual-AR model, **gated** on Hugging Face, license
  CC-BY-NC-SA-4.0, 13 language tags including French. Model card was not readable
  without access, so reference length, French evidence, speed and exact parameter
  count are not verified. Newer Fish flagship releases are S2-Pro (4B, research
  license) and Drama 3 (35B-A3B, community license), far too large for msi.
- Runtime: Python/PyTorch; a Rust engine exists for OpenAudio S1-mini on Apple
  Metal (`vega-tts-metal`), not a portable ONNX/CUDA path.
- Verdict: non-commercial share-alike, gated, unverified French quality, large
  runtime; not a shortlist candidate.

### IndexTTS2 (bilibili)

- Sources: [HF card](https://huggingface.co/IndexTeam/IndexTTS-2),
  [license](https://huggingface.co/IndexTeam/IndexTTS-2/raw/main/LICENSE.txt).
- Languages: English and Chinese only on the model card; ~1.5B parameters;
  bilibili Model Use License (use permitted with conditions, but a separate license
  is required above 100M MAU or RMB 1B revenue).
- No French; excluded.

### VoxCPM / VoxCPM2 (OpenBMB)

- Sources: [VoxCPM2 card](https://huggingface.co/openbmb/VoxCPM2),
  [repo](https://github.com/OpenBMB/VoxCPM).
- VoxCPM2: 2B parameters, tokenizer-free diffusion autoregressive, 30 languages
  including French, 48 kHz output, bf16, ~8 GB VRAM, RTF ~0.30 on RTX 4090,
  ~0.13 with Nano-vLLM, streaming, Apache-2.0. IWSLT FR blindset (4-speaker
  subset): WER 0.128, ECAPA-TDNN SIM 0.575.
- VoxCPM (v1) is a 0.5B model with strong zh/en numbers in CosyVoice's table;
  VoxCPM2 is the multilingual release. Too large and bf16-dependent for the GTX
  1060, and slower than the target on a 4070/4090.

### Kyutai TTS (tts-1.6b-en_fr)

- Source: [HF card](https://huggingface.co/kyutai/tts-1.6b-en_fr).
- 1.8B (1B backbone + 600M depth transformer; "1.6B" is a misnomer in the name),
  CC-BY-4.0, English and French, Mimi codec at 12.5 Hz, streaming text-in/audio-out
  with 16-step (1.28 s) text/audio shift, trained on 2.5M h public audio with
  Whisper-medium synthetic transcripts. Streaming throughput claim 75x in batches.
- Voice conditioning uses pre-computed voice embeddings from the
  `kyutai/tts-voices` repo; the card says the authors deliberately restrict voice
  cloning to pre-computed embeddings. No arbitrary 30 s zero-shot cloning from
  user audio is advertised; how to create a new embedding is not documented in the
  card (not verified). Too large for 6 GB Pascal and no French quality metric
  published in the card.

### Voxtral TTS (Mistral AI)

- Sources: [HF card](https://huggingface.co/mistralai/Voxtral-4B-TTS-2603),
  [arXiv 2603.25551](https://arxiv.org/abs/2603.25551),
  [Mistral release note](https://docs.mistral.ai/resources/release-notes/2026-03-23-voxtral-tts-release).
- 4B parameters, CC-BY-NC-4.0, 9 languages including French, 24 kHz, 20 preset
  voices, BF16 weights, requires a single GPU with >=16 GB VRAM, served with
  vLLM-Omni. Reported on H200: 70 ms latency, RTF 0.103 at concurrency 1
  (500-character text, 10 s audio reference). Paper abstract says it generates
  from 3 s of reference audio and reports a 68.4% human win rate over ElevenLabs
  Flash v2.5 for multilingual cloning.
- Cloning-release ambiguity: the HF card says "20 preset voices and easy
  adaptation to new voices" and benchmarks with a 10 s audio reference, but a
  conference talk summary says the cloning encoder was not released and users can
  only pick preset voices ([The Decoder](https://the-decoder.com/mistrals-first-open-weight-tts-model-voxtral-clones-voices-from-three-seconds-of-audio-across-nine-languages/)).
  Not resolved from primary release files here.
- Verdict: >16 GB VRAM requirement rules it out for msi regardless.

### F5-TTS French finetune

- Sources: [F5-TTS shared models](https://raw.githubusercontent.com/SWivid/F5-TTS/main/src/f5_tts/infer/SHARED.md),
  [RASPIAUDIO/F5-French-MixedSpeakers-reduced](https://huggingface.co/RASPIAUDIO/F5-French-MixedSpeakers-reduced).
- F5-TTS base is 336M, flow-matching, non-streaming (32 steps typical), model
  weights CC-BY-NC-4.0. The French community checkpoint is trained on French
  LibriVox public-domain material: round 1 single speaker (80k samples, 100
  epochs), round 2 multiple speakers (120k samples, 150 epochs). No French WER,
  similarity or MOS was published.
- Python/PyTorch only; non-streaming diffusion and Pascal's lack of PyTorch
  support make it a poor fit.

### Kokoro-82M

- Sources: [HF card](https://huggingface.co/hexgrad/Kokoro-82M),
  [VOICES.md](https://huggingface.co/hexgrad/Kokoro-82M/blob/main/VOICES.md).
- 82M, Apache-2.0, 54 preset voices across 8 languages. French has exactly one
  preset voice (`ff_siwis`), trained on <11 h SIWIS data (grade B-).
- The card describes StyleTTS2 + ISTFTNet, "Decoder only: no diffusion, no
  encoder release": there is no voice encoder and no cloning. Not a candidate for
  voice cloning. (It could voice a VC pipeline efficiently, but gives no advantage
  over the existing Pocket TTS voice.)

### Newer 2026 releases checked

- **Gradium Phonon** (Oct 2026): open `phonon-40m-fr` is a 40M-parameter French
  model, 74.6 MB q8 GGUF, 24 kHz, streaming, CC-BY-NC-4.0. French vendor numbers:
  Elo 2072 from 172 raters, 2.4% hard-set WER, 1.3% Seed-TTS LLM WER; the card
  says it is built on Pocket TTS/Mimi and runs on the `xn-ptts` runtime (Rust
  crate `ptts`, C ABI). However the open model ships **preset voices only**; the
  card says instant voice cloning and voice design are available through Gradium
  studio. An earlier 2026 ~100M Phonon was benchmarked with cloning from a 10 s
  reference across five languages (French WER 2.18%, WavLM similarity 78.98% vs
  Pocket TTS 2.87%/77.65%, NeuTTS Nano 4.11%/64.70%), but that checkpoint was not
  found as an open release
  ([HF card](https://huggingface.co/gradium/phonon-40m-fr),
  [blog](https://gradium.ai/blog/phonon-multilingual-smaller-clearer-better),
  [release blog](https://gradium.ai/blog/gradium-releases-phonon)).
- **Chatterbox-Flash** and **Chatterbox-Nano** (2026): see Chatterbox section;
  English only.
- **NeuTTS-2M**: enterprise on-device, French included, not open.
- **FireRedTTS3-Base**: mentioned in the Mimvox benchmark as 24 languages,
  Apache-2.0, ~3B parameters with autoencoder, 12.3 GB download, Windows RTF
  ~2.0 (slower than real time), 6 GB VRAM + 13.5 GB host RAM; too big for 6 GB
  Pascal and not otherwise verified here.

---

## 2. Voice conversion after Pocket TTS

Pocket TTS already runs fast and streams on CPU. Post-conversion means taking
the PCM output (24 kHz) and re-voicing it into the target speaker. The trade-off
is an extra 100-500 ms and the risk that conversion damages intelligibility or
prosody.

### Comparison

| System | Type / data | Params | Latency / speed | Runtimes | License | Timbre evidence | Verdict |
|---|---|---|---|---|---|---|---|
| **RVC v2** | any-to-one, trained per speaker; ~6-10+ min | ContentVec + RMVPE + VITS (per-voice ~small) | 170 ms e2e (90 ms ASIO); RTF 0.032 on 4070 | ONNX (voiceclonnx); Rust `vc-rs` (unverified) | MIT code + MIT ContentVec + Apache-2.0 RMVPE | ECAPA 0.86-0.94 with 6.4 min data (Mimvox) | **Best timbre**, needs data/training |
| **Seed-VC** | zero-shot 1-30 s ref; v1 tiny 25M / offline 98M; v2 67M CFM + 90M AR | content encoders dominate | RT 430 ms on 3060 laptop; RTF 0.12-0.22 on 4070 | Python; unofficial ONNX (v2 0.9 GB fp16, RTF 0.43 CUDA); pure-Rust claim unverified | GPL-3.0 | ECAPA 0.33-0.44 hold-out (from 0.04); WavLM 0.855 | Best zero-shot gain, GPL + moderate |
| **Chatterbox VC** | zero-shot; conditional decoder + speaker encoder (no LM) | 0.5B-class parts | ~14x real time on 4070 in one test | ONNX (voiceclonnx engine), Python | MIT | ZONOS3 sim 0.67 vs Seed-VC 0.68; changed sounds 16.9% vs 15.5% | Good MIT alternative to Seed-VC |
| **MeanVC / MeanVC2** | zero-shot streaming; 14M / 18M | Fast-U2++ + DiT + Vocos | MeanVC2: 110 ms e2e, RTF <0.633 1 CPU core, 40 ms chunks | Python/PyTorch + JIT; no verified ONNX/Rust | Apache-2.0 | Paper claims SOTA-like; EN/ZH only | Latency ideal, French unproven |
| **OpenVoice v2** | tone-color converter, any-to-any | VITS-style converter + ref encoder | RTF 0.01-0.03, 0.4 GB VRAM on 4070 | ONNX (voiceclonnx), GGUF (audio.cpp Tone Color VC) | MIT | ECAPA 0.12-0.19 vs 0.04 unconverted; SECS 0.755 vs Seed-VC 0.868 | Too weak |
| **kNN-VC** | zero-shot kNN on WavLM features; 10-60 s (plateau ~5 min) | WavLM-Large + HiFi-GAN | RTF 0.01-0.03, 1.7-2.2 GB VRAM on 4070 | ONNX (WavLM 387 MB fp32/98 MB int8 + HiFiGAN 63 MB) | MIT | ECAPA 0.32-0.39; UTMOS 3.0-3.2; WER ~4-5% (base Whisper) | Rough, not best |

### RVC v2 (Retrieval-based Voice Conversion)

- Sources: [WebUI repo](https://github.com/RVC-Project/Retrieval-based-Voice-Conversion-WebUI),
  [voiceclonnx RVC engine](https://raw.githubusercontent.com/TigreGotico/voiceclonnx/dev/docs/engines/rvc.md),
  [mimvox measurements](https://github.com/tarpetos/mimvox/blob/master/docs/performance.md).
- Any-to-one: target speaker identity is baked into a per-voice model trained on
  the target. The official README recommends at least 10 minutes of low-noise
  speech (the project title says "data <= 10 mins"); Mimvox trained a 40 kHz RVC
  model on 6.4 minutes for 300 epochs in ~55 minutes on an RTX 4070.
- Inference: ContentVec (HuBERT-based content encoder) + RMVPE F0 predictor +
  VITS `net_g` synthesizer; output 40 or 48 kHz depending on model. README reports
  170 ms end-to-end latency (90 ms with ASIO). Mimvox measured RVC RTF 0.032
  (0.3-0.6 s per 5-20 s segment) on a 4070, and ~1-2 GB VRAM for the RVC worker.
- Timbre: Mimvox ECAPA (`spkrec-ecapa-voxceleb`, speechbrain) similarity:
  - OmniVoice zero-shot 0.81 -> **+ RVC 0.94** (English, 6.4 min model).
  - IndexTTS-2.5 0.75-0.80 -> **+ RVC 0.86-0.88**, against a 0.88 ceiling of the
    speaker's own recordings; WER with RVC 0.0-1.2%.
  - RVC in a non-native language: at index rate 1.0 an English-only feature index
    garbled Ukrainian (WER 25% vs 6%); at 0.3 words survived and similarity fell
    only 0.87 -> 0.84. For French speech with French-enough training data, set
    index rate 1.0; otherwise test 0.3.
- Quality risk: a community RVC model in the voiceclonnx one-sentence demo had
  38% WER (fp32), while Mimvox's trained model had 0-1.2%. Per-voice quality is
  highly model-dependent; the voice model must be evaluated with WER.
- Runtime: ONNX Runtime via community ONNX exports (`voiceclonnx` uses
  ContentVec + RMVPE base ONNX plus a user-supplied per-voice `.onnx`; helper
  converts `.pth` to `.onnx`); a Rust project `shirohata/vc-rs` claims real-time
  RVC with ONNX on Windows ML/TensorRT (not verified here). License MIT for the
  WebUI; ContentVec MIT, RMVPE Apache-2.0.
- Data requirement is the main mismatch: the owner currently has ~30 s. With only
  30 s, RVC is not trainable to the above quality; a few minutes of clean audio
  (the brief mentions a few minutes) are needed.

### Seed-VC

- Sources: [repo](https://github.com/Plachtaa/seed-vc),
  [EVAL.md](https://raw.githubusercontent.com/Plachtaa/seed-vc/main/EVAL.md),
  [ONNX v2 card](https://huggingface.co/moonbox-dev/Seed-VC-v2-ONNX),
  [mimvox](https://github.com/tarpetos/mimvox/blob/master/docs/performance.md).
- Zero-shot voice conversion from 1-30 s of reference speech, 22.05 kHz output,
  no training. Models: v1 tiny `seed-uvit-tat-xlsr-tiny` (25M DiT, XLSR-large
  content encoder, HiFT vocoder, "suitable for real-time"); v1 offline
  whisper-small/wavenet 98M; v2 `hubert-bsqvae-small` (67M CFM + 90M AR,
  "best in suppressing source speaker traits").
- Latency: README's real-time GUI table on an RTX 3060 laptop with the 25M tiny
  model, 10 diffusion steps, 0.18 s block: **430 ms latency** (150 ms inference
  per chunk); algorithm delay ~300 ms + device ~100 ms. Offline v1 on a 4070:
  RTF 0.12-0.22 depending on steps, 1.5 GB VRAM; 12 steps gave no ECAPA drop vs
  25 in Mimvox's 28-clip check.
- Quality: Seed-VC's own EVAL.md (LibriTTS source, 12 in-the-wild references,
  Resemblyzer SECS): Seed-VC 0.8676 SECS / 11.99 WER / 2.92 CER vs OpenVoice
  0.7547 / 15.46 / 4.73 and CosyVoice 0.8440 / 18.98 / 7.29. On Mimvox's single
  speaker with ECAPA: converting a native TTS voice to the owner gave hold-out
  ECAPA 0.33-0.44 (unconverted 0.041; ceiling 0.88), WavLM-SV 0.855, WER 0% in
  their test. Good zero-shot gain, far short of trained RVC.
- Runtime: PyTorch; an unofficial ONNX v2 export exists (fp16 0.90 GB, int8
  0.72 GB; CUDA RTF 0.43 on RTX 3080 laptop, speaker similarity 0.906/0.932,
  WER 2.6% English/CER 27.1% Chinese in their 12-conversion set) and is GPL-3.0.
  A search result named `thewh1teagle/seed-vc-rs` (pure Rust ONNX), but fetching
  the repo returned 404, so Rust support is unverified. Upstream Seed-VC was
  archived by its author on 2025-11-21 per a maintained fork
  ([fork README](https://github.com/jiaheguo521/seed-vc-realtime)); the fork
  continues real-time work.
- License: GPL-3.0 (code and model cards), which constrains shipping inside a
  proprietary binary.

### Chatterbox voice converter (MIT alternative)

- Source: [voiceclonnx Chatterbox engine](https://raw.githubusercontent.com/TigreGotico/voiceclonnx/dev/docs/index.md)
  and [mimvox](https://github.com/tarpetos/mimvox/blob/master/docs/performance.md).
- Runs only Chatterbox's speech encoder + conditional decoder as a voice
  conversion graph (no LLM); ONNX via `voiceclonnx`, MIT weights.
- Mimvox compared it to Seed-VC on one speaker, 70 languages, 4 sentences each,
  10 vs 12 steps on RTX 4070: Chatterbox changed 16.9% of sounds vs 15.5%,
  similarity 0.67 vs 0.68 (ZONOS3 embedding), wrong letters 8.0% vs 7.3%, speed
  14.1x vs 13.7x real time. Equivalent to Seed-VC in that test, with MIT instead
  of GPL-3.0.

### MeanVC / MeanVC2

- Sources: [MeanVC repo](https://github.com/ASLP-lab/MeanVC),
  [MeanVC2 repo](https://github.com/ASLP-lab/MeanVC2),
  [MeanVC2 card](https://huggingface.co/ASLP-lab/MeanVC2).
- Apache-2.0, zero-shot streaming voice conversion. MeanVC: 14M, streaming
  chunk-wise DiT with mean flows, offline default 2 steps, latency ~211 ms
  (160 ms config). MeanVC2: ~18M, Fast-U2++ streaming ASR encoder (WeNet) ->
  content bottleneck features -> 4-layer DiT CFM (mean flows, 1 NFE) -> Vocos
  16 kHz; ECAPA/WavLM speaker encoder; 110 ms end-to-end first-packet latency at
  40 ms chunks, full-pipeline RTF < 0.633 on a single CPU core, robust to
  low-quality references (UTTE).
- French: cards declare only `en, zh`; the content encoder is an English/Chinese
  streaming ASR (Fast-U2++). French is not claimed and should be assumed weak
  until measured.
- Runtime: PyTorch + TorchScript JIT (ASR/vocoder), Windows CPU executables
  available. No official ONNX export or Rust runtime found (unverified).
- Verdict: the ideal latency profile, but French support is a blocker to verify
  first.

### OpenVoice v2

- Sources: [repo](https://github.com/MyShell-ai/OpenVoice),
  [voiceclonnx OpenVoice engine](https://raw.githubusercontent.com/TigreGotico/voiceclonnx/dev/docs/engines/openvoice.md),
  [mimvox](https://github.com/tarpetos/mimvox/blob/master/docs/performance.md).
- MIT; tone-color conversion: a reference encoder gives a 256-dim tone color
  embedding; a VITS-style converter with built-in HiFi-GAN applies it to source
  audio; 22.05 kHz. OpenVoice V2 natively supports English, Spanish, French,
  Chinese, Japanese, Korean.
- Runtime: ONNX export exists (voiceclonnx: reference encoder + tone converter,
  fp32/int8); a GGUF "Tone Color VC" exists in `audio.cpp`. Fits CPU easily.
- Timbre gain is weak: Seed-VC's EVAL.md resemblyzer SECS 0.7547 (vs Seed-VC
  0.8676); Mimvox ECAPA hold-out 0.117-0.192 vs 0.041 unconverted. Not enough to
  close a 0.50-0.63 to 0.82 gap.

### kNN-VC

- Sources: [repo](https://github.com/bshall/knn-vc),
  [voiceclonnx kNN-VC engine](https://raw.githubusercontent.com/TigreGotico/voiceclonnx/dev/docs/engines/knnvc.md),
  [ONNX model](https://huggingface.co/voiceclonnx/knn-vc).
- MIT; WavLM-Large layer-6 features of source and reference, replace each source
  frame by the mean of k nearest reference frames, HiFi-GAN vocoder; 16 kHz.
  Longer reference helps; quality gain flattens beyond ~5 minutes of reference.
  No training needed.
- Mimvox on one speaker: ECAPA 0.32-0.39 (10-60 s ref), UTMOS 3.0-3.2, Whisper
  base WER ~4-5%, 1.7-2.2 GB VRAM, RTF 0.01-0.03 on 4070. Pure ONNX engine
  exists (WavLM fp32 387 MB or int8 98 MB + HiFiGAN 63 MB).
- Verdict: fast and simple but timbre conversion is mediocre and audio is
  rougher; not the best converter.

### What converts timbre best at low latency?

From the evidence above:

1. **RVC v2 trained on several minutes of the target**: near the ceiling
   (ECAPA 0.86-0.94 in two independent-ish speaker tests), 170 ms latency,
   ONNX export available, MIT. Cost: needs minutes of clean speech and a training
   step (not zero-shot).
2. **Seed-VC / Chatterbox VC (zero-shot)**: best zero-shot converters among
   those measured; moderate gain (ECAPA ~0.33-0.44 from ~0.04 in one speaker test;
   WavLM 0.85), 0.1-0.4 s per segment on a 4070, 100-430 ms latency in real-time
   mode. Seed-VC is GPL-3.0; Chatterbox VC is MIT.
3. **MeanVC2**: 110 ms latency and <0.633 RTF on one CPU core look ideal, but
   the French/content-encoder question is open and there is no ONNX/Rust runtime.
4. OpenVoice v2 and kNN-VC do not move timbre enough.

---

## 3. Ranked routes for msi

### Route 1: keep Pocket TTS, add RVC v2 voice conversion trained on the owner (ONNX Runtime)

- What: Pocket TTS `french` stays the streaming TTS (4.4-4.8x on msi CPU,
  ~69 ms first audio); its 24 kHz PCM is resampled and passed through an RVC v2
  model per voice (per-voice `.onnx` in the existing ONNX Runtime, ContentVec +
  RMVPE base models shared). Voice model is trained once on the dev PC from a few
  minutes of the owner's clean speech.
- Why: it is the only route with published evidence of reaching a real speaker's
  ceiling (ECAPA 0.86-0.88 with 6.4 min, 0.94 on OmniVoice output; ceiling
  0.88-0.93), it keeps all existing latency/streaming work, and the per-voice
  converter is small (Mimvox: RVC worker 1-2 GB VRAM; RTF 0.032 on 4070; 170 ms
  GUI latency). MIT/ONNX, no Python at runtime.
- Main risk: data and artifacts. The owner currently has ~30 s, which is not
  enough for RVC's recommended >=10 min; it needs a few minutes of clean French
  speech. RVC can introduce artifacts or hurt WER on bad voice models (one demo
  had 38% WER; Mimvox's trained models had 0-1.2%), and the 170 ms latency is
  measured in the WebUI, not in this Rust/ONNX pipeline. Also verify ONNX Runtime
  CUDA 12.x on sm_61 (fallback: CPU, since RVC is small).

### Route 2: replace TTS with OmniVoice (GGUF via `omnivoice.cpp`, Q8_0/BF16)

- What: OmniVoice 612M backbone + Higgs tokenizer, Q8_0 GGUF (656 MB + 289 MB)
  fits within the ~3 GB free VRAM; `omnivoice.cpp` exposes a C ABI and a server
  with PCM streaming and resident voice prompts. Sentence-by-sentence text
  chunking; pre-encode the owner's reference once (`.rvq`) and reuse it.
- Why: strongest published French zero-shot cloning numbers: ECAPA-TDNN 0.753 on
  the IWSLT FR blindset (vs 0.619 Chatterbox, 0.575 VoxCPM2, 0.533 Qwen3-TTS
  1.7B), 0.801 SIM-o on MiniMax FR, 3.3% WER; FLEURS French CER 1.95 (below
  ground truth 2.13). The weights license (CC-BY-NC 4.0) fits private
  non-commercial use. 16 steps keep quality close to 32 steps.
- Main risk: latency on the GTX 1060. OmniVoice is a diffusion model and emits a
  full sentence's audio only after its N unmasking steps. On a 4070, first audio
  was ~1.5 s at 16 steps; on a 4090 C++ it was 106 ms for a 5-word sentence, but
  a GTX 1060 has no tensor cores and slow fp16, and Pascal speed is unmeasured.
  CPU is far too slow (15x real time on an 8-core Zen 3). If 16-step Q8 on the
  1060 cannot stay under ~0.7 s sentence latency and >=1.5x RTF, it can still be
  useful for typed replies or offline generation, but not live voice turns.

### Route 3: replace TTS with Sopro V2 Turbo (120M, Apache-2.0, GGUF streaming via `audio.cpp`)

- What: Sopro V2 Turbo, 120M, 24 kHz, French among four languages, Apache-2.0;
  `audio.cpp` runs it from a single 318 MB f16 GGUF with streaming events
  (`--mode streaming`), a voice cache (`sopro_tts.voice_cache_slots`) that
  pre-solves the prompt, and the same type of C++/GGML stack as `omnivoice.cpp`.
  Reference 5-20 s; crop/level normalisation built in.
- Why: it is the only small open French model with published French WER and
  similarity besides Pocket TTS, and it streams. French: WER 4.60 / WavLM SIM
  0.702 (2 steps) on MiniMax FR (vs Pocket TTS French 2.87% WER / 77.65% WavLM
  SIM in Gradium's vendor benchmark—different encoders, not directly comparable
  to the project's ECAPA numbers). Streaming RTF 0.21 on M3 CPU, voice cache
  brings first chunk to ~0.4-0.5 s on 6 threads; 0.21 RTF leaves room on the
  i7-8750H if the same ratio holds, and it can also run on the GPU via GGML.
- Main risk: French is a secondary language in training (English + European
  Portuguese focus), and there are no ECAPA numbers; it may improve on Pocket
  TTS less than OmniVoice does. Without a warm voice cache first audio measured
  1.6-1.8 s on an Apple CPU; on the i7 it could miss 0.5 s. The text frontend is
  minimal (numbers, symbols and mixed-language text need normalization; the
  existing French normalizer already handles numbers/times/ordinals). Only a
  browser ONNX export and a C++ GGUF runtime are official; a native ONNX Runtime
  or Rust binding is an integration task to verify.

### Not in the top three

- **Pocket TTS + Seed-VC or Chatterbox VC** is the best zero-shot-only option if
  no extra recordings can be made: no training, 10-30 s reference, MIT
  (Chatterbox VC) or GPL-3.0 (Seed-VC), and Mimvox's measured ECAPA gain was
  ~0.33-0.44 hold-out. That is better than 0.04 unconverted but likely still
  below the ~0.75+ target; keep it as a fallback while collecting data.
- **Qwen3-TTS 0.6B Base** stays the quality reference; the user already observed
  it is too slow on the 1060, and no published Pascal/GGUF numbers contradict
  that.
- **NeuTTS Nano French, Chatterbox Multilingual V3, CosyVoice 3, Fish S1-mini,
  Kyutai TTS, Voxtral, VoxCPM2, F5-TTS French, IndexTTS2, Kokoro, Phonon**
  fail on French evidence, cloning ability, size/runtime or license.

---

## 4. Measurement plan to compare routes on the dev PC (RTX 4070)

Goal: decide between the three routes against the current Pocket TTS baseline
using the project's ECAPA similarity and the project's French STT WER, before
spending time on a msi port.

### Inputs

- **Reference clips** (the speaker): a 30 s clean phone clip (the current
  material), a 10 s prefix, the same clip band-limited to 8 kHz and back to
  24 kHz, and—if Route 1 is taken—6-10 min of clean speech for RVC training.
- **Held-out real clips** for the similarity target: >=10 clips of the real
  speaker not in any reference (>=20 s total), and the existing real-vs-real
  split-half anchor (0.82) recomputed with the same code.
- **Text set**: 20 held-out French replies, 5-25 words, covering digits,
  ordinals, times, proper names, questions and short interjections (same mix as
  `voice-engine/src/normalize.rs` handles). Store as a plain list outside the
  repo or in a temporary test file; do not commit audio or the owner's voice.
- **Baseline**: current Pocket TTS `me-french` (or the same exported voice file)
  on the same text set and same ECAPA code, to anchor the 0.50-0.63 number.

### Metrics

1. **Speaker similarity**: ECAPA-TDNN cosine (fix the exact checkpoint and use
   the same one for every system—use the one that produced 0.50-0.63/0.82; if
   that was not speechbrain `spkrec-ecapa-voxceleb`, state the checkpoint).
   Compare each generated clip with (a) the reference clip and (b) the held-out
   real clip centroid; report the held-out value as the headline. Also report the
   real-vs-real baseline and mean ± 95% bootstrap CI across clips. For RVC, also
   report the converter's own speaker embedding and WER per voice model.
2. **Intelligibility**: transcribe each output with LINAGORA
   `linto_stt_fr_fastconformer` CTC (the engine's STT) and optionally Whisper
   large-v3; WER/CER after the existing normalization. Report sentence-level mean
   and a catastrophic-failure rate (empty, cut-off, repeated loop, wrong
   language, hallucinated continuation when the reference transcript is absent).
3. **Sound quality** (secondary): UTMOS or DNSMOS; optional blind A/B by the
   owner on 10 samples per route.
4. **Latency and speed** on the RTX 4070 (warm model, 10 runs): time to first PCM
   chunk, first 100 ms/first 500 ms, RTF = synthesis time / audio duration,
   p50/p95; VRAM peak; CPU-only RTF (6 threads, to extrapolate to the i7-8750H).
   Existing `voice-engine bench` gives Pocket TTS numbers on the same machine.

### Runs

| Route | Conditions |
|---|---|
| Pocket TTS baseline | current `me-french`, 3 seeds x 20 sentences; batch bench for TTFA/RTF |
| Route 1: Pocket + RVC v2 | train RVC 40k or 48k on 6-10 min; test voice models with 300 epochs; index rate 1.0 and 0.3; 3 seeds x 20; measure converter-only latency/RTF and end-to-end TTFA; compare reference clips 30 s vs 10 s |
| Route 1b: zero-shot converters | Seed-VC v1 tiny (10/12/25 steps) and v2; Chatterbox VC; OpenVoice v2; kNN-VC; MeanVC2 if French WER is acceptable; same 30 s/10 s/8 kHz references |
| Route 2: OmniVoice | Q8_0 (and Q4_K_M) via `omnivoice.cpp` (or Python for a first pass); steps 16 and 32; prompt denoise off/on; ref 10 s / 30 s, transcript supplied and auto; sentence-level first audio vs full-sentence time; 3 seeds x 20 |
| Route 3: Sopro V2 Turbo | streaming and offline; voice cache on/off; FR language tag; 3 seeds x 20; GGUF f16 via `audio.cpp` on CUDA and CPU; also Python int8 AR if available |

If time only allows two: run **Pocket+RVC** and **OmniVoice** first, since they
bound the quality/latency trade-off; add **Sopro** next.

### Gates (proposed, adjust with the owner)

- **Similarity**: held-out ECAPA mean >= 0.75 and at least +0.10 over the Pocket
  baseline (current 0.50-0.63; real half-split 0.82). Also no single-sentence
  collapse below 0.60.
- **WER**: <= 5% normalized WER and < 2% catastrophic failures; no route with
  > 10% WER is accepted regardless of similarity.
- **Latency**: warm TTFA <= 0.5 s (streaming) or <= 0.7 s (sentence-level) and
  RTF <= 0.67 (>=1.5x real time) on the 4070; then repeat the winning candidate
  on msi with the GTX 1060 for the real gate (VRAM <= 3 GB extra, RTF <= 0.67,
  TTFA <= 0.5-0.7 s).
- **Data/consent**: only voices with the speaker's consent; no voice files or
  evaluation audio committed (follow the `voices/` policy in `docs/voice-engine.md`).

### Decision rule

- If a few minutes of the owner's speech can be collected and **Pocket+RVC**
  passes the similarity gate without WER regression, ship Route 1: it preserves
  the existing streaming engine and CPU margin.
- Else if **OmniVoice** passes latency on the 1060 (or sentence-level voice turns
  are acceptable), switch to it; its French zero-shot similarity is the only one
  with published ECAPA evidence above the current gap.
- Else test **Sopro V2 Turbo** as the streaming replacement; if it only matches
  Pocket TTS quality, keep Pocket TTS and use Route 1b (Chatterbox VC /
  Seed-VC) as a stopgap while collecting RVC training data.

---

## NOT VERIFIED / open items

- **OmniVoice speed on GTX 1060 (Pascal)** and on the i7-8750H; published numbers
  are H20, 4090, 4070, Strix Halo CPU. Also first-audio latency for one short
  French sentence on msi.
- **Sopro V2 Turbo speed on GTX 1060 / i7-8750H**; first-chunk numbers are from
  Apple M-series 6 threads. Native ONNX Runtime (ort) parity and Rust bindings are
  not provided upstream; only browser ONNX and `audio.cpp` GGUF were found.
- **Qwen3-TTS 0.6B on 1060 via `qwentts.cpp` quantized** (the user's "too slow"
  observation is the only Pascal-data point; no published 1060 benchmark).
- **CosyVoice 3 French quality** (no French metrics found) and its third-party
  L4 latency figure (OINF page was read only as a search snippet).
- **Chatterbox Multilingual V3 speed on 1060**, exact per-language French CER
  (published only as a 6-8% band), official open-source streaming behavior, and
  whether `chatterbox-rs`/community GGML ports support Multilingual V3 (they
  document Turbo, English-only). The V3 vendor RTF is on an H100.
- **Fish/OpenAudio S1-mini**: model card gated, so parameter count, reference
  length, French quality and runtime requirements are unverified; newer Fish
  models are 4B/35B and not a substitute.
- **Kyutai TTS arbitrary-voice cloning**: the card restricts cloning to
  precomputed voice embeddings; whether a user can generate new embeddings with
  public code is not documented.
- **Voxtral TTS cloning encoder release**: HF card/paper and vLLM benchmark
  describe reference-audio cloning, but a conference talk report says the encoder
  was not released and only 20 preset voices are available. Unresolved.
- **NeuTTS Open License 1.0 terms** (the $5M revenue threshold is from
  Neuphonic's comparison blog, not the license text); NeuTTS Nano French quality
  is vendor-published (Gradium) only, and its WavLM metric is not comparable to
  the project's ECAPA numbers.
- **MeanVC / MeanVC2 French support, ONNX/Rust runtime**: cards only claim
  English/Chinese and the content encoder is an EN/ZH ASR module; no export found.
- **Seed-VC pure-Rust ONNX** (`thewh1teagle/seed-vc-rs` appeared in search but
  returned 404); ONNX v2 is an unofficial export and GPL-3.0.
- **RVC ONNX on Pascal** (ONNX Runtime CUDA 12 on sm_61), RVC latency/quality in
  this specific pipeline, and whether the owner can provide the few minutes of
  speech RVC needs. Per-voice `.onnx` size/warm-up time not measured.
- **Phonon open models**: cloning is confirmed only through Gradium studio/API;
  the earlier ~100M cloning Phonon benchmarks are vendor-published and not tied
  to an open checkpoint.
- **Chatterbox-Flash / Nano**: English only, so not evaluated for French; MLX RTF
  is on M4, not CUDA Pascal.
- **All similarity numbers across papers use different encoders**: WavLM-based
  ECAPA-TDNN (OmniVoice), WavLM-large (Sopro/Phonon/NeuTTS), Resemblyzer
  (Seed-VC), WavLM-base-plus-sv (Moonbox ONNX), ZONOS3 (Chatterbox VC), ECAPA
  `spkrec-ecapa-voxceleb` (mimvox). Never compare them directly; the project's
  own ECAPA run is the only acceptance metric.
