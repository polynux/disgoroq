package config

import (
	"fmt"
	"github.com/disgoorg/snowflake/v2"
	"math"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"polynux/disgoroq/triggerwords"
)

// Validate checks if the configuration is valid and returns an error describing any issues.
func (c *Config) Validate() error {
	var errors []string

	if err := c.Discord.validate(); err != nil {
		errors = append(errors, err.Error())
	}

	if err := c.Database.validate(); err != nil {
		errors = append(errors, err.Error())
	}

	if err := c.AI.validate(); err != nil {
		errors = append(errors, err.Error())
	}

	if err := c.Logging.validate(); err != nil {
		errors = append(errors, err.Error())
	}

	if err := c.Memory.validate(&c.AI); err != nil {
		errors = append(errors, err.Error())
	}

	if err := c.Emoji.validate(); err != nil {
		errors = append(errors, err.Error())
	}

	if err := c.Horoscope.validate(); err != nil {
		errors = append(errors, err.Error())
	}

	if err := c.Reengage.validate(); err != nil {
		errors = append(errors, err.Error())
	}

	if err := c.Votes.validate(); err != nil {
		errors = append(errors, err.Error())
	}

	if err := c.MediaLibrary.validate(); err != nil {
		errors = append(errors, err.Error())
	}

	if err := c.Bot.validate(); err != nil {
		errors = append(errors, err.Error())
	}

	if err := c.Voice.validate(); err != nil {
		errors = append(errors, err.Error())
	}

	if err := c.Web.validate(); err != nil {
		errors = append(errors, err.Error())
	}

	if len(errors) > 0 {
		return fmt.Errorf("configuration errors:\n  - %s", strings.Join(errors, "\n  - "))
	}

	return nil
}

func (c *DiscordConfig) validate() error {
	if c.Token == "" {
		return fmt.Errorf("discord.token is required")
	}
	for _, guildID := range c.DevGuildIDs {
		if strings.TrimSpace(guildID) == "" {
			return fmt.Errorf("discord.dev_guild_ids cannot contain empty values")
		}
	}
	for _, userID := range c.AdminUserIDs {
		if _, err := snowflake.Parse(userID); err != nil {
			return fmt.Errorf("discord.admin_user_ids: %q is not a Discord user ID", userID)
		}
	}
	return nil
}

func (c *DatabaseConfig) validate() error {
	// Local database doesn't require URL or token
	if c.Local {
		return nil
	}

	if c.URL == "" {
		return fmt.Errorf("database.url is required when not using local database")
	}
	if c.Token == "" {
		return fmt.Errorf("database.token is required when not using local database")
	}
	return nil
}

