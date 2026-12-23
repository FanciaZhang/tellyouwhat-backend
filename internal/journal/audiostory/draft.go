package audiostory

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/tellyouwhat/backend/internal/journal/provider"
)

// Each stage has its own immutable encrypted queue item and idempotency key.
// Only the writer receives the user's original words. Timing weights carry no text.
type Input struct {
	Stage          string                    `json:"stage"`
	PreviousPhrase string                    `json:"previousPhrase,omitempty"`
	NextPhrase     string                    `json:"nextPhrase,omitempty"`
	HasPrevious    bool                      `json:"hasPrevious,omitempty"`
	HasNext        bool                      `json:"hasNext,omitempty"`
	Phrases        []string                  `json:"phrases,omitempty"`
	Paragraphs     []provider.AudioParagraph `json:"paragraphs,omitempty"`
	Script         *Script                   `json:"script,omitempty"`
	Weights        []int                     `json:"weights,omitempty"`
}

type Script struct {
	VoiceID  string    `json:"voiceID"`
	Delivery string    `json:"delivery"`
	Segments []Segment `json:"segments"`
}

type Segment struct {
	Through            int    `json:"through"`
	Title              string `json:"title"`
	Text               string `json:"text"`
	Direction          string `json:"direction"`
	Ambience           string `json:"ambience"`
	Sound              string `json:"sound"`
	Anchor             string `json:"anchor"`
	AlternateDirection string `json:"alternateDirection,omitempty"`
	AlternateAmbience  string `json:"alternateAmbience,omitempty"`
	AlternateSound     string `json:"alternateSound,omitempty"`
}

func knownVoice(id string) bool {
	for _, v := range voices {
		if id == v.ID {
			return true
		}
	}
	return false
}

func (in Input) Validate() error {
	switch in.Stage {
	case "script":
		if in.Script != nil || in.Weights != nil || in.HasPrevious || in.HasNext {
			return ErrInvalid
		}
		for _, neighbor := range []string{in.PreviousPhrase, in.NextPhrase} {
			if neighbor != "" && (!bounded(neighbor, 240) || strings.TrimSpace(neighbor) == "") {
				return ErrInvalid
			}
		}
		if len(in.Phrases) == 0 {
			return ErrInvalid
		}
		// Validate the indivisible units. The writer partitions the whole
		// entry before applying its per-request token and phrase limits.
		for _, phrase := range in.Phrases {
			if !bounded(phrase, 240) || strings.TrimSpace(phrase) == "" {
				return ErrInvalid
			}
		}
		prev := 0
		for _, p := range in.Paragraphs {
			if p.Through <= prev || p.Through > len(in.Phrases) || p.Mood < 0 || p.Mood > 5 {
				return ErrInvalid
			}
			prev = p.Through
		}
		if in.Paragraphs != nil && prev != len(in.Phrases) {
			return ErrInvalid
		}
	case "audio":
		if in.Phrases != nil || in.Paragraphs != nil || in.Script == nil || in.PreviousPhrase != "" || in.NextPhrase != "" {
			return ErrInvalid
		}
		if err := in.Script.validate(in.Weights, true); err != nil {
			return err
		}
	default:
		return ErrInvalid
	}
	return nil
}

func bounded(s string, n int) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0) && utf8.RuneCountInString(s) <= n
}

