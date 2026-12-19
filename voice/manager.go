package voice

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/disgo/voice"
	"github.com/disgoorg/snowflake/v2"
	"go.uber.org/zap"

	"polynux/disgoroq/config"
	"polynux/disgoroq/logger"
	"polynux/disgoroq/utils"
)

// Manager handles voice connections across multiple guilds.
type Manager struct {
	client    *bot.Client
	sessions  map[string]*VoiceSession // guildID -> session
	joining   map[string]*pendingJoin  // guildID -> join under way
	mu        sync.RWMutex
	onJoin    func(guildID, channelID string)
	onLeave   func(guildID string)
	onSpeak   func(guildID string, ssrc uint32, userID string, audio []byte)
	onSilence func(guildID, userID string)

	// Track voice connections by guildID using snowflake.ID
	// connections map[snowflake.ID]voice.Conn - managed by client.VoiceManager

	// Opus decoders per guild
	opusDecoders map[string]*OpusDecodeSession
	opusMu       sync.Mutex

	// Opus encoder for TTS
	opusEncoder *OpusEncoder
	encoderMu   sync.Mutex

	streamBufferSizeMs int
	audioFrameDuration time.Duration
	audioFrameSize     int
}

// NewManager creates a new voice manager.

func NewManager(client *bot.Client, cfg config.VoiceConfig) *Manager {
	frameDuration := cfg.Audio.FrameDuration()
	if frameDuration <= 0 {
		frameDuration = 20 * time.Millisecond
	}
	frameSize := cfg.Audio.FrameSize
	if frameSize <= 0 {
		frameSize = 960
	}
	streamBufferSizeMs := cfg.Audio.StreamBufferSize
	if streamBufferSizeMs < 0 {
		streamBufferSizeMs = 0
	}

	return &Manager{
		client:             client,
		sessions:           make(map[string]*VoiceSession),
		joining:            make(map[string]*pendingJoin),
		opusDecoders:       make(map[string]*OpusDecodeSession),
		streamBufferSizeMs: streamBufferSizeMs,
		audioFrameDuration: frameDuration,
		audioFrameSize:     frameSize,
	}
}

// pendingJoin is a join under way: LeaveVoice cancels it with ErrJoinCancelled.
type pendingJoin struct {
	channelID string
	cancel    context.CancelCauseFunc
}

// JoinVoice connects the bot to a voice channel in a guild: BeginJoin, then the join.
func (m *Manager) JoinVoice(ctx context.Context, guildID, channelID, textChannelID string) error {
	join, err := m.BeginJoin(ctx, guildID, channelID, textChannelID)
	if err != nil {
		return err
	}
	return join()
}

