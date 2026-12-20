package voice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"polynux/disgoroq/logger"
)

// EngineTTSClient speaks through the Rust voice engine (voice-engine/): Pocket TTS on the CPU.
// The engine streams raw PCM, signed 16-bit little-endian mono, at the rate it reports in
// X-Sample-Rate; see voice-engine/src/api.rs and docs/voice-engine.md.
type EngineTTSClient struct {
	endpoint     string
	defaultVoice string
	sampleRate   int
	httpClient   *http.Client
	// controlClient prepares and releases voices: a prepare may load a model, longer than
	// the speech requests' header timeout.
	controlClient *http.Client
}

// EngineTTSConfig configures EngineTTSClient.
type EngineTTSConfig struct {
	// Endpoint is the engine's base URL, e.g. http://127.0.0.1:8890.
	Endpoint string
	// DefaultVoice is used when a request names none; empty lets the engine choose its own.
	DefaultVoice string
	// SampleRate is the rate the bot expects; a response at another rate is refused.
	SampleRate int
	// TimeoutMs bounds the wait for the response headers. The audio itself streams for as long
	// as the caller's context allows.
	TimeoutMs int
}

type engineTTSRequest struct {
	Text        string   `json:"text"`
	Voice       string   `json:"voice,omitempty"`
	Temperature *float64 `json:"temperature,omitempty"`
}

type engineError struct {
	Error string `json:"error"`
}

// NewEngineTTSClient creates a client for the voice engine.
func NewEngineTTSClient(cfg EngineTTSConfig) *EngineTTSClient {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = time.Duration(cfg.TimeoutMs) * time.Millisecond
	return &EngineTTSClient{
		endpoint:     strings.TrimRight(cfg.Endpoint, "/"),
		defaultVoice: cfg.DefaultVoice,
		sampleRate:   cfg.SampleRate,
		httpClient:   &http.Client{Transport: transport},
		// Loading OmniVoice and calibrating a voice takes seconds; a cold disk, more.
		controlClient: &http.Client{Timeout: 3 * time.Minute},
	}
}

// PrepareVoice implements VoicePreparer: the engine starts what the voice needs (its OmniVoice
// server) and registers it. An empty name is the configured default voice; with none, the
// engine's own default needs nothing.
func (c *EngineTTSClient) PrepareVoice(ctx context.Context, voice string) error {
	if voice == "" {
		voice = c.defaultVoice
	}
	if voice == "" {
		return nil
	}
	return c.control(ctx, "/v1/voice/prepare", map[string]string{"voice": voice})
}

// ReleaseVoices implements VoicePreparer: the engine stops its OmniVoice server, which frees
// its GPU memory; the next prepare or reply starts it again.
func (c *EngineTTSClient) ReleaseVoices(ctx context.Context) error {
	return c.control(ctx, "/v1/voice/release", struct{}{})
}

// engineHealth is the part of the engine's /health that names its voices.
type engineHealth struct {
	Voices       []string `json:"voices"`
	OmniVoices   []string `json:"omni_voices"`
	DefaultVoice string   `json:"default_voice"`
}

// Voices implements VoiceLister: the engine's Pocket TTS and OmniVoice voices, sorted, each
// once, and the engine's own default (its --default-voice).
func (c *EngineTTSClient) Voices(ctx context.Context) ([]string, string, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint+"/health", nil)
	if err != nil {
		return nil, "", fmt.Errorf("create health request: %w", err)
	}
	resp, err := c.controlClient.Do(httpReq)
	if err != nil {
		return nil, "", fmt.Errorf("voice engine unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("voice engine returned %d on /health", resp.StatusCode)
	}
	var health engineHealth
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&health); err != nil {
		return nil, "", fmt.Errorf("decode /health: %w", err)
	}
	voices := slices.Concat(health.Voices, health.OmniVoices)
	slices.Sort(voices)
	return slices.Compact(voices), health.DefaultVoice, nil
}