func (s Script) validate(weights []int, confirmed bool) error {
	if !knownVoice(s.VoiceID) || clean(s.Delivery) == "" || !bounded(s.Delivery, 240) || len(weights) == 0 || len(s.Segments) == 0 {
		return ErrInvalid
	}
	for _, w := range weights {
		if w < 1 || w > 240 {
			return ErrInvalid
		}
	}
	start, total := 0, 0
	for _, part := range s.Segments {
		if part.Through <= start || part.Through > len(weights) || !bounded(part.Title, 32) || !bounded(part.Text, 740) ||
			!bounded(part.Direction, 180) || !bounded(part.Ambience, 240) || !bounded(part.Sound, 160) || !bounded(part.Anchor, 40) ||
			!bounded(part.AlternateDirection, 180) || !bounded(part.AlternateAmbience, 240) || !bounded(part.AlternateSound, 160) {
			return ErrInvalid
		}
		if confirmed && (part.AlternateDirection != "" || part.AlternateAmbience != "" || part.AlternateSound != "") {
			return ErrInvalid
		}
		if part.Anchor != "" && (part.Sound == "" || !strings.Contains(part.Text, part.Anchor)) {
			return ErrInvalid
		}
		if part.Text != "" && len(symbols(part.Text)) == 0 {
			return ErrInvalid
		}
		total += utf8.RuneCountInString(part.Text)
		start = part.Through
	}
	if start != len(weights) || total == 0 {
		return ErrInvalid
	}
	return nil
}

func (in Input) manuscript() provider.AudioManuscript {
	names := make([]string, 0, len(voices))
	for _, v := range voices {
		names = append(names, v.Name)
	}
	return provider.AudioManuscript{Phrases: in.Phrases, Paragraphs: in.Paragraphs, Narrators: names,
		PreviousPhrase: in.PreviousPhrase, NextPhrase: in.NextPhrase}
}

// The quoted action is an aid to verifying AI suggestions, not part of the
// render request. A verb can still be negated, or refer to a silent setting.
// Never infer a physical button, click or notification from a screen event.
var (
	negatedSound = regexp.MustCompile(`(没(有)?|未(曾)?|不曾|并不|不会)(再|能|真|真的|人|谁|传来|发出|任何|听见|听到|一声|一下|一点|什么){0,3}(响|震|振|嗡|敲|叮|撞|碰|摔|铃|声|动静)`)
	unrealized   = regexp.MustCompile(`(差一点|差点儿?|险些|如果|假如|要是|担心|生怕|想象|打算|以为)[^。！？；，\n]{0,8}$|(没(有)?|未|不曾)(再|能|真|真的)?$`)
	negatedCue   = regexp.MustCompile(`^(没|未曾|不曾|并不|不会)`)
	screenEvent  = regexp.MustCompile(`静音|截图|转发|消息|屏幕|通知|触控|侧键|按键|手机`)
	stillImage   = regexp.MustCompile(`(照片|相片|插画|海报|画像|截图)(里|中|上)(面)?(的)?[^，。！？；,;!?\n]{0,24}$`)
	ringingPhone = regexp.MustCompile(`^(手机|电话)(突然|忽然|又|一直|轻轻|不停地?|反复|也|在|就|开始){0,3}(响了|响起|响个不停|振动|震动|震了|振了|嗡嗡|叮[的了咚])`)
	quietGesture = regexp.MustCompile(`夹(给|菜|起|了|到|过来|进)|递(给|了|来|过)|[点摇挥](了|一下|点|摇|挥)?(头|手)|微笑|对视|抿嘴笑`)
	innerSpeech  = regexp.MustCompile(`(心里|心中|脑海里)(又|再|反复|悄悄|暗自|默|地|轻轻)*[念读说问]`)
	audibleEvent = regexp.MustCompile(`声|响|振|震|嗡|叮|铃|敲|拨|按下|碰|摔|拍打`)

	lostComposure = regexp.MustCompile(`^(没(有)?|未(曾)?)(能)?(忍|憋|绷|压|止)住(了)?(笑|哭|眼泪|泪水|喷嚏|哈欠)?$`)
	vocalReaction = regexp.MustCompile(`笑|哭|泣|哽咽|呜咽|抽噎|哼|轻吟|喘|吸气|呼气|抽气|咳|喷嚏|哈欠`)
)