// BeginJoin registers a join of channelID, so that a LeaveVoice from now on cancels it
// (ErrJoinCancelled), and returns the function that performs it, which the caller must run.
// A join already under way for the guild gives ErrAlreadyConnected.
//
// Registering is quick and the join is not, so that a gateway event handler can register the
// join and then run it on a goroutine of its own: the join waits for Discord's voice events,
// which that handler's goroutine delivers. m.mu is held only around the bookkeeping, since
// the handlers of those events read this manager.
func (m *Manager) BeginJoin(ctx context.Context, guildID, channelID, textChannelID string) (func() error, error) {
	guildSnowflake, err := snowflake.Parse(guildID)
	if err != nil {
		return nil, fmt.Errorf("invalid guild ID: %w", err)
	}
	channelSnowflake, err := snowflake.Parse(channelID)
	if err != nil {
		return nil, fmt.Errorf("invalid channel ID: %w", err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.joining[guildID] != nil {
		return nil, ErrAlreadyConnected
	}
	if session, exists := m.sessions[guildID]; exists {
		if session.ChannelID == channelID {
			return nil, ErrAlreadyConnected
		}
		logger.Info("Leaving current voice channel before joining new one",
			zap.String("guild_id", guildID),
			zap.String("old_channel", session.ChannelID),
			zap.String("new_channel", channelID))
		_ = m.leaveVoiceLocked(ctx, guildID)
	}
	joinCtx, cancelJoin := context.WithCancelCause(ctx)
	pending := &pendingJoin{channelID: channelID, cancel: cancelJoin}
	m.joining[guildID] = pending

	return func() error {
		defer cancelJoin(nil)
		defer func() {
			m.mu.Lock()
			if m.joining[guildID] == pending {
				delete(m.joining, guildID)
			}
			m.mu.Unlock()
		}()
		err := m.join(joinCtx, guildSnowflake, channelSnowflake, guildID, channelID, textChannelID)
		if err != nil && !errors.Is(err, ErrJoinCancelled) {
			logger.Error("Failed to join voice channel",
				zap.String("guild_id", guildID),
				zap.String("channel_id", channelID),
				zap.Error(err))
		}
		return err
	}, nil
}

// join opens the voice connection and creates the session. When joinCtx ends first, the
// connection is closed, so that Discord does not show the bot in the channel, and the cause is
// returned: ErrJoinCancelled after a leave.
func (m *Manager) join(joinCtx context.Context, guildSnowflake, channelSnowflake snowflake.ID, guildID, channelID, textChannelID string) error {
	closeConn := func(conn voice.Conn) {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		conn.Close(closeCtx)
		closeCancel()
	}

	// Check if there's an existing connection in the voice manager and close it
	// This can happen if leaveVoice didn't fully clean up
	if existingConn := m.client.VoiceManager.GetConn(guildSnowflake); existingConn != nil {
		logger.Info("Found existing voice connection, closing it",
			zap.String("guild_id", guildID))
		closeConn(existingConn)
	}

	// Create voice connection using disgo's voice manager
	conn := m.client.VoiceManager.CreateConn(guildSnowflake)

	// Open voice connection (selfMute=false, selfDeaf=false)
	if err := conn.Open(joinCtx, channelSnowflake, false, false); err != nil {
		closeConn(conn)
		if joinCtx.Err() != nil {
			return context.Cause(joinCtx)
		}
		return err
	}

	// Wait for gateway to be ready (DAVE key exchange must complete before receiving audio)
	readyCtx, readyCancel := context.WithTimeout(joinCtx, 30*time.Second)
	defer readyCancel()
	for {
		status := conn.Gateway().Status()
		if status == voice.StatusReady {
			break
		}
		select {
		case <-readyCtx.Done():
			closeConn(conn)
			if joinCtx.Err() != nil {
				return context.Cause(joinCtx)
			}
			return fmt.Errorf("timeout waiting for voice gateway ready (status %d)", int(status))
		case <-time.After(100 * time.Millisecond):
			// Continue polling
		}
	}

	logger.Info("Voice gateway ready",
		zap.String("guild_id", guildID),
		zap.String("channel_id", channelID))

	// Wait additional time for DAVE key exchange to complete
	// Even after StatusReady, DAVE needs time to set up MLS keys
	select {
	case <-joinCtx.Done():
		closeConn(conn)
		return context.Cause(joinCtx)
	case <-time.After(500 * time.Millisecond):
	}

	session := &VoiceSession{
		GuildID:       guildID,
		ChannelID:     channelID,
		TextChannelID: textChannelID,
		State:         StateIdle,
		AudioBuffer:   NewAudioBuffer(8192, 48000, 2), // 48kHz, stereo
	}
	m.mu.Lock()
	if joinCtx.Err() != nil {
		// Left while the join was ending.
		m.mu.Unlock()
		closeConn(conn)
		return context.Cause(joinCtx)
	}
	m.sessions[guildID] = session
	m.mu.Unlock()

	logger.Info("Joined voice channel",
		zap.String("guild_id", guildID),
		zap.String("channel_id", channelID))

	// Start listening for audio
	go m.listenForAudio(conn, guildID, session)

	// Notify callback
	if m.onJoin != nil {
		go m.onJoin(guildID, channelID)
	}

	return nil
}

// LeaveVoice disconnects the bot from a voice channel.
func (m *Manager) LeaveVoice(ctx context.Context, guildID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, inVoice := m.sessions[guildID]; !inVoice {
		if join := m.joining[guildID]; join != nil {
			logger.Info("Cancelling voice join", zap.String("guild_id", guildID))
			join.cancel(ErrJoinCancelled)
			return nil
		}
	}
	return m.leaveVoiceLocked(ctx, guildID)
}

// leaveVoiceLocked is the internal version that assumes the lock is held.
func (m *Manager) leaveVoiceLocked(ctx context.Context, guildID string) error {
	session, exists := m.sessions[guildID]
	if !exists {
		return ErrNotConnected
	}

	// Get voice connection from disgo manager
	guildSnowflake, err := snowflake.Parse(guildID)
	if err != nil {
		return fmt.Errorf("invalid guild ID: %w", err)
	}

	conn := m.client.VoiceManager.GetConn(guildSnowflake)
	if conn != nil {
		// Use a timeout context for closing to avoid blocking forever
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer closeCancel()

		logger.Info("Closing voice connection", zap.String("guild_id", guildID))
		conn.Close(closeCtx)
	}

	// Clear session
	delete(m.sessions, guildID)

	logger.Info("Left voice channel",
		zap.String("guild_id", guildID),
		zap.String("channel_id", session.ChannelID))

	// Notify callback
	if m.onLeave != nil {
		go m.onLeave(guildID)
	}

	return nil
}

// GetSession returns the voice session for a guild.
func (m *Manager) GetSession(guildID string) (*VoiceSession, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	session, exists := m.sessions[guildID]
	return session, exists
}

// ChannelID returns the voice channel the bot is in for a guild.
func (m *Manager) ChannelID(guildID string) (string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	session, exists := m.sessions[guildID]
	if !exists {
		return "", false
	}
	return session.ChannelID, true
}

// TargetChannel returns the voice channel the bot is in or joining for a guild.
func (m *Manager) TargetChannel(guildID string) (string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if session, exists := m.sessions[guildID]; exists {
		return session.ChannelID, true
	}
	if join := m.joining[guildID]; join != nil {
		return join.channelID, true
	}
	return "", false
}

// FollowMove records that the bot is now in channelID, after someone moved it: disgo
// reconnects the voice connection itself.
func (m *Manager) FollowMove(guildID, channelID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	session, exists := m.sessions[guildID]
	if !exists || session.ChannelID == channelID {
		return
	}
	logger.Info("Bot moved to another voice channel",
		zap.String("guild_id", guildID),
		zap.String("old_channel", session.ChannelID),
		zap.String("new_channel", channelID))
	session.ChannelID = channelID
}

// stillListening reports whether the listener started for session on conn should go on:
// the session is still the guild's, and conn still disgo's connection for it.
func (m *Manager) stillListening(guildID string, session *VoiceSession, conn voice.Conn) bool {
	m.mu.RLock()
	current := m.sessions[guildID]
	m.mu.RUnlock()
	if current != session {
		return false
	}
	guildSnowflake, err := snowflake.Parse(guildID)
	if err != nil {
		return false
	}
	return m.client.VoiceManager.GetConn(guildSnowflake) == conn
}

// GetState returns the current state for a guild.
func (m *Manager) GetState(guildID string) AgentState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if session, exists := m.sessions[guildID]; exists {
		return session.State
	}
	return StateIdle
}

// SetState updates the state for a guild's voice session.
func (m *Manager) SetState(guildID string, state AgentState) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if session, exists := m.sessions[guildID]; exists {
		oldState := session.State
		session.State = state
		logger.Debug("Voice state transition",
			zap.String("guild_id", guildID),
			zap.String("from", oldState.String()),
			zap.String("to", state.String()))
	}
}

