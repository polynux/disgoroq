package voice

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/snowflake/v2"
	"go.uber.org/zap"

	"polynux/disgoroq/ai"
	"polynux/disgoroq/config"
	"polynux/disgoroq/logger"
	"polynux/disgoroq/memory"
	"polynux/disgoroq/utils"
)

// Orchestrator manages the voice conversation flow.
// It coordinates between STT (speech-to-text), AI service, and TTS (text-to-speech).
type Orchestrator struct {
	manager           *Manager
	sttClient         STTClient
	ttsClient         TTSClient
	aiService         voiceChat
	memoryService     memory.Service
	contextBuilder    *ai.ContextBuilder
	client            *bot.Client
	repo              Repository
	configRuntime     *config.Runtime
	voiceSystemPrompt string // Separate prompt for voice mode
	config            config.VoiceConfig

	// State management
	sessions   map[string]*VoiceConversation // guildID -> conversation
	sessionsMu sync.RWMutex

	// Callbacks
	onStateChange func(guildID string, oldState, newState AgentState)

	// playAudio plays a reply's whole audio: Manager.PlayAudio.
	playAudio func(ctx context.Context, guildID string, pcm []byte, sampleRate int) error

	// voiceResourcesMu orders the engine's voice prepares and releases: join and leave
	// callbacks run on goroutines of their own.
	voiceResourcesMu sync.Mutex
}

// voiceChat answers a voice turn: the bot's *ai.Service.
type voiceChat interface {
	Chat(ctx context.Context, req *ai.ChatRequest) (*ai.ChatResponse, error)
}

// Repository defines the interface for voice-related database operations.
type Repository interface {
	GetVoiceEnabled(ctx context.Context, guildID string) bool
	GetTemperature(ctx context.Context, guildID string) float32
	GetPrompt(ctx context.Context, guildID string) (string, bool)
	GetVoicePrompt(ctx context.Context, guildID string) (string, bool)
	GetVoiceTTSVoice(ctx context.Context, guildID string) (string, bool)
}

// VoiceConversation represents an active voice conversation in a guild.
type VoiceConversation struct {
	GuildID       string
	TextChannelID string
	State         AgentState
	LastActivity  time.Time
	// ctx ends with the session (CancelFunc, on leave): a turn under way stops with it.
	ctx        context.Context
	CancelFunc context.CancelFunc

	// History tracks voice conversation messages for context
	History *VoiceHistoryManager

	// StateManager handles idle timeout and audio buffering during pauses
	StateManager *VoiceStateManager

	// speakers holds each person's speech since their last transcription, by Discord audio
	// stream (SSRC), so that two people talking at once are never mixed in one transcription.
	speakers map[uint32]*speakerTurn

	// SilenceCheckCancel cancels the silence checking goroutine
	SilenceCheckCancel context.CancelFunc

	// lastSpeechAt is when anyone last spoke, lastReplyEnd when the bot last finished speaking.
	lastSpeechAt time.Time
	lastReplyEnd time.Time

	mu         sync.Mutex
	processing bool
}

// speakerTurn is one person's speech since their last transcription.
type speakerTurn struct {
	audio *AudioBufferManager
	// userID stays empty until Discord maps the stream to a user.
	userID string
	// spokenWhilePreparingMs is what this person said since the turn of the reply being
	// prepared was taken: a whole turn of it drops the reply (see talkedOver).
	spokenWhilePreparingMs int
}