// Recover the literal text if the writer normalized quotation marks or
// separators. Never match by semantic similarity or skip a word (e.g. a
// negation). The result, including any punctuation, comes from this line.
func literalCueQuote(source, quote string) string {
	quote = strings.TrimSpace(quote)
	if quote == "" || !bounded(quote, 40) {
		return ""
	}
	if strings.Contains(source, quote) {
		return quote
	}
	isSeparator := func(r rune) bool { return strings.ContainsRune(" \t，,、‘’“”「」『』\"", r) }
	target := []rune(strings.Join(strings.FieldsFunc(strings.Trim(quote, "。！？!?.；;"), isSeparator), ""))
	if len(target) == 0 {
		return ""
	}
	// Keep original rune offsets so the cue shown in the editor and sent
	// to the renderer is always a verbatim substring.
	var letters []rune
	var offsets []int
	text := []rune(source)
	for i, r := range text {
		if !isSeparator(r) {
			letters = append(letters, r)
			offsets = append(offsets, i)
		}
	}
	compact, needle := string(letters), string(target)
	index := strings.Index(compact, needle)
	if index < 0 || index != strings.LastIndex(compact, needle) {
		return ""
	}
	start := utf8.RuneCountInString(compact[:index])
	match := text[offsets[start] : offsets[start+len(target)-1]+1]
	if len(match) > 40 {
		return ""
	}
	return string(match)
}

func groundedAction(original, spoken, excerpt, anchor, sound string) bool {
	before, _, found := strings.Cut(original, excerpt)
	prefix, _, quoted := strings.Cut(excerpt, anchor)
	if !found || !quoted || anchor == "" || !bounded(excerpt, 40) || !strings.Contains(spoken, anchor) {
		return false
	}
	// The model may quote "没响" or even just "手机", not just the verb.
	// Inspect the clause around the action, never a preceding independent event.
	left := before + prefix
	right := original[len(left):]
	if edge := strings.LastIndexAny(left, "，。！？；,;!?\n"); edge >= 0 {
		left = left[edge:]
	}
	if edge := strings.IndexAny(right, "，。！？；,;!?\n"); edge >= 0 {
		right = right[:edge]
	}
	if unrealized.MatchString(left) || unrealized.MatchString(anchor) || negatedSound.MatchString(left+right) {
		return false
	}
	if span := innerSpeech.FindStringIndex(left + right); span != nil && span[0] < len(left)+len(anchor) && span[1] > len(left) {
		return false
	}
	// Limit the still-image check to this clause. A real event after a
	// description of a picture may well need sound.
	if stillImage.MatchString(left) || stillImage.MatchString(anchor) {
		return false
	}
	// A cue may include its own negation ("没有开枪"). Check the cue, not
	// the entire clause: "拿着枪却没开枪" still supports a sound at "拿着枪".
	// Negating restraint can imply a vocal reaction. Keep the other
	// checks for hypotheticals, quiet gestures and off-screen events.
	if lostComposure.MatchString(anchor) {
		if !vocalReaction.MatchString(sound) {
			return false
		}
	} else if negatedCue.MatchString(anchor) && !audibleEvent.MatchString(anchor) {
		return false
	}
	// A handoff does not imply two objects struck each other. Keep the
	// sound when the excerpt itself says so, e.g. "夹菜时筷子碰到碗边".
	if audibleEvent.MatchString(strings.ReplaceAll(excerpt, "声音", "")) {
		return true
	}
	// A writer can quote just the device as the onset. Require a real
	// ringing/vibration verb immediately after that very device.
	if (anchor == "手机" || anchor == "电话") && ringingPhone.MatchString(right) {
		return true
	}
	return !quietGesture.MatchString(excerpt) && !screenEvent.MatchString(excerpt) && !screenEvent.MatchString(sound)
}

// When the cue word also occurs earlier (possibly negated), extend it
// within the verified action, keeping the same onset whenever possible.
func cueAnchor(spoken, action, anchor string) string {
	if strings.Count(spoken, action) != 1 {
		return anchor
	}
	before, after, _ := strings.Cut(action, anchor)
	if strings.Count(spoken, anchor) == 1 {
		// Prefer a short, verbatim action to cueing only its first syllable.
		if before == "" && utf8.RuneCountInString(anchor) == 1 && utf8.RuneCountInString(action) <= 4 {
			return action
		}
		return anchor
	}
	// If the verified action begins at the cue, its full wording resolves
	// ambiguity without shifting the onset or cutting a word in half.
	if before == "" {
		return action
	}
	for _, r := range after {
		anchor += string(r)
		if strings.Count(spoken, anchor) == 1 {
			return anchor
		}
	}
	for before != "" {
		r, size := utf8.DecodeLastRuneInString(before)
		before = before[:len(before)-size]
		anchor = string(r) + anchor
		if strings.Count(spoken, anchor) == 1 {
			break
		}
	}
	return anchor
}

