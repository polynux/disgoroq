package voice

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/disgoorg/disgo/voice"
	"go.uber.org/zap"

	"polynux/disgoroq/logger"
)

// silenceFrames end each reply: Discord's decoder then fades out instead of stretching the last
// frame (disgo's own AudioSender sends as many).
const silenceFrames = 5

// pcmFramer turns mono s16le PCM chunks into Discord frames: 48 kHz stereo s16le PCM of frameSize
// samples per channel. Chunks may split anywhere: the frames are the ones the whole audio gives
// (ConvertToDiscordFormat), so a streamed reply sounds like the same reply played at once.
type pcmFramer struct {
	inRate       int
	frameSize    int
	inFrameBytes int    // the mono input bytes of one frame
	pending      []byte // input not framed yet
}

func newPCMFramer(inRate, frameSize int) (*pcmFramer, error) {
	if inRate <= 0 || frameSize <= 0 || frameSize*inRate%48000 != 0 {
		return nil, fmt.Errorf("a frame of %d samples at 48 kHz is not a whole number of samples at %d Hz", frameSize, inRate)
	}
	return &pcmFramer{inRate: inRate, frameSize: frameSize, inFrameBytes: frameSize * inRate / 48000 * 2}, nil
}

// push takes the next chunk, a whole number of samples, and returns the frames it completes.
func (f *pcmFramer) push(chunk []byte) [][]byte {
	f.pending = append(f.pending, chunk...)
	var frames [][]byte
	// One sample past the frame is kept, so that the frame's last samples interpolate towards it.
	for len(f.pending) >= f.inFrameBytes+2 {
		converted, _ := ConvertToDiscordFormat(f.pending[:f.inFrameBytes+2], f.inRate, 1)
		frames = append(frames, converted[:f.frameSize*4])
		f.pending = f.pending[f.inFrameBytes:]
	}
	return frames
}

// flush returns the last frames, the very last one padded with silence.
func (f *pcmFramer) flush() [][]byte {
	if len(f.pending) == 0 {
		return nil
	}
	converted, _ := ConvertToDiscordFormat(f.pending, f.inRate, 1)
	f.pending = nil
	frameBytes := f.frameSize * 4
	var frames [][]byte
	for start := 0; start < len(converted); start += frameBytes {
		frame := make([]byte, frameBytes)
		copy(frame, converted[start:])
		frames = append(frames, frame)
	}
	return frames
}

// sendPaced writes Opus frames on a clock of one frame per frameDuration, counted from the first
// frame rather than from the previous write, so that the rate stays exact; then silenceFrames.
// The first frame waits for preBuffer frames (or the end of the stream) to absorb the jitter of
// the generation; a frame that comes late, after the generation fell behind, restarts the clock,
// so that the next ones are not rushed out to catch up. A stream without frames sends no silence either.
// It returns the number of audio frames written.
func sendPaced(ctx context.Context, guildID string, w io.Writer, frames <-chan []byte, preBuffer int, frameDuration time.Duration) (int, error) {
	var queue [][]byte
	open := true
	for open && len(queue) < preBuffer {
		select {
		case frame, ok := <-frames:
			if !ok {
				open = false
			} else {
				queue = append(queue, frame)
			}
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	var due time.Time
	starved := false
	next := func() ([]byte, bool) {
		if len(queue) > 0 {
			frame := queue[0]
			queue = queue[1:]
			return frame, true
		}
		if !open {
			return nil, false
		}
		select {
		case frame, ok := <-frames:
			return frame, ok
		default:
		}
		// The generation fell behind: the frame that ends the wait starts the clock again.
		starved = true
		select {
		case frame, ok := <-frames:
			return frame, ok
		case <-ctx.Done():
			return nil, false
		}
	}

	write := func(frame []byte) error {
		now := time.Now()
		if due.IsZero() || (starved && now.After(due)) || now.Sub(due) > frameDuration {
			due = now
		}
		starved = false
		if wait := time.Until(due); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		due = due.Add(frameDuration)
		_, err := w.Write(frame)
		return err
	}

	sent := 0
	for frame, ok := next(); ok; frame, ok = next() {
		if err := write(frame); err != nil {
			if ctx.Err() != nil {
				return sent, ctx.Err()
			}
			logger.Error("Failed to write Opus frame", zap.String("guild_id", guildID), zap.Error(err))
			continue
		}
		sent++
	}
	if err := ctx.Err(); err != nil || sent == 0 {
		return sent, err
	}
	for range silenceFrames {
		if err := write(voice.SilenceAudioFrame); err != nil {
			if ctx.Err() != nil {
				return sent, ctx.Err()
			}
			logger.Error("Failed to write silence frame", zap.String("guild_id", guildID), zap.Error(err))
		}
	}
	return sent, nil
}

// opusStream encodes a TTS stream into the Opus frames sendPaced plays, as the chunks come. A
// stream that fails mid-reply still gives the frames that came. streamErr waits for the encoding
// to end, then returns why the stream failed, if it did; the encoding ends with ctx too.
func opusStream(ctx context.Context, guildID string, audioStream <-chan StreamChunk, frameSize int, encoder *OpusEncoder) (frames <-chan []byte, streamErr func() error) {
	out := make(chan []byte, 256)
	done := make(chan struct{})
	var failure error
	emit := func(pcm [][]byte) bool {
		for _, frame := range pcm {
			if ctx.Err() != nil {
				return false
			}
			opusFrames, err := encoder.Encode(frame)
			if err != nil {
				logger.Error("Failed to encode Opus", zap.String("guild_id", guildID), zap.Error(err))
				continue
			}
			for _, opusFrame := range opusFrames {
				select {
				case out <- opusFrame:
				case <-ctx.Done():
					return false
				}
			}
		}
		return true
	}
	go func() {
		defer close(done)
		defer close(out)
		var framer *pcmFramer
		for {
			var chunk StreamChunk
			var ok bool
			select {
			case chunk, ok = <-audioStream:
			case <-ctx.Done():
				return
			}
			if !ok {
				break
			}
			if chunk.Err != nil {
				logger.Error("Stream error", zap.String("guild_id", guildID), zap.Error(chunk.Err))
				failure = chunk.Err
				break
			}
			if framer == nil {
				var err error
				if framer, err = newPCMFramer(chunk.SampleRate, frameSize); err != nil {
					failure = err
					return
				}
			}
			if !emit(framer.push(chunk.Data)) {
				return
			}
		}
		if framer != nil {
			emit(framer.flush())
		}
	}()
	return out, func() error {
		<-done
		return failure
	}
}
