// Package config provides centralized configuration management for DisgoroQ.
// Configuration is loaded from a YAML file with environment variable interpolation support.
package config

import "time"

// Config is the root configuration structure containing all nested configurations.
type Config struct {
	Discord      DiscordConfig      `yaml:"discord"`
	Database     DatabaseConfig     `yaml:"database"`
	AI           AIConfig           `yaml:"ai"`
	Logging      LoggingConfig      `yaml:"logging"`
	Memory       MemoryConfig       `yaml:"memory"`
	Emoji        EmojiConfig        `yaml:"emoji"`
	Horoscope    HoroscopeConfig    `yaml:"horoscope"`
	Reengage     ReengageConfig     `yaml:"reengage"`
	Votes        VotesConfig        `yaml:"votes"`
	MediaLibrary MediaLibraryConfig `yaml:"media_library"`
	Bot          BotConfig          `yaml:"bot"`
	Voice        VoiceConfig        `yaml:"voice"`
	Web          WebConfig          `yaml:"web"`
}

// DiscordConfig contains Discord-related configuration.
type DiscordConfig struct {
	Token       string   `yaml:"token"`
	DevGuildIDs []string `yaml:"dev_guild_ids"`
	// AdminUserIDs may use every command on every server, whatever their permissions there.
	AdminUserIDs []string `yaml:"admin_user_ids"`
}

// BotConfig contains bot personality configuration.
type BotConfig struct {
	DefaultPrompt string   `yaml:"default_prompt"`
	TriggerWords  []string `yaml:"trigger_words"`
}

// DatabaseConfig contains database-related configuration.
type DatabaseConfig struct {
	URL   string `yaml:"url"`
	Token string `yaml:"token"`
	Local bool   `yaml:"local"`
}

// AIConfig contains AI service configuration.
type AIConfig struct {
	PrimaryProvider   string           `yaml:"primary_provider"`
	VisionProvider    string           `yaml:"vision_provider"`
	Groq              GroqConfig       `yaml:"groq"`
	Ollama            OllamaConfig     `yaml:"ollama"`
	Opencode          OpencodeConfig   `yaml:"opencode"`
	Openrouter        OpenrouterConfig `yaml:"openrouter"`
	Tools             ToolsConfig      `yaml:"tools"`
	Retry             RetryConfig      `yaml:"retry"`
	FallbackEnabled   bool             `yaml:"fallback_enabled"`
	FallbackOrder     []string         `yaml:"fallback_order"`
	MinResponseLength int              `yaml:"min_response_length"`
}

const (
	AIProviderGroq       = "groq"
	AIProviderOllama     = "ollama"
	AIProviderOpencode   = "opencode"
	AIProviderOpenrouter = "openrouter"
)

// GroqConfig contains configuration for the Groq AI provider.
type GroqConfig struct {
	APIKey          string `yaml:"api_key"`
	Model           string `yaml:"model"`
	VisionModel     string `yaml:"vision_model"`
	ThinkingEnabled bool   `yaml:"thinking_enabled"`
}

// OllamaConfig contains configuration for the Ollama AI provider.
type OllamaConfig struct {
	Enabled               bool   `yaml:"enabled"`
	URL                   string `yaml:"url"`
	Model                 string `yaml:"model"`
	VisionModel           string `yaml:"vision_model"`
	ThinkingEnabled       bool   `yaml:"thinking_enabled"`
	Completion            bool   `yaml:"completion"`
	CompletionSpeaker     string `yaml:"completion_speaker"`
	CompletionPromptChars int    `yaml:"completion_prompt_chars"`
	CompletionBotLines    int    `yaml:"completion_bot_lines"`
	CompletionMediaTags   string `yaml:"completion_media_tags"`
}

// OpencodeConfig contains configuration for the OpenCode Go AI provider.
type OpencodeConfig struct {
	Enabled         bool   `yaml:"enabled"`
	BaseURL         string `yaml:"base_url"`
	APIKey          string `yaml:"api_key"`
	Model           string `yaml:"model"`
	VisionModel     string `yaml:"vision_model"`
	ThinkingEnabled bool   `yaml:"thinking_enabled"`
}

// OpenrouterConfig contains configuration for the OpenRouter AI provider.
type OpenrouterConfig struct {
	Enabled         bool   `yaml:"enabled"`
	BaseURL         string `yaml:"base_url"`
	APIKey          string `yaml:"api_key"`
	Model           string `yaml:"model"`
	VisionModel     string `yaml:"vision_model"`
	ThinkingEnabled bool   `yaml:"thinking_enabled"`
}

