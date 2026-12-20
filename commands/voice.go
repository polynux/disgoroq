package commands

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/omit"
	"github.com/disgoorg/snowflake/v2"
	"go.uber.org/zap"

	"polynux/disgoroq/config"
	appcontext "polynux/disgoroq/context"
	"polynux/disgoroq/database"
	"polynux/disgoroq/logger"
	"polynux/disgoroq/voice"
)

// VoiceCommands contains the dependencies for voice commands.
type VoiceCommands struct {
	repo         *database.Repository
	orchestrator *voice.Orchestrator
	client       *bot.Client
	runtime      *config.Runtime
}

// NewVoiceCommands creates a new VoiceCommands instance.
func NewVoiceCommands(repo *database.Repository, orchestrator *voice.Orchestrator, client *bot.Client, cfgRuntime *config.Runtime) *VoiceCommands {
	return &VoiceCommands{
		repo:         repo,
		orchestrator: orchestrator,
		client:       client,
		runtime:      cfgRuntime,
	}
}

func (vc *VoiceCommands) defaultVoicePrompt() string {
	cfg := vc.runtime.Current()
	if cfg.Voice.VoiceSystemPrompt != "" {
		return cfg.Voice.VoiceSystemPrompt
	}
	return cfg.Bot.DefaultPrompt
}

// RegisterVoiceCommands registers all voice-related slash commands.
func RegisterVoiceCommands(registry *Registry, voiceCmds *VoiceCommands) {
	if voiceCmds == nil {
		logger.Info("Voice commands not registered - voice orchestrator is nil")
		return
	}

	perms := discord.PermissionManageMessages

	// Main voice command with subcommands
	registry.AddCommand(
		discord.SlashCommandCreate{
			Name:        "voice",
			Description: "Voice chat commands",
			Options: []discord.ApplicationCommandOption{
				discord.ApplicationCommandOptionSubCommand{
					Name:        "join",
					Description: "Join your current voice channel",
				},
				discord.ApplicationCommandOptionSubCommand{
					Name:        "leave",
					Description: "Leave the current voice channel",
				},
				discord.ApplicationCommandOptionSubCommand{
					Name:        "status",
					Description: "Show voice chat status",
				},
				discord.ApplicationCommandOptionSubCommand{
					Name:        "enable",
					Description: "Enable voice chat for this server",
				},
				discord.ApplicationCommandOptionSubCommand{
					Name:        "disable",
					Description: "Disable voice chat for this server",
				},
				discord.ApplicationCommandOptionSubCommand{
					Name:        "voix",
					Description: "Voir ou choisir la voix du bot sur ce serveur",
					Options: []discord.ApplicationCommandOption{
						discord.ApplicationCommandOptionString{
							Name:         "nom",
							Description:  "La voix à utiliser (vide : voir la voix actuelle et la liste)",
							Autocomplete: true,
							MaxLength:    ptr(voiceNameMaxLength),
						},
					},
				},
				discord.ApplicationCommandOptionSubCommandGroup{
					Name:        "autojoin",
					Description: "Configure auto-join settings",
					Options: []discord.ApplicationCommandOptionSubCommand{
						{
							Name:        "enable",
							Description: "Enable auto-join for this voice channel",
							Options: []discord.ApplicationCommandOption{
								discord.ApplicationCommandOptionChannel{
									Name:        "channel",
									Description: "The voice channel to auto-join",
									Required:    true,
									ChannelTypes: []discord.ChannelType{
										discord.ChannelTypeGuildVoice,
									},
								},
							},
						},
						{
							Name:        "disable",
							Description: "Disable auto-join",
						},
						{
							Name:        "status",
							Description: "Show current auto-join settings",
						},
					},
				},
				discord.ApplicationCommandOptionSubCommandGroup{
					Name:        "prompt",
					Description: "Manage the voice system prompt",
					Options: []discord.ApplicationCommandOptionSubCommand{
						{
							Name:        "see",
							Description: "View the current voice prompt",
						},
						{
							Name:        "append",
							Description: "Append text to the current voice prompt",
							Options: []discord.ApplicationCommandOption{
								discord.ApplicationCommandOptionString{
									Name:        "text",
									Description: "Text to append to the voice prompt",
									Required:    true,
									MaxLength:   ptr(promptInlineMaxLength),
								},
							},
						},
						{
							Name:        "set",
							Description: "Set a custom voice prompt",
							Options: []discord.ApplicationCommandOption{
								discord.ApplicationCommandOptionString{
									Name:        "prompt",
									Description: "The custom prompt for voice",
									Required:    true,
									MaxLength:   ptr(promptInlineMaxLength),
								},
							},
						},
						{
							Name:        "file",
							Description: "Upload a .txt or .md file as the custom voice prompt",
							Options: []discord.ApplicationCommandOption{
								discord.ApplicationCommandOptionAttachment{
									Name:        "file",
									Description: "A UTF-8 .txt or .md prompt file",
									Required:    true,
								},
							},
						},
						{
							Name:        "reset",
							Description: "Reset to the default voice prompt",
						},
					},
				},
			},
			DefaultMemberPermissions: omit.NewPtr(perms),
		},
		voiceCmds.voiceHandler(),
	)
	registry.AddAutocomplete("voice", voiceCmds.voiceAutocomplete)
}

