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
