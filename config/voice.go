package config

import "time"

// VoiceConfig contains voice chat configuration.
type VoiceConfig struct {
	Enabled               bool        `yaml:"enabled"`
	TTS                   TTSConfig   `yaml:"tts"`
	STT                   STTConfig   `yaml:"stt"`
	Audio                 AudioConfig `yaml:"audio"`
	IdleTimeoutMs         int         `yaml:"idle_timeout_ms"`          // Idle timeout between AI speech and next voice processing (ms)
	VoiceContextMaxLength int         `yaml:"voice_context_max_length"` // Maximum messages in voice conversation history
	VoiceSystemPrompt     string      `yaml:"voice_system_prompt"`      // Separate system prompt for voice mode
	// ReplyGapMs is how long nobody may have spoken before the bot says a prepared reply (ms).
	ReplyGapMs int `yaml:"reply_gap_ms"`
	// ReplyCooldownMs is the least time from the end of one reply to the start of the next (ms).
	ReplyCooldownMs int `yaml:"reply_cooldown_ms"`
}

// Default reply timings: a pause in the talk, and a breather between two replies.
const (
	DefaultReplyGapMs      = 1200
	DefaultReplyCooldownMs = 8000
)

// TTSConfig configures the voice engine client (voice-engine/, see docs/voice-engine.md).
type TTSConfig struct {
	Endpoint       string `yaml:"endpoint"`         // Voice engine base URL
	TimeoutMs      int    `yaml:"timeout_ms"`       // Wait for the engine's response headers (ms)
	DefaultVoice   string `yaml:"default_voice"`    // Engine voice name; empty uses the engine's --default-voice
	SampleRate     int    `yaml:"sample_rate"`      // Must match the engine (24000 for Pocket TTS)
	StaticMode     bool   `yaml:"static_mode"`      // Use static generation (generate entire response before playing)
	MaxTextLength  int    `yaml:"max_text_length"`  // Maximum text length per TTS request
	FallbackToText bool   `yaml:"fallback_to_text"` // Send text message if TTS fails
	AlwaysSendText bool   `yaml:"always_send_text"` // Always send text response in chat (in addition to TTS)
	// Temperature is how lively the voice sounds, from 0 (flat) to 2; sent with each request,
	// so a change applies without a restart. 0.3 sounds robotic, 0.6 close to a real voice.
	Temperature float64 `yaml:"temperature"`
}

// STTConfig configures speech to text through the voice engine (voice-engine/).
type STTConfig struct {
	Endpoint  string `yaml:"endpoint"`   // Voice engine base URL (usually the TTS one)
	TimeoutMs int    `yaml:"timeout_ms"` // Bound on one transcription (ms)
}

// AudioConfig contains audio processing configuration.
type AudioConfig struct {
	FrameSize  int `yaml:"frame_size"`  // Samples per frame (20ms at 48kHz = 960)
	SampleRate int `yaml:"sample_rate"` // Discord uses 48kHz
	Channels   int `yaml:"channels"`    // Stereo = 2
	BufferMs   int `yaml:"buffer_ms"`   // Deprecated: use VAD settings instead
	// VAD (Voice Activity Detection) settings
	VADSilenceMs          int     `yaml:"vad_silence_ms"`          // Silence duration to trigger transcription (ms)
	VADSpeechMinMs        int     `yaml:"vad_speech_min_ms"`       // Minimum speech duration to process (ms)
	VADMaxDurationMs      int     `yaml:"vad_max_duration_ms"`     // Maximum recording duration (ms)
	VADAmplitudeThreshold float64 `yaml:"vad_amplitude_threshold"` // Amplitude threshold (0.0-1.0)
	// Streaming playback settings
	StreamBufferSize int `yaml:"stream_buffer_size"` // Pre-buffer size for streaming (ms)
}

// DefaultTTSTemperature comes close to the pitch range of a real voice (docs/voice-engine.md).
const DefaultTTSTemperature = 0.6

// MaxTTSTemperature is the highest the voice engine accepts.
const MaxTTSTemperature = 2.0

// GetVoiceConfigDefaults returns the default voice configuration.
func GetVoiceConfigDefaults() VoiceConfig {
	return VoiceConfig{
		Enabled: false,
		TTS: TTSConfig{
			Endpoint:       "http://127.0.0.1:8890",
			TimeoutMs:      30000,
			SampleRate:     24000,
			StaticMode:     false,
			MaxTextLength:  500,
			FallbackToText: true,
			Temperature:    DefaultTTSTemperature,
		},
		STT: STTConfig{
			Endpoint:  "http://127.0.0.1:8890",
			TimeoutMs: 30000,
		},
		Audio: AudioConfig{
			FrameSize:  960,   // 20ms at 48kHz
			SampleRate: 48000, // Discord uses 48kHz
			Channels:   2,     // Stereo
			BufferMs:   0,     // Deprecated: VAD handles this now
			// VAD settings - trigger transcription after silence
			VADSilenceMs:          700,   // 700ms silence = user stopped talking
			VADSpeechMinMs:        300,   // Minimum 300ms of speech to process
			VADMaxDurationMs:      10000, // 10 seconds max recording
			VADAmplitudeThreshold: 0.15,  // Voice activity threshold (15% of max amplitude)
			// Streaming settings
			StreamBufferSize: 200, // Pre-buffer 200ms before playing
		},
		IdleTimeoutMs:         3000, // 3 seconds between AI speech and next voice processing
		ReplyGapMs:            DefaultReplyGapMs,
		ReplyCooldownMs:       DefaultReplyCooldownMs,
		VoiceContextMaxLength: 10, // Keep last 10 messages in voice conversation history
		VoiceSystemPrompt:     "Tu es en conversation vocale. Réponds de manière concise et naturelle, comme dans une vraie conversation. Évite les réponses trop longues.",
	}
}

// TTSConfigWithDurations returns TTS config with timeout as duration.
func (c TTSConfig) Timeout() time.Duration {
	return time.Duration(c.TimeoutMs) * time.Millisecond
}

// AudioConfigDuration returns buffer duration.
func (c AudioConfig) BufferDuration() time.Duration {
	return time.Duration(c.BufferMs) * time.Millisecond
}

// FrameDuration returns the duration of a single audio frame.
func (c AudioConfig) FrameDuration() time.Duration {
	// Frame size / sample rate = duration in seconds
	// e.g., 960 / 48000 = 0.02 seconds = 20ms
	return time.Duration(c.FrameSize*1000/c.SampleRate) * time.Millisecond
}

// IdleTimeout returns the idle timeout as a duration.
func (c VoiceConfig) IdleTimeout() time.Duration {
	return time.Duration(c.IdleTimeoutMs) * time.Millisecond
}