func (c *AIConfig) validate() error {
	switch c.PrimaryProvider {
	case AIProviderGroq, AIProviderOllama, AIProviderOpencode, AIProviderOpenrouter:
	default:
		return fmt.Errorf("ai.primary_provider must be one of %q, %q, %q, or %q", AIProviderGroq, AIProviderOllama, AIProviderOpencode, AIProviderOpenrouter)
	}

	if c.VisionProvider != "" {
		switch c.VisionProvider {
		case AIProviderGroq, AIProviderOllama, AIProviderOpencode, AIProviderOpenrouter:
		default:
			return fmt.Errorf("ai.vision_provider must be one of %q, %q, %q, or %q", AIProviderGroq, AIProviderOllama, AIProviderOpencode, AIProviderOpenrouter)
		}
	}

	seenFallback := make(map[string]bool, len(c.FallbackOrder))
	for _, provider := range c.FallbackOrder {
		switch provider {
		case AIProviderGroq, AIProviderOllama, AIProviderOpencode, AIProviderOpenrouter:
		default:
			return fmt.Errorf("ai.fallback_order contains unknown provider %q; must be one of %q, %q, %q, or %q", provider, AIProviderGroq, AIProviderOllama, AIProviderOpencode, AIProviderOpenrouter)
		}
		if seenFallback[provider] {
			return fmt.Errorf("ai.fallback_order contains duplicate provider %q", provider)
		}
		seenFallback[provider] = true
	}

	if c.PrimaryProvider == AIProviderGroq {
		if c.Groq.APIKey == "" {
			return fmt.Errorf("ai.groq.api_key is required when ai.primary_provider is %q", AIProviderGroq)
		}
	}
	if c.VisionProvider == AIProviderGroq && c.Groq.APIKey == "" {
		return fmt.Errorf("ai.groq.api_key is required when ai.vision_provider is %q", AIProviderGroq)
	}

	if c.shouldValidateGroq() {
		if err := c.Groq.validate(); err != nil {
			return err
		}
	}

	if c.PrimaryProvider == AIProviderOllama && !c.Ollama.Enabled {
		return fmt.Errorf("ai.ollama.enabled must be true when ai.primary_provider is %q", AIProviderOllama)
	}
	if c.VisionProvider == AIProviderOllama && !c.Ollama.Enabled {
		return fmt.Errorf("ai.ollama.enabled must be true when ai.vision_provider is %q", AIProviderOllama)
	}

	if c.shouldValidateOllama() {
		requireOllamaVision := c.VisionProvider == "" || c.VisionProvider == AIProviderOllama
		if err := c.Ollama.validate(requireOllamaVision); err != nil {
			return err
		}
	}

	if c.PrimaryProvider == AIProviderOpencode && !c.Opencode.Enabled {
		return fmt.Errorf("ai.opencode.enabled must be true when ai.primary_provider is %q", AIProviderOpencode)
	}
	if c.VisionProvider == AIProviderOpencode && !c.Opencode.Enabled {
		return fmt.Errorf("ai.opencode.enabled must be true when ai.vision_provider is %q", AIProviderOpencode)
	}

	if c.shouldValidateOpencode() {
		if err := c.Opencode.validate(); err != nil {
			return err
		}
	}

	if c.PrimaryProvider == AIProviderOpenrouter && !c.Openrouter.Enabled {
		return fmt.Errorf("ai.openrouter.enabled must be true when ai.primary_provider is %q", AIProviderOpenrouter)
	}
	if c.VisionProvider == AIProviderOpenrouter && !c.Openrouter.Enabled {
		return fmt.Errorf("ai.openrouter.enabled must be true when ai.vision_provider is %q", AIProviderOpenrouter)
	}

	if c.shouldValidateOpenrouter() {
		if err := c.Openrouter.validate(); err != nil {
			return err
		}
	}

	if err := c.Retry.validate(); err != nil {
		return err
	}

	if c.MinResponseLength < 1 {
		return fmt.Errorf("ai.min_response_length must be at least 1, got %d", c.MinResponseLength)
	}

	if err := c.Tools.validate(); err != nil {
		return err
	}

	return nil
}

func (c *AIConfig) shouldValidateGroq() bool {
	return c.PrimaryProvider == AIProviderGroq || c.VisionProvider == AIProviderGroq || c.Groq.APIKey != ""
}

func (c *AIConfig) shouldValidateOllama() bool {
	return c.PrimaryProvider == AIProviderOllama || c.VisionProvider == AIProviderOllama || c.Ollama.Enabled
}

func (c *AIConfig) shouldValidateOpencode() bool {
	return c.PrimaryProvider == AIProviderOpencode || c.VisionProvider == AIProviderOpencode || c.Opencode.Enabled
}

func (c *AIConfig) shouldValidateOpenrouter() bool {
	return c.PrimaryProvider == AIProviderOpenrouter || c.VisionProvider == AIProviderOpenrouter || c.Openrouter.Enabled
}

func (c *GroqConfig) validate() error {
	if c.Model == "" {
		return fmt.Errorf("ai.groq.model cannot be empty")
	}
	if strings.TrimSpace(c.VisionModel) == "" {
		return fmt.Errorf("ai.groq.vision_model cannot be empty")
	}
	return nil
}