// Sometimes action quotes the lead-in ("临散场时，") but the actual
// source ("广播") is named in the next phrase. Recover only that exact
// source, never a guessed action, a rewrite or a cue from another line.
func adjacentSoundSource(phrases []string, original, action, anchor string) string {
	if action == "" || utf8.RuneCountInString(anchor) < 2 ||
		strings.Count(original, anchor) != 1 || strings.Count(original, action) != 1 {
		return ""
	}
	for i := 1; i < len(phrases); i++ {
		prev, phrase := phrases[i-1], phrases[i]
		if !strings.Contains(prev, action) || !strings.Contains(phrase, anchor) {
			continue
		}
		if (!strings.HasSuffix(prev, "，") && !strings.HasSuffix(prev, ",")) ||
			!strings.HasSuffix(strings.TrimRight(prev, "，,"), action) || unrealized.MatchString(action) ||
			!bounded(phrase, 40) || !audibleEvent.MatchString(phrase) || strings.ContainsAny(phrase, "没不未无") {
			return ""
		}
		return phrase
	}
	return ""
}

// A phone mentioned in the preceding phrase can be taken out of a pocket.
// Allow fabric movement, never a new electronic event or a device inferred
// from a generic reach. Recheck negations and the literal cue as usual.
func (in Input) pocketSound(start int, original, spoken, action, anchor, sound string) bool {
	if !strings.Contains(action, "掏") || !strings.Contains(sound, "手机") ||
		!strings.ContainsAny(sound, "衣布袋兜") || strings.ContainsAny(sound, "铃振震屏键鸣响嗡叮") || strings.Contains(sound, "提示") {
		return false
	}
	prev := in.PreviousPhrase
	if start > 0 {
		prev = in.Phrases[start-1]
	}
	return strings.Contains(prev, "手机") && groundedAction(original, spoken, action, anchor, strings.ReplaceAll(sound, "手机", ""))
}

// A writer can put the onset only in a performance direction, e.g.
// “敲门”后让叩击声落完. A quoted emphasis by itself is not a cue.
var directedOnset = regexp.MustCompile(`[“‘「"']([^“”‘’「」"']{1,40})[”’」"'](时|处|后让|后等)[^。！？；，,]{0,16}(声|响|脚步|敲击|鸣|吠)`)

func (in Input) addWriterSound(seg *Segment, start int, original string, line provider.AudioLine) {
	if line.Sound == "" && line.AlternateSound == "" {
		return
	}
	action := literalCueQuote(original, line.Action)
	anchor := literalCueQuote(action, line.Anchor)
	if line.Action == "" && line.Anchor == "" && seg.Text == original {
		if matches := directedOnset.FindAllStringSubmatch(line.Direction, 2); len(matches) == 1 && strings.Count(original, matches[0][1]) == 1 {
			action, anchor = matches[0][1], matches[0][1]
		}
	}
	recoverSource := anchor == "" && seg.Text == original
	if recoverSource {
		anchor = strings.TrimSpace(line.Anchor)
		action = adjacentSoundSource(in.Phrases[start:line.Through], original, action, anchor)
	}
	if action == "" || anchor == "" || len(symbols(anchor)) == 0 {
		return
	}
	// Validate both suggestions independently. An unusable first choice
	// shouldn't discard a valid description of the same event.
	for _, candidate := range []string{line.Sound, line.AlternateSound} {
		sound := clean(candidate)
		if sound == "" || sound == seg.Sound || (recoverSource && !strings.Contains(sound, anchor)) {
			continue
		}
		if !groundedAction(original, seg.Text, action, anchor, sound) && !in.pocketSound(start, original, seg.Text, action, anchor, sound) {
			continue
		}
		if seg.Sound == "" {
			seg.Sound, seg.Anchor = sound, cueAnchor(seg.Text, action, anchor)
		} else {
			seg.AlternateSound = sound
		}
	}
}

