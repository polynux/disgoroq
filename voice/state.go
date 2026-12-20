package voice

import (
	"sync"
	"time"

	"go.uber.org/zap"

	"polynux/disgoroq/logger"
)

// VoiceStateManager holds the pause after each reply of the bot: what people say meanwhile stays
// in their own buffers (see speakerTurn) and is transcribed once the pause is over.
type VoiceStateManager struct {
	// lastSpeechEnd tracks when the AI finished speaking
	lastSpeechEnd time.Time

	// idleTimeout is the duration to wait after speech ends before processing
	idleTimeout time.Duration

	// inIdle tracks whether we're currently in an idle timeout period
	inIdle bool

	// mu protects concurrent access to state
	mu sync.RWMutex
}

// NewVoiceStateManager creates a new voice state manager with the specified idle timeout.
func NewVoiceStateManager(idleTimeout time.Duration) *VoiceStateManager {
	return &VoiceStateManager{idleTimeout: idleTimeout}
}

// MarkSpeechEnd marks when the AI finishes speaking and starts the idle period.
// This should be called immediately after TTS audio playback completes.
func (m *VoiceStateManager) MarkSpeechEnd() {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.lastSpeechEnd = time.Now()
	wasInIdle := m.inIdle
	m.inIdle = true

	logger.Debug("Entered idle state",
		zap.Duration("timeout", m.idleTimeout),
		zap.Bool("previously_in_idle", wasInIdle))
}

// IsInIdle returns true if currently in the idle timeout period.
func (m *VoiceStateManager) IsInIdle() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.inIdle
}

// CanProcess returns true if the idle timeout has passed and new audio can be processed.
// This indicates that the bot is ready to listen for new user input.
func (m *VoiceStateManager) CanProcess() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if !m.inIdle {
		return true
	}

	// Check if idle timeout has elapsed
	elapsed := time.Since(m.lastSpeechEnd)
	return elapsed >= m.idleTimeout
}

// ExitIdle ends the pause.
func (m *VoiceStateManager) ExitIdle() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.inIdle = false
}

// TimeSinceLastSpeech returns the duration since the AI finished speaking.
// Returns 0 if not in idle state or if last speech end has not been set.
func (m *VoiceStateManager) TimeSinceLastSpeech() time.Duration {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if m.lastSpeechEnd.IsZero() {
		return 0
	}

	return time.Since(m.lastSpeechEnd)
}

// Reset clears all state.
// This should be called when leaving a voice channel or resetting conversation.
func (m *VoiceStateManager) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.lastSpeechEnd = time.Time{}
	m.inIdle = false

	logger.Debug("Voice state manager reset")
}
