package voice

import (
	"encoding/binary"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func pcmFrame(samples ...int16) []byte {
	buf := make([]byte, len(samples)*2)
	for i, sample := range samples {
		binary.LittleEndian.PutUint16(buf[i*2:], uint16(sample))
	}
	return buf
}

// framesOf adds samples to mgr in frames of perFrame samples, as Discord frames arrive.
func framesOf(mgr *AudioBufferManager, perFrame int, samples []int16) {
	for i := 0; i+perFrame <= len(samples); i += perFrame {
		mgr.AddFrame(pcmFrame(samples[i : i+perFrame]...))
	}
}

func repeated(n int, value func(i int) int16) []int16 {
	out := make([]int16, n)
	for i := range out {
		out[i] = value(i)
	}
	return out
}

func TestTrimSilenceKeepsQuietSpeechAndAMarginAroundIt(t *testing.T) {
	// 1 kHz, 10 ms frames: 500 ms of silence, 300 ms of quiet speech (2.4 % of full scale, far
	// below msi's peak threshold of 15 %), 500 ms of silence.
	mgr := NewAudioBufferManager(1000, 1, 10)
	mgr.SetSilenceThresholdFromNormalized(0.15)
	quiet := func(i int) int16 { return int16(800 * (1 - 2*(i%2))) }
	samples := append(repeated(500, func(int) int16 { return 0 }), repeated(300, quiet)...)
	samples = append(samples, repeated(500, func(int) int16 { return 0 })...)
	framesOf(mgr, 10, samples)

	trimmed := mgr.TrimSilence()
	// The speech and trimMargin (200 ms) on each side.
	require.Len(t, trimmed, 700*2)
	assert.Equal(t, pcmFrame(samples[300:1000]...), trimmed)
}

func TestTrimSilenceClampsTheMarginAtTheEdges(t *testing.T) {
	mgr := NewAudioBufferManager(1000, 1, 10)
	loud := func(i int) int16 { return int16(9000 * (1 - 2*(i%2))) }
	samples := append(repeated(100, loud), repeated(100, func(int) int16 { return 0 })...)
	framesOf(mgr, 10, samples)

	assert.Equal(t, pcmFrame(samples...), mgr.TrimSilence())
}

func TestTrimSilenceOfOnlyNoiseGivesNothing(t *testing.T) {
	mgr := NewAudioBufferManager(1000, 1, 10)
	framesOf(mgr, 10, repeated(500, func(i int) int16 { return int16(20 * (1 - 2*(i%2))) }))

	assert.Empty(t, mgr.TrimSilence())
}

// sine is stereo 48 kHz PCM of a sine at freq Hz, one second long.
func sine(freq, amplitude float64) []byte {
	samples := make([]int16, 0, 2*48000)
	for i := 0; i < 48000; i++ {
		v := int16(amplitude * math.Sin(2*math.Pi*freq*float64(i)/48000))
		samples = append(samples, v, v)
	}
	return pcmFrame(samples...)
}

func TestConvertFromDiscordFormatFiltersWhatSixteenKilohertzCannotHold(t *testing.T) {
	speech, err := ConvertFromDiscordFormat(sine(1000, 10000), 16000, 1)
	require.NoError(t, err)
	require.Len(t, speech, 16000*2)
	assert.InDelta(t, 10000/math.Sqrt2, rms(speech[200:len(speech)-200]), 10000/math.Sqrt2*0.02,
		"a 1 kHz tone passes")

	// 10 kHz is above 8 kHz, half the new rate: unfiltered, it folds back as a 6 kHz tone.
	high, err := ConvertFromDiscordFormat(sine(10000, 10000), 16000, 1)
	require.NoError(t, err)
	assert.Less(t, rms(high[200:len(high)-200]), 10000/math.Sqrt2*0.01, "a 10 kHz tone is gone (-40 dB)")
}

func TestConvertDiscordFormatsRoundTripMono(t *testing.T) {
	mono := append(pcmFrame(1000), pcmFrame(-1000)...)
	toDiscord, err := ConvertToDiscordFormat(mono, 48000, 1)
	require.NoError(t, err)
	assert.Len(t, toDiscord, len(mono)*2)

	fromDiscord, err := ConvertFromDiscordFormat(toDiscord, 48000, 1)
	require.NoError(t, err)
	assert.Len(t, fromDiscord, len(mono))
	assert.Equal(t, mono, fromDiscord)
}
