package commands

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/omit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"polynux/disgoroq/config"
)

// A known voice is stored; the default voice clears the choice; an unknown one is refused.
func TestVoiceChoice(t *testing.T) {
	voices := []string{"alba", "chloe", "mia"}

	store, ok := voiceChoice(" chloe ", "mia", voices)
	assert.True(t, ok)
	assert.Equal(t, "chloe", store)

	store, ok = voiceChoice("mia", "mia", voices)
	assert.True(t, ok)
	assert.Equal(t, "", store, "the default voice needs no setting")

	_, ok = voiceChoice("lola", "mia", voices)
	assert.False(t, ok)
	_, ok = voiceChoice("", "mia", voices)
	assert.False(t, ok)
}

// Suggestions match what was typed, anywhere in the name and in any case, mark the default
// voice, and stop at the 25 Discord accepts.
func TestVoiceSuggestions(t *testing.T) {
	choices := voiceSuggestions([]string{"alba", "chloe", "mia", "marius"}, "MI", "mia")
	assert.Equal(t, []discord.AutocompleteChoice{
		discord.AutocompleteChoiceString{Name: "mia (par défaut)", Value: "mia"},
	}, choices)

	choices = voiceSuggestions([]string{"Chloe", "alba"}, "chl", "mia")
	assert.Equal(t, []discord.AutocompleteChoice{
		discord.AutocompleteChoiceString{Name: "Chloe", Value: "Chloe"},
	}, choices)

	choices = voiceSuggestions([]string{"alba", "marius"}, "", "mia")
	assert.Equal(t, []discord.AutocompleteChoice{
		discord.AutocompleteChoiceString{Name: "alba", Value: "alba"},
		discord.AutocompleteChoiceString{Name: "marius", Value: "marius"},
	}, choices)

	many := make([]string, 40)
	for i := range many {
		many[i] = "voix" + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	assert.Len(t, voiceSuggestions(many, "", ""), 25)
}

// /voice voix takes an optional voice name, suggested as it is typed.
func TestRegisterVoiceCommands_VoiceChoice(t *testing.T) {
	var client *bot.Client
	registry, err := NewRegistry(client, false, nil, nil)
	require.NoError(t, err)
	RegisterVoiceCommands(registry, NewVoiceCommands(nil, nil, client, config.NewRuntime(&config.Config{})))

	command := findSlashCommand(t, registry.commands, "voice")
	voix := findSubCommandOption(t, command.Options, "voix")
	require.Len(t, voix.Options, 1)
	name := voix.Options[0].(discord.ApplicationCommandOptionString)
	assert.Equal(t, "nom", name.Name)
	assert.False(t, name.Required)
	assert.True(t, name.Autocomplete)
	require.NotNil(t, name.MaxLength)
	assert.Equal(t, voiceNameMaxLength, *name.MaxLength)
	_, ok := registry.autocompletes["voice"]
	assert.True(t, ok, "the voice command answers autocomplete")
}

// autocomplete is what Discord sends while a member with permissions types an option of
// command; answered records whether the bot answered it, with an empty list of suggestions.
func autocomplete(t *testing.T, command, permissions string) (e *events.AutocompleteInteractionCreate, answered *bool) {
	t.Helper()
	raw := fmt.Sprintf(`{"id": "1", "application_id": "2", "type": 4, "token": "t", "version": 1,
		"channel_id": "444444444444444444", "guild_id": "333333333333333333",
		"member": {"user": {"id": %q, "username": "u"}, "roles": [], "joined_at": "2024-01-01T00:00:00Z", "permissions": %q},
		"data": {"id": "5", "name": %q, "type": 1}}`, memberID, permissions, command)
	var parsed discord.AutocompleteInteraction
	require.NoError(t, json.Unmarshal([]byte(raw), &parsed))
	answered = new(bool)
	return &events.AutocompleteInteractionCreate{
		AutocompleteInteraction: parsed,
		Respond: func(_ discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
			raw, err := json.Marshal(data)
			require.NoError(t, err)
			assert.JSONEq(t, `{"choices": []}`, string(raw), "Discord wants a list, even an empty one")
			*answered = true
			return nil
		},
	}, answered
}

// Autocomplete goes to the handler of its command, for a member who may use the command; a
// member who may not, or a command without suggestions, gets none.
func TestRegistryRoutesAutocomplete(t *testing.T) {
	registry, err := NewRegistry(nil, false, nil, nil)
	require.NoError(t, err)
	registry.AddCommand(discord.SlashCommandCreate{
		Name:                     "voice",
		DefaultMemberPermissions: omit.NewPtr(discord.PermissionManageMessages),
	}, nil)
	var got []string
	registry.AddAutocomplete("voice", func(e *events.AutocompleteInteractionCreate) {
		got = append(got, e.Data.CommandName)
	})
	manage := fmt.Sprint(int64(discord.PermissionManageMessages))

	e, answered := autocomplete(t, "voice", manage)
	registry.HandleAutocomplete(e)
	assert.Equal(t, []string{"voice"}, got)
	assert.False(t, *answered, "the handler answers")

	for _, tc := range []struct{ command, permissions string }{{"voice", "0"}, {"prompt", manage}} {
		e, answered := autocomplete(t, tc.command, tc.permissions)
		registry.HandleAutocomplete(e)
		assert.True(t, *answered, "%s with %s: answered with no suggestions", tc.command, tc.permissions)
	}
	assert.Equal(t, []string{"voice"}, got)
}

// The voice list names 25 voices at most, so that it fits a Discord message.
func TestVoiceListFitsAMessage(t *testing.T) {
	assert.Equal(t, "aucune", voiceList(nil, "mia"))
	assert.Equal(t, "alba, mia (par défaut)", voiceList([]string{"alba", "mia"}, "mia"))
	many := make([]string, 30)
	for i := range many {
		many[i] = fmt.Sprintf("voix%02d", i)
	}
	list := voiceList(many, "")
	assert.Contains(t, list, "voix24, et 5 autres")
	assert.NotContains(t, list, "voix25")
}
