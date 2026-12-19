package handlers

import (
	"context"
	"errors"
	"time"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/snowflake/v2"
	"go.uber.org/zap"

	"polynux/disgoroq/database"
	"polynux/disgoroq/logger"
	"polynux/disgoroq/voice"
)

// VoiceHandler handles Discord voice state events.
type VoiceHandler struct {
	orchestrator *voice.Orchestrator
	repo         *database.Repository
	client       *bot.Client
}

// NewVoiceHandler creates a new voice handler.
func NewVoiceHandler(orchestrator *voice.Orchestrator, repo *database.Repository, client *bot.Client) *VoiceHandler {
	return &VoiceHandler{
		orchestrator: orchestrator,
		repo:         repo,
		client:       client,
	}
}

// HandleVoiceStateUpdate handles voice state update events from Discord: auto-join, auto-leave
// and the bot's own moves. disgo runs it on the gateway's goroutine, so it must never wait on
// a later gateway event: a voice join waits for two of them.
func (h *VoiceHandler) HandleVoiceStateUpdate(e *events.GuildVoiceStateUpdate) {
	// Skip if orchestrator or repo is not initialized
	if h.orchestrator == nil || h.repo == nil {
		return
	}

	guildID := e.VoiceState.GuildID.String()
	userID := e.VoiceState.UserID.String()

	// Skip events for the bot itself
	if userID == h.client.ID().String() {
		h.handleBotVoiceStateUpdate(e)
		return
	}

	// Create a context with timeout for database operations
	dbCtx, dbCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer dbCancel()

	// Check whether the user left or moved out of our active channel.
	// This must run regardless of autojoin settings so manual sessions also auto-leave.
	h.maybeLeaveEmptyChannel(e)

	if e.Member.User.Bot {
		return
	}

	// Check if auto-join is enabled for this guild
	autoJoin := h.repo.GetVoiceAutoJoin(dbCtx, guildID)
	if !autoJoin {
		return
	}

	// Get the configured auto-join channel
	autoJoinChannel, hasChannel := h.repo.GetVoiceAutoJoinChannel(dbCtx, guildID)
	if !hasChannel || autoJoinChannel == "" {
		return
	}

	oldChannelID := channelIDStr(e.OldVoiceState.ChannelID)
	newChannelID := channelIDStr(e.VoiceState.ChannelID)

	// Check if this is an actual join/move into the configured auto-join channel.
	if e.VoiceState.ChannelID != nil && newChannelID == autoJoinChannel && oldChannelID != autoJoinChannel {
		// Check if we're not already connected
		if !h.orchestrator.IsConnected(guildID) {
			// Check if voice is enabled
			if !h.repo.GetVoiceEnabled(dbCtx, guildID) {
				return
			}

			logger.Info("Auto-joining voice channel",
				zap.String("guild_id", guildID),
				zap.String("channel_id", autoJoinChannel),
				zap.String("trigger_user_id", userID))

			// Find a text channel for fallback messages
			textChannelID := h.findDefaultTextChannel(e.VoiceState.GuildID)

			// Register the join here, so that a leave right after cancels it, and run it off
			// the gateway's goroutine: it waits for the voice events the gateway delivers. A
			// DAVE handshake can take 30+ seconds.
			joinCtx, joinCancel := context.WithTimeout(context.Background(), 60*time.Second)
			join, err := h.orchestrator.BeginJoin(joinCtx, guildID, autoJoinChannel, textChannelID)
			if err != nil {
				joinCancel()
				if !errors.Is(err, voice.ErrAlreadyConnected) {
					logger.Error("Failed to auto-join voice channel",
						zap.String("guild_id", guildID),
						zap.String("channel_id", autoJoinChannel),
						zap.Error(err))
				}
				return
			}
			go func() {
				defer joinCancel()
				switch err := join(); {
				case errors.Is(err, voice.ErrJoinCancelled):
					logger.Info("Auto-join cancelled: the bot was asked to leave during the join",
						zap.String("guild_id", guildID))
				case err != nil:
					logger.Error("Failed to auto-join voice channel",
						zap.String("guild_id", guildID),
						zap.String("channel_id", autoJoinChannel),
						zap.Error(err))
				}
			}()
		}
	}

}