// voiceHandler returns the main voice command handler.
func (vc *VoiceCommands) voiceHandler() func(e *events.ApplicationCommandInteractionCreate) {
	return func(e *events.ApplicationCommandInteractionCreate) {
		// Check if orchestrator is available
		if vc.orchestrator == nil {
			vc.respondError(e, "Voice chat is not available")
			return
		}

		data := e.SlashCommandInteractionData()

		// Check for subcommand group first
		if data.SubCommandGroupName != nil {
			switch *data.SubCommandGroupName {
			case "autojoin":
				if data.SubCommandName == nil {
					vc.respondError(e, "No autojoin subcommand specified")
					return
				}
				vc.handleAutojoin(e, *data.SubCommandName)
				return
			case "prompt":
				if data.SubCommandName == nil {
					vc.respondError(e, "No prompt subcommand specified")
					return
				}
				vc.handlePrompt(e, *data.SubCommandName)
				return
			}
		}

		// Handle regular subcommands
		subcommand := ""
		if data.SubCommandName != nil {
			subcommand = *data.SubCommandName
		}

		switch subcommand {
		case "join":
			vc.handleJoin(e)
		case "leave":
			vc.handleLeave(e)
		case "status":
			vc.handleStatus(e)
		case "enable":
			vc.handleEnable(e)
		case "disable":
			vc.handleDisable(e)
		case "voix":
			vc.handleVoix(e)
		default:
			vc.respondError(e, "Unknown subcommand: "+subcommand)
		}
	}
}

