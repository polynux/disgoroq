package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/voice"
)

// However the engine's stream splits a reply, Discord gets the frames of the whole reply: no
// silence padded in the middle, no seam at the chunk boundaries.
func TestStreamedFramesMatchTheWholeReply(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for trial := range 200 {
		samples := rng.IntN(5000) + 1
		whole := make([]byte, samples*2)
		for i := range samples {
			binary.LittleEndian.PutUint16(whole[i*2:], uint16(rng.IntN(65536)))
		}
		framer, err := newPCMFramer(24000, 960)
		if err != nil {
			t.Fatal(err)
		}
		var streamed []byte
		for rest := whole; len(rest) > 0; {
			n := min(len(rest), (rng.IntN(1000)+1)*2)
			for _, frame := range framer.push(rest[:n]) {
				streamed = append(streamed, frame...)
			}
			rest = rest[n:]
		}
		for _, frame := range framer.flush() {
			if len(frame) != 960*4 {
				t.Fatalf("trial %d: a frame of %d bytes", trial, len(frame))
			}
			streamed = append(streamed, frame...)
		}

		want, _ := ConvertToDiscordFormat(whole, 24000, 1)
		if pad := len(want) % (960 * 4); pad != 0 {
			want = append(want, make([]byte, 960*4-pad)...)
		}
		if !bytes.Equal(streamed, want) {
			t.Fatalf("trial %d (%d samples): the streamed frames differ from the whole reply's", trial, samples)
		}
	}
}

func TestAFramerNeedsWholeSamplesPerFrame(t *testing.T) {
	if _, err := newPCMFramer(11025, 960); err == nil {
		t.Fatal("11025 Hz has no whole number of samples in 20 ms at 48 kHz, yet was accepted")
	}
}

// Between two loud samples of opposite sign, the interpolated sample is near zero; the
// difference must not wrap around in 16 bits.
func TestResampleDoesNotWrapOnLargeSwings(t *testing.T) {
	in := make([]byte, 4)
	binary.LittleEndian.PutUint16(in, uint16(0xFFFF&-30000))
	binary.LittleEndian.PutUint16(in[2:], 30000)
	out := Resample(in, 24000, 48000, 1)
	if mid := int16(binary.LittleEndian.Uint16(out[2:])); mid < -10 || mid > 10 {
		t.Fatalf("halfway between -30000 and 30000: %d", mid)
	}
}

type timedWriter struct {
	mu     sync.Mutex
	times  []time.Time
	frames [][]byte
}

func (w *timedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.times = append(w.times, time.Now())
	w.frames = append(w.frames, append([]byte(nil), p...))
	return len(p), nil
}

// The engine generates faster than real time, in chunks of 4 frames: they must still leave at
// one frame per 20 ms, then the reply ends on silence frames.
func TestFramesLeaveAtOnePer20ms(t *testing.T) {
	const n = 40
	frames := make(chan []byte, n)
	for i := range n {
		frames <- []byte{byte(i)}
	}
	close(frames)
	w := &timedWriter{}
	sent, err := sendPaced(context.Background(), "g", w, frames, 10, 20*time.Millisecond)
	if err != nil || sent != n {
		t.Fatalf("sent %d, err %v", sent, err)
	}
	if len(w.frames) != n+silenceFrames {
		t.Fatalf("%d writes, want %d frames and %d silence frames", len(w.frames), n, silenceFrames)
	}
	for _, frame := range w.frames[n:] {
		if !bytes.Equal(frame, voice.SilenceAudioFrame) {
			t.Fatalf("the reply ends on %v, not silence", frame)
		}
	}
	elapsed := w.times[len(w.times)-1].Sub(w.times[0])
	want := time.Duration(n+silenceFrames-1) * 20 * time.Millisecond
	if elapsed < want-5*time.Millisecond || elapsed > want+40*time.Millisecond {
		t.Fatalf("%d frames took %v, want %v", n+silenceFrames, elapsed, want)
	}
}

// When the generation stalls, playback resumes at the normal rate: the frames that come late
// are not rushed out to catch up, which Discord would play as skipped or squeezed audio.
func TestAStallDoesNotRushTheNextFrames(t *testing.T) {
	frames := make(chan []byte)
	go func() {
		defer close(frames)
		for i := range 30 {
			if i == 10 {
				time.Sleep(200 * time.Millisecond)
			}
			frames <- []byte{byte(i)}
		}
	}()
	w := &timedWriter{}
	if _, err := sendPaced(context.Background(), "g", w, frames, 0, 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(w.times); i++ {
		if gap := w.times[i].Sub(w.times[i-1]); gap < 15*time.Millisecond {
			t.Fatalf("frames %d and %d left %v apart", i-1, i, gap)
		}
	}
}

func TestPlaybackStopsWithItsContext(t *testing.T) {
	frames := make(chan []byte, 100)
	for range 100 {
		frames <- []byte{1}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	w := &timedWriter{}
	start := time.Now()
	if _, err := sendPaced(ctx, "g", w, frames, 0, 20*time.Millisecond); err == nil {
		t.Fatal("no error after the context ended")
	}
	if took := time.Since(start); took > 200*time.Millisecond {
		t.Fatalf("stopped after %v", took)
	}
}
