package voice

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"polynux/disgoroq/config"
)

type testVoiceRepo struct {
	voiceEnabled bool
}

func (r testVoiceRepo) GetVoiceEnabled(ctx context.Context, guildID string) bool {
	return r.voiceEnabled
}
func (r testVoiceRepo) GetTemperature(ctx context.Context, guildID string) float32 { return 0 }
func (r testVoiceRepo) GetPrompt(ctx context.Context, guildID string) (string, bool) {
	return "", false
}
func (r testVoiceRepo) GetVoicePrompt(ctx context.Context, guildID string) (string, bool) {
	return "", false
}

func TestOrchestratorLimitTTSText(t *testing.T) {
	o := &Orchestrator{config: config.VoiceConfig{TTS: config.TTSConfig{MaxTextLength: 20}}}
	assert.Equal(t, "short", o.limitTTSText("short"))
	assert.Equal(t, "hello there", o.limitTTSText("hello there general kenobi friend"))
}

func TestOrchestratorResolveSpeakerID(t *testing.T) {
	o := &Orchestrator{}
	conv := &VoiceConversation{LastSpeakerID: "fallback-user"}
	assert.Equal(t, "explicit-user", o.resolveSpeakerID(conv, "explicit-user"))
	assert.Equal(t, "fallback-user", o.resolveSpeakerID(conv, ""))
}