// The writer can leave a whole action at the end of the preceding line and
// put its sound on the next. Move only that exact phrase, never a rewritten
// word or a cue across a paragraph. Both lines must still pass normal checks.
func (in Input) lineEnd(start int, line, next provider.AudioLine) int {
	end := line.Through
	if end-start < 2 || next.Through <= end || next.Through > len(in.Phrases) ||
		line.Rewrite != "" || next.Rewrite != "" || line.Sound != "" || line.AlternateSound != "" ||
		next.Sound == "" || next.Action == "" || next.Anchor == "" || len(in.Paragraphs) == 0 {
		return end
	}
	if strings.TrimRight(in.Phrases[end-1], "，。！？；,;!?. ") != next.Action ||
		slices.ContainsFunc(in.Paragraphs, func(p provider.AudioParagraph) bool { return p.Through == end }) {
		return end
	}
	text := strings.Join(in.Phrases[end-1:next.Through], "")
	if utf8.RuneCountInString(text) > 240 || strings.Count(text, next.Anchor) != 1 ||
		!groundedAction(text, text, next.Action, next.Anchor, next.Sound) {
		return end
	}
	return end - 1
}

func draft(in Input, raw provider.AudioScript) (*Script, error) {
	if raw.Declined {
		return nil, ErrRestricted
	}
	phrases := in.Phrases
	s := &Script{Delivery: clean(raw.Delivery)}
	for _, voice := range voices {
		if voice.Name == raw.Voice {
			s.VoiceID = voice.ID
			break
		}
	}
	weights := make([]int, len(phrases))
	for i, p := range phrases {
		weights[i] = utf8.RuneCountInString(p)
	}
	start := 0
	for _, scene := range raw.Scenes {
		if len(scene.Lines) == 0 {
			return nil, ErrIncomplete
		}
		for i, l := range scene.Lines {
			if start > 0 && l.Through == start {
				return nil, errRepeatedBoundary
			}
			if l.Through <= start || l.Through > len(phrases) {
				return nil, ErrIncomplete
			}
			if i+1 < len(scene.Lines) {
				l.Through = in.lineEnd(start, l, scene.Lines[i+1])
			}
			original := strings.Join(phrases[start:l.Through], "")
			text := strings.TrimSpace(l.Rewrite)
			if text == "" {
				text = original
			}
			n, originalCount := utf8.RuneCountInString(text), utf8.RuneCountInString(original)
			// Restoring the original in review must also fit a spoken line.
			if originalCount > 740 || n > 740 || (text != original && originalCount+n > 740) {
				return nil, provider.ErrAudioTextTooLong
			}
			if n*5 < originalCount || n > originalCount*2+32 {
				return nil, ErrIncomplete
			}
			seg := Segment{Through: l.Through, Title: clean(scene.Title), Text: text, Direction: clean(l.Direction), Ambience: clean(scene.Ambience),
				AlternateDirection: clean(l.AlternateDirection), AlternateAmbience: clean(scene.AlternateAmbience)}
			// Only the verified words in the spoken text can become a cue.
			// The source evidence is never a separate render instruction.
			in.addWriterSound(&seg, start, original, l)
			s.Segments = append(s.Segments, seg)
			start = l.Through
		}
	}
	if start > 0 && start < len(phrases) {
		// Only reuse a validated prefix from a complete JSON response.
		// Keep the remaining request at most half as large, just like a
		// normal split. Very short fragments still need a fresh plan.
		if start >= len(phrases)-start && s.validate(weights[:start], false) == nil {
			return s, errMissingTail
		}
		return nil, errMissingTail
	}
	if err := s.validate(weights, false); err != nil {
		return nil, ErrIncomplete
	}
	return s, nil
}
