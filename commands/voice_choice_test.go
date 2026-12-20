package commands

import (
	"testing"

	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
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
	_, ok := registry.autocompletes["voice"]
	assert.True(t, ok, "the voice command answers autocomplete")
}

// Autocomplete goes to the handler of its command; another command's is ignored.
func TestRegistryRoutesAutocomplete(t *testing.T) {
	registry, err := NewRegistry(nil, false, nil, nil)
	require.NoError(t, err)
	var got []string
	registry.AddAutocomplete("voice", func(e *events.AutocompleteInteractionCreate) {
		got = append(got, e.Data.CommandName)
	})

	autocomplete := func(command string) *events.AutocompleteInteractionCreate {
		return &events.AutocompleteInteractionCreate{AutocompleteInteraction: discord.AutocompleteInteraction{
			Data: discord.AutocompleteInteractionData{CommandName: command},
		}}
	}
	registry.HandleAutocomplete(autocomplete("voice"))
	registry.HandleAutocomplete(autocomplete("prompt"))
	assert.Equal(t, []string{"voice"}, got)
}
