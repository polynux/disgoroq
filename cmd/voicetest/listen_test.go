package main

import "testing"

func TestEngineWebSocketURL(t *testing.T) {
	for endpoint, want := range map[string]string{
		"http://127.0.0.1:8890":  "ws://127.0.0.1:8890/v1/stt/stream",
		"http://127.0.0.1:8890/": "ws://127.0.0.1:8890/v1/stt/stream",
		"https://engine.lan/":    "wss://engine.lan/v1/stt/stream",
	} {
		if got := engineWebSocketURL(endpoint); got != want {
			t.Errorf("engineWebSocketURL(%q) = %q, want %q", endpoint, got, want)
		}
	}
}
