package voice

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeEngine answers /v1/tts like voice-engine: it records the request and streams the given
// writes, flushing after each, at the given sample rate.
func fakeEngine(t *testing.T, rate string, writes [][]byte, captured *map[string]any) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/v1/tts", r.URL.Path)
		if captured != nil {
			require.NoError(t, json.NewDecoder(r.Body).Decode(captured))
		}
		w.Header().Set("Content-Type", "audio/L16; rate="+rate+"; channels=1")
		w.Header().Set("X-Sample-Rate", rate)
		for _, data := range writes {
			_, _ = w.Write(data)
			w.(http.Flusher).Flush()
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func newTestEngineClient(url, voice string) *EngineTTSClient {
	return NewEngineTTSClient(EngineTTSConfig{
		Endpoint:     url,
		DefaultVoice: voice,
		SampleRate:   24000,
		TimeoutMs:    2000,
	})
}

func TestEngineClientStreamsWholeSamplesInOrder(t *testing.T) {
	var captured map[string]any
	writes := [][]byte{{1, 2, 3}, {4, 5}, {6}, {7, 8}}
	server := fakeEngine(t, "24000", writes, &captured)
	client := newTestEngineClient(server.URL, "me-french")

	chunks, err := client.StreamStreaming(context.Background(), &TTSRequest{Text: "salut"})
	require.NoError(t, err)
	var audio []byte
	for chunk := range chunks {
		require.NoError(t, chunk.Err)
		assert.Zero(t, len(chunk.Data)%2, "chunk %v splits a sample", chunk.Data)
		assert.Equal(t, 24000, chunk.SampleRate)
		audio = append(audio, chunk.Data...)
	}
	assert.Equal(t, []byte{1, 2, 3, 4, 5, 6, 7, 8}, audio)
	assert.Equal(t, map[string]any{"text": "salut", "voice": "me-french"}, captured)
}

// The temperature travels with the request; without one the engine keeps its own default.
func TestEngineClientSendsTheTemperature(t *testing.T) {
	var captured map[string]any
	server := fakeEngine(t, "24000", [][]byte{{0, 0}}, &captured)
	client := newTestEngineClient(server.URL, "")

	lively := 0.6
	_, err := client.Generate(context.Background(), &TTSRequest{Text: "salut", Temperature: &lively})
	require.NoError(t, err)
	assert.Equal(t, 0.6, captured["temperature"])

	flat := 0.0
	captured = nil
	_, err = client.Generate(context.Background(), &TTSRequest{Text: "salut", Temperature: &flat})
	require.NoError(t, err)
	assert.Equal(t, 0.0, captured["temperature"], "0 is a temperature, not a missing one")

	captured = nil
	_, err = client.Generate(context.Background(), &TTSRequest{Text: "salut"})
	require.NoError(t, err)
	assert.NotContains(t, captured, "temperature")
}

func TestEngineClientVoiceChoice(t *testing.T) {
	var captured map[string]any
	server := fakeEngine(t, "24000", [][]byte{{0, 0}}, &captured)

	_, err := newTestEngineClient(server.URL, "me-french").
		Generate(context.Background(), &TTSRequest{Text: "salut", VoiceID: "estelle"})
	require.NoError(t, err)
	assert.Equal(t, "estelle", captured["voice"])

	captured = nil
	_, err = newTestEngineClient(server.URL, "").
		Generate(context.Background(), &TTSRequest{Text: "salut"})
	require.NoError(t, err)
	assert.NotContains(t, captured, "voice", "no voice lets the engine use its default")
}

func TestEngineClientGenerateReturnsThePCM(t *testing.T) {
	server := fakeEngine(t, "24000", [][]byte{{1, 2}, {3, 4}}, nil)
	audio, err := newTestEngineClient(server.URL, "").
		Generate(context.Background(), &TTSRequest{Text: "salut"})
	require.NoError(t, err)
	assert.Equal(t, []byte{1, 2, 3, 4}, audio)
}

func TestEngineClientRefusesHalfASample(t *testing.T) {
	server := fakeEngine(t, "24000", [][]byte{{1, 2, 3}}, nil)
	_, err := newTestEngineClient(server.URL, "").
		Generate(context.Background(), &TTSRequest{Text: "salut"})
	assert.ErrorContains(t, err, "not whole 16-bit samples")

	chunks, err := newTestEngineClient(server.URL, "").
		StreamStreaming(context.Background(), &TTSRequest{Text: "salut"})
	require.NoError(t, err)
	var last StreamChunk
	for chunk := range chunks {
		last = chunk
	}
	assert.ErrorContains(t, last.Err, "middle of a sample")
}

func TestEngineClientAcceptsATrailingSlash(t *testing.T) {
	server := fakeEngine(t, "24000", [][]byte{{1, 2}}, nil)
	audio, err := newTestEngineClient(server.URL+"/", "").
		Generate(context.Background(), &TTSRequest{Text: "salut"})
	require.NoError(t, err)
	assert.Equal(t, []byte{1, 2}, audio)
}

func TestTruncateTextKeepsWholeCharacters(t *testing.T) {
	assert.Equal(t, "été...", truncateText("étéétéété", 3))
	assert.Equal(t, "court", truncateText("court", 10))
}

func TestEngineClientRefusesAnotherSampleRate(t *testing.T) {
	server := fakeEngine(t, "22050", [][]byte{{0, 0}}, nil)
	_, err := newTestEngineClient(server.URL, "").
		StreamStreaming(context.Background(), &TTSRequest{Text: "salut"})
	assert.ErrorContains(t, err, "voice.tts.sample_rate is 24000")
}

func TestEngineClientReportsTheEngineError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"unknown voice \"nobody\""}`))
	}))
	defer server.Close()

	_, err := newTestEngineClient(server.URL, "nobody").
		StreamStreaming(context.Background(), &TTSRequest{Text: "salut"})
	assert.ErrorContains(t, err, `voice engine returned 400: unknown voice "nobody"`)
}

func TestEngineClientStopsWhenTheContextEnds(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Sample-Rate", "24000")
		for {
			select {
			case <-r.Context().Done():
				close(release)
				return
			default:
			}
			_, _ = w.Write(make([]byte, 4800))
			w.(http.Flusher).Flush()
			time.Sleep(10 * time.Millisecond)
		}
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	chunks, err := newTestEngineClient(server.URL, "").
		StreamStreaming(ctx, &TTSRequest{Text: "une très longue réponse"})
	require.NoError(t, err)
	<-chunks
	cancel()

	select {
	case <-release:
	case <-time.After(5 * time.Second):
		t.Fatal("the engine request was not cancelled")
	}
	for range chunks {
		// drained until the client closes the channel
	}
}

// The engine's voice routes: prepare names the voice (the configured default when none is
// given), release frees them, and the engine's error message comes back.
func TestEngineClientPreparesAndReleasesVoices(t *testing.T) {
	var calls []string
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		calls = append(calls, r.URL.Path+" "+fmt.Sprint(body["voice"]))
		w.WriteHeader(status)
		if status != http.StatusOK {
			_, _ = w.Write([]byte(`{"error":"the OmniVoice server exited while starting"}`))
		}
	}))
	t.Cleanup(server.Close)
	client := newTestEngineClient(server.URL, "mia")
	ctx := context.Background()

	require.NoError(t, client.PrepareVoice(ctx, "lola"))
	require.NoError(t, client.PrepareVoice(ctx, ""))
	require.NoError(t, client.ReleaseVoices(ctx))
	assert.Equal(t, []string{
		"/v1/voice/prepare lola",
		"/v1/voice/prepare mia",
		"/v1/voice/release <nil>",
	}, calls)

	status = http.StatusServiceUnavailable
	err := client.PrepareVoice(ctx, "mia")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exited while starting")

	// Without any voice configured, the engine's default needs nothing.
	calls = nil
	require.NoError(t, newTestEngineClient(server.URL, "").PrepareVoice(ctx, ""))
	assert.Empty(t, calls)
}

// The engine's voices come from its /health: the Pocket TTS ones and the OmniVoice ones, in
// one sorted list, with the engine's default; an engine that fails says so.
func TestEngineClientListsTheVoices(t *testing.T) {
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "/health", r.URL.Path)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"sample_rate":24000,"voices":["marius","alba"],"default_voice":"alba",` +
			`"stt":true,"omni_voices":["mia","chloe","alba"],"omni_running":false}`))
	}))
	t.Cleanup(server.Close)
	client := newTestEngineClient(server.URL, "mia")

	voices, engineDefault, err := client.Voices(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"alba", "chloe", "marius", "mia"}, voices)
	assert.Equal(t, "alba", engineDefault)

	status = http.StatusInternalServerError
	_, _, err = client.Voices(context.Background())
	assert.Error(t, err)
}