// channelIDStr safely converts a channel ID pointer to string.
func channelIDStr(id *snowflake.ID) string {
	if id == nil {
		return "nil"
	}
	return id.String()
}

// handleBotVoiceStateUpdate handles voice state updates for the bot itself.
func (h *VoiceHandler) handleBotVoiceStateUpdate(e *events.GuildVoiceStateUpdate) {
	guildID := e.VoiceState.GuildID.String()
	if e.VoiceState.ChannelID != nil {
		// Someone moved the bot: disgo reconnects, and the session follows it.
		h.orchestrator.GetManager().FollowMove(guildID, e.VoiceState.ChannelID.String())
		return
	}
	logger.Info("Bot was disconnected from voice channel", zap.String("guild_id", guildID))
	if h.orchestrator.IsConnected(guildID) {
		_ = h.orchestrator.LeaveVoice(guildID)
	}
}

// maybeLeaveEmptyChannel checks if the voice channel is empty and leaves if so.
func (h *VoiceHandler) maybeLeaveEmptyChannel(e *events.GuildVoiceStateUpdate) {
	guildID := e.VoiceState.GuildID

	// The channel the bot is in, or joining: a leave during the join cancels it.
	botChannel, exists := h.orchestrator.GetManager().TargetChannel(guildID.String())
	if !exists {
		return
	}

	oldChannelID := channelIDStr(e.OldVoiceState.ChannelID)
	newChannelID := channelIDStr(e.VoiceState.ChannelID)
	if oldChannelID != botChannel || newChannelID == botChannel {
		return
	}

	humansRemaining := h.humansIn(guildID, botChannel)
	if humansRemaining > 0 {
		logger.Debug("Voice channel still has active users",
			zap.String("guild_id", guildID.String()),
			zap.String("channel_id", botChannel),
			zap.Int("humans_remaining", humansRemaining))
		return
	}

	logger.Info("Leaving empty voice channel",
		zap.String("guild_id", guildID.String()),
		zap.String("channel_id", botChannel))

	if err := h.orchestrator.LeaveVoice(guildID.String()); err != nil {
		logger.Error("Failed to leave empty voice channel",
			zap.String("guild_id", guildID.String()),
			zap.String("channel_id", botChannel),
			zap.Error(err))
	}
}

// humansIn counts the people, bots aside, in a voice channel of the guild.
func (h *VoiceHandler) humansIn(guildID snowflake.ID, channelID string) int {
	humans := 0
	for state := range h.client.Caches.VoiceStates(guildID) {
		if state.ChannelID == nil || state.ChannelID.String() != channelID {
			continue
		}
		if state.UserID == h.client.ID() {
			continue
		}
		if member, ok := h.client.Caches.Member(guildID, state.UserID); ok && member.User.Bot {
			continue
		}
		humans++
	}
	return humans
}

// findDefaultTextChannel finds a suitable text channel for fallback messages.
func (h *VoiceHandler) findDefaultTextChannel(guildID snowflake.ID) string {
	channels, err := h.client.Rest.GetGuildChannels(guildID)
	if err != nil {
		return ""
	}

	// Look for the first text channel
	for _, channel := range channels {
		if channel.Type() == discord.ChannelTypeGuildText {
			return channel.ID().String()
		}
	}

	return ""
}

// HandleVoiceServerUpdate handles voice server update events.
// Note: We do NOT forward this to VoiceManager because:
// 1. Disgo's VoiceManager already receives these events from the gateway
// 2. Forwarding causes "voice gateway already connected" errors
// 3. Reconnection logic is handled internally by disgo
func (h *VoiceHandler) HandleVoiceServerUpdate(e *events.VoiceServerUpdate) {
	// No-op - disgo handles VoiceServerUpdate internally
	// Forwarding causes duplicate connection attempts
}