// handleJoin handles the /voice join command.
func (vc *VoiceCommands) handleJoin(e *events.ApplicationCommandInteractionCreate) {
	guildID := e.GuildID()
	if guildID == nil {
		vc.respondError(e, "This command can only be used in a guild")
		return
	}
	guildIDStr := guildID.String()
	ctx, cancel := appcontext.Command()
	defer cancel()
	if !vc.repo.GetVoiceEnabled(ctx, guildIDStr) {
		vc.respondError(e, "Voice chat is disabled for this server. Use `/voice enable` first.")
		return
	}

	// Check if already connected
	if vc.orchestrator.IsConnected(guildIDStr) {
		vc.respond(e, "🔊 I'm already in a voice channel! Use `/voice leave` first.")
		return
	}

	// Get member from interaction
	member := e.Member()
	if member == nil {
		vc.respondError(e, "Could not get your user info. Try using `/voice autojoin enable` instead.")
		return
	}

	// Try to get voice state from cache
	voiceState, ok := vc.client.Caches.VoiceState(*guildID, member.User.ID)
	if !ok || voiceState.ChannelID == nil {
		vc.respond(e, "❌ You're not in a voice channel. Join one first, or use `/voice autojoin enable` to set a specific channel.")
		return
	}

	channelID := voiceState.ChannelID.String()

	// Use the channel where the command was invoked for text messages
	textChannelID := e.Channel().ID().String()

	// Get channel name for response
	channelName := "the voice channel"
	ch, err := vc.client.Rest.GetChannel(*voiceState.ChannelID)
	if err == nil && ch != nil {
		channelName = ch.Name()
	}

	// Acknowledge the interaction immediately (Discord has 3s timeout)
	if err := e.DeferCreateMessage(false); err != nil {
		logger.Error("Failed to defer interaction", zap.Error(err))
		return
	}

	// Send initial status
	_, _ = vc.client.Rest.CreateFollowupMessage(e.ApplicationID(), e.Token(), discord.MessageCreate{
		Content: fmt.Sprintf("🔊 Connecting to **%s**...", channelName),
	})

	// Register the join now, so that a /voice leave right after cancels it, and do it
	// asynchronously, with a longer timeout (a DAVE handshake can take time).
	joinCtx, joinCancel := context.WithTimeout(context.Background(), 120*time.Second)
	join, joinErr := vc.orchestrator.BeginJoin(joinCtx, guildIDStr, channelID, textChannelID)
	go func() {
		defer joinCancel()

		err := joinErr
		if err == nil {
			err = join()
		}
		if errors.Is(err, voice.ErrJoinCancelled) {
			_, _ = vc.client.Rest.CreateFollowupMessage(e.ApplicationID(), e.Token(), discord.MessageCreate{
				Content: "🔇 Connexion annulée : on m'a demandé de quitter le vocal.",
			})
			return
		}
		if err != nil {
			logger.Error("Failed to join voice channel",
				zap.String("guild_id", guildIDStr),
				zap.String("channel_id", channelID),
				zap.Error(err))

			// Send error followup
			_, _ = vc.client.Rest.CreateFollowupMessage(e.ApplicationID(), e.Token(), discord.MessageCreate{
				Content: fmt.Sprintf("❌ Failed to join voice channel: %s", err.Error()),
			})
			return
		}

		// Send success followup
		_, _ = vc.client.Rest.CreateFollowupMessage(e.ApplicationID(), e.Token(), discord.MessageCreate{
			Content: fmt.Sprintf("🔊 Joined **%s**! I'll listen and respond when you speak.", channelName),
		})
	}()
}

// handleLeave handles the /voice leave command.
func (vc *VoiceCommands) handleLeave(e *events.ApplicationCommandInteractionCreate) {
	guildID := e.GuildID()
	if guildID == nil {
		vc.respondError(e, "This command can only be used in a guild")
		return
	}
	guildIDStr := guildID.String()

	if _, inOrJoining := vc.orchestrator.GetManager().TargetChannel(guildIDStr); !inOrJoining {
		vc.respond(e, "🔇 I'm not in a voice channel.")
		return
	}

	// Defer the interaction to avoid 3s timeout (LeaveVoice can block on connection close)
	if err := e.DeferCreateMessage(false); err != nil {
		logger.Error("Failed to defer interaction", zap.Error(err))
		return
	}

	// Process leave asynchronously
	go func() {
		err := vc.orchestrator.LeaveVoice(guildIDStr)
		if err != nil {
			logger.Error("Failed to leave voice channel",
				zap.String("guild_id", guildIDStr),
				zap.Error(err))
			_, _ = vc.client.Rest.CreateFollowupMessage(e.ApplicationID(), e.Token(), discord.MessageCreate{
				Content: "❌ Failed to leave voice channel: " + err.Error(),
			})
			return
		}

		_, _ = vc.client.Rest.CreateFollowupMessage(e.ApplicationID(), e.Token(), discord.MessageCreate{
			Content: "👋 Left the voice channel. See you next time!",
		})
	}()
}

