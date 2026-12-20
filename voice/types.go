// Package voice provides voice chat capabilities for the Discord bot.
// It handles voice connections, speech-to-text, and text-to-speech integration.
package voice

import (
	"context"
	"errors"
	"time"
)

// AgentState represents the current state of the voice agent.
type AgentState int

const (
	// StateIdle means the bot is not in a voice channel or is idle.
	StateIdle AgentState = iota
	// StateListening means the bot is actively listening to user input.
	StateListening
	// StateThinking means the bot is processing the user's input with AI.
	StateThinking
	// StateSpeaking means the bot is playing TTS audio back to the channel.
	StateSpeaking
	// StateIdleProcessing means the bot is idle but buffering audio for context
	// during the idle timeout period after speaking.
	StateIdleProcessing
)

// String returns a human-readable representation of the state.
func (s AgentState) String() string {
	switch s {
	case StateIdle:
		return "idle"
	case StateListening:
		return "listening"
	case StateThinking:
		return "thinking"
	case StateSpeaking:
		return "speaking"
	case StateIdleProcessing:
		return "idle_processing"
	default:
		return "unknown"
	}
}

// Common errors for the voice package.
var (
	ErrNotConnected      = errors.New("not connected to voice channel")
	ErrAlreadyConnected  = errors.New("already connected to a voice channel")
	ErrJoinCancelled     = errors.New("voice join cancelled by a leave")
	ErrVoiceDisabled     = errors.New("voice chat is disabled for this server")
	ErrStateTransition   = errors.New("invalid state transition")
	ErrSTTUnavailable    = errors.New("speech-to-text service unavailable")
	ErrTTSUnavailable    = errors.New("text-to-speech service unavailable")
	ErrTranscriptionFail = errors.New("transcription failed")
	ErrTTSError          = errors.New("TTS generation failed")
	ErrAudioBufferEmpty  = errors.New("audio buffer is empty")
	ErrContextCanceled   = errors.New("context canceled")
)

// STTClient defines the interface for speech-to-text clients.
type STTClient interface {
	// Transcribe returns the text of one utterance: PCM, signed 16-bit little-endian mono at
	// 16 kHz. ErrSTTUnavailable when the service cannot be reached.
	Transcribe(ctx context.Context, audio []byte) (string, error)

	// Close releases the client's connections.
	Close() error
}

// StreamChunk is a chunk of streaming TTS audio: raw mono s16le PCM, or the error that ended
// the stream.
type StreamChunk struct {
	// Data is the raw PCM audio bytes, a whole number of samples.
	Data []byte
	// SampleRate is the sample rate of the audio.
	SampleRate int
	// Err contains any error that occurred during streaming.
	Err error
}

// TTSClient defines the interface for text-to-speech clients.
type TTSClient interface {
	// StreamStreaming generates audio and yields PCM chunks as they are generated, so that
	// playback starts before the whole reply is synthesized.
	StreamStreaming(ctx context.Context, req *TTSRequest) (<-chan StreamChunk, error)

	// Generate returns the whole reply as raw mono PCM at the configured sample rate.
	Generate(ctx context.Context, req *TTSRequest) ([]byte, error)

	// Close releases the client's connections.
	Close() error
}

// VoicePreparer is a TTSClient whose voices hold resources while in use (the voice engine's
// OmniVoice server, on the GPU). PrepareVoice readies a voice before its first reply, so that
// it comes without a model load; ReleaseVoices frees what the voices hold.
type VoicePreparer interface {
	PrepareVoice(ctx context.Context, voice string) error
	ReleaseVoices(ctx context.Context) error
}

// VoiceLister is a TTSClient that can name the voices it speaks in, and the one it speaks in
// when a request names none.
type VoiceLister interface {
	Voices(ctx context.Context) (voices []string, defaultVoice string, err error)
}

// TTSRequest represents a text-to-speech request.
type TTSRequest struct {
	// Text is the text to synthesize.
	Text string `json:"text"`

	// VoiceID names one of the engine's voices; empty means the configured default.
	VoiceID string `json:"voice_id,omitempty"`

	// Temperature is how lively the voice sounds (voice.tts.temperature); nil leaves the
	// engine's default.
	Temperature *float64 `json:"temperature,omitempty"`
}

// VoiceSession represents an active voice session in a guild.
type VoiceSession struct {
	// GuildID is the Discord guild ID.
	GuildID string

	// ChannelID is the Discord voice channel ID.
	ChannelID string

	// TextChannelID is the text channel for fallback messages.
	TextChannelID string

	// State is the current state of the voice agent.
	State AgentState

	// UserID tracks who is currently speaking (for single-user mode).
	CurrentSpeaker string

	// AudioBuffer accumulates audio for transcription.
	AudioBuffer *AudioBuffer
}

// AudioBuffer manages buffered audio data for transcription.
type AudioBuffer struct {
	// Data contains the raw audio bytes.
	Data []byte

	// SampleRate is the sample rate of the audio.
	SampleRate int

	// Channels is the number of audio channels.
	Channels int

	// DurationMs is the total duration in milliseconds.
	DurationMs int
}

// Append adds audio data to the buffer.
func (b *AudioBuffer) Append(data []byte, durationMs int) {
	b.Data = append(b.Data, data...)
	b.DurationMs += durationMs
}

// Clear resets the buffer.
func (b *AudioBuffer) Clear() {
	b.Data = b.Data[:0]
	b.DurationMs = 0
}

// Len returns the length of the buffered data.
func (b *AudioBuffer) Len() int {
	return len(b.Data)
}

// IsEmpty returns true if the buffer has no data.
func (b *AudioBuffer) IsEmpty() bool {
	return len(b.Data) == 0
}

// NewAudioBuffer creates a new audio buffer with pre-allocated capacity.
func NewAudioBuffer(initialCapacity int, sampleRate, channels int) *AudioBuffer {
	return &AudioBuffer{
		Data:       make([]byte, 0, initialCapacity),
		SampleRate: sampleRate,
		Channels:   channels,
	}
}

// VoiceMessage represents a message in voice conversation history.
// Used for maintaining context across multiple voice interactions.
type VoiceMessage struct {
	// UserID is the Discord user ID of the speaker.
	UserID string

	// Username is the display name of the speaker.
	Username string

	// Content is the transcribed text of the voice message.
	Content string

	// Timestamp is when the message was spoken.
	Timestamp time.Time

	// IsBot indicates if this message is from the bot (true) or a user (false).
	IsBot bool
}

// TranscriptionResult represents the result of a transcription.
type TranscriptionResult struct {
	// Text is the transcribed text.
	Text string

	// Confidence is the confidence score (0-1).
	Confidence float64

	// Language is the detected language.
	Language string

	// Duration is the duration of the transcribed audio in seconds.
	Duration float64

	// IsFinal indicates if this is the final result.
	IsFinal bool
}

// StateTransition represents a state change event.
type StateTransition struct {
	// From is the previous state.
	From AgentState

	// To is the new state.
	To AgentState

	// GuildID is the guild where the transition occurred.
	GuildID string

	// Reason is an optional reason for the transition.
	Reason string
}
