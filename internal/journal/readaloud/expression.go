package readaloud

import (
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Only literal, documented fidelity-boost tags can affect narration. Unknown
// bracketed words must survive even when an expression occurs in the same unit.
var expressionTag = regexp.MustCompile("\\[(?:" +
	"happy|开心|frustrated|懊恼|excited|兴奋|" +
	"sarcastic|讽刺|sad|伤心|stammering|结巴|" +
	"angry|生气|whispering|耳语|nervous|紧张|" +
	"shouting|大喊|fearful|害怕|muttering|嘟囔|" +
	"panicked|惊慌|tired|疲惫|surprised|惊讶|" +
	"crying|哭着说|disgusted|厌恶|trembling|声音发抖|" +
	"desperate|急切|laughs|笑声|pants|急喘|" +
	"chuckles|轻笑|wheezing|喘鸣声|giggles|咯咯笑|" +
	"clears throat|清嗓子|sobs|抽泣|coughs|咳嗽声|" +
	"scoffs|嗤笑|groans|痛哼|inhales deeply|深吸气|" +
	"sniffs|吸鼻子|gasps|倒吸气|sneezes|喷嚏声|" +
	"exhales sharply|急呼气|yawns|打哈欠|sighs|叹气)\\]")

func emojiExpression(r rune) string {
	switch r {
	case '😂', '🤣':
		return "[laughs]"
	case '🤭', '😆':
		return "[chuckles]"
	case '😄', '😊', '😁', '🥰':
		return "[happy]"
	case '😢', '😭', '😔':
		return "[sad]"
	}
	return ""
}

type speechScript struct {
	wire   string
	spoken speechText
	inline bool
}

// Keep the submitted text intact for idempotency and quota. The provider's
// subtitles omit tags, so map only spoken UTF-16 code units back to the input.
func renderSpeech(text string) speechScript {
	matches := expressionTag.FindAllStringIndex(text, -1)
	if len(matches) == 0 && strings.IndexFunc(text, func(r rune) bool { return emojiExpression(r) != "" }) < 0 {
		return speechScript{wire: text, spoken: speechText{text: text}}
	}
	var spoken, wire strings.Builder
	var positions []int
	var mood string
	offset, count, last := 0, 0, -1
	writeTag := func(tag string) {
		if count < 8 && spoken.Len() != last {
			wire.WriteString(tag)
			last = spoken.Len()
			count++
		}
	}
	for index := 0; index < len(text); {
		if len(matches) > 0 && index == matches[0][0] {
			end := matches[0][1]
			tag := text[index:end]
			writeTag(tag)
			offset += utf16Length(tag)
			index = end
			matches = matches[1:]
			continue
		}
		r, size := utf8.DecodeRuneInString(text[index:])
		index += size
		width := utf16.RuneLen(r)
		if tag := emojiExpression(r); tag != "" {
			// A smile or a tear conveys tone, including at the very end of
			// a sentence. Laughter is an audible event at the emoji itself.
			if tag == "[happy]" || tag == "[sad]" {
				if mood == "" {
					mood = tag
				}
			} else {
				writeTag(tag)
			}
			offset += width
			continue
		}
		switch r {
		case '[':
			r = '［'
		case ']':
			r = '］'
		}
		spoken.WriteRune(r)
		wire.WriteRune(r)
		for n := range width {
			positions = append(positions, offset+n)
		}
		offset += width
	}
	return speechScript{wire: mood + wire.String(), spoken: speechText{text: spoken.String(), offsets: positions}, inline: true}
}