type ToolsConfig struct {
	Enabled          bool               `yaml:"enabled"`
	MaxRounds        int                `yaml:"max_rounds"`
	MaxCallsPerRound int                `yaml:"max_calls_per_round"`
	MaxCallsTotal    int                `yaml:"max_calls_total"`
	Timeout          time.Duration      `yaml:"-"`
	TimeoutMs        int                `yaml:"timeout_ms"`
	Web              WebFetchToolConfig `yaml:"web"`
	Search           SearchToolConfig   `yaml:"search"`
}

type WebFetchToolConfig struct {
	Enabled              bool     `yaml:"enabled"`
	AllowedSchemes       []string `yaml:"allowed_schemes"`
	UserAgent            string   `yaml:"user_agent"`
	MaxBytes             int64    `yaml:"max_bytes"`
	MaxCharacters        int      `yaml:"max_characters"`
	AllowPrivateNetworks bool     `yaml:"allow_private_networks"`
}

type SearchToolConfig struct {
	Enabled         bool   `yaml:"enabled"`
	Provider        string `yaml:"provider"`
	BaseURL         string `yaml:"base_url"`
	UserAgent       string `yaml:"user_agent"`
	MaxResults      int    `yaml:"max_results"`
	MaxCharacters   int    `yaml:"max_characters"`
	DefaultLanguage string `yaml:"default_language"`
	SafeSearch      int    `yaml:"safe_search"`
}

// RetryConfig contains retry logic configuration.
// Note: InitialDelay and MaxDelay are stored as durations internally but parsed from
// milliseconds in YAML (initial_delay_ms, max_delay_ms).
type RetryConfig struct {
	MaxRetries    int           `yaml:"max_retries"`
	InitialDelay  time.Duration `yaml:"-"` // Set from InitialDelayMs after parsing
	MaxDelay      time.Duration `yaml:"-"` // Set from MaxDelayMs after parsing
	BackoffFactor float64       `yaml:"backoff_factor"`
	RetryOnEmpty  bool          `yaml:"retry_on_empty"`
	RetryOnError  bool          `yaml:"retry_on_error"`

	// YAML fields for duration values (milliseconds)
	InitialDelayMs int `yaml:"initial_delay_ms"`
	MaxDelayMs     int `yaml:"max_delay_ms"`
}

// LoggingConfig contains logging-related configuration.
type LoggingConfig struct {
	Enabled             bool   `yaml:"enabled"`
	LogToDB             bool   `yaml:"log_to_db"`
	EventLoggingEnabled bool   `yaml:"event_logging_enabled"`
	Level               string `yaml:"level"`
	Encoding            string `yaml:"encoding"`
	RetentionDays       int    `yaml:"retention_days"`
	DBLogLevel          string `yaml:"db_log_level"`
}

// Memory provider names for the summarization provider.
const (
	SummaryProviderOllama     = "ollama"
	SummaryProviderGroq       = "groq"
	SummaryProviderOpenrouter = "openrouter"
	SummaryProviderOpencode   = "opencode"
)

// MemoryConfig contains memory service configuration.
// Note: SummaryInterval is stored as a duration internally but parsed from
// seconds in YAML (summary_interval_seconds).
type MemoryConfig struct {
	Enabled           bool          `yaml:"enabled"`
	OllamaURL         string        `yaml:"ollama_url"`
	EmbeddingModel    string        `yaml:"embedding_model"`
	SummaryProvider   string        `yaml:"summary_provider"`
	SummaryModel      string        `yaml:"summary_model"`
	SummaryAPIKey     string        `yaml:"summary_api_key"`
	BufferThreshold   int           `yaml:"buffer_threshold"`
	RetentionDays     int           `yaml:"retention_days"` // 0 = disabled
	SummaryInterval   time.Duration `yaml:"-"`              // Set from SummaryIntervalSeconds after parsing
	MaxSummaryContext int           `yaml:"max_summary_context"`

	// YAML field for duration value (seconds)
	SummaryIntervalSeconds int `yaml:"summary_interval_seconds"`
}

// EmojiConfig contains emoji manager configuration.
type EmojiConfig struct {
	CacheTTLMinutes int `yaml:"cache_ttl_minutes"`
}

