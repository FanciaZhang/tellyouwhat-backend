package voice

import (
	"encoding/json"
	"io"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Read only complete tokens. A preview may end inside a paragraph string, but
// never guesses the rest of an edit, source reference or editorial note.
type writtenReader struct {
	*json.Decoder
	raw     string
	preview bool
}

func (r writtenReader) value(depth int, key string) (any, bool, error) {
	// Metadata never drives a preview. Leave it opaque until the manuscript
	// is complete so malformed suggestions cannot fail the paragraph parser.
	if depth == 1 && key == "metadata" {
		var raw json.RawMessage
		err := r.Decode(&raw)
		if r.preview && (err == io.ErrUnexpectedEOF || err == io.EOF) {
			return nil, false, nil
		}
		return raw, err == nil, err
	}
	if depth > 12 {
		return nil, false, ErrInvalid
	}
	offset := r.InputOffset()
	tok, err := r.Token()
	if err != nil {
		if r.preview && (err == io.ErrUnexpectedEOF || err == io.EOF) {
			if key == "text" {
				tail := strings.TrimLeft(r.raw[offset:], ": \t\r\n")
				if strings.HasPrefix(tail, "\"") {
					for n := 0; n <= 12 && n < len(tail); n++ {
						var text string
						if json.Unmarshal([]byte(tail[:len(tail)-n]+"\""), &text) == nil {
							return strings.TrimSuffix(text, "\ufffd"), false, nil
						}
					}
				}
			}
			return nil, false, nil
		}
		return nil, false, ErrInvalid
	}
	switch tok {
	case json.Delim('{'):
		obj := map[string]any{}
		for r.More() {
			if len(obj) >= 32 {
				return nil, false, ErrInvalid
			}
			k, e := r.Token()
			if r.preview && (e == io.EOF || e == io.ErrUnexpectedEOF) {
				return obj, false, nil
			}
			name, ok := k.(string)
			if !ok || len(name) > 64 || strings.HasPrefix(name, "_") {
				return nil, false, ErrInvalid
			}
			if _, exists := obj[name]; exists {
				return nil, false, ErrInvalid
			}
			next, done, e := r.value(depth+1, name)
			if e != nil {
				return nil, false, e
			}
			if next != nil || done {
				obj[name] = next
			}
			if !done {
				return obj, false, nil
			}
		}
		end, e := r.Token()
		if r.preview && e == io.EOF {
			return obj, false, nil
		}
		if end != json.Delim('}') {
			return nil, false, ErrInvalid
		}
		obj["_closed"] = true
		return obj, true, nil
	case json.Delim('['):
		arr := []any{}
		for r.More() {
			if len(arr) >= 1024 {
				return nil, false, ErrInvalid
			}
			v, done, e := r.value(depth+1, "")
			if e != nil {
				return nil, false, e
			}
			if v != nil || done {
				arr = append(arr, v)
			}
			if !done {
				return arr, false, nil
			}
		}
		end, e := r.Token()
		if r.preview && e == io.EOF {
			return arr, false, nil
		}
		if end != json.Delim(']') {
			return nil, false, ErrInvalid
		}
		return arr, true, nil
	default:
		return tok, true, nil
	}
}

var internalWrittenLabel = regexp.MustCompile(`\b[GB][0-9]{1,4}\b|本组|reflowGroup`)

func writtenString(v any, limit int) string {
	s, _ := v.(string)
	if utf8.RuneCountInString(s) > limit || strings.IndexFunc(s, unsafeWrittenRune) >= 0 || internalWrittenLabel.MatchString(s) {
		return ""
	}
	return strings.TrimSpace(s)
}
func writtenTags(v any, maxTags int) []string {
	list, _ := v.([]any)
	var result []string
	for _, item := range list {
		tag := writtenString(item, 18)
		if tag != "" && !slices.Contains(result, tag) {
			result = append(result, tag)
		}
		if len(result) == maxTags {
			break
		}
	}
	return result
}

// A change of quotation marks alone does not change the quoted words.
func writtenFacts(text string) []string {
	facts := writtenProtected.FindAllString(text, -1)
	for i, fact := range facts {
		if words, ok := writtenQuote(fact); ok {
			facts[i] = "quote:" + words
		}
	}
	slices.Sort(facts)
	return facts
}

func writtenQuote(literal string) (string, bool) {
	first, n := utf8.DecodeRuneInString(literal)
	last, m := utf8.DecodeLastRuneInString(literal)
	if first == '「' && last == '」' || first == '『' && last == '』' || first == '“' && last == '”' || first == '"' && last == '"' {
		return literal[n : len(literal)-m], true
	}
	return "", false
}

// Reinsert missing delimiters only around one exact, unquoted occurrence.
func restoreWrittenQuotes(source, text string) string {
	for _, span := range writtenProtected.FindAllStringIndex(source, -1) {
		literal := source[span[0]:span[1]]
		words, quoted := writtenQuote(literal)
		if !quoted || words == "" || strings.Count(text, words) != 1 {
			continue
		}
		pos := strings.Index(text, words)
		end := pos + len(words)
		left, _ := utf8.DecodeLastRuneInString(text[:pos])
		right, _ := utf8.DecodeRuneInString(text[end:])
		sourceLeft, _ := utf8.DecodeLastRuneInString(source[:span[0]])
		sourceRight, _ := utf8.DecodeRuneInString(source[span[1]:])
		first, _ := utf8.DecodeRuneInString(words)
		last, _ := utf8.DecodeLastRuneInString(words)
		if !safeBoundary(text, pos) || !safeBoundary(text, end) ||
			!writtenQuoteEdge(first, left, sourceLeft) || !writtenQuoteEdge(last, right, sourceRight) {
			continue
		}
		if slices.ContainsFunc(writtenProtected.FindAllStringIndex(text, -1), func(span []int) bool {
			return span[0] < end && span[1] > pos
		}) {
			continue
		}
		text = text[:pos] + literal + text[end:]
	}
	return text
}

// Avoid quoting part of a different word. Without spaces, require the same adjacent letter as in the source.
func writtenQuoteEdge(inside, outside, sourceOutside rune) bool {
	if syntax.IsWordChar(inside) && syntax.IsWordChar(outside) {
		return false
	}
	return !unicode.IsLetter(inside) || !unicode.IsLetter(outside) || outside == sourceOutside
}

// A merged paragraph can quote most of a source verbatim but omit its ID.
// Only repair an unambiguous, complete sentence in the same reflow group.
func recoverWrittenSource(original []string, first int, seen map[int]bool, paragraphs []WrittenParagraph) bool {
	if len(seen)+1 != len(original) {
		return false
	}
	for i, source := range original {
		id := first + i
		if seen[id] {
			continue
		}
		for _, sentence := range polishSourceSentences(source) {
			n := utf8.RuneCountInString(sentence)
			if n < 24 || n*2 <= utf8.RuneCountInString(source) {
				continue
			}
			for j, other := range original {
				if j != i && strings.Contains(other, sentence) {
					return false
				}
			}
			match := -1
			for j, paragraph := range paragraphs {
				// A preceding sentence can become a clause when paragraphs merge.
				if slices.ContainsFunc(polishSourceSentences(paragraph.Text), func(candidate string) bool {
					return candidate == sentence || strings.HasSuffix(candidate, "，"+sentence)
				}) {
					if match >= 0 {
						return false
					}
					match = j
				}
			}
			if match < 0 || len(paragraphs[match].From) >= 32 {
				return false
			}
			paragraphs[match].From = append(paragraphs[match].From, id)
			return true
		}
	}
	return false
}

func decodeWritten(text string, plan OrganizationPlan, preview bool) (*WrittenResult, error) {
	if len(text) > 1<<20 || !utf8.ValidString(text) {
		return nil, polishInvalid("written_output_limit")
	}
	reader := writtenReader{json.NewDecoder(strings.NewReader(text)), text, preview}
	value, closed, err := reader.value(0, "")
	root, ok := value.(map[string]any)
	if err != nil || !ok || !preview && (!closed || !json.Valid([]byte(text))) {
		return nil, polishInvalid("written_invalid_json")
	}
	section := plan.Sections[0]
	targets := section.Polish.Targets
	result := &WrittenResult{Version: WrittenVersion, Mode: "proofread"}
	if section.WritingStyle == writtenProofreadStyle {
		blocks, _ := root["blocks"].([]any)
		if len(blocks) > len(targets) || !preview && len(blocks) != len(targets) {
			return nil, polishInvalid("written_block_count")
		}
		seen := map[int]bool{}
		for _, item := range blocks {
			block, _ := item.(map[string]any)
			if preview && block["id"] == nil {
				break
			}
			id, _ := block["id"].(string)
			index, e := strconv.Atoi(strings.TrimPrefix(id, "B"))
			if e != nil || index <= 0 || index > len(targets) || id != "B"+strconv.Itoa(index) || seen[index] {
				return nil, polishInvalid("written_block_id")
			}
			seen[index] = true
			source := targets[index-1].Text
			edits, ok := block["edits"].([]any)
			if !ok && block["_closed"] == true || len(edits) > 128 {
				return nil, polishInvalid("written_edits_missing")
			}
			var accepted []WrittenEdit
			protected := writtenProtected.FindAllStringIndex(source, -1)
			for _, raw := range edits {
				obj, _ := raw.(map[string]any)
				if obj["_closed"] != true {
					continue
				}
				edit, valid := locateEdit(source, index, obj, protected)
				if !valid {
					continue
				}
				if slices.ContainsFunc(accepted, func(prev WrittenEdit) bool {
					return prev.Start == edit.Start || prev.End > edit.Start && prev.Start < edit.End
				}) {
					continue
				}
				accepted = append(accepted, edit)
			}
			if block["_closed"] == true && strings.HasPrefix(strings.ToLower(plan.Language), "zh") {
				accepted = completeChineseCommas(source, index, protected, accepted)
			}
			result.Edits = append(result.Edits, accepted...)
			if len(result.Edits) > 2048 {
				return nil, polishInvalid("written_output_limit")
			}
			if block["_closed"] == true {
				result.Checked = append(result.Checked, index)
			} else {
				result.ActiveBlock = index
			}
		}
		return result, nil
	}
	result.Mode = "rewrite"
	result.Direction = writtenString(root["direction"], 64)
	groups, _ := root["groups"].([]any)
	ranges := finalTargetRanges(targets, true)
	if len(groups) > len(ranges) || !preview && len(groups) != len(ranges) {
		return nil, polishInvalid("written_group_count")
	}
	chars := 0
	var body []string
	restoredQuotes, changed := false, false
	for g, raw := range groups {
		group, _ := raw.(map[string]any)
		if preview && group["id"] == nil {
			break
		}
		if group["id"] != "G"+strconv.Itoa(g+1) {
			return nil, polishInvalid("written_group_id")
		}
		span := ranges[g]
		fixed := targets[span.start].ReflowGroup == 0
		paragraphs, _ := group["paragraphs"].([]any)
		if len(paragraphs) > 32 || fixed && len(paragraphs) > 1 || group["_closed"] == true && len(paragraphs) == 0 {
			return nil, polishInvalid("written_paragraph_count")
		}
		seen := map[int]bool{}
		start := len(result.Paragraphs)
		var original []string
		for i := span.start; i < span.end; i++ {
			original = append(original, targets[i].Text)
		}
		for _, item := range paragraphs {
			par, _ := item.(map[string]any)
			out := WrittenParagraph{ID: len(result.Paragraphs) + 1, Group: g + 1, Note: writtenString(par["note"], 64), Tags: writtenTags(par["changes"], 2), Closed: par["_closed"] == true}
			from, _ := par["from"].([]any)
			for _, v := range from {
				id, _ := v.(string)
				b, e := strconv.Atoi(strings.TrimPrefix(id, "B"))
				if e != nil || b <= span.start || b > span.end || id != "B"+strconv.Itoa(b) || slices.Contains(out.From, b) {
					out.From = nil
					break
				}
				out.From = append(out.From, b)
			}
			if len(out.From) == 0 {
				if !out.Closed && len(from) == 0 {
					break
				}
				for i := span.start; i < span.end; i++ {
					out.From = append(out.From, i+1)
				}
				out.Note = ""
				out.Tags = nil
			}
			for _, b := range out.From {
				seen[b] = true
			}
			out.Text, _ = par["text"].(string)
			n := utf8.RuneCountInString(out.Text)
			chars += n
			if n > 6000 || chars > MaxContextCharacters || out.ID > 1024 || strings.IndexFunc(out.Text, func(r rune) bool { return r != '\n' && r != '\r' && r != '\t' && r != '\u200d' && unsafeWrittenRune(r) }) >= 0 {
				return nil, polishInvalid("written_output_limit")
			}
			// A single-source prefix can still finish verbatim. Publish the note once the change is certain.
			if len(original) == 1 && strings.HasPrefix(original[0], out.Text) && (!out.Closed || out.Text == original[0]) {
				out.Note, out.Tags = "", nil
			}
			if out.Closed {
				expected := ""
				if fixed {
					expected = writtenLineBreaks(targets[span.start].Text)
				}
				if strings.TrimSpace(out.Text) == "" || writtenLineBreaks(out.Text) != expected {
					return nil, polishInvalid("written_paragraph_layout")
				}
			}
			result.Paragraphs = append(result.Paragraphs, out)
			body = append(body, out.Text)
		}
		if group["_closed"] == true {
			if len(seen) != len(original) && !recoverWrittenSource(original, span.start+1, seen, result.Paragraphs[start:]) {
				return nil, polishInvalid("written_missing_source")
			}
			before, after := strings.Join(original, "\n"), strings.Join(body[start:], "\n")
			if utf8.RuneCountInString(before) > 100 && utf8.RuneCountInString(after)*5 < utf8.RuneCountInString(before) {
				return nil, polishInvalid("written_content_loss")
			}
			facts := writtenFacts(before)
			if !slices.Equal(facts, writtenFacts(after)) {
				if preview {
					return nil, polishInvalid("written_fact_changed")
				}
				repaired := restoreWrittenQuotes(before, after)
				if !slices.Equal(facts, writtenFacts(repaired)) {
					return nil, polishInvalid("written_fact_changed")
				}
				restoredQuotes = true
				rows := []string{repaired}
				if !fixed {
					rows = strings.Split(repaired, "\n")
				}
				for i, text := range rows {
					n := utf8.RuneCountInString(text)
					chars += n - utf8.RuneCountInString(body[start+i])
					if n > 6000 || chars > MaxContextCharacters {
						return nil, polishInvalid("written_output_limit")
					}
					body[start+i] = text
					result.Paragraphs[start+i].Text = text
				}
				after = repaired
			}
			changed = changed || before != after
		}
	}
	if restoredQuotes && !changed {
		return nil, polishInvalid("written_fact_changed")
	}
	result.Summary = writtenString(root["summary"], 180)
	if !preview {
		result.Tags = writtenTags(root["changes"], 3)
		var meta map[string]json.RawMessage
		raw, _ := root["metadata"].(json.RawMessage)
		_ = json.Unmarshal(raw, &meta)
		m := finalMetadata(plan.Metadata, meta, body)
		result.Metadata = &m
	}
	return result, nil
}