// HasSessions reports whether the bot is in a voice channel in any guild.
func (m *Manager) HasSessions() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.sessions) > 0
}

// IsConnected returns true if connected to a voice channel in the guild.
func (m *Manager) IsConnected(guildID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, exists := m.sessions[guildID]
	return exists
}

// GetVoiceConnection returns the disgo voice connection for a guild.
func (m *Manager) GetVoiceConnection(guildID string) (voice.Conn, error) {
	guildSnowflake, err := snowflake.Parse(guildID)
	if err != nil {
		return nil, fmt.Errorf("invalid guild ID: %w", err)
	}

	conn := m.client.VoiceManager.GetConn(guildSnowflake)
	if conn == nil {
		return nil, ErrNotConnected
	}
	return conn, nil
}

// listenForAudio handles incoming audio from a voice connection.
// udpReadWait bounds each voice socket read, so the listener notices a socket disgo replaced.
const udpReadWait = 500 * time.Millisecond

func (m *Manager) listenForAudio(conn voice.Conn, guildID string, session *VoiceSession) {
	logger.Info("Starting audio listener for guild", zap.String("guild_id", guildID))

	// Create Opus decoder for this session
	opusDecoder := NewOpusDecodeSession()
	m.opusMu.Lock()
	m.opusDecoders[guildID] = opusDecoder
	m.opusMu.Unlock()

	// Cleanup on exit
	defer func() {
		opusDecoder.Close()
		m.opusMu.Lock()
		delete(m.opusDecoders, guildID)
		m.opusMu.Unlock()
		logger.Info("Audio listener stopped", zap.String("guild_id", guildID))
	}()

	packetCount := 0

	// Listen for UDP packets
	for {
		// A short deadline lets each read pick up the socket disgo dialled last: it dials a new
		// one on every voice READY, and closes the old one only on some reconnect paths.
		_ = conn.UDP().SetReadDeadline(time.Now().Add(udpReadWait))
		packet, err := conn.UDP().ReadPacket()
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				if !m.stillListening(guildID, session, conn) {
					return
				}
				continue
			}
			if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
				// disgo closes the socket when the bot leaves, and also when it reconnects
				// (the bot was moved, the voice server changed), then dials a new one.
				if !m.stillListening(guildID, session, conn) {
					logger.Info("UDP connection closed (leave)", zap.String("guild_id", guildID))
					return
				}
				time.Sleep(200 * time.Millisecond)
				continue
			}
			if strings.Contains(err.Error(), "missing key ratchet") ||
				strings.Contains(err.Error(), "failed to DAVE decrypt") {
				logger.Debug("DAVE decryption error (key exchange may be in progress)",
					zap.String("guild_id", guildID),
					zap.Error(err))
				continue
			}
			logger.Error("Error reading UDP packet",
				zap.String("guild_id", guildID),
				zap.Error(err))
			continue
		}

		if packet == nil || len(packet.Opus) == 0 {
			continue
		}

		// Decode Opus to PCM
		pcmData, err := opusDecoder.DecodePacket(packet.Opus, packet.SSRC)
		if err != nil {
			logger.Error("Failed to decode Opus packet",
				zap.String("guild_id", guildID),
				zap.Uint32("ssrc", packet.SSRC),
				zap.Error(err))
			continue
		}

		if len(pcmData) == 0 {
			continue
		}

		packetCount++

		// Log every 50 packets to avoid spam
		if packetCount%50 == 0 {
			// Calculate audio level
			var maxSample int16
			for i := 0; i < len(pcmData)-1; i += 2 {
				sample := int16(binary.LittleEndian.Uint16(pcmData[i:]))
				if sample > maxSample {
					maxSample = sample
				}
			}
			logger.Info("Received audio packet",
				zap.String("guild_id", guildID),
				zap.Int("packet_count", packetCount),
				zap.Int("pcm_len", len(pcmData)),
				zap.Uint32("ssrc", packet.SSRC),
				zap.Int16("max_amplitude", maxSample))
		}

		userID := conn.UserIDBySSRC(packet.SSRC)
		userIDStr := ""
		if userID != 0 {
			userIDStr = userID.String()
		}

		// Handle the audio packet (now as PCM)
		if m.onSpeak != nil {
			m.onSpeak(guildID, packet.SSRC, userIDStr, pcmData)
		}
	}
}

