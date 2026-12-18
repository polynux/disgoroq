package commands

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/omit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	adminID  = "1526606275935338648"
	memberID = "222222222222222222"
)

// interaction is what Discord sends when userID runs command, with the member's permissions
// in the channel (empty: a direct message, with no member).
func interaction(t *testing.T, command, userID, permissions string) (*events.ApplicationCommandInteractionCreate, *[]discord.MessageCreate) {
	t.Helper()
	user := fmt.Sprintf(`{"id": %q, "username": "u"}`, userID)
	where := `"user": ` + user
	if permissions != "" {
		where = fmt.Sprintf(`"guild_id": "333333333333333333", "member": {"user": %s, "roles": [], "joined_at": "2024-01-01T00:00:00Z", "permissions": %q}`, user, permissions)
	}
	raw := fmt.Sprintf(`{"id": "1", "application_id": "2", "type": 2, "token": "t", "version": 1,
		"channel_id": "444444444444444444", %s,
		"data": {"id": "5", "name": %q, "type": 1}}`, where, command)
	var parsed discord.ApplicationCommandInteraction
	require.NoError(t, json.Unmarshal([]byte(raw), &parsed))
	var replies []discord.MessageCreate
	return &events.ApplicationCommandInteractionCreate{
		ApplicationCommandInteraction: parsed,
		Respond: func(_ discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			replies = append(replies, data.(discord.MessageCreate))
			return nil
		},
	}, &replies
}

func TestAdminsReachEveryCommandAndOthersNeedThePermission(t *testing.T) {
	registry, err := NewRegistry(nil, false, nil, []string{adminID})
	require.NoError(t, err)
	var ran []string
	run := func(e *events.ApplicationCommandInteractionCreate) { ran = append(ran, e.User().ID.String()) }
	registry.AddCommand(discord.SlashCommandCreate{
		Name:                     "clean",
		DefaultMemberPermissions: omit.NewPtr(discord.PermissionManageMessages),
	}, run)
	registry.AddCommand(discord.SlashCommandCreate{Name: "ping"}, run)

	manage := fmt.Sprint(int64(discord.PermissionManageMessages))
	administrator := fmt.Sprint(int64(discord.PermissionAdministrator))
	for _, tc := range []struct {
		command, user, permissions string
		runs                       bool
	}{
		{"clean", adminID, "0", true},
		{"clean", adminID, "", true}, // in a direct message
		{"clean", memberID, manage, true},
		{"clean", memberID, administrator, true},
		{"clean", memberID, "0", false},
		{"clean", memberID, "", false},
		{"ping", memberID, "0", true},
	} {
		ran = nil
		e, replies := interaction(t, tc.command, tc.user, tc.permissions)
		registry.HandleCommand(e)
		name := fmt.Sprintf("%s by %s with %q", tc.command, tc.user, tc.permissions)
		if tc.runs {
			assert.Equal(t, []string{tc.user}, ran, name)
			assert.Empty(t, *replies, name)
			continue
		}
		assert.Empty(t, ran, name)
		require.Len(t, *replies, 1, name)
		assert.Equal(t, deniedMessage, (*replies)[0].Content, name)
		assert.Equal(t, discord.MessageFlagEphemeral, (*replies)[0].Flags, name)
	}
}

// Discord would hide a command with default permissions from the admins on servers where they
// lack them, so every command is registered as visible and the registry checks instead.
func TestEveryRegisteredCommandIsVisible(t *testing.T) {
	registry, err := NewRegistry(nil, false, nil, nil)
	require.NoError(t, err)
	RegisterAll(registry, nil, nil, nil, nil, nil)
	require.NotEmpty(t, registry.commands)
	for _, command := range registry.commands {
		create, ok := command.(discord.SlashCommandCreate)
		if !ok {
			continue
		}
		assert.True(t, create.DefaultMemberPermissions.OK, create.Name)
		assert.Nil(t, create.DefaultMemberPermissions.Value, create.Name)
	}
	assert.Equal(t, discord.PermissionManageMessages, registry.required["clean"])
}

func TestAnInvalidAdminIDIsRefused(t *testing.T) {
	_, err := NewRegistry(nil, false, nil, []string{"moi"})
	assert.ErrorContains(t, err, "discord.admin_user_ids")
}
