package voice

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// EngineSTTClient transcribes through the voice engine's POST /v1/stt: raw PCM, signed 16-bit
// little-endian mono at 16 kHz, as ConvertFromDiscordFormat(audio, 16000, 1) gives it. See
// voice-engine/src/api.rs.
type EngineSTTClient struct {
	endpoint   string
	httpClient *http.Client
}

// EngineSTTConfig configures EngineSTTClient.
type EngineSTTConfig struct {
	// Endpoint is the engine's base URL, e.g. http://127.0.0.1:8890.
	Endpoint string
	// TimeoutMs bounds a whole transcription.
	TimeoutMs int
}

// NewEngineSTTClient creates a speech-to-text client for the voice engine.
func NewEngineSTTClient(cfg EngineSTTConfig) *EngineSTTClient {
	return &EngineSTTClient{
		endpoint:   strings.TrimRight(cfg.Endpoint, "/"),
		httpClient: &http.Client{Timeout: time.Duration(cfg.TimeoutMs) * time.Millisecond},
	}
}

// Transcribe implements STTClient. An engine that cannot be reached, or that runs without a
// speech-to-text model, gives ErrSTTUnavailable.
func (c *EngineSTTClient) Transcribe(ctx context.Context, audio []byte) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+"/v1/stt", bytes.NewReader(audio))
	if err != nil {
		return "", fmt.Errorf("create STT request: %w", err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrSTTUnavailable, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("%w: read STT response: %v", ErrSTTUnavailable, err)
	}
	var body struct {
		Text  string `json:"text"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(raw, &body)
	switch {
	case resp.StatusCode == http.StatusServiceUnavailable:
		return "", fmt.Errorf("%w: %s", ErrSTTUnavailable, body.Error)
	case resp.StatusCode != http.StatusOK:
		message := body.Error
		if message == "" {
			message = string(raw)
		}
		return "", fmt.Errorf("voice engine returned %d: %s", resp.StatusCode, message)
	}
	return strings.TrimSpace(body.Text), nil
}

// Close implements STTClient.
func (c *EngineSTTClient) Close() error {
	c.httpClient.CloseIdleConnections()
	return nil
}
