package main

import (
	"log"
	"net/http"
	"strings"
	"sync"

	"github.com/gorilla/websocket"
)

// The page talks to the engine's /v1/stt/stream through this relay: one port to open (or tunnel)
// for the whole test page, and the engine stays on localhost.

var upgrader = websocket.Upgrader{ReadBufferSize: 16 << 10, WriteBufferSize: 16 << 10}

// engineWebSocketURL turns the engine's HTTP base URL into its speech-to-text WebSocket URL.
func engineWebSocketURL(endpoint string) string {
	url := strings.TrimRight(endpoint, "/") + "/v1/stt/stream"
	if rest, ok := strings.CutPrefix(url, "https://"); ok {
		return "wss://" + rest
	}
	return "ws://" + strings.TrimPrefix(url, "http://")
}

// handleListen relays the page's microphone audio to the engine and the engine's partial and
// final texts back, until either side closes.
func (s *server) handleListen(w http.ResponseWriter, r *http.Request) {
	engine, resp, err := websocket.DefaultDialer.DialContext(r.Context(), s.sttURL, nil)
	if err != nil {
		status := http.StatusBadGateway
		if resp != nil && resp.StatusCode == http.StatusServiceUnavailable {
			status = http.StatusServiceUnavailable // the engine runs without a speech-to-text model
		}
		http.Error(w, "moteur vocal : transcription indisponible", status)
		return
	}
	defer engine.Close()
	page, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return // the upgrader has answered
	}
	defer page.Close()

	var once sync.Once
	done := make(chan struct{})
	stop := func() { once.Do(func() { close(done) }) }
	pump := func(from, to *websocket.Conn, name string) {
		defer stop()
		for {
			kind, data, err := from.ReadMessage()
			if err != nil {
				if !websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
					log.Printf("listen: %s closed: %v", name, err)
				}
				return
			}
			if err := to.WriteMessage(kind, data); err != nil {
				return
			}
		}
	}
	go pump(page, engine, "page")
	go pump(engine, page, "engine")
	<-done
}
