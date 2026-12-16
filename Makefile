.PHONY: test test-unit test-integration test-all run build voicetest voice clean help

# go-libsql ships an archive with LLVM bitcode, which Go 1.26+ refuses to link
# ("disallowed LTO section"): build with the go.mod version until it is upgraded.
export GOTOOLCHAIN := go1.24.1

# Set PKG_CONFIG_PATH for libdave (Discord E2EE voice)
# Set CGO_CFLAGS to suppress Opus warnings and enable optimization
PKG_CONFIG_PATH := $(HOME)/.local/lib/pkgconfig
CGO_CFLAGS := -Wno-stringop-overread -O2

test: test-all
	@echo "Running all tests..."

test-unit:
	@echo "Running unit tests..."
	@PKG_CONFIG_PATH="$(PKG_CONFIG_PATH)" CGO_CFLAGS="$(CGO_CFLAGS)" go test -v ./database/ ./horoscope/ ./ai/ ./commands/

test-integration:
	@echo "Running integration tests..."
	@PKG_CONFIG_PATH="$(PKG_CONFIG_PATH)" CGO_CFLAGS="$(CGO_CFLAGS)" go test -v -tags=integration ./...

test-all:
	@echo "Running all tests..."
	@PKG_CONFIG_PATH="$(PKG_CONFIG_PATH)" CGO_CFLAGS="$(CGO_CFLAGS)" go test -v ./...

run:
	@echo "Running bot..."
	@PKG_CONFIG_PATH="$(PKG_CONFIG_PATH)" CGO_CFLAGS="$(CGO_CFLAGS)" go run main.go -local

build:
	@echo "Building bot..."
	@PKG_CONFIG_PATH="$(PKG_CONFIG_PATH)" CGO_CFLAGS="$(CGO_CFLAGS)" go build -o disgoroq main.go

voicetest:
	@echo "Voice test page on http://127.0.0.1:8891 ..."
	@PKG_CONFIG_PATH="$(PKG_CONFIG_PATH)" CGO_CFLAGS="$(CGO_CFLAGS)" go run ./cmd/voicetest $(ARGS)

voice:
	@voice-engine/make-voice.sh "$(CLIP)" "$(NAME)"

clean:
	@echo "Cleaning build artifacts..."
	@rm -f disgoroq
	@rm -rf tmp/

help:
	@echo "Available targets:"
	@echo "  test       - Run all tests (alias for test-all)"
	@echo "  test-unit  - Run unit tests only"
	@echo "  test-integration - Run integration tests only"
	@echo "  test-all   - Run all tests"
	@echo "  run        - Run the bot with local database"
	@echo "  build      - Build the bot binary"
	@echo "  voicetest  - Run the voice test page (ARGS=\"-voice me-french\" to pass flags)"
	@echo "  voice      - Clone a voice: make voice CLIP=clip.wav NAME=my-voice"
	@echo "  clean      - Remove build artifacts"
	@echo "  help       - Show this help message"
