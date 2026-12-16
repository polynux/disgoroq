// Command voicetest is a local test page for the voice stack: talk to the bot (or type), get its
// reply from the same AI service and voice prompt as a Discord voice turn, and hear it through
// the voice engine, which also transcribes the microphone. It never connects to Discord.
//
//	make voicetest                      # then open http://127.0.0.1:8891
//	make voicetest ARGS="-engine http://127.0.0.1:8890 -voice me-french"
//
// It links the bot's packages, so it needs the Makefile's libdave and Go version settings.
//
// It reads config.yaml and .env.local/.env like the bot. Browsers only allow the microphone
// on localhost or HTTPS: to test a remote machine, run it there and tunnel the port
// (ssh -L 8891:127.0.0.1:8891 host).
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"

	"polynux/disgoroq/ai"
	"polynux/disgoroq/config"
	"polynux/disgoroq/database"
	"polynux/disgoroq/logger"
	"polynux/disgoroq/utils"
	"polynux/disgoroq/voice"
)

//go:embed index.html
var indexHTML []byte

// testUserID and testUserName are the speaker of the test page in the history and the prompt.
const (
	testUserID   = "voicetest"
	testUserName = "testeur"
)

// maxTextLength caps a typed message, as Discord caps a transcript in practice.
const maxTextLength = 1000

type server struct {
	ai          *ai.Service
	tts         voice.TTSClient
	history     *voice.VoiceHistoryManager
	prompt      string
	temperature float32
	maxTTSChars int
	sttURL      string
}

func main() {
	configPath := flag.String("config", config.DefaultConfigPath, "bot config file")
	listen := flag.String("listen", "127.0.0.1:8891", "address of the test page")
	botNick := flag.String("bot-nick", "feunboy", "bot nickname for {{.BotNick}} in the voice prompt")
	voiceName := flag.String("voice", "", "engine voice (default: voice.tts.default_voice)")
	engineURL := flag.String("engine", "", "voice engine URL (default: voice.tts.endpoint)")
	flag.Parse()

	if err := godotenv.Load(".env.local"); err != nil {
		_ = godotenv.Load(".env")
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("load %s: %v", *configPath, err)
	}
	logger.InitFromConfig(&cfg.Logging)

	aiConfig := ai.ServiceConfigFromAppConfig(cfg.AI)
	if err := aiConfig.Validate(); err != nil {
		log.Fatalf("ai config: %v", err)
	}
	service := ai.NewService(aiConfig)
	if service == nil {
		log.Fatal("cannot create the AI service")
	}

	if *engineURL != "" {
		cfg.Voice.TTS.Endpoint = *engineURL
	}
	engineVoice := cfg.Voice.TTS.DefaultVoice
	if *voiceName != "" {
		engineVoice = *voiceName
	}
	prompt := cfg.Voice.VoiceSystemPrompt
	if prompt == "" {
		prompt = cfg.Bot.DefaultPrompt
	}
	historyLength := cfg.Voice.VoiceContextMaxLength
	if historyLength <= 0 {
		historyLength = 10
	}
	s := &server{
		ai: service,
		tts: voice.NewEngineTTSClient(voice.EngineTTSConfig{
			Endpoint:     cfg.Voice.TTS.Endpoint,
			DefaultVoice: engineVoice,
			SampleRate:   cfg.Voice.TTS.SampleRate,
			TimeoutMs:    cfg.Voice.TTS.TimeoutMs,
		}),
		history:     voice.NewVoiceHistoryManager(historyLength),
		prompt:      voice.RenderVoicePrompt(prompt, *botNick),
		temperature: database.DefaultTemperature,
		maxTTSChars: cfg.Voice.TTS.MaxTextLength,
		sttURL:      engineWebSocketURL(cfg.Voice.TTS.Endpoint),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(indexHTML)
	})
	mux.HandleFunc("POST /api/reply", s.handleReply)
	mux.HandleFunc("POST /api/speak", s.handleSpeak)
	mux.HandleFunc("POST /api/reset", s.handleReset)
	mux.HandleFunc("GET /api/listen", s.handleListen)

	log.Printf("voicetest on http://%s (AI: %s, engine: %s)", *listen, service.Name(), cfg.Voice.TTS.Endpoint)
	log.Fatal(http.ListenAndServe(*listen, mux))
}

type textRequest struct {
	Text string `json:"text"`
}

func readText(r *http.Request) (string, error) {
	var req textRequest
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 64<<10)).Decode(&req); err != nil {
		return "", fmt.Errorf("JSON invalide : %w", err)
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return "", errors.New("message vide")
	}
	if len([]rune(text)) > maxTextLength {
		return "", fmt.Errorf("message trop long (%d caractères au plus)", maxTextLength)
	}
	return text, nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

// handleReply asks the AI for the bot's spoken reply, as a Discord voice turn does.
func (s *server) handleReply(w http.ResponseWriter, r *http.Request) {
	text, err := readText(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()

	start := time.Now()
	response, err := s.ai.Chat(ctx, voice.VoiceTurn{
		Instructions: s.prompt,
		History:      s.history.GetHistory(),
		UserID:       testUserID,
		UserName:     testUserName,
		Text:         text,
		Temperature:  s.temperature,
	}.ChatRequest())
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("IA : %w", err))
		return
	}
	reply := utils.NormalizeBotText(response.Content)
	s.history.AddMessage(testUserID, testUserName, text, false)
	s.history.AddMessage("bot", "Bot", reply, true)
	writeJSON(w, http.StatusOK, map[string]any{
		"reply": reply,
		"ai_ms": time.Since(start).Milliseconds(),
	})
}

// handleSpeak streams the engine's PCM for a text, as the bot plays it in a voice channel.
func (s *server) handleSpeak(w http.ResponseWriter, r *http.Request) {
	text, err := readText(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if s.maxTTSChars > 0 && len([]rune(text)) > s.maxTTSChars {
		text = string([]rune(text)[:s.maxTTSChars])
	}
	chunks, err := s.tts.StreamStreaming(r.Context(), &voice.TTSRequest{Text: text})
	if err != nil {
		writeError(w, http.StatusBadGateway, fmt.Errorf("moteur vocal : %w", err))
		return
	}
	flusher, _ := w.(http.Flusher)
	headerSent := false
	for chunk := range chunks {
		if chunk.Err != nil {
			if !headerSent {
				writeError(w, http.StatusBadGateway, fmt.Errorf("moteur vocal : %w", chunk.Err))
			}
			return
		}
		if !headerSent {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("X-Sample-Rate", strconv.Itoa(chunk.SampleRate))
			headerSent = true
		}
		if _, err := w.Write(chunk.Data); err != nil {
			return
		}
		if flusher != nil {
			flusher.Flush()
		}
	}
}

func (s *server) handleReset(w http.ResponseWriter, _ *http.Request) {
	s.history.Clear()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
