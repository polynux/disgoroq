package voice

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"polynux/disgoroq/ai"
)

func testHistory() []VoiceMessage {
	history := NewVoiceHistoryManager(10)
	history.AddMessage("u1", "juja", "salut", false)
	history.AddMessage("bot", "Bot", "yo", true)
	return history.GetHistory()
}

func TestVoiceTurnSendsTheNewMessageOnce(t *testing.T) {
	req := VoiceTurn{
		Instructions:  "Tu es en vocal.",
		MemoryContext: "\n\nContexte",
		History:       testHistory(),
		UserID:        "u1",
		UserName:      "juja",
		Text:          "ça va ?",
		Temperature:   0.7,
	}.ChatRequest()

	assert.Equal(t, []ai.Message{
		{Role: "user", Content: "salut", Text: "salut", AuthorID: "u1", AuthorNick: "juja"},
		{Role: "assistant", Content: "yo", Text: "yo", AuthorID: "bot", AuthorNick: "Bot"},
		{Role: "user", Content: "ça va ?", Text: "ça va ?", AuthorID: "u1", AuthorNick: "juja"},
	}, req.Messages)
	assert.Equal(t, "Tu es en vocal.\n\nContexte", req.SystemPrompt)
	assert.Equal(t, float32(0.7), req.Temperature)
	assert.Equal(t, voiceReplyMaxTokens, req.MaxTokens)
}

// In completion mode (Luciole on msi), the model only sees the chat log the Ollama provider
// builds from the messages: a voice turn must reach it with every line and its speaker.
func TestVoiceTurnReachesTheCompletionPrompt(t *testing.T) {
	var prompt string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/api/generate", r.URL.Path)
		var body struct {
			Prompt string `json:"prompt"`
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		prompt = body.Prompt
		_, _ = w.Write([]byte(`{"model":"luciole","response":" bien et toi","done":true,"done_reason":"stop"}`))
	}))
	defer server.Close()

	provider, err := ai.NewOllamaProvider(server.URL, false)
	require.NoError(t, err)
	provider.SetCompletionMode(true)
	provider.SetCompletionConfig("feunboy", 0, 0, "v1")

	response, err := provider.Chat(context.Background(), VoiceTurn{
		Instructions: "Tu es en vocal.",
		History:      testHistory(),
		UserID:       "u1",
		UserName:     "juja",
		Text:         "ça va ?",
	}.ChatRequest())
	require.NoError(t, err)
	assert.Equal(t, "juja: salut\nfeunboy: yo\njuja: ça va ?\nfeunboy:", prompt)
	assert.Equal(t, "bien et toi", response.Content)
}

func TestRenderVoicePrompt(t *testing.T) {
	assert.Equal(t, "t'es feunboy", RenderVoicePrompt("t'es {{.BotNick}}", "feunboy"))
	assert.Equal(t, "sans gabarit", RenderVoicePrompt("sans gabarit", "feunboy"))
	assert.Equal(t, "cassé {{.BotNick", RenderVoicePrompt("cassé {{.BotNick", "feunboy"))
}