func (c *OllamaConfig) validate(requireVisionModel bool) error {
	// Ollama is optional, only validate if enabled
	if !c.Enabled {
		return nil
	}

	if c.URL == "" {
		return fmt.Errorf("ai.ollama.url is required when ollama is enabled")
	}
	if c.Model == "" {
		return fmt.Errorf("ai.ollama.model cannot be empty when ollama is enabled")
	}
	if requireVisionModel && strings.TrimSpace(c.VisionModel) == "" {
		return fmt.Errorf("ai.ollama.vision_model cannot be empty when ollama is enabled")
	}
	switch strings.ToLower(strings.TrimSpace(c.CompletionMediaTags)) {
	case "", "v0", "v1":
	default:
		return fmt.Errorf("ai.ollama.completion_media_tags must be %q or %q", "v0", "v1")
	}
	if c.CompletionBotLines < 1 {
		return fmt.Errorf("ai.ollama.completion_bot_lines must be at least 1")
	}
	return nil
}

func (c *OpencodeConfig) validate() error {
	if !c.Enabled {
		return nil
	}

	if c.BaseURL == "" {
		return fmt.Errorf("ai.opencode.base_url is required when opencode is enabled")
	}
	if c.APIKey == "" {
		return fmt.Errorf("ai.opencode.api_key is required when opencode is enabled")
	}
	if c.Model == "" {
		return fmt.Errorf("ai.opencode.model cannot be empty when opencode is enabled")
	}
	if strings.TrimSpace(c.VisionModel) == "" {
		return fmt.Errorf("ai.opencode.vision_model cannot be empty when opencode is enabled")
	}
	return nil
}

func (c *OpenrouterConfig) validate() error {
	if !c.Enabled {
		return nil
	}

	if c.BaseURL == "" {
		return fmt.Errorf("ai.openrouter.base_url is required when openrouter is enabled")
	}
	if c.APIKey == "" {
		return fmt.Errorf("ai.openrouter.api_key is required when openrouter is enabled")
	}
	if c.Model == "" {
		return fmt.Errorf("ai.openrouter.model cannot be empty when openrouter is enabled")
	}
	if strings.TrimSpace(c.VisionModel) == "" {
		return fmt.Errorf("ai.openrouter.vision_model cannot be empty when openrouter is enabled")
	}
	return nil
}

func (c *ToolsConfig) validate() error {
	if !c.Enabled {
		return nil
	}

	if c.MaxRounds < 1 {
		return fmt.Errorf("ai.tools.max_rounds must be at least 1")
	}
	if c.MaxCallsPerRound < 1 {
		return fmt.Errorf("ai.tools.max_calls_per_round must be at least 1")
	}
	if c.MaxCallsTotal < c.MaxCallsPerRound {
		return fmt.Errorf("ai.tools.max_calls_total must be greater than or equal to max_calls_per_round")
	}
	if c.Timeout <= 0 {
		return fmt.Errorf("ai.tools.timeout_ms must be positive")
	}

	if err := c.Web.validate(); err != nil {
		return err
	}

	return c.Search.validate()
}

func (c *WebFetchToolConfig) validate() error {
	if !c.Enabled {
		return nil
	}

	if len(c.AllowedSchemes) == 0 {
		return fmt.Errorf("ai.tools.web.allowed_schemes cannot be empty when the web tool is enabled")
	}
	for _, scheme := range c.AllowedSchemes {
		switch strings.ToLower(strings.TrimSpace(scheme)) {
		case "http", "https":
		default:
			return fmt.Errorf("ai.tools.web.allowed_schemes only supports http and https, got %q", scheme)
		}
	}
	if c.UserAgent == "" {
		return fmt.Errorf("ai.tools.web.user_agent cannot be empty when the web tool is enabled")
	}
	if c.MaxBytes < 1 {
		return fmt.Errorf("ai.tools.web.max_bytes must be positive")
	}
	if c.MaxCharacters < 1 {
		return fmt.Errorf("ai.tools.web.max_characters must be positive")
	}

	return nil
}

