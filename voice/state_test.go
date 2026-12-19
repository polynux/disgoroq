package voice

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestVoiceStateManagerIdleLifecycle(t *testing.T) {
	mgr := NewVoiceStateManager(40 * time.Millisecond)

	assert.True(t, mgr.CanProcess())
	assert.False(t, mgr.IsInIdle())

	mgr.MarkSpeechEnd()
	assert.True(t, mgr.IsInIdle())
	assert.False(t, mgr.CanProcess())

	time.Sleep(50 * time.Millisecond)
	assert.True(t, mgr.CanProcess())
	mgr.ExitIdle()
	assert.False(t, mgr.IsInIdle())
}

func TestVoiceStateManagerResetClearsState(t *testing.T) {
	mgr := NewVoiceStateManager(time.Second)
	mgr.MarkSpeechEnd()
	mgr.Reset()

	assert.False(t, mgr.IsInIdle())
	assert.True(t, mgr.CanProcess())
	assert.Zero(t, mgr.TimeSinceLastSpeech())
}