// handleStatus handles the /voice status command.
func (vc *VoiceCommands) handleStatus(e *events.ApplicationCommandInteractionCreate) {
	ctx, cancel := appcontext.Command()
	defer cancel()
	guildID := e.GuildID()
	if guildID == nil {
		vc.respondError(e, "This command can only be used in a guild")
		return
	}
	guildIDStr := guildID.String()

	// Get voice settings
	enabled := vc.repo.GetVoiceEnabled(ctx, guildIDStr)
	autoJoin := vc.repo.GetVoiceAutoJoin(ctx, guildIDStr)
	autoJoinChannel, hasAutoJoinChannel := vc.repo.GetVoiceAutoJoinChannel(ctx, guildIDStr)

	// Check current connection
	connected := vc.orchestrator.IsConnected(guildIDStr)
	state := vc.orchestrator.GetState(guildIDStr)

	// Build status message
	status := "**Voice Chat Status**\n\n"
	status += fmt.Sprintf("• Voice Enabled: %s\n", boolEmoji(enabled))
	status += fmt.Sprintf("• Connected: %s\n", boolEmoji(connected))
	status += fmt.Sprintf("• Voix : %s\n", voiceLabel(vc.orchestrator.GuildVoice(ctx, guildIDStr), vc.orchestrator.DefaultVoice()))

	if connected {
		status += fmt.Sprintf("• State: %s\n", state.String())

		// Get current voice channel
		manager := vc.orchestrator.GetManager()
		if voiceChannel, exists := manager.ChannelID(guildIDStr); exists {
			channelID, err := snowflake.Parse(voiceChannel)
			if err == nil {
				channel, err := vc.client.Rest.GetChannel(channelID)
				if err == nil && channel != nil {
					status += fmt.Sprintf("• Channel: %s\n", channel.Name())
				}
			}
		}
	}

	status += fmt.Sprintf("• Auto-Join: %s\n", boolEmoji(autoJoin))
	if hasAutoJoinChannel && autoJoinChannel != "" {
		channelID, err := snowflake.Parse(autoJoinChannel)
		if err == nil {
			channel, err := vc.client.Rest.GetChannel(channelID)
			if err == nil && channel != nil {
				status += fmt.Sprintf("• Auto-Join Channel: %s\n", channel.Name())
			}
		}
	}

	vc.respond(e, status)
}

// handleAutojoin handles autojoin subcommands.
func (vc *VoiceCommands) handleAutojoin(e *events.ApplicationCommandInteractionCreate, subcommand string) {
	ctx, cancel := appcontext.Command()
	defer cancel()
	guildID := e.GuildID()
	if guildID == nil {
		vc.respondError(e, "This command can only be used in a guild")
		return
	}
	guildIDStr := guildID.String()

	switch subcommand {
	case "enable":
		// Get the channel from the command option
		data := e.SlashCommandInteractionData()
		channel := data.Channel("channel")

		ctx, cancel := appcontext.Command()
		defer cancel()
		if err := vc.repo.SetVoiceAutoJoin(ctx, guildIDStr, true); err != nil {
			vc.respondError(e, "Failed to enable auto-join")
			return
		}
		if err := vc.repo.SetVoiceAutoJoinChannel(ctx, guildIDStr, channel.ID.String()); err != nil {
			vc.respondError(e, "Failed to set auto-join channel")
			return
		}

		ch, err := vc.client.Rest.GetChannel(channel.ID)
		channelName := "this channel"
		if err == nil && ch != nil {
			channelName = ch.Name()
		}

		vc.respond(e, fmt.Sprintf("✅ Auto-join enabled for **%s**! I'll automatically join when someone enters.", channelName))

	case "disable":
		if err := vc.repo.SetVoiceAutoJoin(ctx, guildIDStr, false); err != nil {
			vc.respondError(e, "Failed to disable auto-join")
			return
		}
		vc.respond(e, "✅ Auto-join disabled.")

	case "status":
		autoJoin := vc.repo.GetVoiceAutoJoin(ctx, guildIDStr)
		autoJoinChannel, hasChannel := vc.repo.GetVoiceAutoJoinChannel(ctx, guildIDStr)

		status := fmt.Sprintf("**Auto-Join Status**\n• Enabled: %s\n", boolEmoji(autoJoin))
		if hasChannel && autoJoinChannel != "" {
			channelID, err := snowflake.Parse(autoJoinChannel)
			if err == nil {
				channel, err := vc.client.Rest.GetChannel(channelID)
				if err == nil && channel != nil {
					status += fmt.Sprintf("• Channel: %s\n", channel.Name())
				}
			}
		}

		vc.respond(e, status)

	default:
		vc.respondError(e, "Unknown autojoin subcommand: "+subcommand)
	}
}