// newConversation is a voice session listening in guildID, with no speech yet.
func (o *Orchestrator) newConversation(guildID, textChannelID string) *VoiceConversation {
	idleTimeoutMs := o.config.IdleTimeoutMs
	if idleTimeoutMs <= 0 {
		idleTimeoutMs = 3000
	}
	maxHistoryLength := o.config.VoiceContextMaxLength
	if maxHistoryLength <= 0 {
		maxHistoryLength = 10
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &VoiceConversation{
		ctx:           ctx,
		CancelFunc:    cancel,
		GuildID:       guildID,
		TextChannelID: textChannelID,
		State:         StateListening,
		LastActivity:  time.Now(),
		History:       NewVoiceHistoryManager(maxHistoryLength),
		StateManager:  NewVoiceStateManager(time.Duration(idleTimeoutMs) * time.Millisecond),
		speakers:      map[uint32]*speakerTurn{},
	}
}

// vadThreshold is the peak level, as a fraction of full scale, above which a frame counts as
// speech for the end of a turn.
func (o *Orchestrator) vadThreshold() float64 {
	if o.config.Audio.VADAmplitudeThreshold > 0 {
		return o.config.Audio.VADAmplitudeThreshold
	}
	return 0.02
}

// speaker is the turn of the person on stream ssrc, started on their first frame. Call with
// conv.mu held.
func (o *Orchestrator) speaker(conv *VoiceConversation, ssrc uint32) *speakerTurn {
	turn, ok := conv.speakers[ssrc]
	if !ok {
		audio := NewAudioBufferManager(o.config.Audio.SampleRate, o.config.Audio.Channels,
			max(1, int(o.config.Audio.FrameDuration()/time.Millisecond)))
		audio.SetSilenceThresholdFromNormalized(o.vadThreshold())
		turn = &speakerTurn{audio: audio}
		conv.speakers[ssrc] = turn
	}
	return turn
}

// OrchestratorConfig contains configuration for the orchestrator.
type OrchestratorConfig struct {
	STTClient         STTClient
	TTSClient         TTSClient
	AIService         *ai.Service
	MemoryService     memory.Service
	Client            *bot.Client
	Repository        Repository
	ConfigRuntime     *config.Runtime
	DefaultPrompt     string
	VoiceConfig       config.VoiceConfig
	VoiceSystemPrompt string // Separate system prompt for voice mode
}

// NewOrchestrator creates a new voice orchestrator.
func NewOrchestrator(cfg OrchestratorConfig) *Orchestrator {
	// Use VoiceSystemPrompt from config if set, otherwise use DefaultPrompt
	voicePrompt := cfg.VoiceSystemPrompt
	if voicePrompt == "" {
		voicePrompt = cfg.DefaultPrompt
	}

	o := &Orchestrator{
		manager:           NewManager(cfg.Client, cfg.VoiceConfig),
		sttClient:         cfg.STTClient,
		ttsClient:         cfg.TTSClient,
		aiService:         cfg.AIService,
		memoryService:     cfg.MemoryService,
		contextBuilder:    ai.NewContextBuilder(cfg.Client, cfg.AIService),
		client:            cfg.Client,
		repo:              cfg.Repository,
		configRuntime:     cfg.ConfigRuntime,
		voiceSystemPrompt: voicePrompt,
		config:            cfg.VoiceConfig,
		sessions:          make(map[string]*VoiceConversation),
	}

	o.playAudio = o.manager.PlayAudio

	// Set up audio callback
	o.manager.OnSpeak(o.handleAudio)
	o.manager.onJoin = o.handleJoin
	o.manager.onLeave = o.handleLeave

	return o
}

func (o *Orchestrator) currentDefaultPrompt() string {
	return o.configRuntime.Current().Bot.DefaultPrompt
}

func (o *Orchestrator) currentVoiceSystemPrompt() string {
	if o.configRuntime != nil {
		cfg := o.configRuntime.Current()
		if cfg.Voice.VoiceSystemPrompt != "" {
			return cfg.Voice.VoiceSystemPrompt
		}
		return cfg.Bot.DefaultPrompt
	}
	if o.voiceSystemPrompt != "" {
		return o.voiceSystemPrompt
	}
	return o.configRuntime.Current().Bot.DefaultPrompt
}

// JoinVoice connects to a voice channel and starts listening: BeginJoin, then the join.
func (o *Orchestrator) JoinVoice(ctx context.Context, guildID, channelID, textChannelID string) error {
	join, err := o.BeginJoin(ctx, guildID, channelID, textChannelID)
	if err != nil {
		return err
	}
	return join()
}

// BeginJoin registers a join of the voice channel and returns the function that performs it
// and starts listening (see Manager.BeginJoin): a gateway event handler registers the join,
// so that a leave right after cancels it, and runs it on a goroutine of its own.
func (o *Orchestrator) BeginJoin(ctx context.Context, guildID, channelID, textChannelID string) (func() error, error) {
	if o.repo != nil && !o.repo.GetVoiceEnabled(ctx, guildID) {
		return nil, ErrVoiceDisabled
	}
	if o.manager.IsConnected(guildID) {
		return nil, ErrAlreadyConnected
	}
	join, err := o.manager.BeginJoin(ctx, guildID, channelID, textChannelID)
	if err != nil {
		return nil, err
	}
	return func() error {
		if err := join(); err != nil {
			return err
		}
		return o.startConversation(guildID, channelID, textChannelID)
	}, nil
}

// startConversation starts listening in the voice session just joined, unless a leave ended
// that session already: the conversation would outlive it.
func (o *Orchestrator) startConversation(guildID, channelID, textChannelID string) error {
	conv := o.newConversation(guildID, textChannelID)
	o.sessionsMu.Lock()
	if !o.manager.IsConnected(guildID) {
		o.sessionsMu.Unlock()
		return ErrJoinCancelled
	}
	// Discord sends no packets during silence: a checker ends turns on wall-clock time.
	silenceCheckCtx, silenceCheckCancel := context.WithCancel(context.Background())
	conv.SilenceCheckCancel = silenceCheckCancel
	o.sessions[guildID] = conv
	o.sessionsMu.Unlock()
	go o.silenceChecker(silenceCheckCtx, guildID, conv)

	logger.Info("Voice session created with VAD settings",
		zap.String("guild_id", guildID),
		zap.Float64("vad_threshold", o.vadThreshold()),
		zap.Int("silence_threshold_ms", o.config.Audio.VADSilenceMs),
		zap.Int("speech_min_ms", o.config.Audio.VADSpeechMinMs))
	logger.Debug("Voice orchestrator joined channel",
		zap.String("guild_id", guildID),
		zap.String("channel_id", channelID))
	return nil
}

// LeaveVoice disconnects from a voice channel.
func (o *Orchestrator) LeaveVoice(guildID string) error {
	o.sessionsMu.Lock()
	if conv, exists := o.sessions[guildID]; exists {
		if conv.CancelFunc != nil {
			conv.CancelFunc()
		}
		if conv.SilenceCheckCancel != nil {
			conv.SilenceCheckCancel()
		}
		delete(o.sessions, guildID)
	}
	o.sessionsMu.Unlock()

	return o.manager.LeaveVoice(context.Background(), guildID)
}

// ProcessVoiceInput processes transcribed voice input through the AI and responds.
func (o *Orchestrator) ProcessVoiceInput(ctx context.Context, userID, guildID, text string) error {
	o.sessionsMu.RLock()
	conv, exists := o.sessions[guildID]
	o.sessionsMu.RUnlock()

	if !exists {
		return ErrNotConnected
	}

	// Get bot's nickname for prompt template
	guildSnowflake, err := snowflake.Parse(guildID)
	if err != nil {
		logger.Warn("Failed to parse guild ID", zap.Error(err))
	}

	var botNick string
	if err == nil {
		botMember, err := o.client.Rest.GetMember(guildSnowflake, o.client.ID())
		if err != nil {
			logger.Warn("Failed to get bot member", zap.Error(err))
		} else if botMember != nil && botMember.Nick != nil {
			botNick = *botMember.Nick
		}
	}

	// Build the system prompt - use voice-specific prompt
	var instructions string

	// Try to get custom voice prompt first (completely replaces the default)
	if prompt, ok := o.repo.GetVoicePrompt(ctx, guildID); ok {
		instructions = prompt
	} else {
		// Use the voice system prompt (already includes voice context instructions)
		instructions = RenderVoicePrompt(o.currentVoiceSystemPrompt(), botNick)
	}

	// Get username for history
	username := userID // Default to user ID
	if guildSnowflake, err := snowflake.Parse(guildID); err == nil {
		userSnowflake, err := snowflake.Parse(userID)
		if err == nil {
			if member, err := o.client.Rest.GetMember(guildSnowflake, userSnowflake); err == nil {
				if member.Nick != nil && *member.Nick != "" {
					username = *member.Nick
				} else {
					username = member.User.Username
				}
			}
		}
	}

	// The earlier turns, then the new message joins the history
	botID := o.client.ID().String()
	history := conv.History.GetHistory()
	conv.History.AddMessage(userID, username, text, false)

	// Build memory context if available
	var memoryContext string
	if o.memoryService != nil {
		memoryCtx, err := o.memoryService.GetMemoryContext(ctx, userID, guildID, text)
		if err == nil && memoryCtx != nil && len(memoryCtx.Summaries) > 0 {
			memoryContext = "\n\n**Contexte de conversation:**\n"
			for i, summary := range memoryCtx.Summaries {
				if i < 2 {
					memoryContext += fmt.Sprintf("- %s\n", summary.Content)
				}
			}
		}
	}

	// Buffer message for memory
	if o.memoryService != nil {
		go func() {
			input := memory.BufferMessageInput{
				UserID:     userID,
				GuildID:    guildID,
				AuthorName: userID,
				Content:    text,
				Timestamp:  time.Now(),
			}
			if err := o.memoryService.BufferMessage(context.Background(), input); err != nil {
				logger.Warn("Failed to buffer voice message", zap.Error(err))
			}
		}()
	}

	// Get temperature
	temperature := o.repo.GetTemperature(ctx, guildID)

	// Call AI service
	response, err := o.aiService.Chat(ctx, VoiceTurn{
		Instructions:  instructions,
		MemoryContext: memoryContext,
		History:       history,
		UserID:        userID,
		UserName:      username,
		Text:          text,
		Temperature:   temperature,
	}.ChatRequest())

	if err != nil {
		logger.Error("AI chat failed in voice mode",
			zap.Error(err),
			zap.String("guild_id", guildID))

		if ctx.Err() != nil {
			return err // the bot left, or the turn timed out
		}
		// Fallback to text
		fallbackMsg := "Désolé, j'ai eu un problème technique..."
		return o.manager.SendTextFallback(context.Background(), guildID, fallbackMsg)
	}

	if response.Content == "" {
		if ctx.Err() != nil {
			return nil // the bot left, or the turn timed out
		}
		return o.manager.SendTextFallback(context.Background(), guildID, "Euh... je n'ai rien à dire...")
	}

	reply := utils.NormalizeBotText(response.Content)
	logger.Info("Preparing voice response",
		zap.String("guild_id", guildID),
		zap.String("text", truncateText(reply, 100)))
	return o.sayWhenQuiet(ctx, guildID, conv, botID, reply)
}

// Waiting for a quiet channel: how often it is checked, and when a reply is given up.
const (
	replySlotPoll = 50 * time.Millisecond
	replyMaxWait  = 30 * time.Second
)

// sayWhenQuiet generates the reply's whole audio, then plays it once the channel is quiet (see
// awaitReplySlot). A reply people talked over is dropped, from the history too: the next turn
// answers what they said as well.
func (o *Orchestrator) sayWhenQuiet(ctx context.Context, guildID string, conv *VoiceConversation, botID, reply string) error {
	dropped := func(why string) error {
		logger.Info("Voice reply dropped: "+why,
			zap.String("guild_id", guildID),
			zap.String("text", truncateText(reply, 50)))
		return nil
	}
	if o.talkedOver(conv) {
		return dropped("people spoke while it was prepared")
	}
	ttsText := o.limitTTSText(SpeechText(reply))
	if ttsText == "" {
		o.rememberReply(guildID, conv, botID, reply)
		return nil
	}
	ttsCtx, ttsCancel := context.WithTimeout(ctx, 60*time.Second)
	audio, err := o.ttsClient.Generate(ttsCtx, o.ttsRequest(ctx, guildID, ttsText))
	ttsCancel()
	if err != nil {
		logger.Error("TTS generation failed",
			zap.Error(err),
			zap.String("guild_id", guildID),
			zap.String("text", truncateText(reply, 50)))
		if o.talkedOver(conv) {
			return dropped("people spoke while it was prepared")
		}
		// After a leave, the guild's text channel may belong to a later session.
		if conv.ctx.Err() == nil && o.sendTTSFallback(guildID, reply) {
			// The text stands for the reply: the pause and the cooldown follow it too.
			o.rememberReply(guildID, conv, botID, reply)
			o.endSpeech(guildID)
		}
		return fmt.Errorf("TTS generation failed: %w", err)
	}
	if why := o.awaitReplySlot(ctx, conv); why != "" {
		return dropped(why)
	}
	said, err := o.playReply(ctx, conv, guildID, reply, audio)
	if said {
		o.rememberReply(guildID, conv, botID, reply)
	}
	return err
}

// awaitReplySlot waits until a prepared reply may play: nobody has spoken for the reply gap,
// and the cooldown since the bot's last reply is over. It returns why the reply is dropped
// instead, or "" to play it: someone said a whole turn meanwhile (see talkedOver), or the
// slot did not come within replyMaxWait beyond the longer of the two timings. The timings
// are read live, at each check.
func (o *Orchestrator) awaitReplySlot(ctx context.Context, conv *VoiceConversation) string {
	start := time.Now()
	ticker := time.NewTicker(replySlotPoll)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return "the turn ended (timeout, or the bot left)"
		}
		live := o.configRuntime.Current().Voice
		gap := time.Duration(live.ReplyGapMs) * time.Millisecond
		cooldown := time.Duration(live.ReplyCooldownMs) * time.Millisecond
		if o.talkedOver(conv) {
			return "people spoke while it was prepared"
		}
		conv.mu.Lock()
		quiet := time.Since(conv.lastSpeechAt) >= gap
		rested := time.Since(conv.lastReplyEnd) >= cooldown
		conv.mu.Unlock()
		if quiet && rested {
			return ""
		}
		if time.Since(start) >= max(gap, cooldown)+replyMaxWait {
			return "the channel never went quiet"
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
		}
	}
}

