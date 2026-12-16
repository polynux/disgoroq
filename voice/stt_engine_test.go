package voice

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestSTTClient(url string) *EngineSTTClient {
	return NewEngineSTTClient(EngineSTTConfig{Endpoint: url, TimeoutMs: 2000})
}

func TestEngineSTTClientSendsPCMAndReadsTheText(t *testing.T) {
	var received []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/v1/stt", r.URL.Path)
		received, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"text":" salut tout le monde ","audio_ms":1200,"decode_ms":20}`))
	}))
	defer server.Close()

	text, err := newTestSTTClient(server.URL+"/").Transcribe(context.Background(), []byte{1, 2, 3, 4})
	require.NoError(t, err)
	assert.Equal(t, "salut tout le monde", text)
	assert.Equal(t, []byte{1, 2, 3, 4}, received)
}

func TestEngineSTTClientErrors(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		body        string
		unavailable bool
		message     string
	}{
		{"no model", http.StatusServiceUnavailable, `{"error":"no speech-to-text model"}`, true, "no speech-to-text model"},
		{"bad audio", http.StatusBadRequest, `{"error":"audio is longer than 30 s"}`, false, "400: audio is longer than 30 s"},
		{"not json", http.StatusInternalServerError, `boom`, false, "500: boom"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			_, err := newTestSTTClient(server.URL).Transcribe(context.Background(), []byte{0, 0})
			require.Error(t, err)
			assert.Equal(t, tc.unavailable, errors.Is(err, ErrSTTUnavailable))
			assert.ErrorContains(t, err, tc.message)
		})
	}

	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL
	server.Close()
	_, err := newTestSTTClient(url).Transcribe(context.Background(), []byte{0, 0})
	assert.ErrorIs(t, err, ErrSTTUnavailable, "an engine that is down")
}

// The engine can go away after the status line (a restart, a timeout mid-body): the user still
// gets the fallback message, which keys on ErrSTTUnavailable.
func TestEngineSTTClientCutResponseIsUnavailable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"text":"sal`))
	}))
	defer server.Close()
	_, err := newTestSTTClient(server.URL).Transcribe(context.Background(), []byte{0, 0})
	assert.ErrorIs(t, err, ErrSTTUnavailable)
}
