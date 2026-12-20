package voice

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
	"github.com/stretchr/testify/assert"

	"polynux/disgoroq/config"
)

type testVoiceRepo struct {
	voiceEnabled bool
	// voices holds the voice chosen for each server.
	voices map[string]string
}

func (r testVoiceRepo) GetVoiceTTSVoice(ctx context.Context, guildID string) (string, bool) {
	voice, ok := r.voices[guildID]
	return voice, ok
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

// recordingTTS records what would be said. Its stream fails to start, or with streams set, it
// starts and then playback fails for want of a Discord voice connection.
type recordingTTS struct {
	texts        []string
	temperatures []float64
	voices       []string
	streams      bool
}

func (r *recordingTTS) StreamStreaming(ctx context.Context, req *TTSRequest) (<-chan StreamChunk, error) {
	r.texts = append(r.texts, req.Text)
	r.voices = append(r.voices, req.VoiceID)
	if req.Temperature != nil {
		r.temperatures = append(r.temperatures, *req.Temperature)
	}
	if r.streams {
		chunks := make(chan StreamChunk, 1)
		chunks <- StreamChunk{Data: make([]byte, 960), SampleRate: 24000}
		close(chunks)
		return chunks, nil
	}
	return nil, errors.New("no engine in this test")
}
func (r *recordingTTS) Generate(ctx context.Context, req *TTSRequest) ([]byte, error) {
	r.voices = append(r.voices, req.VoiceID)
	return nil, errors.New("no engine in this test")
}
func (r *recordingTTS) Close() error { return nil }

// recordingRest records the messages the bot would post.
type recordingRest struct {
	rest.Rest
	posted []string
}

func (r *recordingRest) CreateMessage(channelID snowflake.ID, message discord.MessageCreate, opts ...rest.RequestOpt) (*discord.Message, error) {
	r.posted = append(r.posted, message.Content)
	return &discord.Message{}, nil
}

func orchestratorInVoice(tts TTSClient, posted *recordingRest) *Orchestrator {
	full := config.DefaultConfig()
	cfg := full.Voice
	// Text on, so that a test sees whether speaking posts the reply.
	cfg.TTS.AlwaysSendText, cfg.TTS.FallbackToText = true, true
	o := &Orchestrator{
		manager:       NewManager(&bot.Client{Rest: posted}, cfg),
		ttsClient:     tts,
		configRuntime: config.NewRuntime(full),
		config:        cfg,
		sessions:      map[string]*VoiceConversation{},
	}
	o.manager.sessions["g1"] = &VoiceSession{GuildID: "g1", ChannelID: "222", TextChannelID: "111"}
	o.sessions["g1"] = o.newConversation("g1", "111")
	o.sessions["g1"].StateManager = NewVoiceStateManager(0)
	return o
}

func TestSpeakReplySpeaksTypedRepliesOfTheVoiceSession(t *testing.T) {
	tts, posted := &recordingTTS{}, &recordingRest{}
	o := orchestratorInVoice(tts, posted)
	o.SpeakReply(context.Background(), "g1", "111", "grave <:pepe:1> https://tenor.com/x")
	o.SpeakReply(context.Background(), "g1", "222", "dans le vocal")
	o.SpeakReply(context.Background(), "g1", "333", "ailleurs")
	o.SpeakReply(context.Background(), "g2", "111", "autre serveur")
	o.SpeakReply(context.Background(), "g1", "111", "https://tenor.com/seulement-un-gif")
	assert.Equal(t, []string{"grave", "dans le vocal"}, tts.texts)
	assert.Empty(t, posted.posted, "the typed reply is already in the channel")
}

// The web admin stores a new config: the next reply speaks at its temperature, no restart.
func TestSpeechFollowsTheLiveTemperature(t *testing.T) {
	tts := &recordingTTS{streams: true}
	o := orchestratorInVoice(tts, &recordingRest{})
	o.SpeakReply(context.Background(), "g1", "111", "avant")

	changed := *o.configRuntime.Current()
	changed.Voice.TTS.Temperature = 0.9
	o.configRuntime.Store(&changed)
	o.SpeakReply(context.Background(), "g1", "111", "après")

	assert.Equal(t, []float64{config.DefaultTTSTemperature, 0.9}, tts.temperatures)
	assert.True(t, config.IsHotApply("voice.tts.temperature"))
}

// Speech that fails at either step: the typed reply posts nothing, the voice reply posts its
// text first (AlwaysSendText) and again as the fallback (FallbackToText), as before.
func TestOnlyVoiceRepliesPostTheirText(t *testing.T) {
	for _, streams := range []bool{false, true} {
		tts, posted := &recordingTTS{streams: streams}, &recordingRest{}
		o := orchestratorInVoice(tts, posted)
		o.SpeakReply(context.Background(), "g1", "111", "tapé")
		assert.Empty(t, posted.posted, "streams=%v", streams)
		assert.Error(t, o.Speak(context.Background(), "g1", "dit"))
		assert.Equal(t, []string{"dit", "dit"}, posted.posted, "streams=%v", streams)
		assert.Equal(t, []string{"tapé", "dit"}, tts.texts)
	}
}

func TestSpeakReplyLeavesAVoiceTurnAlone(t *testing.T) {
	tts := &recordingTTS{}
	o := orchestratorInVoice(tts, &recordingRest{})
	conv := o.sessions["g1"]
	assert.True(t, o.beginProcessing(conv))
	o.SpeakReply(context.Background(), "g1", "111", "pendant un tour de parole")
	assert.Empty(t, tts.texts)
	o.endProcessing(conv)
	o.SpeakReply(context.Background(), "g1", "111", "après")
	assert.Equal(t, []string{"après"}, tts.texts)
}

// preparingTTS is a recordingTTS that also records voice prepares and releases.
type preparingTTS struct {
	recordingTTS
	prepared []string
	released int
}

func (p *preparingTTS) PrepareVoice(ctx context.Context, voice string) error {
	p.prepared = append(p.prepared, voice)
	return nil
}

func (p *preparingTTS) ReleaseVoices(ctx context.Context) error {
	p.released++
	return nil
}

// Joining gets the configured voice ready; only leaving the last voice channel releases it.
func TestJoinPreparesTheVoiceAndTheLastLeaveReleasesIt(t *testing.T) {
	tts := &preparingTTS{}
	o := orchestratorInVoice(tts, &recordingRest{})
	o.config.TTS.DefaultVoice = "mia"
	o.manager.sessions["g2"] = &VoiceSession{GuildID: "g2", ChannelID: "333"}

	o.handleJoin("g1", "222")
	assert.Equal(t, []string{"mia"}, tts.prepared)

	// The manager forgets a guild before it calls handleLeave.
	delete(o.manager.sessions, "g1")
	o.handleLeave("g1")
	assert.Equal(t, 0, tts.released, "still in a voice channel in g2")

	delete(o.manager.sessions, "g2")
	o.handleLeave("g2")
	assert.Equal(t, 1, tts.released)
}

// inVoiceToo puts the bot in a voice channel of a second server, g2.
func inVoiceToo(o *Orchestrator) {
	o.manager.sessions["g2"] = &VoiceSession{GuildID: "g2", ChannelID: "333", TextChannelID: "444"}
	o.sessions["g2"] = o.newConversation("g2", "444")
	o.sessions["g2"].StateManager = NewVoiceStateManager(0)
}

// Each server speaks in the voice chosen for it; a server without one, in the configured voice.
func TestEachServerSpeaksInItsOwnVoice(t *testing.T) {
	for _, static := range []bool{false, true} {
		// A stream that starts, so that a failed stream does not fall back to Generate.
		tts := &recordingTTS{streams: !static}
		o := orchestratorInVoice(tts, &recordingRest{})
		o.config.TTS.DefaultVoice, o.config.TTS.StaticMode = "mia", static
		o.repo = testVoiceRepo{voiceEnabled: true, voices: map[string]string{"g1": "chloe"}}
		inVoiceToo(o)

		o.SpeakReply(context.Background(), "g1", "111", "salut")
		o.SpeakReply(context.Background(), "g2", "444", "coucou")
		assert.Equal(t, []string{"chloe", "mia"}, tts.voices, "static=%v", static)
	}
}

// Joining gets the server's own voice ready.
func TestJoinPreparesTheServersVoice(t *testing.T) {
	tts := &preparingTTS{}
	o := orchestratorInVoice(tts, &recordingRest{})
	o.config.TTS.DefaultVoice = "mia"
	o.repo = testVoiceRepo{voices: map[string]string{"g1": "chloe"}}
	inVoiceToo(o)

	o.handleJoin("g1", "222")
	o.handleJoin("g2", "333")
	assert.Equal(t, []string{"chloe", "mia"}, tts.prepared)
}

// A voice chosen during a call is got ready at once, so that the next reply does not wait for
// it; a server the bot is not in a call on prepares nothing.
func TestAVoiceChosenDuringACallIsPrepared(t *testing.T) {
	tts := &preparingTTS{}
	o := orchestratorInVoice(tts, &recordingRest{})
	o.config.TTS.DefaultVoice = "mia"
	voices := map[string]string{}
	o.repo = testVoiceRepo{voices: voices}

	voices["g1"], voices["g3"] = "chloe", "chloe"
	o.VoiceChanged("g1")
	o.VoiceChanged("g3")
	assert.Equal(t, []string{"chloe"}, tts.prepared)
	assert.Equal(t, 0, tts.released)
}

// A voice change whose leave got the lock first prepares nothing: the leave released the
// voices, and with the bot still in a call in g2, nothing would release this one.
func TestAVoiceChangeAfterTheLeaveLoadsNothing(t *testing.T) {
	tts := &preparingTTS{}
	o := orchestratorInVoice(tts, &recordingRest{})
	o.repo = testVoiceRepo{voices: map[string]string{"g1": "chloe"}}
	inVoiceToo(o)

	o.voiceResourcesMu.Lock() // a leave's release under way
	done := make(chan struct{})
	go func() {
		o.VoiceChanged("g1")
		close(done)
	}()
	time.Sleep(50 * time.Millisecond) // the change waits on the lock
	o.manager.mu.Lock()
	delete(o.manager.sessions, "g1")
	o.manager.mu.Unlock()
	o.voiceResourcesMu.Unlock()
	<-done
	assert.Empty(t, tts.prepared)
}

// listingTTS is a recordingTTS that names its voices and its default.
type listingTTS struct {
	recordingTTS
	engineDefault string
}

func (l *listingTTS) Voices(ctx context.Context) ([]string, string, error) {
	return []string{"alba", "chloe", "mia"}, l.engineDefault, nil
}

// The voice of a guild that chose none: voice.tts.default_voice, else the engine's default.
func TestTheDefaultVoiceIsTheConfiguredOneElseTheEngines(t *testing.T) {
	o := orchestratorInVoice(&listingTTS{engineDefault: "alba"}, &recordingRest{})
	o.config.TTS.DefaultVoice = "mia"
	voices, defaultVoice, err := o.EngineVoices(context.Background())
	assert.NoError(t, err)
	assert.Equal(t, []string{"alba", "chloe", "mia"}, voices)
	assert.Equal(t, "mia", defaultVoice)

	o.config.TTS.DefaultVoice = ""
	_, defaultVoice, err = o.EngineVoices(context.Background())
	assert.NoError(t, err)
	assert.Equal(t, "alba", defaultVoice)
}

// A leave whose release came before the join's prepare: the prepare, finding no voice channel
// any more, releases what it started.
func TestAPrepareAfterTheLastLeaveReleasesAgain(t *testing.T) {
	tts := &preparingTTS{}
	o := orchestratorInVoice(tts, &recordingRest{})
	delete(o.manager.sessions, "g1")

	o.handleLeave("g1")
	assert.Equal(t, 1, tts.released)
	o.handleJoin("g1", "222")
	assert.Len(t, tts.prepared, 1)
	assert.Equal(t, 2, tts.released, "the late prepare left its voice loaded")
}

// A leave that ended the voice session while the join was finishing leaves no conversation.
func TestAConversationDoesNotOutliveItsSession(t *testing.T) {
	o := orchestratorInVoice(&recordingTTS{}, &recordingRest{})
	delete(o.manager.sessions, "g1")
	delete(o.sessions, "g1")

	assert.ErrorIs(t, o.startConversation("g1", "222", "111"), ErrJoinCancelled)
	assert.NotContains(t, o.sessions, "g1")
}

func TestALeaveStopsTheSilenceChecker(t *testing.T) {
	o := orchestratorInVoice(&recordingTTS{}, &recordingRest{})
	stopped := false
	o.sessions["g1"].SilenceCheckCancel = func() { stopped = true }

	o.handleLeave("g1")

	assert.True(t, stopped)
}