// talkedOver reports whether someone waiting for their turn has said a whole turn
// (VADSpeechMinMs) while a reply was prepared. Counted per person, so that the speech dropping the
// reply is a turn of its own, transcribed next.
func (o *Orchestrator) talkedOver(conv *VoiceConversation) bool {
	speechMinMs := cmp.Or(o.config.Audio.VADSpeechMinMs, 300)
	conv.mu.Lock()
	defer conv.mu.Unlock()
	for _, turn := range conv.speakers {
		if turn.spokenWhilePreparingMs >= speechMinMs {
			return true
		}
	}
	return false
}

// rememberReply adds what the bot said to the voice history and to memory.
func (o *Orchestrator) rememberReply(guildID string, conv *VoiceConversation, botID, reply string) {
	conv.History.AddMessage(botID, "Bot", reply, true)
	if o.memoryService == nil {
		return
	}
	go func() {
		input := memory.BufferMessageInput{
			UserID:     botID,
			GuildID:    guildID,
			AuthorName: "Bot",
			Content:    reply,
			Timestamp:  time.Now(),
		}
		if err := o.memoryService.BufferMessage(context.Background(), input); err != nil {
			logger.Warn("Failed to buffer voice response", zap.Error(err))
		}
	}()
}

// playReply plays a prepared reply's audio, and posts its text with AlwaysSendText. It reports
// whether the reply reached people, as audio or text: only then does the pause after a reply
// and the cooldown follow.
//
// A leave during playback ends conv: the guild's session, if any, is then a later one, which
// it leaves alone.
func (o *Orchestrator) playReply(ctx context.Context, conv *VoiceConversation, guildID, text string, audio []byte) (said bool, err error) {
	o.transitionState(guildID, StateSpeaking)
	defer func() {
		if conv.ctx.Err() != nil {
			return
		}
		if said {
			o.endSpeech(guildID)
		} else {
			o.transitionState(guildID, StateListening)
		}
	}()
	posted := false
	if o.config.TTS.AlwaysSendText {
		if err := o.manager.SendTextFallback(context.Background(), guildID, text); err != nil {
			logger.Warn("Failed to send text fallback",
				zap.String("guild_id", guildID),
				zap.Error(err))
		} else {
			posted = true
		}
	}
	if err := o.playAudio(ctx, guildID, audio, o.config.TTS.SampleRate); err != nil {
		logger.Error("Failed to play audio",
			zap.Error(err),
			zap.String("guild_id", guildID))
		return posted || (conv.ctx.Err() == nil && o.sendTTSFallback(guildID, text)),
			fmt.Errorf("audio playback failed: %w", err)
	}
	return true, nil
}