// control posts a JSON payload to one of the engine's voice routes and checks the answer.
func (c *EngineTTSClient) control(ctx context.Context, path string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode %s request: %w", path, err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+path, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create %s request: %w", path, err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := c.controlClient.Do(httpReq)
	if err != nil {
		return fmt.Errorf("voice engine unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var apiErr engineError
		if json.Unmarshal(raw, &apiErr) == nil && apiErr.Error != "" {
			return fmt.Errorf("voice engine returned %d on %s: %s", resp.StatusCode, path, apiErr.Error)
		}
		return fmt.Errorf("voice engine returned %d on %s: %s", resp.StatusCode, path, string(raw))
	}
	return nil
}

// open sends the request and checks the response; the caller closes the body.
func (c *EngineTTSClient) open(ctx context.Context, req *TTSRequest) (*http.Response, error) {
	voice := req.VoiceID
	if voice == "" {
		voice = c.defaultVoice
	}
	body, err := json.Marshal(engineTTSRequest{Text: req.Text, Voice: voice, Temperature: req.Temperature})
	if err != nil {
		return nil, fmt.Errorf("encode TTS request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+"/v1/tts", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create TTS request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("voice engine unreachable: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var apiErr engineError
		if json.Unmarshal(raw, &apiErr) == nil && apiErr.Error != "" {
			return nil, fmt.Errorf("voice engine returned %d: %s", resp.StatusCode, apiErr.Error)
		}
		return nil, fmt.Errorf("voice engine returned %d: %s", resp.StatusCode, string(raw))
	}
	rate, err := strconv.Atoi(resp.Header.Get("X-Sample-Rate"))
	if err != nil || rate != c.sampleRate {
		resp.Body.Close()
		return nil, fmt.Errorf("voice engine speaks at %q Hz, voice.tts.sample_rate is %d",
			resp.Header.Get("X-Sample-Rate"), c.sampleRate)
	}
	return resp, nil
}

// StreamStreaming implements TTSClient: PCM chunks as the engine generates them, each a whole
// number of 16-bit samples.
func (c *EngineTTSClient) StreamStreaming(ctx context.Context, req *TTSRequest) (<-chan StreamChunk, error) {
	resp, err := c.open(ctx, req)
	if err != nil {
		return nil, err
	}
	logger.Debug("TTS streaming started", zap.String("text", truncateText(req.Text, 50)))

	ch := make(chan StreamChunk, 10)
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		send := func(chunk StreamChunk) bool {
			select {
			case ch <- chunk:
				return true
			case <-ctx.Done():
				return false
			}
		}
		buf := make([]byte, 8192)
		var odd []byte // a byte left over from a read that split a sample
		for {
			n, err := resp.Body.Read(buf)
			if n > 0 {
				data := append(odd, buf[:n]...)
				whole := len(data) &^ 1
				odd = append([]byte(nil), data[whole:]...)
				if whole > 0 && !send(StreamChunk{Data: data[:whole], SampleRate: c.sampleRate}) {
					return
				}
			}
			if errors.Is(err, io.EOF) {
				if len(odd) > 0 {
					send(StreamChunk{Err: errors.New("voice engine stream ended in the middle of a sample")})
				}
				return
			}
			if err != nil && ctx.Err() != nil {
				return // the caller stopped listening
			}
			if err != nil {
				logger.Error("TTS streaming read error", zap.Error(err))
				send(StreamChunk{Err: err})
				return
			}
		}
	}()
	return ch, nil
}

// Generate implements TTSClient: the whole reply as raw PCM at the configured sample rate.
func (c *EngineTTSClient) Generate(ctx context.Context, req *TTSRequest) ([]byte, error) {
	resp, err := c.open(ctx, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	audio, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read TTS audio: %w", err)
	}
	if len(audio)%2 != 0 {
		return nil, fmt.Errorf("voice engine sent %d bytes, not whole 16-bit samples", len(audio))
	}
	return audio, nil
}

// Close implements TTSClient.
func (c *EngineTTSClient) Close() error {
	c.httpClient.CloseIdleConnections()
	return nil
}

// truncateText shortens text for a log line, on a character boundary.
func truncateText(text string, maxLen int) string {
	runes := []rune(text)
	if len(runes) <= maxLen {
		return text
	}
	return string(runes[:maxLen]) + "..."
}
