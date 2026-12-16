package voice

import (
	"context"
	"errors"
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

// recordingTTS fails every request, so that a test sees what would be said without a Discord
// connection to play it on.
type recordingTTS struct{ texts []string }

func (r *recordingTTS) StreamStreaming(ctx context.Context, req *TTSRequest) (<-chan StreamChunk, error) {
	r.texts = append(r.texts, req.Text)
	return nil, errors.New("no engine in this test")
}
func (r *recordingTTS) Generate(ctx context.Context, req *TTSRequest) ([]byte, error) {
	return nil, errors.New("no engine in this test")
}
func (r *recordingTTS) Close() error { return nil }

func orchestratorInVoice(tts TTSClient) *Orchestrator {
	cfg := config.DefaultConfig().Voice
	// Text on: SpeakReply must still post nothing (the nil Discord client would panic).
	cfg.TTS.AlwaysSendText, cfg.TTS.FallbackToText = true, true
	o := &Orchestrator{
		manager:   NewManager(nil, cfg),
		ttsClient: tts,
		config:    cfg,
		sessions:  map[string]*VoiceConversation{},
	}
	o.manager.sessions["g1"] = &VoiceSession{GuildID: "g1", ChannelID: "222", TextChannelID: "111"}
	o.sessions["g1"] = &VoiceConversation{GuildID: "g1", TextChannelID: "111", StateManager: NewVoiceStateManager(0)}
	return o
}

func TestSpeakReplySpeaksTypedRepliesOfTheVoiceSession(t *testing.T) {
	tts := &recordingTTS{}
	o := orchestratorInVoice(tts)
	o.SpeakReply(context.Background(), "g1", "111", "grave <:pepe:1> https://tenor.com/x")
	o.SpeakReply(context.Background(), "g1", "222", "dans le vocal")
	o.SpeakReply(context.Background(), "g1", "333", "ailleurs")
	o.SpeakReply(context.Background(), "g2", "111", "autre serveur")
	o.SpeakReply(context.Background(), "g1", "111", "https://tenor.com/seulement-un-gif")
	assert.Equal(t, []string{"grave", "dans le vocal"}, tts.texts)
}

func TestSpeakReplyLeavesAVoiceTurnAlone(t *testing.T) {
	tts := &recordingTTS{}
	o := orchestratorInVoice(tts)
	conv := o.sessions["g1"]
	assert.True(t, o.beginProcessing(conv))
	o.SpeakReply(context.Background(), "g1", "111", "pendant un tour de parole")
	assert.Empty(t, tts.texts)
	o.endProcessing(conv)
	o.SpeakReply(context.Background(), "g1", "111", "après")
	assert.Equal(t, []string{"après"}, tts.texts)
}
