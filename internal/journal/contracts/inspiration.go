package contracts

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxInspirationItems = 2
	maxQuoteRunes       = 80
	maxQuestionRunes    = 60
	maxHighlightRunes   = 120
	maxAfterDays        = 365
	maxUntilDays        = 540
)

// A compact subset of unambiguous IDs in JournalApp's CoverStudio catalog.
// The provider sees only these names, never artwork or personal sticker data.
var inspirationStickers = strings.Fields(`auto
lemon seed newLeaf leaves flower bloom cactus dandelion autumn cherry
peaks lake woodland island sunset lighthouse city balcony sail plane hike suitcase map
sunny showers rainbow snow moon
puppy cat bunny bird fish butterfly
coffee tea toast noodles hotpot fruit scoop slice
book journal camera music record paint craft chess movie
run walk cycle yoga swim badminton picnic
moving lamp laptop notes focus
hands chat mail cheers familyHug story
hopeful calmPerson happyPerson balance selfHug
birthday present graduate fireworks lantern compass puzzle`)

type Inspiration struct {
	Followups  []InspirationFollowup `json:"followups"`
	Highlights []string              `json:"highlights"`
}

type InspirationFollowup struct {
	SourceQuote string `json:"sourceQuote"`
	Question    string `json:"question"`
	AfterDays   int    `json:"afterDays"`
	UntilDays   int    `json:"untilDays"`
	StickerID   string `json:"stickerID,omitempty"`
}

// Decode the two lists and their items independently. An advisory type error
// must not turn a usable manuscript or tag result into a paid retry.
func (i *Inspiration) UnmarshalJSON(data []byte) error {
	*i = Inspiration{Followups: []InspirationFollowup{}, Highlights: []string{}}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		return nil
	}
	var followups, highlights []json.RawMessage
	_ = json.Unmarshal(fields["followups"], &followups)
	_ = json.Unmarshal(fields["highlights"], &highlights)
	for _, raw := range followups {
		var f InspirationFollowup
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&f) == nil && f.SourceQuote != "" {
			i.Followups = append(i.Followups, f)
		}
	}
	for _, raw := range highlights {
		var quote string
		if json.Unmarshal(raw, &quote) == nil && quote != "" {
			i.Highlights = append(i.Highlights, quote)
		}
	}
	return nil
}

// The model assesses context. Independently reject obvious sensitive topics,
// identifiers and contact details even when the model copied them verbatim.
var privateInspiration = regexp.MustCompile(`(?i)https?://|www\.|[@＠]|(?:\p{Nd}[ ().+\-]*){6}|` +
	`身份证|银行卡|验证码|密码|住址|门牌|联系方式|手机号|邮箱|微信号|(?:路|街|巷)\s*\p{Nd}+号|` +
	`医疗|医院|看病|患病|生病|复诊|复查|确诊|诊断|病情|治疗|手术|住院|体检|化疗|癌症|抑郁|自杀|流产|怀孕|` +
	`去世|离世|过世|病逝|葬礼|丧亲|哀悼|分手|离婚|家暴|创伤|考试|高考|中考|考研|查分|` +
	`\b(?:address|password|phone|email|medical|hospital|diagnosis|diagnosed|surgery|cancer|therapy|pregnancy|miscarriage|depression|suicide|grief|funeral|died|passed away|divorce|breakup|trauma|exams?|examinations?)\b`)

func inspirationText(text string, limit int, names map[string]bool) bool {
	if text == "" || strings.TrimSpace(text) != text || !utf8.ValidString(text) || utf8.RuneCountInString(text) > limit ||
		!strings.ContainsFunc(text, unicode.IsLetter) ||
		strings.IndexFunc(text, func(r rune) bool {
			return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' || r == '\ufffc' || r == utf8.RuneError
		}) >= 0 || privateInspiration.MatchString(text) {
		return false
	}
	lower := strings.ToLower(text)
	for name := range names {
		if strings.Contains(lower, name) {
			return false
		}
	}
	return true
}