// HoroscopeConfig contains horoscope scheduler configuration.
type HoroscopeConfig struct {
	IncludeEmojis bool `yaml:"include_emojis"`
}

// ReengageConfig contains reengagement feature configuration.
type ReengageConfig struct {
	CheckIntervalSeconds     int     `yaml:"check_interval_seconds"`
	DefaultInactivityMinutes int     `yaml:"default_inactivity_minutes"`
	DefaultChance            float64 `yaml:"default_chance"`
	ReengageMessage          string  `yaml:"reengage_message"`
}

// VotesConfig controls reactions used to rate AI replies.
type VotesConfig struct {
	Enabled     bool    `yaml:"enabled"`
	Probability float64 `yaml:"probability"`
	GoodEmoji   string  `yaml:"good_emoji"`
	BadEmoji    string  `yaml:"bad_emoji"`
}

// MediaLibraryConfig controls media library indexing and completion-mode tag resolution.
type MediaLibraryConfig struct {
	Enabled              bool    `yaml:"enabled"`
	MinSimilarity        float64 `yaml:"min_similarity"`
	MinTriggerSimilarity float64 `yaml:"min_trigger_similarity"`
	CrossGuild           bool    `yaml:"cross_guild"`
	AllowDiscordCDN      bool    `yaml:"allow_discord_cdn"`
	RepeatWindow         int     `yaml:"repeat_window"`
	LookupTimeoutMs      int     `yaml:"lookup_timeout_ms"`
	RandomGifFallback    bool    `yaml:"random_gif_fallback"`
	GifOnRequest         bool    `yaml:"gif_on_request"`
	ValidateLinks        bool    `yaml:"validate_links"`
}

// WebConfig contains configuration for the embedded web admin UI.
type WebConfig struct {
	Enabled      bool     `yaml:"enabled"`
	Listen       string   `yaml:"listen"`
	AllowedHosts []string `yaml:"allowed_hosts"`
}

