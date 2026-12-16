package voice

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"polynux/disgoroq/ai"
)

func TestVoiceTurnSendsTheNewMessageOnce(t *testing.T) {
	history := NewVoiceHistoryManager(10)
	history.AddMessage("u1", "juja", "salut", false)
	history.AddMessage("bot", "Bot", "yo", true)

	req := VoiceTurn{
		Instructions:  "Tu es en vocal.",
		MemoryContext: "\n\nContexte",
		History:       history.GetHistory(),
		UserID:        "u1",
		Text:          "ça va ?",
		Temperature:   0.7,
	}.ChatRequest()

	assert.Equal(t, []ai.Message{
		{Role: "user", Content: "salut", AuthorID: "u1"},
		{Role: "assistant", Content: "yo", AuthorID: "bot"},
		{Role: "user", Content: "ça va ?", AuthorID: "u1"},
	}, req.Messages)
	assert.Equal(t, "Tu es en vocal.\n\nContexte", req.SystemPrompt)
	assert.Equal(t, float32(0.7), req.Temperature)
	assert.Equal(t, voiceReplyMaxTokens, req.MaxTokens)
}

func TestRenderVoicePrompt(t *testing.T) {
	assert.Equal(t, "t'es feunboy", RenderVoicePrompt("t'es {{.BotNick}}", "feunboy"))
	assert.Equal(t, "sans gabarit", RenderVoicePrompt("sans gabarit", "feunboy"))
	assert.Equal(t, "cassé {{.BotNick", RenderVoicePrompt("cassé {{.BotNick", "feunboy"))
}
