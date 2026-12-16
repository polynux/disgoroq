package ai

import "polynux/disgoroq/config"

// ServiceConfigFromAppConfig maps the ai: section of config.yaml to a ServiceConfig. Runtime
// dependencies (AttachmentCache, MediaResolver) are left for the caller to set.
func ServiceConfigFromAppConfig(cfg config.AIConfig) ServiceConfig {
	return ServiceConfig{
		PrimaryProvider:             cfg.PrimaryProvider,
		VisionProvider:              cfg.VisionProvider,
		GroqAPIKey:                  cfg.Groq.APIKey,
		GroqModel:                   cfg.Groq.Model,
		GroqVisionModel:             cfg.Groq.VisionModel,
		GroqThinkingEnabled:         cfg.Groq.ThinkingEnabled,
		OllamaEnabled:               cfg.Ollama.Enabled,
		OllamaURL:                   cfg.Ollama.URL,
		OllamaModel:                 cfg.Ollama.Model,
		OllamaVisionModel:           cfg.Ollama.VisionModel,
		OllamaThinkingEnabled:       cfg.Ollama.ThinkingEnabled,
		OllamaCompletion:            cfg.Ollama.Completion,
		OllamaCompletionSpeaker:     cfg.Ollama.CompletionSpeaker,
		OllamaCompletionPromptChars: cfg.Ollama.CompletionPromptChars,
		OllamaCompletionBotLines:    cfg.Ollama.CompletionBotLines,
		OllamaCompletionMediaTags:   cfg.Ollama.CompletionMediaTags,
		OpencodeEnabled:             cfg.Opencode.Enabled,
		OpencodeBaseURL:             cfg.Opencode.BaseURL,
		OpencodeAPIKey:              cfg.Opencode.APIKey,
		OpencodeModel:               cfg.Opencode.Model,
		OpencodeVisionModel:         cfg.Opencode.VisionModel,
		OpencodeThinkingEnabled:     cfg.Opencode.ThinkingEnabled,
		OpenrouterEnabled:           cfg.Openrouter.Enabled,
		OpenrouterBaseURL:           cfg.Openrouter.BaseURL,
		OpenrouterAPIKey:            cfg.Openrouter.APIKey,
		OpenrouterModel:             cfg.Openrouter.Model,
		OpenrouterVisionModel:       cfg.Openrouter.VisionModel,
		OpenrouterThinkingEnabled:   cfg.Openrouter.ThinkingEnabled,
		RetryConfig: RetryConfig{
			MaxRetries:    cfg.Retry.MaxRetries,
			InitialDelay:  cfg.Retry.InitialDelay,
			MaxDelay:      cfg.Retry.MaxDelay,
			BackoffFactor: cfg.Retry.BackoffFactor,
			RetryOnEmpty:  cfg.Retry.RetryOnEmpty,
			RetryOnError:  cfg.Retry.RetryOnError,
		},
		MinResponseLength: cfg.MinResponseLength,
		FallbackEnabled:   cfg.FallbackEnabled,
		FallbackOrder:     append([]string(nil), cfg.FallbackOrder...),
		ToolConfig: ToolRuntimeConfig{
			Enabled:          cfg.Tools.Enabled,
			MaxRounds:        cfg.Tools.MaxRounds,
			MaxCallsPerRound: cfg.Tools.MaxCallsPerRound,
			MaxCallsTotal:    cfg.Tools.MaxCallsTotal,
			Timeout:          cfg.Tools.Timeout,
			Web: WebToolConfig{
				Enabled:              cfg.Tools.Web.Enabled,
				AllowedSchemes:       append([]string(nil), cfg.Tools.Web.AllowedSchemes...),
				UserAgent:            cfg.Tools.Web.UserAgent,
				MaxBytes:             cfg.Tools.Web.MaxBytes,
				MaxCharacters:        cfg.Tools.Web.MaxCharacters,
				AllowPrivateNetworks: cfg.Tools.Web.AllowPrivateNetworks,
			},
			Search: SearchToolConfig{
				Enabled:         cfg.Tools.Search.Enabled,
				Provider:        cfg.Tools.Search.Provider,
				BaseURL:         cfg.Tools.Search.BaseURL,
				UserAgent:       cfg.Tools.Search.UserAgent,
				MaxResults:      cfg.Tools.Search.MaxResults,
				MaxCharacters:   cfg.Tools.Search.MaxCharacters,
				DefaultLanguage: cfg.Tools.Search.DefaultLanguage,
				SafeSearch:      cfg.Tools.Search.SafeSearch,
			},
		},
	}
}