// endSpeech returns to listening once the bot has spoken, and starts the pause after a reply.
func (o *Orchestrator) endSpeech(guildID string) {
	o.transitionState(guildID, StateListening)
	o.sessionsMu.RLock()
	conv, exists := o.sessions[guildID]
	o.sessionsMu.RUnlock()
	if !exists {
		return
	}
	conv.StateManager.MarkSpeechEnd()
	conv.mu.Lock()
	conv.lastReplyEnd = time.Now()
	conv.mu.Unlock()
}

// SpeakReply says a reply the bot typed in a text channel, when that channel belongs to the
// guild's voice session: the text channel the session posts to, or the voice channel's own chat.
// The reply is already in the channel, so no text is sent, not even as a fallback. A voice turn
// in progress goes first: the typed reply then stays text only.
func (o *Orchestrator) SpeakReply(ctx context.Context, guildID, channelID, text string) {
	o.sessionsMu.RLock()
	conv, exists := o.sessions[guildID]
	o.sessionsMu.RUnlock()
	if !exists {
		return
	}
	voiceChannel, inVoice := o.manager.ChannelID(guildID)
	if channelID != conv.TextChannelID && !(inVoice && channelID == voiceChannel) {
		return
	}
	if !o.beginProcessing(conv) {
		logger.Info("Typed reply not spoken: a voice turn is in progress",
			zap.String("guild_id", guildID))
		return
	}
	defer o.endProcessing(conv)
	if err := o.speak(ctx, guildID, text, false); err != nil {
		logger.Warn("Typed reply not spoken",
			zap.String("guild_id", guildID),
			zap.Error(err))
	}
}

