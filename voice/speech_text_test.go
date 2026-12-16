package voice

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSpeechTextKeepsOnlyWhatCanBeSaid(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"salut ça va", "salut ça va"},
		{"regarde ça https://tenor.com/view/chat-123 mdr", "regarde ça mdr"},
		{"www.example.com/x en vrai", "en vrai"},
		{"<:pepe:123456> salut <@123> et <@!42> <@&7> dans <#456>", "salut et dans"},
		{"<a:dance:99> <t:1700000000:R>", ""},
		{"trop bien :joy: 😂🔥 👍🏽", "trop bien"},
		{"**gras**, __souligné__, ~~barré~~ et ||spoiler|| `code`", "gras, souligné, barré et spoiler code"},
		{"rdv à 12:30:45 ou 18h", "rdv à 12:30:45 ou 18h"},
		{"https://x.y/z.gif", ""},
		{"  plein   d'espaces \n ici ", "plein d'espaces ici"},
		{"il fait 20°C, n° 5, « c'est l'été »", "il fait 20°C, n° 5, « c'est l'été »"},
		{"*italique* et _penché_", "italique et penché"},
		{"regarde [ce site](https://example.fr) stp", "regarde ce site stp"},
		{"le lien (https://x.y/z) est là", "le lien est là"},
		{"rejoins discord.gg/abc12 ou tenor.com/view/x", "rejoins ou"},
		{"# Titre\n> citation\n- point un\n* point deux", "Titre citation point un point deux"},
		{"note 1️⃣ premier", "note 1 premier"},
		{"ok.ça marche, 3.5 points", "ok.ça marche, 3.5 points"},
	} {
		assert.Equal(t, tc.want, SpeechText(tc.in), tc.in)
		assert.Equal(t, SpeechText(tc.in), SpeechText(SpeechText(tc.in)), "idempotent: %q", tc.in)
	}
}

func TestSpeechTextNeverKeepsLinksOrTags(t *testing.T) {
	parts := []string{"salut", "https://a.b/c", "<@1>", "<:x:2>", ":fire:", "🔥", "**", "*", "[a](b)", "mdr", "12:30", "é"}
	// Every ordered pair and triple of parts, joined with and without spaces.
	for _, a := range parts {
		for _, b := range parts {
			for _, c := range parts {
				for _, sep := range []string{" ", ""} {
					out := SpeechText(a + sep + b + sep + c)
					for _, bad := range []string{"http", "<@", "<:", "🔥", "*", ":fire:", "](", "\u20e3"} {
						assert.NotContains(t, out, bad, "%q", a+sep+b+sep+c)
					}
					assert.Equal(t, out, strings.TrimSpace(out))
				}
			}
		}
	}
}