// PlayAudio sends audio data to the voice channel.
// It automatically handles WAV format by parsing the header and converting to Discord's expected format.
// Audio is encoded to Opus before sending to Discord.
func (m *Manager) PlayAudio(ctx context.Context, guildID string, audio []byte, sampleRate int) error {
	logger.Info("PlayAudio: ENTERING",
		zap.String("guild_id", guildID),
		zap.Int("audio_bytes", len(audio)),
		zap.Int("sample_rate", sampleRate))

	// Check context before starting
	select {
	case <-ctx.Done():
		logger.Warn("PlayAudio: context already cancelled", zap.String("guild_id", guildID), zap.Error(ctx.Err()))
		return ctx.Err()
	default:
	}

	channelID, exists := m.ChannelID(guildID)
	if !exists {
		logger.Error("PlayAudio: no session found", zap.String("guild_id", guildID))
		return ErrNotConnected
	}
	logger.Info("PlayAudio: session found", zap.String("guild_id", guildID), zap.String("channel_id", channelID))

	logger.Info("PlayAudio: getting voice connection", zap.String("guild_id", guildID))
	conn, err := m.GetVoiceConnection(guildID)
	if err != nil {
		logger.Error("PlayAudio: failed to get connection", zap.Error(err))
		return err
	}

	// Update state
	m.SetState(guildID, StateSpeaking)

	// Signal speaking using disgo API
	logger.Info("PlayAudio: setting speaking flag", zap.String("guild_id", guildID))
	if err := conn.SetSpeaking(ctx, voice.SpeakingFlagMicrophone); err != nil {
		logger.Error("Failed to signal speaking", zap.Error(err))
		return err
	}
	defer conn.SetSpeaking(context.Background(), 0) // Stop speaking

	// Process audio: handle WAV format and convert to Discord format
	logger.Info("PlayAudio: processing audio for Discord", zap.String("guild_id", guildID))
	processedAudio, err := m.processAudioForDiscord(audio, sampleRate)
	if err != nil {
		logger.Error("Failed to process audio", zap.Error(err))
		return err
	}

	logger.Info("Processing audio for Discord",
		zap.String("guild_id", guildID),
		zap.Int("pcm_bytes", len(processedAudio)))

	// Get or create Opus encoder
	logger.Info("PlayAudio: getting Opus encoder", zap.String("guild_id", guildID))
	m.encoderMu.Lock()
	if m.opusEncoder == nil {
		m.opusEncoder, err = NewOpusEncoder(m.audioFrameSize)
		if err != nil {
			m.encoderMu.Unlock()
			return fmt.Errorf("failed to create Opus encoder: %w", err)
		}
	}
	encoder := m.opusEncoder
	m.encoderMu.Unlock()

	// Encode PCM to Opus frames
	logger.Info("PlayAudio: encoding to Opus", zap.String("guild_id", guildID))
	opusFrames, err := encoder.Encode(processedAudio)
	if err != nil {
		return fmt.Errorf("failed to encode Opus: %w", err)
	}

	logger.Info("Encoded Opus frames",
		zap.String("guild_id", guildID),
		zap.Int("frame_count", len(opusFrames)))

	queued := make(chan []byte, len(opusFrames))
	for _, frame := range opusFrames {
		queued <- frame
	}
	close(queued)
	sent, err := sendPaced(ctx, guildID, conn.UDP(), queued, 0, m.audioFrameDuration)
	if err != nil {
		m.SetState(guildID, StateListening)
		return ErrContextCanceled
	}

	logger.Info("Finished sending audio",
		zap.String("guild_id", guildID),
		zap.Int("frames_sent", sent))

	// Return to listening state
	m.SetState(guildID, StateListening)
	return nil
}