// handleEnable handles the /voice enable command.
func (vc *VoiceCommands) handleEnable(e *events.ApplicationCommandInteractionCreate) {
	ctx, cancel := appcontext.Command()
	defer cancel()
	guildID := e.GuildID()
	if guildID == nil {
		vc.respondError(e, "This command can only be used in a guild")
		return
	}

	if err := vc.repo.SetVoiceEnabled(ctx, guildID.String(), true); err != nil {
		vc.respondError(e, "Failed to enable voice chat")
		return
	}

	vc.respond(e, "✅ Voice chat enabled for this server!")
}

// handleDisable handles the /voice disable command.
func (vc *VoiceCommands) handleDisable(e *events.ApplicationCommandInteractionCreate) {
	ctx, cancel := appcontext.Command()
	defer cancel()
	guildID := e.GuildID()
	if guildID == nil {
		vc.respondError(e, "This command can only be used in a guild")
		return
	}
	guildIDStr := guildID.String()

	// Leave the voice channel the bot is in, or cancel its join
	if _, inOrJoining := vc.orchestrator.GetManager().TargetChannel(guildIDStr); inOrJoining {
		_ = vc.orchestrator.LeaveVoice(guildIDStr)
	}

	if err := vc.repo.SetVoiceEnabled(ctx, guildIDStr, false); err != nil {
		vc.respondError(e, "Failed to disable voice chat")
		return
	}

	vc.respond(e, "✅ Voice chat disabled for this server.")
}

// voiceListTimeout bounds the wait for the engine's voices: Discord wants an answer within 3 s.
const voiceListTimeout = 2 * time.Second

// voiceNameMaxLength bounds a voice name typed in /voice voix, which a refusal repeats.
const voiceNameMaxLength = 64

// handleVoix handles /voice voix: without a name, the server's voice and the ones to choose
// from; with one, that voice for the server.
func (vc *VoiceCommands) handleVoix(e *events.ApplicationCommandInteractionCreate) {
	guildID := e.GuildID()
	if guildID == nil {
		vc.respondError(e, "Cette commande ne marche que sur un serveur.")
		return
	}
	guildIDStr := guildID.String()
	listCtx, cancelList := context.WithTimeout(context.Background(), voiceListTimeout)
	voices, defaultVoice, err := vc.orchestrator.EngineVoices(listCtx)
	cancelList()
	if err != nil {
		logger.Warn("Voice engine did not list its voices", zap.Error(err))
		vc.respondError(e, "Le moteur vocal ne répond pas : je ne peux pas lister ses voix.")
		return
	}

	ctx, cancel := appcontext.Command()
	defer cancel()
	name, given := e.SlashCommandInteractionData().OptString("nom")
	if !given {
		current := vc.orchestrator.GuildVoice(ctx, guildIDStr)
		if current == "" {
			current = defaultVoice
		}
		vc.respond(e, fmt.Sprintf("🔊 Voix du serveur : **%s**\nVoix disponibles : %s",
			voiceLabel(current, defaultVoice), voiceList(voices, defaultVoice)))
		return
	}
	store, ok := voiceChoice(name, defaultVoice, voices)
	if !ok {
		vc.respondError(e, fmt.Sprintf("Je ne connais pas la voix « %s ». Voix disponibles : %s",
			strings.TrimSpace(name), voiceList(voices, defaultVoice)))
		return
	}
	if store == "" {
		err = vc.repo.DeleteGuildSetting(ctx, guildIDStr, "voice_tts_voice")
	} else {
		err = vc.repo.SetVoiceTTSVoice(ctx, guildIDStr, store)
	}
	if err != nil {
		logger.Error("Failed to save the server's voice", zap.String("guild_id", guildIDStr), zap.Error(err))
		vc.respondError(e, "Je n'ai pas pu enregistrer la voix.")
		return
	}
	// In a call, the new voice gets ready now rather than on the next reply.
	go vc.orchestrator.VoiceChanged(guildIDStr)
	chosen := store
	if chosen == "" {
		chosen = defaultVoice
	}
	vc.respond(e, fmt.Sprintf("✅ Voix du serveur : **%s**", voiceLabel(chosen, defaultVoice)))
}