func (f InspirationFollowup) valid(names map[string]bool) bool {
	if f.AfterDays < 1 || f.AfterDays > maxAfterDays || f.UntilDays < f.AfterDays || f.UntilDays > maxUntilDays ||
		!inspirationText(f.Question, maxQuestionRunes, names) {
		return false
	}
	switch strings.TrimRight(strings.ToLower(f.Question), " ?？。!！…") {
	case "后来呢", "然后呢", "后来怎么样了", "怎么样了", "what happened next", "and then":
		return false
	}
	return true
}

// ForBody returns only excerpts from a single final paragraph. Never use a
// title, a book name, a pre-rewrite draft or omitted speech as evidence.
func (i *Inspiration) ForBody(paragraphs []string, tags []Tag, speakers ...string) *Inspiration {
	if i == nil {
		return nil
	}
	names := map[string]bool{}
	for _, name := range speakers {
		names[strings.ToLower(strings.TrimSpace(name))] = true
	}
	for _, tag := range tags {
		if tag.Type == "person" {
			names[strings.ToLower(tag.Name)] = true
		}
	}
	for _, label := range []string{"", "我", "i", "me"} {
		delete(names, label)
	}
	grounded := func(quote string, limit int) bool {
		return inspirationText(quote, limit, names) && slices.ContainsFunc(paragraphs, func(p string) bool {
			return strings.Contains(p, quote)
		})
	}
	result := &Inspiration{Followups: []InspirationFollowup{}, Highlights: []string{}}
	for _, f := range i.Followups {
		if !f.valid(names) || !grounded(f.SourceQuote, maxQuoteRunes) {
			continue
		}
		if slices.ContainsFunc(result.Followups, func(prev InspirationFollowup) bool {
			return prev.SourceQuote == f.SourceQuote || prev.Question == f.Question
		}) {
			continue
		}
		// A missing or invented picture must never cost a valid question.
		if f.StickerID == "auto" || !slices.Contains(inspirationStickers, f.StickerID) {
			f.StickerID = ""
		}
		result.Followups = append(result.Followups, f)
		if len(result.Followups) == maxInspirationItems {
			break
		}
	}
	for _, quote := range i.Highlights {
		if grounded(quote, maxHighlightRunes) && !slices.Contains(result.Highlights, quote) {
			result.Highlights = append(result.Highlights, quote)
			if len(result.Highlights) == maxInspirationItems {
				break
			}
		}
	}
	if len(result.Followups)+len(result.Highlights) == 0 {
		return nil
	}
	return result
}

// The provider's strict schema requires every property. Null maps to an
// omitted inspiration on the public response.
func AddInspirationSchema(schema map[string]any) {
	text := func(maximum int) map[string]any {
		return map[string]any{"type": "string", "minLength": 1, "maxLength": maximum}
	}
	followup := map[string]any{
		"type": "object", "additionalProperties": false,
		"required": []string{"sourceQuote", "question", "afterDays", "untilDays", "stickerID"},
		"properties": map[string]any{
			"sourceQuote": text(maxQuoteRunes),
			"question":    text(maxQuestionRunes),
			"afterDays":   map[string]any{"type": "integer", "minimum": 1, "maximum": maxAfterDays},
			"untilDays":   map[string]any{"type": "integer", "minimum": 1, "maximum": maxUntilDays},
			"stickerID":   map[string]any{"type": "string", "enum": inspirationStickers},
		},
	}
	schema["required"] = append(schema["required"].([]string), "inspiration")
	schema["properties"].(map[string]any)["inspiration"] = map[string]any{
		"type": []string{"object", "null"}, "additionalProperties": false,
		"required": []string{"followups", "highlights"},
		"properties": map[string]any{
			"followups":  map[string]any{"type": "array", "maxItems": maxInspirationItems, "items": followup},
			"highlights": map[string]any{"type": "array", "maxItems": maxInspirationItems, "items": text(maxHighlightRunes)},
		},
	}
}