// Speak generates TTS audio and plays it in the voice channel.
// Uses streaming generation when StaticMode is false (recommended for lower latency),
// or static generation when StaticMode is true.
func (o *Orchestrator) Speak(ctx context.Context, guildID, text string) error {
	return o.speak(ctx, guildID, text, true)
}

// speak says text; sendText posts it to the session's text channel too (AlwaysSendText), and as
// the fallback when speech fails (FallbackToText).
func (o *Orchestrator) speak(ctx context.Context, guildID, text string, sendText bool) error {
	logger.Debug("Speak() called",
		zap.String("guild_id", guildID),
		zap.Int("text_len", len(text)),
		zap.Bool("static_mode", o.config.TTS.StaticMode))

	ttsText := o.limitTTSText(SpeechText(text))
	if ttsText == "" {
		return nil
	}

	// Update state to speaking
	o.transitionState(guildID, StateSpeaking)
	defer o.endSpeech(guildID)

	// Send text to chat first if AlwaysSendText is enabled
	if sendText && o.config.TTS.AlwaysSendText {
		if err := o.manager.SendTextFallback(context.Background(), guildID, text); err != nil {
			logger.Warn("Failed to send text fallback",
				zap.String("guild_id", guildID),
				zap.Error(err))
		}
	}

	// Check for context cancellation
	select {
	case <-ctx.Done():
		logger.Warn("Context cancelled before TTS", zap.String("guild_id", guildID))
		return ctx.Err()
	default:
	}

	// Use streaming mode for lower latency, or fallback to static mode
	if !o.config.TTS.StaticMode {
		return o.speakStreaming(ctx, guildID, text, ttsText, sendText)
	}
	return o.speakStatic(ctx, guildID, text, ttsText, sendText)
}

// speakStreaming generates audio with real-time streaming for lower latency.
// Playback starts with the first chunk instead of waiting for the whole reply.
func (o *Orchestrator) speakStreaming(ctx context.Context, guildID, text, ttsText string, sendText bool) error {
	logger.Debug("Using streaming TTS mode",
		zap.String("guild_id", guildID),
		zap.Int("text_len", len(text)))

	req := o.ttsRequest(ctx, guildID, ttsText)

	// Use a fresh context with timeout for TTS
	ttsCtx, ttsCancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer ttsCancel()

	// Start streaming TTS
	audioStream, err := o.ttsClient.StreamStreaming(ttsCtx, req)
	if err != nil {
		logger.Error("TTS streaming failed, falling back to static",
			zap.Error(err),
			zap.String("guild_id", guildID))

		// Fallback to static mode
		return o.speakStatic(ctx, guildID, text, ttsText, sendText)
	}

	logger.Debug("TTS streaming started, playing audio",
		zap.String("guild_id", guildID))

	// Play streaming audio
	if err := o.manager.PlayAudioStream(ctx, guildID, audioStream); err != nil {
		logger.Error("Failed to play streaming audio",
			zap.Error(err),
			zap.String("guild_id", guildID))

		// Fallback to text
		if sendText {
			o.sendTTSFallback(guildID, text)
		}
		return fmt.Errorf("audio playback failed: %w", err)
	}

	return nil
}

// speakStatic generates complete audio before playing (legacy mode).
func (o *Orchestrator) speakStatic(ctx context.Context, guildID, text, ttsText string, sendText bool) error {
	logger.Debug("Using static TTS mode",
		zap.String("guild_id", guildID),
		zap.Int("text_len", len(text)))

	req := o.ttsRequest(ctx, guildID, ttsText)

	// Use a fresh context with timeout for TTS
	ttsCtx, ttsCancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer ttsCancel()

	audio, err := o.ttsClient.Generate(ttsCtx, req)
	if err != nil {
		logger.Error("TTS generation failed",
			zap.Error(err),
			zap.String("guild_id", guildID),
			zap.String("text", truncateText(text, 50)))

		// Fallback to text
		if sendText {
			o.sendTTSFallback(guildID, text)
		}
		return fmt.Errorf("TTS generation failed: %w", err)
	}

	logger.Debug("TTS audio generated",
		zap.String("guild_id", guildID),
		zap.Int("audio_bytes", len(audio)),
		zap.Int("sample_rate", o.config.TTS.SampleRate))

	// Play the complete audio
	if err := o.manager.PlayAudio(ctx, guildID, audio, o.config.TTS.SampleRate); err != nil {
		logger.Error("Failed to play audio",
			zap.Error(err),
			zap.String("guild_id", guildID))

		// Fallback to text
		if sendText {
			o.sendTTSFallback(guildID, text)
		}
		return fmt.Errorf("audio playback failed: %w", err)
	}

	return nil
}