// voiceAutocomplete suggests the engine's voices for /voice voix.
func (vc *VoiceCommands) voiceAutocomplete(e *events.AutocompleteInteractionCreate) {
	var choices []discord.AutocompleteChoice
	if vc.orchestrator != nil {
		ctx, cancel := context.WithTimeout(context.Background(), voiceListTimeout)
		defer cancel()
		voices, defaultVoice, err := vc.orchestrator.EngineVoices(ctx)
		if err != nil {
			logger.Warn("Voice engine did not list its voices", zap.Error(err))
		}
		choices = voiceSuggestions(voices, e.Data.String("nom"), defaultVoice)
	}
	if err := e.AutocompleteResult(choices); err != nil {
		logger.Error("Failed to answer voice autocomplete", zap.Error(err))
	}
}

// maxAutocompleteChoices is the most suggestions Discord shows; a voice list names as many.
const maxAutocompleteChoices = 25

// voiceChoice checks a voice name against the engine's voices. It returns the name to store,
// or "" for the default voice, which needs no setting; false for a voice the engine lacks.
func voiceChoice(name, defaultVoice string, voices []string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" || !slices.Contains(voices, name) {
		return "", false
	}
	if name == defaultVoice {
		return "", true
	}
	return name, true
}

// voiceSuggestions lists the voices whose name holds typed, in any case, the default marked.
func voiceSuggestions(voices []string, typed, defaultVoice string) []discord.AutocompleteChoice {
	typed = strings.ToLower(strings.TrimSpace(typed))
	choices := []discord.AutocompleteChoice{}
	for _, voice := range voices {
		if len(choices) == maxAutocompleteChoices {
			break
		}
		if strings.Contains(strings.ToLower(voice), typed) {
			choices = append(choices, discord.AutocompleteChoiceString{
				Name:  voiceLabel(voice, defaultVoice),
				Value: voice,
			})
		}
	}
	return choices
}

// voiceLabel names a voice for people, the default one marked; no voice at all is the engine's.
func voiceLabel(voice, defaultVoice string) string {
	switch {
	case voice == "":
		return "celle du moteur vocal"
	case voice == defaultVoice:
		return voice + " (par défaut)"
	default:
		return voice
	}
}

// voiceList names the voices to choose from, in one line that fits a Discord message.
func voiceList(voices []string, defaultVoice string) string {
	if len(voices) == 0 {
		return "aucune"
	}
	labels := make([]string, 0, min(len(voices), maxAutocompleteChoices)+1)
	for _, voice := range voices[:min(len(voices), maxAutocompleteChoices)] {
		labels = append(labels, voiceLabel(voice, defaultVoice))
	}
	if len(voices) > maxAutocompleteChoices {
		labels = append(labels, fmt.Sprintf("et %d autres", len(voices)-maxAutocompleteChoices))
	}
	return strings.Join(labels, ", ")
}

// Helper functions

func (vc *VoiceCommands) respond(e *events.ApplicationCommandInteractionCreate, content string) {
	err := e.CreateMessage(discord.MessageCreate{
		Content:         content,
		AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}},
	})
	if err != nil {
		logger.Error("Failed to respond to interaction", zap.Error(err))
	}
}

func (vc *VoiceCommands) respondError(e *events.ApplicationCommandInteractionCreate, message string) {
	err := e.CreateMessage(discord.MessageCreate{
		Content:         "❌ " + message,
		Flags:           discord.MessageFlagEphemeral,
		AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}},
	})
	if err != nil {
		logger.Error("Failed to respond with error", zap.Error(err))
	}
}

func boolEmoji(b bool) string {
	if b {
		return "✅"
	}
	return "❌"
}

// findTextChannel finds a suitable text channel for fallback messages.
func (vc *VoiceCommands) findTextChannel(guildID snowflake.ID) string {
	channels, err := vc.client.Rest.GetGuildChannels(guildID)
	if err != nil {
		return ""
	}

	for _, channel := range channels {
		if channel.Type() == discord.ChannelTypeGuildText {
			return channel.ID().String()
		}
	}
	return ""
}

