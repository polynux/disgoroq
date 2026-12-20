package commands

import (
	stdcontext "context"
	"fmt"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/omit"
	"github.com/disgoorg/snowflake/v2"
	"go.uber.org/zap"

	"polynux/disgoroq/logger"
)

type Registry struct {
	client   *bot.Client
	commands []discord.ApplicationCommandCreate
	handlers map[string]func(e *events.ApplicationCommandInteractionCreate)
	// autocompletes answer the options a command marked Autocomplete, by command name.
	autocompletes map[string]func(e *events.AutocompleteInteractionCreate)
	local         bool
	devGuilds     []snowflake.ID
	// required holds the permission a command asked for; the registry checks it itself.
	required map[string]discord.Permissions
	// admins may use every command on every server (discord.admin_user_ids).
	admins map[snowflake.ID]struct{}
}

// deniedMessage answers a member who may not use a command.
const deniedMessage = "Tu n'as pas la permission d'utiliser cette commande."

func NewRegistry(client *bot.Client, local bool, devGuildIDs, adminUserIDs []string) (*Registry, error) {
	registry := &Registry{
		client:        client,
		commands:      make([]discord.ApplicationCommandCreate, 0),
		handlers:      make(map[string]func(e *events.ApplicationCommandInteractionCreate)),
		autocompletes: make(map[string]func(e *events.AutocompleteInteractionCreate)),
		local:         local,
		devGuilds:     make([]snowflake.ID, 0, len(devGuildIDs)),
		required:      make(map[string]discord.Permissions),
		admins:        make(map[snowflake.ID]struct{}, len(adminUserIDs)),
	}

	for _, userID := range adminUserIDs {
		parsed, err := snowflake.Parse(userID)
		if err != nil {
			return nil, fmt.Errorf("invalid discord.admin_user_ids entry %q: %w", userID, err)
		}
		registry.admins[parsed] = struct{}{}
	}

	for _, guildID := range devGuildIDs {
		parsed, err := snowflake.Parse(guildID)
		if err != nil {
			return nil, fmt.Errorf("invalid discord.dev_guild_ids entry %q: %w", guildID, err)
		}
		registry.devGuilds = append(registry.devGuilds, parsed)
	}

	return registry, nil
}

// AddCommand registers cmd. Its DefaultMemberPermissions becomes a check the registry makes
// when the command is used, and Discord shows the command to everyone: Discord cannot let one
// user through its own check, and the admins must reach every command on every server.
func (r *Registry) AddCommand(cmd discord.ApplicationCommandCreate, handler func(e *events.ApplicationCommandInteractionCreate)) {
	name := ""
	var required omit.Omit[*discord.Permissions]
	switch c := cmd.(type) {
	case discord.SlashCommandCreate:
		name, required = c.Name, c.DefaultMemberPermissions
		c.DefaultMemberPermissions = omit.NewNilPtr[discord.Permissions]()
		cmd = c
	case discord.UserCommandCreate:
		name, required = c.Name, c.DefaultMemberPermissions
		c.DefaultMemberPermissions = omit.NewNilPtr[discord.Permissions]()
		cmd = c
	case discord.MessageCommandCreate:
		name, required = c.Name, c.DefaultMemberPermissions
		c.DefaultMemberPermissions = omit.NewNilPtr[discord.Permissions]()
		cmd = c
	}
	if required.OK && required.Value != nil {
		r.required[name] = *required.Value
	}
	r.commands = append(r.commands, cmd)
	r.handlers[name] = handler
}

// AddAutocomplete registers the handler that suggests values for command's Autocomplete options.
func (r *Registry) AddAutocomplete(command string, handler func(e *events.AutocompleteInteractionCreate)) {
	r.autocompletes[command] = handler
}

// HandleAutocomplete passes an autocomplete interaction to its command's handler, for those
// who may use the command; anyone else gets no suggestions.
func (r *Registry) HandleAutocomplete(e *events.AutocompleteInteractionCreate) {
	var permissions discord.Permissions
	if member := e.Member(); member != nil {
		permissions = member.Permissions
	}
	handler, ok := r.autocompletes[e.Data.CommandName]
	if !ok || !r.allowed(e.Data.CommandName, e.User().ID, permissions) {
		if err := e.AutocompleteResult([]discord.AutocompleteChoice{}); err != nil {
			logger.Error("Failed to answer autocomplete", zap.Error(err))
		}
		return
	}
	handler(e)
}

// allowed reports whether a user may run a command: an admin always, anyone else with the
// permission the command asked for (or Administrator), resolved in the channel.
func (r *Registry) allowed(command string, userID snowflake.ID, permissions discord.Permissions) bool {
	if _, ok := r.admins[userID]; ok {
		return true
	}
	required, ok := r.required[command]
	if !ok {
		return true
	}
	return permissions.Has(required) || permissions.Has(discord.PermissionAdministrator)
}

func (r *Registry) Register(ctx stdcontext.Context) error {
	if r.local {
		if len(r.devGuilds) == 0 {
			return fmt.Errorf("discord.dev_guild_ids must be configured when running in local mode")
		}

		for _, guildID := range r.devGuilds {
			commands, err := r.client.Rest.SetGuildCommands(r.client.ID(), guildID, r.commands, rest.WithCtx(ctx))
			if err != nil {
				logger.Error("Error registering guild commands",
					zap.Error(err),
					zap.Int("count", len(r.commands)),
					zap.String("guild_id", guildID.String()))
				return err
			}
			logger.Info("Guild commands registered successfully",
				zap.Int("count", len(commands)),
				zap.String("guild_id", guildID.String()))
		}
		return nil
	}

	commands, err := r.client.Rest.SetGlobalCommands(r.client.ID(), r.commands, rest.WithCtx(ctx))
	if err != nil {
		logger.Error("Error registering commands", zap.Error(err), zap.Int("count", len(r.commands)))
		return err
	}
	logger.Info("Commands registered successfully", zap.Int("count", len(commands)))
	return nil
}

func (r *Registry) HandleCommand(e *events.ApplicationCommandInteractionCreate) {
	data := e.Data

	// Outside a server there is no member, so no permissions: only an admin passes a check.
	var permissions discord.Permissions
	if member := e.Member(); member != nil {
		permissions = member.Permissions
	}
	if !r.allowed(data.CommandName(), e.User().ID, permissions) {
		logger.Info("Command refused: missing permission",
			zap.String("command", data.CommandName()),
			zap.String("user_id", e.User().ID.String()))
		if err := e.CreateMessage(discord.MessageCreate{
			Content: deniedMessage,
			Flags:   discord.MessageFlagEphemeral,
		}); err != nil {
			logger.Error("Failed to refuse a command", zap.Error(err))
		}
		return
	}

	handler, ok := r.handlers[data.CommandName()]
	if !ok {
		userID := ""
		if e.Member() != nil {
			userID = e.Member().User.ID.String()
		}

		guildIDStr := ""
		if e.GuildID() != nil {
			guildIDStr = e.GuildID().String()
		}

		logger.Warn("Unknown command received",
			zap.String("command", data.CommandName()),
			zap.String("guild_id", guildIDStr),
			zap.String("user_id", userID),
		)
		return
	}

	userID := ""
	if e.Member() != nil {
		userID = e.Member().User.ID.String()
	}

	guildIDStr := ""
	if e.GuildID() != nil {
		guildIDStr = e.GuildID().String()
	}

	logger.Debug("Command received",
		zap.String("command", data.CommandName()),
		zap.String("guild_id", guildIDStr),
		zap.String("user_id", userID),
	)

	handler(e)
}