// handleAudio takes a decoded 20 ms frame of one person's audio stream (ssrc). Each person's
// frames go to their own turn; a turn ends after VADSilenceMs without their audio (see
// endTurns), or here, at VADMaxDurationMs or after silent frames.
func (o *Orchestrator) handleAudio(guildID string, ssrc uint32, userID string, audio []byte) {
	o.sessionsMu.RLock()
	conv, exists := o.sessions[guildID]
	o.sessionsMu.RUnlock()
	if !exists {
		return
	}

	conv.mu.Lock()
	defer conv.mu.Unlock()

	// While the bot speaks, nobody is heard. While it prepares a reply, people are heard for
	// their next turn, and what they say counts against the reply (see awaitReplySlot).
	if conv.State != StateListening && conv.State != StateThinking {
		return
	}
	turn := o.speaker(conv, ssrc)
	if userID != "" {
		turn.userID = userID
	}
	spokenBefore := turn.audio.SpeechDuration()
	turn.audio.AddFrame(audio)
	conv.LastActivity = time.Now()
	if spoken := turn.audio.SpeechDuration() - spokenBefore; spoken > 0 {
		conv.lastSpeechAt = conv.LastActivity
		if conv.State == StateThinking {
			turn.spokenWhilePreparingMs += spoken
		}
	}
	if conv.State == StateThinking {
		return
	}

	// In the pause after a reply, speech is kept for later.
	if conv.StateManager.IsInIdle() {
		if !conv.StateManager.CanProcess() {
			return
		}
		conv.StateManager.ExitIdle()
	}

	silenceThresholdMs := cmp.Or(o.config.Audio.VADSilenceMs, 700)
	maxDurationMs := cmp.Or(o.config.Audio.VADMaxDurationMs, 10000)
	speechMinMs := cmp.Or(o.config.Audio.VADSpeechMinMs, 300)
	bufferMs := turn.audio.Duration()
	silenceMs := turn.audio.SilenceDuration()
	speechMs := turn.audio.SpeechDuration()
	hasSpeech := turn.audio.HasSpeech()

	switch {
	case bufferMs >= maxDurationMs && hasSpeech:
		logger.Debug("Max duration reached, processing audio",
			zap.String("guild_id", guildID),
			zap.Uint32("ssrc", ssrc),
			zap.Int("buffer_ms", bufferMs),
			zap.Int("speech_ms", speechMs))
		go o.processBufferedAudio(guildID, conv, ssrc)
	case silenceMs >= silenceThresholdMs && hasSpeech && speechMs >= speechMinMs:
		logger.Debug("Silence detected after speech, processing audio",
			zap.String("guild_id", guildID),
			zap.Uint32("ssrc", ssrc),
			zap.Int("buffer_ms", bufferMs),
			zap.Int("speech_ms", speechMs),
			zap.Int("silence_ms", silenceMs))
		go o.processBufferedAudio(guildID, conv, ssrc)
	case silenceMs >= silenceThresholdMs || bufferMs >= maxDurationMs:
		// Too little speech (noise), or none, as with a held push-to-talk key
		delete(conv.speakers, ssrc)
	}
}

// processBufferedAudio processes accumulated audio through STT and AI.
// One turn at a time: while another is processed, this speaker's turn waits for the next
// endTurns.
func (o *Orchestrator) processBufferedAudio(guildID string, conv *VoiceConversation, ssrc uint32) {
	if !o.beginProcessing(conv) {
		logger.Debug("Skipping duplicate buffered audio processing",
			zap.String("guild_id", guildID))
		return
	}
	defer o.endProcessing(conv)

	conv.mu.Lock()
	turn, ok := conv.speakers[ssrc]
	delete(conv.speakers, ssrc)
	// Others keep what they said while an earlier reply was prepared: a whole turn of it
	// drops this reply too, so that the reply after answers them all at once.
	conv.mu.Unlock()
	if !ok {
		return
	}
	// From here to the reply, what people say is kept for the next turn and can drop the reply.
	o.transitionState(guildID, StateThinking)
	defer func() {
		// After a leave, the guild's conversation, if any, is a new one.
		if conv.ctx.Err() == nil && o.GetState(guildID) == StateThinking {
			o.transitionState(guildID, StateListening)
		}
	}()
	audio := turn.audio.GetTrimmedAudio()
	userID := turn.userID

	if len(audio) == 0 {
		logger.Debug("No audio in buffer to process (after trimming silence)", zap.String("guild_id", guildID))
		return
	}

	logger.Debug("Processing audio for STT",
		zap.String("guild_id", guildID),
		zap.Int("audio_bytes", len(audio)))

	// Check if STT client is available
	if o.sttClient == nil {
		logger.Error("STT client is nil - cannot transcribe",
			zap.String("guild_id", guildID))
		_ = o.manager.SendTextFallback(context.Background(), guildID, "Le service vocal n'est pas disponible.")
		return
	}

	// Convert from Discord format to STT format
	// Discord uses 48kHz stereo, STT typically expects 16kHz mono
	sttAudio, err := ConvertFromDiscordFormat(audio, 16000, 1)
	if err != nil {
		logger.Error("Failed to convert audio format",
			zap.String("guild_id", guildID),
			zap.Error(err))
		return
	}

	// One bound for the whole turn: STT, AI, TTS, the wait for a quiet channel and playback.
	ctx, cancel := context.WithTimeout(conv.ctx, 2*time.Minute)
	defer cancel()

	text, err := o.sttClient.Transcribe(ctx, sttAudio)
	if err != nil {
		logger.Error("STT transcription failed",
			zap.String("guild_id", guildID),
			zap.Error(err))

		// Check if STT is unavailable
		// Not after a leave: the guild's text channel may belong to a later session.
		if errors.Is(err, ErrSTTUnavailable) && ctx.Err() == nil {
			_ = o.manager.SendTextFallback(context.Background(), guildID,
				"Je n'arrive pas à comprendre ce que tu dis. Peux-tu répéter?")
		}
		return
	}

	// Skip empty transcriptions
	if text == "" || len(text) < 2 {
		logger.Info("Empty transcription, skipping",
			zap.String("guild_id", guildID))
		return
	}

	logger.Info("Voice transcription received",
		zap.String("guild_id", guildID),
		zap.String("user_id", userID),
		zap.String("text", text))

	// Process through AI
	if err := o.ProcessVoiceInput(ctx, userID, guildID, text); err != nil {
		logger.Error("Failed to process voice input",
			zap.Error(err),
			zap.String("guild_id", guildID))
	}
}

