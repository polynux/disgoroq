package voice

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	speechURL       = regexp.MustCompile(`(?i)(?:https?://|www\.)\S+`)
	speechDiscord   = regexp.MustCompile(`<(?:a?:\w+:\d+|@[!&]?\d+|#\d+|t:\d+(?::\w)?)>`)
	speechShortcode = regexp.MustCompile(`:[a-z][a-z0-9_+-]*:`)
	speechMarkdown  = strings.NewReplacer("**", "", "__", "", "~~", "", "||", "", "`", "")
)

// SpeechText is the part of a chat reply that can be said aloud: links, Discord mentions,
// custom emojis, timestamps, emoji shortcodes, emojis and markdown marks are dropped. The text
// the channel shows keeps them.
func SpeechText(text string) string {
	text = speechURL.ReplaceAllString(text, " ")
	text = speechDiscord.ReplaceAllString(text, " ")
	text = speechShortcode.ReplaceAllString(text, " ")
	text = speechMarkdown.Replace(text)
	text = strings.Map(func(r rune) rune {
		// Emojis, their skin tones, joiners and presentation selectors.
		if unicode.Is(unicode.So, r) || unicode.Is(unicode.Sk, r) || r == '\u200d' || r == '\ufe0f' {
			return ' '
		}
		return r
	}, text)
	text = strings.Join(strings.Fields(text), " ")
	// A space left before punctuation by a removed piece.
	for _, mark := range []string{",", "."} {
		text = strings.ReplaceAll(text, " "+mark, mark)
	}
	return text
}
