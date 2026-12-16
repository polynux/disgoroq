package voice

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"polynux/disgoroq/ai"
)

// Against a running voice engine: VOICE_ENGINE_URL=http://127.0.0.1:8890 go test -run Live ./voice/
func TestLiveEngineSpeaksFrench(t *testing.T) {
	url := os.Getenv("VOICE_ENGINE_URL")
	if url == "" {
		t.Skip("set VOICE_ENGINE_URL to a running voice engine")
	}
	client := NewEngineTTSClient(EngineTTSConfig{Endpoint: url, SampleRate: 24000, TimeoutMs: 10000})
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	start := time.Now()
	chunks, err := client.StreamStreaming(ctx, &TTSRequest{Text: "Salut ! J'ai mangé 3 pizzas à 21 h."})
	require.NoError(t, err)

	var firstAudio time.Duration
	total := 0
	for chunk := range chunks {
		require.NoError(t, chunk.Err)
		if total == 0 {
			firstAudio = time.Since(start)
		}
		assert.Zero(t, len(chunk.Data)%2)
		total += len(chunk.Data)
	}
	seconds := float64(total) / 2 / 24000
	t.Logf("first audio after %v, %.2f s of audio in %v", firstAudio, seconds, time.Since(start))
	assert.Greater(t, seconds, 1.0)
}

// The engine hears what it says: speech from /v1/tts, at 16 kHz as the bot sends Discord audio,
// through the bot's speech-to-text client.
func TestLiveEngineHearsItself(t *testing.T) {
	url := os.Getenv("VOICE_ENGINE_URL")
	if url == "" {
		t.Skip("set VOICE_ENGINE_URL to a running voice engine with speech to text")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	tts := NewEngineTTSClient(EngineTTSConfig{Endpoint: url, SampleRate: 24000, TimeoutMs: 10000})
	speech, err := tts.Generate(ctx, &TTSRequest{Text: "Bonjour, on se retrouve ce soir pour jouer."})
	require.NoError(t, err)

	stt := NewEngineSTTClient(EngineSTTConfig{Endpoint: url, TimeoutMs: 10000})
	text, err := stt.Transcribe(ctx, Resample(speech, 24000, 16000, 1))
	require.NoError(t, err)
	t.Logf("heard %q", text)
	assert.Contains(t, text, "soir")
}

// Luciole inside the engine answers the bot's completion requests as Ollama did: the bot's own
// Ollama provider, in completion mode, pointed at the engine.
func TestLiveEngineRepliesAsLuciole(t *testing.T) {
	url := os.Getenv("VOICE_ENGINE_URL")
	if url == "" {
		t.Skip("set VOICE_ENGINE_URL to a running voice engine started with --llm-model")
	}
	provider, err := ai.NewOllamaProvider(url, false)
	require.NoError(t, err)
	provider.SetCompletionMode(true)
	provider.SetCompletionConfig("feunboy", 0, 0, "v1")

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	response, err := provider.Chat(ctx, VoiceTurn{
		History:  testHistory(),
		UserID:   "u1",
		UserName: "juja",
		Text:     "vous faites quoi ce soir ?",
	}.ChatRequest())
	if err != nil && strings.Contains(err.Error(), "--llm-model") {
		t.Skip("the engine runs without a language model")
	}
	require.NoError(t, err)
	t.Logf("feunboy: %q (%d prompt tokens, %d generated)", response.Content, response.PromptTokens, response.CompletionTokens)
	assert.Greater(t, response.PromptTokens, 5)
}