func (c *SearchToolConfig) validate() error {
	if !c.Enabled {
		return nil
	}

	if strings.TrimSpace(c.Provider) == "" {
		return fmt.Errorf("ai.tools.search.provider cannot be empty when the search tool is enabled")
	}
	if !strings.EqualFold(strings.TrimSpace(c.Provider), "searxng") {
		return fmt.Errorf("ai.tools.search.provider only supports searxng, got %q", c.Provider)
	}
	if strings.TrimSpace(c.BaseURL) == "" {
		return fmt.Errorf("ai.tools.search.base_url cannot be empty when the search tool is enabled")
	}
	parsedURL, err := url.Parse(strings.TrimSpace(c.BaseURL))
	if err != nil || parsedURL.Scheme == "" || parsedURL.Host == "" {
		return fmt.Errorf("ai.tools.search.base_url must be a valid absolute URL")
	}
	if c.UserAgent == "" {
		return fmt.Errorf("ai.tools.search.user_agent cannot be empty when the search tool is enabled")
	}
	if c.MaxResults < 1 {
		return fmt.Errorf("ai.tools.search.max_results must be positive")
	}
	if c.MaxCharacters < 1 {
		return fmt.Errorf("ai.tools.search.max_characters must be positive")
	}
	if c.SafeSearch < 0 || c.SafeSearch > 2 {
		return fmt.Errorf("ai.tools.search.safe_search must be between 0 and 2")
	}

	return nil
}

func (c *RetryConfig) validate() error {
	if c.MaxRetries < 0 {
		return fmt.Errorf("ai.retry.max_retries cannot be negative: %d", c.MaxRetries)
	}
	if c.InitialDelay <= 0 {
		return fmt.Errorf("ai.retry.initial_delay_ms must be positive: %v", c.InitialDelay)
	}
	if c.MaxDelay <= 0 {
		return fmt.Errorf("ai.retry.max_delay_ms must be positive: %v", c.MaxDelay)
	}
	if c.BackoffFactor < 1.0 {
		return fmt.Errorf("ai.retry.backoff_factor must be >= 1.0: %f", c.BackoffFactor)
	}
	if c.InitialDelay > c.MaxDelay {
		return fmt.Errorf("ai.retry.initial_delay_ms (%v) cannot be greater than max_delay_ms (%v)", c.InitialDelay, c.MaxDelay)
	}
	return nil
}

func (c *LoggingConfig) validate() error {
	validLevels := map[string]bool{
		"debug": true,
		"info":  true,
		"warn":  true,
		"error": true,
	}

	if !validLevels[strings.ToLower(c.Level)] {
		return fmt.Errorf("logging.level must be one of: debug, info, warn, error; got: %s", c.Level)
	}

	validEncodings := map[string]bool{
		"json":    true,
		"console": true,
	}

	if !validEncodings[strings.ToLower(c.Encoding)] {
		return fmt.Errorf("logging.encoding must be one of: json, console; got: %s", c.Encoding)
	}

	if c.RetentionDays < 1 {
		return fmt.Errorf("logging.retention_days must be at least 1, got: %d", c.RetentionDays)
	}

	validDBLogLevels := map[string]bool{
		"none":  true,
		"error": true,
		"warn":  true,
		"info":  true,
		"debug": true,
		"all":   true,
	}

	if !validDBLogLevels[strings.ToLower(c.DBLogLevel)] {
		return fmt.Errorf("logging.db_log_level must be one of: none, error, warn, info, debug, all; got: %s", c.DBLogLevel)
	}

	return nil
}

