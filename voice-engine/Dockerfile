# The voice engine. Two images from one file:
#
#   CPU (default):  docker build -t disgoroq-voice-engine voice-engine
#   NVIDIA GPU:     docker build --target cuda --build-context omnivoice=<omnivoice.cpp fork> \
#                     -t disgoroq-voice-engine:cuda voice-engine
#   Binary only:    docker build --target binary --output type=local,dest=voice-engine/dist voice-engine
#
# Both build on old enough C libraries (Debian bookworm, Ubuntu 22.04) for the binaries to run on
# msi (Ubuntu 24.04). The CUDA image uses CUDA 12, the last to build for Pascal cards such as
# msi's GTX 1060 (sm_61); CUDA_ARCHITECTURES picks the GPU generations to compile for (61 for
# msi, 89 for an RTX 40 card). The x86 builds need AVX2 (.cargo/config.toml).

ARG CUDA_VERSION=12.9.1

FROM rust:1-bookworm AS build
# llama.cpp (Luciole) builds with CMake and needs libclang for its bindings; sherpa-onnx (speech
# to text) downloads its prebuilt static libraries from GitHub.
RUN apt-get update \
    && apt-get install -y --no-install-recommends cmake clang libclang-dev \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY . .
ARG JOBS=8
RUN --mount=type=cache,target=/usr/local/cargo/registry \
    --mount=type=cache,target=/src/target \
    CMAKE_BUILD_PARALLEL_LEVEL=$JOBS cargo build --release --locked -j $JOBS \
    && cp target/release/voice-engine /voice-engine

FROM nvidia/cuda:${CUDA_VERSION}-devel-ubuntu22.04 AS build-cuda
RUN apt-get update \
    && apt-get install -y --no-install-recommends curl ca-certificates cmake clang libclang-dev pkg-config \
    && rm -rf /var/lib/apt/lists/*
RUN curl -sSf https://sh.rustup.rs | sh -s -- -y --profile minimal --default-toolchain stable
ENV PATH=/root/.cargo/bin:$PATH
WORKDIR /src
COPY . .
ARG JOBS=8
ARG CUDA_ARCHITECTURES="61;89"
RUN --mount=type=cache,target=/root/.cargo/registry \
    --mount=type=cache,target=/src/target \
    CMAKE_CUDA_ARCHITECTURES="$CUDA_ARCHITECTURES" CMAKE_BUILD_PARALLEL_LEVEL=$JOBS \
    cargo build --release --locked -j $JOBS --features cuda \
    && cp target/release/voice-engine /voice-engine && strip /voice-engine

# omnivoice.cpp's tts-server, which speaks the OmniVoice voices (src/omnivoice.rs): the disgoroq
# fork of ServeurpersoCom/omnivoice.cpp, branch msi-perf (reference cache, unpadded CFG,
# --steps), given as the named build context "omnivoice". GGML_STATIC links the CUDA runtime and
# cuBLAS in, like the engine, so the runtime image needs no CUDA libraries.
FROM nvidia/cuda:${CUDA_VERSION}-devel-ubuntu22.04 AS build-omnivoice
RUN apt-get update \
    && apt-get install -y --no-install-recommends cmake \
    && rm -rf /var/lib/apt/lists/*
COPY --from=omnivoice . /omnivoice
WORKDIR /omnivoice
ARG JOBS=8
ARG CUDA_ARCHITECTURES="61;89"
RUN cmake -S . -B build -DCMAKE_BUILD_TYPE=Release -DGGML_CUDA=ON -DGGML_STATIC=ON \
        -DBUILD_SHARED_LIBS=OFF -DGGML_NATIVE=OFF -DGGML_CUDA_NCCL=OFF \
        -DCMAKE_CUDA_ARCHITECTURES="$CUDA_ARCHITECTURES" \
    && cmake --build build --target tts-server -j $JOBS \
    && strip build/tts-server && cp build/tts-server /tts-server

FROM scratch AS binary
COPY --from=build /voice-engine /voice-engine

# Model weights download on first start into /home/engine/.cache: keep it on a volume, which
# Docker creates owned by the engine user from the folder below. Voices are <name>.safetensors
# files mounted at /voices, readable by uid 10001. The speech-to-text model (`make stt-model`)
# and Luciole's GGUF are mounted too, named by VOICE_ENGINE_STT_DIR and VOICE_ENGINE_LLM_MODEL.

# The CUDA runtime and cuBLAS are linked into the binary, so the image needs no CUDA libraries of
# its own: the NVIDIA container runtime mounts the driver (libcuda) from the host, as asked by the
# two NVIDIA_* variables (Docker's `--gpus` or compose's `gpus:` do the same).
FROM ubuntu:22.04 AS cuda
ENV NVIDIA_VISIBLE_DEVICES=all \
    NVIDIA_DRIVER_CAPABILITIES=compute,utility
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates libgomp1 \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --system --uid 10001 --create-home engine \
    && install -d -o engine -g engine /home/engine/.cache
COPY --from=build-cuda /voice-engine /usr/local/bin/voice-engine
COPY --from=build-omnivoice /tts-server /usr/local/bin/tts-server
USER engine
# OmniVoice stays off until VOICE_ENGINE_OMNIVOICE_SERVER names /usr/local/bin/tts-server (see
# docker-compose.yml); its models and voices are mounted at /omnivoice and /omnivoices.
ENV VOICE_ENGINE_HOST=0.0.0.0 \
    VOICE_ENGINE_PORT=8890 \
    VOICE_ENGINE_VOICES_DIR=/voices \
    VOICE_ENGINE_OMNIVOICE_VOICES_DIR=/omnivoices
EXPOSE 8890
ENTRYPOINT ["voice-engine"]
CMD ["serve"]

FROM debian:bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates libgomp1 \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --system --uid 10001 --create-home engine \
    && install -d -o engine -g engine /home/engine/.cache
COPY --from=build /voice-engine /usr/local/bin/voice-engine
USER engine
ENV VOICE_ENGINE_HOST=0.0.0.0 \
    VOICE_ENGINE_PORT=8890 \
    VOICE_ENGINE_VOICES_DIR=/voices
EXPOSE 8890
ENTRYPOINT ["voice-engine"]
CMD ["serve"]