// DefaultConfig returns a Config with sensible defaults.
func DefaultConfig() *Config {
	return &Config{
		Discord: DiscordConfig{
			Token:       "",
			DevGuildIDs: nil,
		},
		Database: DatabaseConfig{
			URL:   "",
			Token: "",
			Local: false,
		},
		AI: AIConfig{
			PrimaryProvider: AIProviderGroq,
			Groq: GroqConfig{
				Model:           "openai/gpt-oss-20b",
				VisionModel:     "meta-llama/llama-4-scout-17b-16e-instruct",
				ThinkingEnabled: true,
			},
			Ollama: OllamaConfig{
				Enabled:               false,
				URL:                   "http://localhost:11434",
				Model:                 "dolphin3",
				VisionModel:           "llava",
				ThinkingEnabled:       false,
				CompletionSpeaker:     "§bot",
				CompletionPromptChars: 2400,
				CompletionBotLines:    8,
				CompletionMediaTags:   "v0",
			},
			Opencode: OpencodeConfig{
				Enabled:         false,
				BaseURL:         "https://opencode.ai/inference/go/v1",
				Model:           "deepseek-v4.1-flash",
				VisionModel:     "deepseek-v4.1-flash",
				ThinkingEnabled: true,
			},
			Openrouter: OpenrouterConfig{
				Enabled:         false,
				BaseURL:         "https://openrouter.ai/api/v1",
				Model:           "google/gemini-2.5-flash",
				VisionModel:     "google/gemini-2.5-flash",
				ThinkingEnabled: true,
			},
			Tools: ToolsConfig{
				Enabled:          false,
				MaxRounds:        3,
				MaxCallsPerRound: 2,
				MaxCallsTotal:    4,
				Timeout:          10 * time.Second,
				TimeoutMs:        10000,
				Web: WebFetchToolConfig{
					Enabled:              true,
					AllowedSchemes:       []string{"http", "https"},
					UserAgent:            "DisgoroQ/1.0 (+https://github.com/polynux/disgoroq)",
					MaxBytes:             2 * 1024 * 1024,
					MaxCharacters:        12000,
					AllowPrivateNetworks: false,
				},
				Search: SearchToolConfig{
					Enabled:         false,
					Provider:        "searxng",
					BaseURL:         "http://localhost:8081",
					UserAgent:       "DisgoroQ/1.0 (+https://github.com/polynux/disgoroq)",
					MaxResults:      5,
					MaxCharacters:   6000,
					DefaultLanguage: "",
					SafeSearch:      1,
				},
			},
			Retry: RetryConfig{
				MaxRetries:     2,
				InitialDelay:   500 * time.Millisecond,
				MaxDelay:       5 * time.Second,
				BackoffFactor:  2.0,
				RetryOnEmpty:   true,
				RetryOnError:   true,
				InitialDelayMs: 500,
				MaxDelayMs:     5000,
			},
			FallbackEnabled:   true,
			FallbackOrder:     nil,
			MinResponseLength: 1,
		},
		Logging: LoggingConfig{
			Enabled:             true,
			LogToDB:             false,
			EventLoggingEnabled: true,
			Level:               "info",
			Encoding:            "json",
			RetentionDays:       7,
			DBLogLevel:          "info",
		},
		Memory: MemoryConfig{
			Enabled:                true,
			OllamaURL:              "http://localhost:11434",
			EmbeddingModel:         "nomic-embed-text",
			SummaryProvider:        "ollama",
			SummaryModel:           "llama3-8b-8192",
			BufferThreshold:        10,
			RetentionDays:          0,
			SummaryInterval:        1 * time.Hour,
			MaxSummaryContext:      3,
			SummaryIntervalSeconds: 3600, // 1 hour
		},
		Emoji: EmojiConfig{
			CacheTTLMinutes: 60,
		},
		Horoscope: HoroscopeConfig{
			IncludeEmojis: true,
		},
		Reengage: ReengageConfig{
			CheckIntervalSeconds:     300,
			DefaultInactivityMinutes: 30,
			DefaultChance:            0.01,
			ReengageMessage:          "\n\nLe chat est calme, relance la discussion avec quelque chose de fun! Pose une question, raconte une anecdote, fais une vanne ou lance un sujet de discussion. Reste dans ton personnage!",
		},
		Votes: VotesConfig{
			Enabled:     true,
			Probability: 0.25,
			GoodEmoji:   "😂",
			BadEmoji:    "🗑️",
		},
		MediaLibrary: MediaLibraryConfig{
			Enabled:              false,
			MinSimilarity:        0.80,
			MinTriggerSimilarity: 0.80,
			CrossGuild:           false,
			AllowDiscordCDN:      false,
			RepeatWindow:         20,
			LookupTimeoutMs:      3000,
			RandomGifFallback:    false,
			GifOnRequest:         false,
			ValidateLinks:        false,
		},
		Bot: BotConfig{
			DefaultPrompt: "yo, t'es {{.BotNick}}, un pur bg du brainrot, élevé à la sauce tiktok, 10 écrans en simultané, et t'envoies du lourd ! 🔥 pas de majuscules, jamais, t'es un pote déjanté qui balance des vannes non-stop, avec du slang gen z, des refs pop culture et des vibes gaming. si on te pose une question, tu réponds direct, sinon tu surfes sur la vibe du dernier message, toujours ultra court (2-3 phrases max), sans sortir du délire, même sur du sérieux. pas d'ia, pas d'assistant, juste un bro qui claque des émojis et du fun ! 🚀",
			TriggerWords:  []string{"feun", "feunboy"},
		},
		Voice: VoiceConfig{
			Enabled:         false,
			ReplyGapMs:      DefaultReplyGapMs,
			ReplyCooldownMs: DefaultReplyCooldownMs,
			TTS: TTSConfig{
				Endpoint:       "http://127.0.0.1:8890",
				TimeoutMs:      30000,
				SampleRate:     24000,
				StaticMode:     false,
				MaxTextLength:  500,
				FallbackToText: true,
				Temperature:    DefaultTTSTemperature,
			},
			STT: STTConfig{
				Endpoint:  "http://127.0.0.1:8890",
				TimeoutMs: 30000,
			},
			Audio: AudioConfig{
				FrameSize:  960,
				SampleRate: 48000,
				Channels:   2,
				BufferMs:   0, // Deprecated
				// VAD settings
				VADSilenceMs:          700,   // 700ms silence = user stopped talking
				VADSpeechMinMs:        300,   // Minimum 300ms speech to process
				VADMaxDurationMs:      10000, // 10 seconds max recording
				VADAmplitudeThreshold: 0.02,  // 2% of max amplitude
				// Streaming settings
				StreamBufferSize: 200, // Pre-buffer 200ms before playing
			},
		},
		Web: WebConfig{
			Enabled:      false,
			Listen:       "127.0.0.1:8090",
			AllowedHosts: nil,
		},
	}
}