// processAudioForDiscord converts audio to Discord's expected format (48kHz stereo PCM).
func (m *Manager) processAudioForDiscord(audio []byte, sampleRate int) ([]byte, error) {
	inputAudio := audio
	inputChannels := 1 // Assume mono by default

	// Check if audio is WAV format
	if IsWAV(audio) {
		pcmData, info, err := ParseWAV(audio)
		if err != nil {
			return nil, fmt.Errorf("failed to parse WAV: %w", err)
		}

		logger.Info("Parsed WAV audio",
			zap.Int("original_bytes", len(audio)),
			zap.Int("sample_rate", info.SampleRate),
			zap.Int("channels", info.Channels),
			zap.Int("bits", info.BitsPerSample),
			zap.Int("pcm_size", len(pcmData)))

		inputAudio = pcmData
		inputChannels = info.Channels
		sampleRate = info.SampleRate
	}

	// Convert to Discord format (48kHz stereo)
	converted, err := ConvertToDiscordFormat(inputAudio, sampleRate, inputChannels)
	if err != nil {
		return nil, fmt.Errorf("failed to convert audio format: %w", err)
	}

	logger.Info("Converted audio for Discord",
		zap.Int("input_bytes", len(inputAudio)),
		zap.Int("input_sample_rate", sampleRate),
		zap.Int("input_channels", inputChannels),
		zap.Int("output_bytes", len(converted)),
		zap.Int("output_sample_rate", 48000),
		zap.Int("output_channels", 2))

	return converted, nil
}

