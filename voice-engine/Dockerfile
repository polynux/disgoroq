# The voice engine, built on Debian bookworm (glibc 2.36) so that the binary also runs on older
# hosts such as msi (Ubuntu 24.04, glibc 2.39). The x86 build needs AVX2 (.cargo/config.toml).
#
#   Image:        docker build -t disgoroq-voice-engine voice-engine
#   Binary only:  docker build --target binary --output type=local,dest=voice-engine/dist voice-engine

FROM rust:1-bookworm AS build
# CMake and a C++ compiler build the SentencePiece tokenizer.
RUN apt-get update \
    && apt-get install -y --no-install-recommends cmake \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY . .
RUN --mount=type=cache,target=/usr/local/cargo/registry \
    --mount=type=cache,target=/src/target \
    cargo build --release --locked \
    && cp target/release/voice-engine /voice-engine

FROM scratch AS binary
COPY --from=build /voice-engine /voice-engine

FROM debian:bookworm-slim
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --system --uid 10001 --create-home engine \
    && install -d -o engine -g engine /home/engine/.cache
COPY --from=build /voice-engine /usr/local/bin/voice-engine
USER engine
# Model weights download on first start into /home/engine/.cache: keep it on a volume, which
# Docker creates owned by the engine user from the folder above. Voices are <name>.safetensors
# files mounted at /voices, readable by uid 10001.
ENV VOICE_ENGINE_HOST=0.0.0.0 \
    VOICE_ENGINE_PORT=8890 \
    VOICE_ENGINE_VOICES_DIR=/voices
EXPOSE 8890
ENTRYPOINT ["voice-engine"]
CMD ["serve"]
