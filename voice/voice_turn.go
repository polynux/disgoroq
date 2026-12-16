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
	// UserID, UserName and Text are the new message.
	UserID   string
	UserName string
	Text     string
	// Temperature is the guild's sampling temperature.
	Temperature float32
}

// ChatRequest builds the request: the history, then the new message once. Each message carries
// its speaker's name and its own text: completion mode (Luciole) builds its chat-log prompt from
// AuthorNick and Text alone, and drops a message without a name.
func (t VoiceTurn) ChatRequest() *ai.ChatRequest {
	message := func(role, userID, name, text string) ai.Message {
		return ai.Message{Role: role, Content: text, Text: text, AuthorID: userID, AuthorNick: name}
	}
	messages := make([]ai.Message, 0, len(t.History)+1)
	for _, msg := range t.History {
		role := ai.RoleUser
		if msg.IsBot {
			role = ai.RoleAssistant
		}
		messages = append(messages, message(role, msg.UserID, msg.Username, msg.Content))
	}
	messages = append(messages, message(ai.RoleUser, t.UserID, t.UserName, t.Text))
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