func (c *MemoryConfig) validate(ai *AIConfig) error {
	// Memory is optional, only validate if enabled
	if !c.Enabled {
		return nil
	}

	if c.OllamaURL == "" {
		return fmt.Errorf("memory.ollama_url is required when memory is enabled")
	}
	if c.EmbeddingModel == "" {
		return fmt.Errorf("memory.embedding_model cannot be empty when memory is enabled")
	}
	switch c.SummaryProvider {
	case SummaryProviderOllama:
		// Uses memory.ollama_url; nothing more to check.
	case SummaryProviderGroq:
		if c.SummaryAPIKey == "" && ai.Groq.APIKey == "" {
			return fmt.Errorf("memory.summary_api_key is required when memory.summary_provider is %q and ai.groq.api_key is not set", SummaryProviderGroq)
		}
	case SummaryProviderOpenrouter:
		if c.SummaryAPIKey == "" && ai.Openrouter.APIKey == "" {
			return fmt.Errorf("memory.summary_api_key is required when memory.summary_provider is %q and ai.openrouter.api_key is not set", SummaryProviderOpenrouter)
		}
	case SummaryProviderOpencode:
		if c.SummaryAPIKey == "" && ai.Opencode.APIKey == "" {
			return fmt.Errorf("memory.summary_api_key is required when memory.summary_provider is %q and ai.opencode.api_key is not set", SummaryProviderOpencode)
		}
		// The summary provider reuses ai.opencode.base_url, which is only
		// validated when opencode is enabled for chat.
		if strings.TrimSpace(ai.Opencode.BaseURL) == "" {
			return fmt.Errorf("ai.opencode.base_url is required when memory.summary_provider is %q", SummaryProviderOpencode)
		}
	case "":
		return fmt.Errorf("memory.summary_provider cannot be empty when memory is enabled")
	default:
		return fmt.Errorf("memory.summary_provider must be one of %q, %q, %q, or %q, got %q", SummaryProviderOllama, SummaryProviderGroq, SummaryProviderOpenrouter, SummaryProviderOpencode, c.SummaryProvider)
	}
	if c.SummaryModel == "" {
		return fmt.Errorf("memory.summary_model cannot be empty when memory is enabled")
	}
	if c.BufferThreshold < 1 {
		return fmt.Errorf("memory.buffer_threshold must be at least 1, got: %d", c.BufferThreshold)
	}
	if c.SummaryInterval < time.Minute {
		return fmt.Errorf("memory.summary_interval_seconds must be at least 60 seconds (1 minute)")
	}
	if c.MaxSummaryContext < 1 {
		return fmt.Errorf("memory.max_summary_context must be at least 1, got: %d", c.MaxSummaryContext)
	}

	return nil
}

func (c *EmojiConfig) validate() error {
	if c.CacheTTLMinutes < 1 {
		return fmt.Errorf("emoji.cache_ttl_minutes must be at least 1, got: %d", c.CacheTTLMinutes)
	}
	return nil
}

func (c *HoroscopeConfig) validate() error {
	// No validation needed for boolean
	return nil
}

func (c *ReengageConfig) validate() error {
	if c.CheckIntervalSeconds < 0 {
		return fmt.Errorf("reengage.check_interval_seconds cannot be negative")
	}
	if c.DefaultInactivityMinutes < 1 {
		return fmt.Errorf("reengage.default_inactivity_minutes must be at least 1")
	}
	if c.DefaultChance < 0 || c.DefaultChance > 1 {
		return fmt.Errorf("reengage.default_chance must be between 0 and 1")
	}
	return nil
}

func (c *VotesConfig) validate() error {
	if math.IsNaN(c.Probability) || c.Probability < 0 || c.Probability > 1 {
		return fmt.Errorf("votes.probability must be between 0 and 1")
	}
	if strings.TrimSpace(c.GoodEmoji) == "" || strings.TrimSpace(c.BadEmoji) == "" {
		return fmt.Errorf("votes emojis cannot be empty")
	}
	goodEmoji := strings.ReplaceAll(strings.TrimSpace(c.GoodEmoji), "\uFE0F", "")
	badEmoji := strings.ReplaceAll(strings.TrimSpace(c.BadEmoji), "\uFE0F", "")
	if goodEmoji == badEmoji {
		return fmt.Errorf("votes.good_emoji and votes.bad_emoji must be different")
	}
	return nil
}

func (c *MediaLibraryConfig) validate() error {
	if math.IsNaN(c.MinSimilarity) || math.IsInf(c.MinSimilarity, 0) || c.MinSimilarity < 0 || c.MinSimilarity > 1 {
		return fmt.Errorf("media_library.min_similarity must be between 0 and 1")
	}
	if math.IsNaN(c.MinTriggerSimilarity) || math.IsInf(c.MinTriggerSimilarity, 0) || c.MinTriggerSimilarity < 0 || c.MinTriggerSimilarity > 1 {
		return fmt.Errorf("media_library.min_trigger_similarity must be between 0 and 1")
	}
	if c.RepeatWindow < 0 || c.RepeatWindow > 200 {
		return fmt.Errorf("media_library.repeat_window must be between 0 and 200")
	}
	if c.LookupTimeoutMs < 1 {
		return fmt.Errorf("media_library.lookup_timeout_ms must be positive")
	}
	return nil
}