// handleJoin is called when the bot joins a voice channel. It has the engine get the voice
// ready (start its OmniVoice server), so that the first reply comes without a model load.
func (o *Orchestrator) handleJoin(guildID, channelID string) {
	logger.Debug("Voice orchestrator handling join",
		zap.String("guild_id", guildID),
		zap.String("channel_id", channelID))
	preparer, ok := o.ttsClient.(VoicePreparer)
	if !ok {
		return
	}
	o.voiceResourcesMu.Lock()
	defer o.voiceResourcesMu.Unlock()
	o.prepareVoiceLocked(preparer, guildID)
}

// prepareVoiceLocked has the engine get the guild's voice ready; voiceResourcesMu is held.
func (o *Orchestrator) prepareVoiceLocked(preparer VoicePreparer, guildID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	start := time.Now()
	voice := o.GuildVoice(ctx, guildID)
	if err := preparer.PrepareVoice(ctx, voice); err != nil {
		logger.Warn("Voice engine could not prepare the voice; the first reply will",
			zap.String("guild_id", guildID), zap.String("voice", voice), zap.Error(err))
	} else {
		logger.Info("Voice ready",
			zap.String("guild_id", guildID), zap.String("voice", voice),
			zap.Duration("took", time.Since(start)))
	}
	// Left again while the voice was getting ready: its release may have come first.
	if !o.manager.HasSessions() {
		o.releaseVoices(preparer)
	}
}

// releaseVoices has the engine free what the voices hold; voiceResourcesMu is held.
func (o *Orchestrator) releaseVoices(preparer VoicePreparer) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := preparer.ReleaseVoices(ctx); err != nil {
		logger.Warn("Voice engine could not release the voices", zap.Error(err))
	}
}

// handleLeave is called when the bot leaves a voice channel.
func (o *Orchestrator) handleLeave(guildID string) {
	o.sessionsMu.Lock()
	if conv, exists := o.sessions[guildID]; exists {
		if conv.CancelFunc != nil {
			conv.CancelFunc()
		}
		if conv.SilenceCheckCancel != nil {
			conv.SilenceCheckCancel()
		}
		delete(o.sessions, guildID)
	}
	o.sessionsMu.Unlock()

	logger.Debug("Voice orchestrator handling leave",
		zap.String("guild_id", guildID))

	// Out of the last voice channel: the engine frees what the voices hold on the GPU. Decided
	// under voiceResourcesMu, so that a join that came meanwhile keeps its voice.
	if preparer, ok := o.ttsClient.(VoicePreparer); ok {
		o.voiceResourcesMu.Lock()
		defer o.voiceResourcesMu.Unlock()
		if !o.manager.HasSessions() {
			o.releaseVoices(preparer)
		}
	}
}

// transitionState handles state transitions.
func (o *Orchestrator) transitionState(guildID string, newState AgentState) {
	o.sessionsMu.Lock()
	if conv, exists := o.sessions[guildID]; exists {
		// conv.mu guards State against handleAudio and endTurns.
		conv.mu.Lock()
		oldState := conv.State
		conv.State = newState
		conv.mu.Unlock()
		o.manager.SetState(guildID, newState)

		logger.Debug("Voice state transition",
			zap.String("guild_id", guildID),
			zap.String("from", oldState.String()),
			zap.String("to", newState.String()))

		if o.onStateChange != nil {
			go o.onStateChange(guildID, oldState, newState)
		}
	}
	o.sessionsMu.Unlock()
}

// getDefaultPrompt generates the default system prompt.
func (o *Orchestrator) getDefaultPrompt(botNick string) string {
	tmpl, err := template.New("prompt").Parse(o.currentDefaultPrompt())
	if err != nil {
		return fmt.Sprintf("yo, t'es %s, un pur bg du brainrot!", botNick)
	}

	var result strings.Builder
	data := map[string]string{"BotNick": botNick}
	if err := tmpl.Execute(&result, data); err != nil {
		return fmt.Sprintf("yo, t'es %s, un pur bg du brainrot!", botNick)
	}
	return result.String()
}

// GetManager returns the voice manager.
func (o *Orchestrator) GetManager() *Manager {
	return o.manager
}

// GetState returns the current state for a guild.
func (o *Orchestrator) GetState(guildID string) AgentState {
	o.sessionsMu.RLock()
	defer o.sessionsMu.RUnlock()
	if conv, exists := o.sessions[guildID]; exists {
		conv.mu.Lock()
		defer conv.mu.Unlock()
		return conv.State
	}
	return StateIdle
}

// IsConnected returns true if connected to a voice channel.
func (o *Orchestrator) IsConnected(guildID string) bool {
	return o.manager.IsConnected(guildID)
}

// OnStateChange sets the callback for state changes.
func (o *Orchestrator) OnStateChange(callback func(guildID string, oldState, newState AgentState)) {
	o.onStateChange = callback
}

// silenceChecker ends turns on wall-clock time: Discord sends no packets while someone is silent,
// so their frames alone cannot tell that they stopped.
func (o *Orchestrator) silenceChecker(ctx context.Context, guildID string, conv *VoiceConversation) {
	ticker := time.NewTicker(max(50*time.Millisecond, o.silenceThreshold()/2))
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			o.endTurns(guildID, conv)
		}
	}
}

func (o *Orchestrator) silenceThreshold() time.Duration {
	return time.Duration(cmp.Or(o.config.Audio.VADSilenceMs, 700)) * time.Millisecond
}