// PlayAudioStream streams audio chunks from a channel and plays them in real-time.
// This is more efficient than PlayAudio for longer responses as it starts
// playback immediately instead of waiting for complete generation.
// The audio stream should be raw PCM data at the specified sample rate.
func (m *Manager) PlayAudioStream(ctx context.Context, guildID string, audioStream <-chan StreamChunk) error {
	logger.Info("PlayAudioStream: starting",
		zap.String("guild_id", guildID))

	// Check context before starting
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}

	m.mu.RLock()
	_, exists := m.sessions[guildID]
	m.mu.RUnlock()

	if !exists {
		return ErrNotConnected
	}

	conn, err := m.GetVoiceConnection(guildID)
	if err != nil {
		return err
	}

	// Update state
	m.SetState(guildID, StateSpeaking)

	// Signal speaking
	if err := conn.SetSpeaking(ctx, voice.SpeakingFlagMicrophone); err != nil {
		return err
	}
	defer conn.SetSpeaking(context.Background(), 0)

	// Get or create Opus encoder
	m.encoderMu.Lock()
	if m.opusEncoder == nil {
		m.opusEncoder, err = NewOpusEncoder(m.audioFrameSize)
		if err != nil {
			m.encoderMu.Unlock()
			return fmt.Errorf("failed to create Opus encoder: %w", err)
		}
	}
	encoder := m.opusEncoder
	m.encoderMu.Unlock()

	// Pre-buffer for smoother playback.
	preBufferFrames := 0
	if m.streamBufferSizeMs > 0 {
		preBufferFrames = int((time.Duration(m.streamBufferSizeMs) * time.Millisecond) / m.audioFrameDuration)
		if preBufferFrames < 1 {
			preBufferFrames = 1
		}
	}

	frames, streamErr := opusStream(ctx, guildID, audioStream, m.audioFrameSize, encoder)
	totalFrames, err := sendPaced(ctx, guildID, conn.UDP(), frames, preBufferFrames, m.audioFrameDuration)
	// A stream that failed mid-reply has played what came; its error lets the caller fall back to
	// text.
	if failed := streamErr(); err == nil && failed != nil {
		err = fmt.Errorf("audio stream failed: %w", failed)
	}

	logger.Info("PlayAudioStream: finished",
		zap.String("guild_id", guildID),
		zap.Int("total_frames", totalFrames))

	// Return to listening state
	m.SetState(guildID, StateListening)
	return err
}

// SendTextFallback sends a text message to the voice session's text channel.
func (m *Manager) SendTextFallback(ctx context.Context, guildID, message string) error {
	message = utils.NormalizeBotText(message)

	m.mu.RLock()
	session, exists := m.sessions[guildID]
	m.mu.RUnlock()

	if !exists || session.TextChannelID == "" {
		return ErrNotConnected
	}

	channelID, err := snowflake.Parse(session.TextChannelID)
	if err != nil {
		return fmt.Errorf("invalid channel ID: %w", err)
	}

	_, err = m.client.Rest.CreateMessage(channelID, discord.MessageCreate{
		Content: message,
	}, rest.WithCtx(ctx))
	if err != nil {
		logger.Error("Failed to send text fallback",
			zap.String("guild_id", guildID),
			zap.String("channel_id", session.TextChannelID),
			zap.Error(err))
		return err
	}

	logger.Debug("Sent text fallback",
		zap.String("guild_id", guildID),
		zap.String("channel_id", session.TextChannelID))
	return nil
}

// OnLeave sets the callback for when the bot leaves a voice channel.
func (m *Manager) OnLeave(callback func(guildID string)) {
	m.onLeave = callback
}

// OnSpeak sets the callback for each decoded frame: ssrc is the sender's audio stream, userID
// its user once Discord has mapped the stream, else empty.
func (m *Manager) OnSpeak(callback func(guildID string, ssrc uint32, userID string, audio []byte)) {
	m.onSpeak = callback
}

// OnSilence sets the callback for when silence is detected.
func (m *Manager) OnSilence(callback func(guildID, userID string)) {
	m.onSilence = callback
}

// Close disconnects from all voice channels.
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	var lastErr error
	for guildID := range m.sessions {
		if err := m.leaveVoiceLocked(context.Background(), guildID); err != nil {
			lastErr = err
		}
	}

	return lastErr
}

// GetAllSessions returns all active voice sessions.
func (m *Manager) GetAllSessions() map[string]*VoiceSession {
	m.mu.RLock()
	defer m.mu.RUnlock()

	// Return a copy to avoid race conditions
	result := make(map[string]*VoiceSession, len(m.sessions))
	for k, v := range m.sessions {
		result[k] = v
	}
	return result
}
