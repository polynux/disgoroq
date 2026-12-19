package voice

import (
	"context"
	"encoding/binary"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingSTT hands each transcribed utterance to the test and hears nothing in it, so that no
// reply follows.
type recordingSTT struct{ heard chan []byte }

func (r *recordingSTT) Transcribe(ctx context.Context, audio []byte) (string, error) {
	r.heard <- audio
	return "", nil
}
func (r *recordingSTT) Close() error { return nil }

// discordFrame is 20 ms of Discord audio, 48 kHz stereo, every sample at value.
func discordFrame(value int16) []byte {
	frame := make([]byte, 960*2*2)
	for i := 0; i < len(frame); i += 2 {
		binary.LittleEndian.PutUint16(frame[i:], uint16(value))
	}
	return frame
}

// orchestratorListening is in voice in g1 and ends a turn after 30 ms without audio.
func orchestratorListening() (*Orchestrator, *recordingSTT) {
	o := orchestratorInVoice(&recordingTTS{}, &recordingRest{})
	o.config.Audio.VADSilenceMs = 30
	stt := &recordingSTT{heard: make(chan []byte, 4)}
	o.sttClient = stt
	return o, stt
}

// nextUtterance ends turns until one is transcribed.
func nextUtterance(t *testing.T, o *Orchestrator, stt *recordingSTT) []byte {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		o.endTurns("g1", o.sessions["g1"])
		select {
		case audio := <-stt.heard:
			return audio
		case <-time.After(20 * time.Millisecond):
		case <-deadline:
			t.Fatal("no utterance was transcribed")
		}
	}
}

// samplesOf is the 16 kHz mono utterance's samples, without the filter's edges.
func samplesOf(audio []byte) []int16 {
	samples := make([]int16, 0, len(audio)/2)
	for i := 0; i+1 < len(audio); i += 2 {
		samples = append(samples, int16(binary.LittleEndian.Uint16(audio[i:])))
	}
	return samples[50 : len(samples)-50]
}

// Two people talk at once: their frames arrive alternately, and each is transcribed alone.
func TestEachSpeakerIsTranscribedAlone(t *testing.T) {
	o, stt := orchestratorListening()
	for i := 0; i < 25; i++ {
		o.handleAudio("g1", 1, "alice", discordFrame(2000))
		o.handleAudio("g1", 2, "bob", discordFrame(-6000))
	}

	heard := map[int16]int{}
	for range 2 {
		audio := nextUtterance(t, o, stt)
		require.Len(t, audio, 25*320*2, "500 ms of one speaker at 16 kHz")
		samples := samplesOf(audio)
		for _, sample := range samples {
			require.Equal(t, samples[0], sample, "one speaker's audio only")
		}
		heard[samples[0]]++
	}
	assert.Equal(t, map[int16]int{2000: 1, -6000: 1}, heard)
}

// What someone says in the pause after a reply is kept, and transcribed once the pause is over.
func TestSpeechInThePauseAfterAReplyWaitsForItsEnd(t *testing.T) {
	o, stt := orchestratorListening()
	conv := o.sessions["g1"]
	conv.StateManager = NewVoiceStateManager(150 * time.Millisecond)
	conv.StateManager.MarkSpeechEnd()

	for i := 0; i < 25; i++ {
		o.handleAudio("g1", 1, "alice", discordFrame(2000))
	}
	time.Sleep(50 * time.Millisecond)
	o.endTurns("g1", conv)
	select {
	case <-stt.heard:
		t.Fatal("transcribed during the pause")
	case <-time.After(30 * time.Millisecond):
	}

	audio := nextUtterance(t, o, stt)
	assert.Len(t, audio, 25*320*2, "all the speech of the pause")
}

// Someone whose turn was transcribed and who goes on talking starts a new turn.
func TestASpeakerTalksAgainAfterTheirTurn(t *testing.T) {
	o, stt := orchestratorListening()
	for i := 0; i < 25; i++ {
		o.handleAudio("g1", 1, "alice", discordFrame(2000))
	}
	nextUtterance(t, o, stt)
	for i := 0; i < 20; i++ {
		o.handleAudio("g1", 1, "alice", discordFrame(3000))
	}
	audio := nextUtterance(t, o, stt)
	require.Len(t, audio, 20*320*2, "only the new speech")
	assert.Equal(t, int16(3000), samplesOf(audio)[0])
}

// Two people talking in the pause after a reply are each transcribed alone once it is over.
func TestTwoSpeakersInThePauseAreTranscribedApart(t *testing.T) {
	o, stt := orchestratorListening()
	conv := o.sessions["g1"]
	conv.StateManager = NewVoiceStateManager(100 * time.Millisecond)
	conv.StateManager.MarkSpeechEnd()
	for i := 0; i < 25; i++ {
		o.handleAudio("g1", 1, "alice", discordFrame(2000))
		o.handleAudio("g1", 2, "bob", discordFrame(-6000))
	}
	heard := map[int16]bool{}
	for range 2 {
		heard[samplesOf(nextUtterance(t, o, stt))[0]] = true
	}
	assert.Equal(t, map[int16]bool{2000: true, -6000: true}, heard)
}

// A stream that never rises above the VAD threshold, such as a held push-to-talk key, is
// dropped at VADMaxDurationMs instead of growing for as long as it lasts.
func TestAStreamWithNoSpeechIsDropped(t *testing.T) {
	o, _ := orchestratorListening()
	o.config.Audio.VADMaxDurationMs = 200
	for i := 0; i < 15; i++ {
		o.handleAudio("g1", 1, "alice", discordFrame(100))
	}
	conv := o.sessions["g1"]
	conv.mu.Lock()
	defer conv.mu.Unlock()
	if turn, ok := conv.speakers[1]; ok {
		assert.Less(t, turn.audio.Duration(), 200)
	}
}

// The bot's state changes while turns are checked: run with -race.
func TestStateChangesWhileTurnsAreChecked(t *testing.T) {
	o, _ := orchestratorListening()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			o.transitionState("g1", StateThinking)
			o.transitionState("g1", StateListening)
		}
	}()
	for i := 0; i < 200; i++ {
		o.endTurns("g1", o.sessions["g1"])
		o.handleAudio("g1", 1, "alice", discordFrame(100))
	}
	<-done
}