// endTurns ends the turn of everyone silent for VADSilenceMs, once the pause after the bot's
// reply is over. The one who stopped first is transcribed; the others wait for the next call.
// Turns with less than VADSpeechMinMs of speech are noise and dropped.
func (o *Orchestrator) endTurns(guildID string, conv *VoiceConversation) {
	speechMinMs := cmp.Or(o.config.Audio.VADSpeechMinMs, 300)
	conv.mu.Lock()
	if conv.State != StateListening {
		conv.mu.Unlock()
		return
	}
	if conv.StateManager.IsInIdle() {
		if !conv.StateManager.CanProcess() {
			conv.mu.Unlock()
			return
		}
		conv.StateManager.ExitIdle()
	}
	var next uint32
	var nextSilence time.Duration
	for ssrc, turn := range conv.speakers {
		silence := turn.audio.TimeSinceLastAudio()
		if silence < o.silenceThreshold() {
			continue
		}
		if !turn.audio.HasSpeech() || turn.audio.SpeechDuration() < speechMinMs {
			delete(conv.speakers, ssrc)
			continue
		}
		if silence > nextSilence {
			next, nextSilence = ssrc, silence
		}
	}
	conv.mu.Unlock()
	if nextSilence > 0 {
		logger.Debug("Silence detected (time-based), processing audio",
			zap.String("guild_id", guildID),
			zap.Uint32("ssrc", next),
			zap.Duration("silence_duration", nextSilence))
		go o.processBufferedAudio(guildID, conv, next)
	}
}

func (o *Orchestrator) beginProcessing(conv *VoiceConversation) bool {
	conv.mu.Lock()
	defer conv.mu.Unlock()
	if conv.processing {
		return false
	}
	conv.processing = true
	return true
}

func (o *Orchestrator) endProcessing(conv *VoiceConversation) {
	conv.mu.Lock()
	conv.processing = false
	conv.mu.Unlock()
}

// sendTTSFallback posts text when speech failed, with FallbackToText; it reports whether the
// text was posted.
func (o *Orchestrator) sendTTSFallback(guildID, text string) bool {
	if !o.config.TTS.FallbackToText {
		return false
	}
	if err := o.manager.SendTextFallback(context.Background(), guildID, text); err != nil {
		logger.Warn("Failed to send TTS text fallback",
			zap.String("guild_id", guildID),
			zap.Error(err))
		return false
	}
	return true
}

// ttsRequest asks for ttsText in the guild's voice, at the temperature of the current config,
// which the web admin changes live.
func (o *Orchestrator) ttsRequest(ctx context.Context, guildID, ttsText string) *TTSRequest {
	temperature := o.configRuntime.Current().Voice.TTS.Temperature
	return &TTSRequest{
		Text:        ttsText,
		VoiceID:     o.GuildVoice(ctx, guildID),
		Temperature: &temperature,
	}
}

// GuildVoice is the voice a guild is spoken to in: the one chosen for it (/voice voix), else
// voice.tts.default_voice; empty lets the engine choose its own.
func (o *Orchestrator) GuildVoice(ctx context.Context, guildID string) string {
	if o.repo != nil {
		if voice, ok := o.repo.GetVoiceTTSVoice(ctx, guildID); ok {
			return voice
		}
	}
	return o.config.TTS.DefaultVoice
}

// DefaultVoice is voice.tts.default_voice: the voice of a guild that chose none.
func (o *Orchestrator) DefaultVoice() string {
	return o.config.TTS.DefaultVoice
}

// EngineVoices names the voices the engine speaks in, for a guild to choose from, and the
// voice of a guild that chose none: voice.tts.default_voice, else the engine's own default.
func (o *Orchestrator) EngineVoices(ctx context.Context) (voices []string, defaultVoice string, err error) {
	lister, ok := o.ttsClient.(VoiceLister)
	if !ok {
		return nil, "", errors.New("this TTS client cannot list its voices")
	}
	voices, engineDefault, err := lister.Voices(ctx)
	if err != nil {
		return nil, "", err
	}
	if o.config.TTS.DefaultVoice != "" {
		return voices, o.config.TTS.DefaultVoice, nil
	}
	return voices, engineDefault, nil
}

// VoiceChanged gets a guild's newly chosen voice ready when the bot is in a call there, so
// that the next reply does not wait for it. It returns once the voice is ready.
func (o *Orchestrator) VoiceChanged(guildID string) {
	preparer, ok := o.ttsClient.(VoicePreparer)
	if !ok {
		return
	}
	o.voiceResourcesMu.Lock()
	defer o.voiceResourcesMu.Unlock()
	// Checked under the lock: a leave that came first has released the voices already, and a
	// prepare now would keep this voice loaded while another guild's call goes on.
	if o.manager.IsConnected(guildID) {
		o.prepareVoiceLocked(preparer, guildID)
	}
}

func (o *Orchestrator) limitTTSText(text string) string {
	limit := o.config.TTS.MaxTextLength
	if limit <= 0 || len(text) <= limit {
		return text
	}

	trimmed := strings.TrimSpace(text[:limit])
	lastSpace := strings.LastIndex(trimmed, " ")
	if lastSpace >= limit/2 {
		trimmed = strings.TrimSpace(trimmed[:lastSpace])
	}

	logger.Debug("Truncated text for TTS request",
		zap.Int("original_len", len(text)),
		zap.Int("truncated_len", len(trimmed)),
		zap.Int("max_len", limit))

	return trimmed
}

// Close shuts down the orchestrator.
func (o *Orchestrator) Close() error {
	// Close all sessions
	o.sessionsMu.Lock()
	for guildID, conv := range o.sessions {
		if conv.CancelFunc != nil {
			conv.CancelFunc()
		}
		delete(o.sessions, guildID)
	}
	o.sessionsMu.Unlock()

	// Close manager
	if err := o.manager.Close(); err != nil {
		return err
	}

	// Close clients
	if o.sttClient != nil {
		_ = o.sttClient.Close()
	}
	if o.ttsClient != nil {
		_ = o.ttsClient.Close()
	}

	return nil
}