func (c *BotConfig) validate() error {
	if strings.TrimSpace(c.DefaultPrompt) == "" {
		return fmt.Errorf("bot.default_prompt is required")
	}
	if err := triggerwords.Validate(c.TriggerWords); err != nil {
		return fmt.Errorf("bot.trigger_words is invalid: %w", err)
	}
	return nil
}

func (c *VoiceConfig) validate() error {
	if !c.Enabled {
		return nil
	}
	if strings.TrimSpace(c.TTS.Endpoint) == "" {
		return fmt.Errorf("voice.tts.endpoint is required when voice is enabled")
	}
	if c.TTS.TimeoutMs <= 0 {
		return fmt.Errorf("voice.tts.timeout_ms must be positive")
	}
	if !(c.TTS.Temperature >= 0 && c.TTS.Temperature <= MaxTTSTemperature) {
		return fmt.Errorf("voice.tts.temperature must be from 0 to %v", MaxTTSTemperature)
	}
	if c.Audio.SampleRate <= 0 {
		return fmt.Errorf("voice.audio.sample_rate must be positive")
	}
	if c.Audio.Channels <= 0 {
		return fmt.Errorf("voice.audio.channels must be positive")
	}
	if c.ReplyGapMs < 0 || c.ReplyCooldownMs < 0 {
		return fmt.Errorf("voice.reply_gap_ms and voice.reply_cooldown_ms cannot be negative")
	}
	if c.Audio.VADSilenceMs < 0 || c.Audio.VADSpeechMinMs < 0 || c.Audio.VADMaxDurationMs < 0 {
		return fmt.Errorf("voice audio VAD timings cannot be negative")
	}
	if c.Audio.VADAmplitudeThreshold < 0 || c.Audio.VADAmplitudeThreshold > 1 {
		return fmt.Errorf("voice.audio.vad_amplitude_threshold must be between 0 and 1")
	}
	if strings.TrimSpace(c.STT.Endpoint) == "" {
		return fmt.Errorf("voice.stt.endpoint is required when voice is enabled")
	}
	if c.STT.TimeoutMs <= 0 {
		return fmt.Errorf("voice.stt.timeout_ms must be positive")
	}
	return nil
}

func (c *WebConfig) validate() error {
	if !c.Enabled {
		return nil
	}
	listen := strings.TrimSpace(c.Listen)
	if listen == "" {
		return fmt.Errorf("web.listen is required when web is enabled")
	}
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return fmt.Errorf("web.listen must be a valid host:port (%w)", err)
	}
	portNum, err := strconv.Atoi(port)
	if err != nil || portNum < 0 || portNum > 65535 {
		return fmt.Errorf("web.listen port must be between 0 and 65535, got %q", port)
	}
	for _, host := range c.AllowedHosts {
		host = strings.TrimSpace(host)
		if host == "" {
			return fmt.Errorf("web.allowed_hosts cannot contain empty values")
		}
		if strings.ContainsAny(host, "/@?#") {
			return fmt.Errorf("web.allowed_hosts entries must be bare host names or IPs (no scheme or path), got %q", host)
		}
	}
	return nil
}

// GetDelayForAttempt calculates the delay for a specific retry attempt using exponential backoff.
func (c *RetryConfig) GetDelayForAttempt(attempt int) time.Duration {
	if attempt <= 0 {
		return 0
	}

	// Calculate exponential backoff delay
	delay := float64(c.InitialDelay) * pow(c.BackoffFactor, float64(attempt-1))

	// Cap at maximum delay
	if time.Duration(delay) > c.MaxDelay {
		return c.MaxDelay
	}

	return time.Duration(delay)
}

// pow calculates base^exp for float64
func pow(base, exp float64) float64 {
	result := 1.0
	for i := 0; i < int(exp); i++ {
		result *= base
	}
	return result
}

// String returns a string representation of the retry configuration.
func (c RetryConfig) String() string {
	return fmt.Sprintf("RetryConfig{MaxRetries:%d, InitialDelay:%v, MaxDelay:%v, BackoffFactor:%.1f, RetryOnEmpty:%t, RetryOnError:%t}",
		c.MaxRetries, c.InitialDelay, c.MaxDelay, c.BackoffFactor, c.RetryOnEmpty, c.RetryOnError)
}
