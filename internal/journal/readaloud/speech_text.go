package readaloud

import (
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf16"
)

// The original input remains the idempotency key. Only this short-lived
// projection reaches the provider and the character counters.
type speechText struct {
	text string
	// One original UTF-16 offset per spoken UTF-16 code unit. Nil for identity.
	offsets []int
}

var (
	ErrUnreadableText = errors.New("no readable text for synthesis")
	// Drop destinations, never their visible labels. The gateway can receive
	// pasted text directly, without the editor's rich-text projection.
	speechLinks = regexp.MustCompile("(?ms)" +
		"^[\\t ]*(?:```[^\\r\\n]*\\r?\\n.*?^[\\t ]*```|~~~[^\\r\\n]*\\r?\\n.*?^[\\t ]*~~~)[\\t ]*\\r?$|" +
		`!?\[([^\[\]\r\n]*)\]\((?:[^()\r\n]|\([^()\r\n]*\))*\)`)
	speechMarkup = regexp.MustCompile("(?im)" +
		`(?:https?://|ftp://|file://|www\.|mailto:|data:[^,\s]+,)[^\s<>，。！？；、）】》]+|` +
		`^[\t ]*(?:#{1,6}|[-+*>•])[\t ]+|\*{2,}|~{2,}|` + "`+")
)

func nonSpeech(r rune) bool {
	switch r {
	case '\uFFFC', '\uFFFD', '\u20E3', '\u2800', '\u3164', '\uFFA0', '\u115F', '\u1160':
		return true
	}
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Co, unicode.Variation_Selector) ||
		r >= 0x1F000 && r <= 0x1FAFF || r >= 0x2600 && r <= 0x27BF
}

func hasSpeech(text string) bool {
	if strings.Contains(text, "[") {
		text = expressionTag.ReplaceAllString(text, "")
	}
	for _, r := range text {
		if (unicode.IsLetter(r) || unicode.IsNumber(r)) && !nonSpeech(r) {
			return true
		}
	}
	return false
}

func asciiWord(r rune) bool {
	return r <= unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

func projectSpeech(raw string) speechText {
	var result strings.Builder
	var offsets []int
	position, space, icon := 0, -1, -1
	var previous rune
	repeats := 0
	appendPart := func(text string, keep bool) {
		for _, r := range text {
			start, width := position, utf16.RuneLen(r)
			position += width
			if !keep {
				continue
			}
			if unicode.IsSpace(r) {
				if result.Len() > 0 && space == -1 {
					space = start
				}
				continue
			}
			if emojiExpression(r) != "" && emojiExpression(previous) != "" {
				continue
			}
			if nonSpeech(r) && emojiExpression(r) == "" {
				if (r >= 0x1F000 && r <= 0x1FAFF || r >= 0x2600 && r <= 0x27BF) && asciiWord(previous) {
					icon = start
				}
				continue
			}
			if space == -1 && icon != -1 && asciiWord(r) {
				space = icon
			}
			icon = -1
			if space != -1 {
				result.WriteByte(' ')
				offsets = append(offsets, space)
				space, previous = -1, 0
			}
			if previous != r {
				previous, repeats = r, 0
			}
			repeats++
			if repeats > 2 && (unicode.IsPunct(r) || unicode.IsSymbol(r)) {
				continue
			}
			result.WriteRune(r)
			for i := range width {
				offsets = append(offsets, start+i)
			}
		}
	}
	// Labels are untrusted too: a pasted link may use the URL as its label.
	appendText := func(part string) {
		cursor := 0
		for _, span := range speechMarkup.FindAllStringIndex(part, -1) {
			appendPart(part[cursor:span[0]], true)
			appendPart(part[span[0]:span[1]], false)
			cursor = span[1]
		}
		appendPart(part[cursor:], true)
	}
	cursor := 0
	for _, match := range speechLinks.FindAllStringSubmatchIndex(raw, -1) {
		appendText(raw[cursor:match[0]])
		if match[2] >= 0 {
			appendPart(raw[match[0]:match[2]], false)
			appendText(raw[match[2]:match[3]])
			appendPart(raw[match[3]:match[1]], false)
		} else {
			appendPart(raw[match[0]:match[1]], false)
		}
		cursor = match[1]
	}
	appendText(raw[cursor:])
	if result.String() == raw {
		return speechText{text: raw}
	}
	return speechText{text: result.String(), offsets: offsets}
}

// Provider subtitles are indexed into projected text. Clients highlight the
// text they submitted, including any skipped markup or non-BMP characters.
func (p speechText) originalTimings(cues []Timing) []Timing {
	if p.offsets == nil {
		return cues
	}
	mapped := make([]Timing, len(cues))
	for i, cue := range cues {
		first := p.offsets[cue.UTF16Location]
		last := p.offsets[cue.UTF16Location+cue.UTF16Length-1]
		cue.UTF16Location, cue.UTF16Length = first, last-first+1
		mapped[i] = cue
	}
	return mapped
}
