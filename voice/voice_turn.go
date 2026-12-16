package voice

import (
	"strings"
	"text/template"

	"polynux/disgoroq/ai"
)

// voiceReplyMaxTokens keeps spoken replies short.
const voiceReplyMaxTokens = 150

// VoiceTurn is everything a spoken reply is built from. The Discord orchestrator and the
// voicetest tool (cmd/voicetest) both build their chat requests from it, so that a test turn
// prompts the model as a Discord voice turn does.
type VoiceTurn struct {
	// Instructions is the voice system prompt, already rendered (see RenderVoicePrompt).
	Instructions string
	// MemoryContext is appended to the instructions when not empty.
	MemoryContext string
	// History holds the earlier turns, oldest first, without the new message.
	History []VoiceMessage
	// UserID and Text are the new message.
	UserID string
	Text   string
	// Temperature is the guild's sampling temperature.
	Temperature float32
}

// ChatRequest builds the request: the history, then the new message once.
func (t VoiceTurn) ChatRequest() *ai.ChatRequest {
	messages := make([]ai.Message, 0, len(t.History)+1)
	for _, msg := range t.History {
		role := "user"
		if msg.IsBot {
			role = "assistant"
		}
		messages = append(messages, ai.Message{
			Role:     role,
			Content:  msg.Content,
			AuthorID: msg.UserID,
		})
	}
	messages = append(messages, ai.Message{
		Role:     "user",
		Content:  t.Text,
		AuthorID: t.UserID,
	})
	return &ai.ChatRequest{
		SystemPrompt: t.Instructions + t.MemoryContext,
		Messages:     messages,
		Temperature:  t.Temperature,
		MaxTokens:    voiceReplyMaxTokens,
	}
}

// RenderVoicePrompt fills {{.BotNick}} in a voice prompt; a prompt that is not a valid
// template is used as it is.
func RenderVoicePrompt(prompt, botNick string) string {
	if !strings.Contains(prompt, "{{.BotNick}}") {
		return prompt
	}
	tmpl, err := template.New("prompt").Parse(prompt)
	if err != nil {
		return prompt
	}
	var result strings.Builder
	if err := tmpl.Execute(&result, map[string]string{"BotNick": botNick}); err != nil {
		return prompt
	}
	return result.String()
}