// handlePrompt handles the /voice prompt subcommands.
func (vc *VoiceCommands) handlePrompt(e *events.ApplicationCommandInteractionCreate, subcommand string) {
	ctx, cancel := appcontext.Command()
	defer cancel()
	guildID := e.GuildID()
	if guildID == nil {
		vc.respondError(e, "This command can only be used in a guild")
		return
	}
	guildIDStr := guildID.String()

	switch subcommand {
	case "see":
		vc.handlePromptSee(e, ctx, guildIDStr)
	case "append":
		vc.handlePromptAppend(e, ctx, guildIDStr)
	case "set":
		vc.handlePromptSet(e, ctx, guildIDStr)
	case "file":
		vc.handlePromptFile(e, ctx, guildIDStr)
	case "reset":
		vc.handlePromptReset(e, ctx, guildIDStr)
	default:
		vc.respondError(e, "Unknown prompt subcommand: "+subcommand)
	}
}

// handlePromptSee shows the current voice prompt.
func (vc *VoiceCommands) handlePromptSee(e *events.ApplicationCommandInteractionCreate, ctx context.Context, guildID string) {
	prompt, hasCustom := vc.repo.GetVoicePrompt(ctx, guildID)

	if !hasCustom {
		prompt = vc.defaultVoicePrompt()
	}

	title := "Current voice prompt"
	if !hasCustom {
		title = "Current voice prompt (default)"
	}

	sendPaginatedPrompt(e, title, prompt)
}

// handlePromptAppend appends text to the current voice prompt.
func (vc *VoiceCommands) handlePromptAppend(e *events.ApplicationCommandInteractionCreate, ctx context.Context, guildID string) {
	data := e.SlashCommandInteractionData()
	textToAppend := data.String("text")

	currentPrompt, hasCustom := vc.repo.GetVoicePrompt(ctx, guildID)
	if !hasCustom {
		currentPrompt = vc.defaultVoicePrompt()
	}

	newPrompt := currentPrompt + "\n" + textToAppend

	err := vc.repo.SetGuildSetting(ctx, guildID, "voice_prompt", newPrompt)
	if err != nil {
		vc.respondError(e, "Failed to update voice prompt: "+err.Error())
		return
	}

	vc.respond(e, buildPromptStoredMessage("Voice prompt", "updated", "/voice prompt see", newPrompt))
}

// handlePromptSet sets a custom voice prompt.
func (vc *VoiceCommands) handlePromptSet(e *events.ApplicationCommandInteractionCreate, ctx context.Context, guildID string) {
	data := e.SlashCommandInteractionData()
	customPrompt := data.String("prompt")

	err := vc.repo.SetGuildSetting(ctx, guildID, "voice_prompt", customPrompt)
	if err != nil {
		vc.respondError(e, "Failed to set voice prompt: "+err.Error())
		return
	}

	vc.respond(e, buildPromptStoredMessage("Voice prompt", "set", "/voice prompt see", customPrompt))
}

// handlePromptFile sets a custom voice prompt from an uploaded file.
func (vc *VoiceCommands) handlePromptFile(e *events.ApplicationCommandInteractionCreate, ctx context.Context, guildID string) {
	data := e.SlashCommandInteractionData()
	attachment, ok := data.OptAttachment("file")
	if !ok {
		vc.respondError(e, "Failed to set voice prompt: no file provided")
		return
	}

	customPrompt, err := readPromptAttachment(ctx, attachment)
	if err != nil {
		vc.respondError(e, "Failed to set voice prompt: "+err.Error())
		return
	}

	err = vc.repo.SetGuildSetting(ctx, guildID, "voice_prompt", customPrompt)
	if err != nil {
		vc.respondError(e, "Failed to set voice prompt: "+err.Error())
		return
	}

	vc.respond(e, buildPromptStoredMessage("Voice prompt", "set", "/voice prompt see", customPrompt))
}

// handlePromptReset resets the voice prompt to default.
func (vc *VoiceCommands) handlePromptReset(e *events.ApplicationCommandInteractionCreate, ctx context.Context, guildID string) {
	err := vc.repo.DeleteGuildSetting(ctx, guildID, "voice_prompt")
	if err != nil {
		vc.respondError(e, "Failed to reset voice prompt: "+err.Error())
		return
	}

	vc.respond(e, buildPromptResetMessage("Voice prompt", "/voice prompt see"))
}
