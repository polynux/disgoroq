package voice

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	// [label](url) keeps its label.
	speechMarkdownLink = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	// With a scheme or www., or a bare domain followed by a path (discord.gg/abc); a closing
	// parenthesis ends it, as around (https://…).
	speechURL       = regexp.MustCompile(`(?i)(?:https?://|www\.)[^\s)]+|\b[a-z0-9-]+(?:\.[a-z0-9-]+)*\.[a-z]{2,}/[^\s)]*`)
	speechDiscord   = regexp.MustCompile(`<(?:a?:\w+:\d+|@[!&]?\d+|#\d+|t:\d+(?::\w)?)>`)
	speechShortcode = regexp.MustCompile(`:[a-z][a-z0-9_+-]*:`)
	// Heading, quote and list marks at the start of a line.
	speechLineMark    = regexp.MustCompile(`(?m)^[ \t]*(?:#{1,6}|>|[-*+])[ \t]+`)
	speechEmptyParens = regexp.MustCompile(`\(\s*\)`)
	speechMarkdown    = strings.NewReplacer("*", "", "_", " ", "~~", "", "||", "", "`", "")
	// Symbols the engine reads aloud (20° is "vingt degrés").
	speechKeptSymbols = "°№"
)

// SpeechText is the part of a chat reply that can be said aloud: links, Discord mentions,
// custom emojis, timestamps, emoji shortcodes, emojis and markdown marks are dropped. The text
// the channel shows keeps them.
func SpeechText(text string) string {
	text = speechMarkdownLink.ReplaceAllString(text, "$1")
	text = speechURL.ReplaceAllString(text, " ")
	text = speechDiscord.ReplaceAllString(text, " ")
	text = speechShortcode.ReplaceAllString(text, " ")
	text = speechLineMark.ReplaceAllString(text, "")
	text = speechEmptyParens.ReplaceAllString(text, " ")
	text = speechMarkdown.Replace(text)
	text = strings.Map(func(r rune) rune {
		if strings.ContainsRune(speechKeptSymbols, r) {
			return r
		}
		// Emojis, their skin tones, joiners, presentation selectors and keycap enclosures.
		if unicode.Is(unicode.So, r) || unicode.Is(unicode.Sk, r) ||
			r == '\u200d' || r == '\ufe0f' || r == '\u20e3' {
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
