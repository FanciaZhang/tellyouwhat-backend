package voice

import (
	"regexp"
	"slices"
	"strings"
)

type finalOmissionReview struct {
	verified  []PolishOmission
	whole     map[string]bool
	protected map[string]bool
	unlocated bool
}

func (r finalOmissionReview) needsRepair() bool {
	return r.unlocated || len(r.protected) != 0
}

// Keep the original bytes, including internal whitespace. Do not fold punctuation,
// numbers or word boundaries. Count overlapping matches as ambiguous too.
func finalOmissionQuote(text, quote string) string {
	quote = strings.TrimSpace(quote)
	if quote == "" {
		return ""
	}
	if strings.Join(strings.Fields(text), " ") == strings.Join(strings.Fields(quote), " ") {
		return text
	}
	if first := strings.Index(text, quote); first >= 0 && first == strings.LastIndex(text, quote) {
		return quote
	}
	return ""
}

var finalNumber = regexp.MustCompile(`[0-9０-９]+(?:[.．][0-9０-９]+)?`)

// Similar records can differ by only a number. Use the original sentence
// even when the model marked only part of it for omission or silently merged
// records. The speaker and all associated source blocks stay linked.
func restoreDistinctRecords(revision *PolishRevision, selected map[string][]PolishOmission) bool {
	type detail struct{ id, sentence, pattern string }
	var details []detail
	first := map[string]string{}
	variants := map[string]bool{}
	for _, source := range polishSources(PolishRequest{Targets: revision.Targets}) {
		for _, sentence := range finalSpeechSentences(source.Text) {
			key := finalNumber.ReplaceAllString(sentence, "#")
			if key == sentence {
				continue
			}
			if previous, ok := first[key]; ok && previous != sentence {
				variants[key] = true
			}
			first[key] = sentence
			details = append(details, detail{source.ID, sentence, key})
		}
	}
	if len(variants) == 0 {
		return false
	}
	present := map[string]bool{}
	for _, paragraph := range revision.Paragraphs {
		for _, value := range finalNumber.FindAllString(paragraph.Text, -1) {
			present[value] = true
		}
	}
	restored := map[string]bool{}
	for _, item := range details {
		if !variants[item.pattern] {
			continue
		}
		values := finalNumber.FindAllString(item.sentence, -1)
		if !slices.ContainsFunc(values, func(value string) bool { return !present[value] }) {
			continue
		}
		for _, value := range values {
			present[value] = true
		}
		restored[item.id] = true
		delete(selected, item.id)
		revision.Paragraphs = append(revision.Paragraphs, PolishParagraph{Text: item.sentence, Style: "body",
			TargetIDs: finalSourceTargets(revision.Targets, item.id)})
	}
	revision.Omissions = slices.DeleteFunc(revision.Omissions, func(o PolishOmission) bool { return restored[o.SourceID] })
	return len(restored) != 0
}

func finalSourceTargets(targets []PolishTarget, sourceID string) []string {
	var ids []string
	for _, target := range targets {
		if slices.Contains(target.SourceIDs, sourceID) {
			ids = append(ids, target.ID)
		}
	}
	return ids
}

func (g finalOrganizationGroup) validateOmissions(request PolishRequest, selected map[string][]PolishOmission) (finalOmissionReview, error) {
	var review finalOmissionReview
	if len(g.Omissions) == 0 && len(selected) == 0 {
		return review, nil
	}
	sources := polishSources(request)
	review.protected = make(map[string]bool)
	quotes := make(map[string]string)
	for _, item := range g.Omissions {
		var id string
		if item.Source >= 1 && item.Source <= len(sources) {
			source := sources[item.Source-1]
			id = source.ID
			if quote := finalOmissionQuote(source.Text, item.Text); quote != "" {
				if prior := quotes[id]; prior != "" && prior != quote {
					review.protected[id] = true
				}
				quotes[id] = quote
				continue
			}
		}
		// A mismatched number can help locate speech to protect, never
		// authorize deleting the quote from a different speaker.
		found := false
		if quote := strings.TrimSpace(item.Text); quote != "" {
			for _, source := range sources {
				if strings.Contains(source.Text, quote) {
					review.protected[source.ID] = true
					found = true
				}
			}
		}
		if !found {
			if id != "" {
				review.protected[id] = true
			} else {
				review.unlocated = true
			}
		}
	}
	for _, source := range sources {
		id := source.ID
		quote := quotes[id]
		if prior := selected[id]; len(prior) != 0 {
			// A retry never saw the previously verified excerpt. It cannot
			// expand that deletion by citing the remaining words.
			if len(prior) != 1 || prior[0].SourceID != id || finalOmissionQuote(source.Text, prior[0].Text) != prior[0].Text {
				return review, polishInvalid("omission_quote")
			}
			review.verified = append(review.verified, prior[0])
			if quote != "" && quote != prior[0].Text {
				review.protected[id] = true
			}
		} else if quote != "" && !review.protected[id] {
			review.verified = append(review.verified, PolishOmission{SourceID: id, Text: quote, Reason: "situationalInterruption"})
		}
	}
	var err error
	review.whole, err = validatePolishOmissions(review.verified, request)
	return review, err
}

// Repair within this group, in recording order. A turn may be shared by many
// blocks, and a single block may own the entire recording. Never substitute
// target.Text (possibly a previous edit) or the model's rejected quote.
func (r finalOmissionReview) restoreSpeech(targets []PolishTarget, draft []PolishParagraph, sources []SourceUtterance, ownDraft polishAnchorIndex) ([]PolishParagraph, error) {
	locations := map[string][]int{}
	anchors := make([]polishAnchorIndex, len(draft))
	for i, paragraph := range draft {
		anchors[i] = indexPolishAnchors(draft[i : i+1])
		for _, sentence := range finalSpeechSentences(paragraph.Text) {
			locations[sentence] = append(locations[sentence], i)
		}
	}
	// Keep exact occurrences already present, including the useful part of
	// a mixed turn. A fuzzy lexical match cannot authorize losing the rest.
	var evidence []PolishParagraph
	at := 0
	insert := make([][]PolishParagraph, len(draft)+1)
	for _, source := range polishSources(PolishRequest{Targets: targets}) {
		if r.whole[source.ID] {
			continue
		}
		text := retainedPolishSourceText(source, r.verified)
		sentences := finalSpeechSentences(text)
		if r.unlocated && slices.ContainsFunc(sentences, func(sentence string) bool {
			return !ownDraft.matches(polishCanonical(sentence))
		}) {
			r.protected[source.ID] = true
		}
		if !r.protected[source.ID] {
			key := polishCanonical(text)
			for i := at; i < len(anchors); i++ {
				if anchors[i].matches(key) {
					at = i + 1
					break
				}
			}
			continue
		}
		ids := finalSourceTargets(targets, source.ID)
		// Slice the actual transcript so that repeated words, punctuation
		// and internal whitespace survive unchanged.
		rest := text
		for _, sentence := range sentences {
			positions := locations[sentence]
			if len(positions) == 0 {
				continue
			}
			locations[sentence] = positions[1:]
			evidence = append(evidence, PolishParagraph{Text: sentence})
			before, after, _ := strings.Cut(rest, sentence)
			if missing := strings.TrimSpace(before); missing != "" {
				insert[at] = append(insert[at], PolishParagraph{Text: missing, Style: "body", TargetIDs: ids})
			}
			at, rest = max(at, positions[0]+1), after
		}
		if missing := strings.TrimSpace(rest); missing != "" {
			insert[at] = append(insert[at], PolishParagraph{Text: missing, Style: "body", TargetIDs: ids})
		}
	}
	if len(draft) == 0 {
		// iOS requires every uncovered target to be omitted in full. Do not
		// consume retained text or a turn the model simply forgot to cite.
		for _, target := range targets {
			if len(target.Turns) == 0 || finalRetainedText(target) != "" || slices.ContainsFunc(target.Turns, func(turn SourceUtterance) bool {
				return !r.whole[turn.ID] && !r.protected[turn.ID]
			}) {
				return nil, polishInvalid("final_output_missing_group")
			}
		}
	}
	for _, source := range sources {
		if !r.protected[source.ID] {
			evidence = append(evidence, PolishParagraph{Text: source.Text})
		}
	}
	// Check the other direction as well. In particular, an unrelated rewrite
	// cannot become valid just because its source was copied back alongside it.
	support := indexPolishAnchors(evidence)
	var result []PolishParagraph
	for i, additions := range insert {
		for _, paragraph := range additions {
			if len(paragraph.TargetIDs) == 0 {
				return nil, polishInvalid("final_output_invalid_paragraph")
			}
			result = append(result, paragraph)
		}
		if i < len(draft) {
			for _, sentence := range finalSpeechSentences(draft[i].Text) {
				if key := polishCanonical(sentence); len(key) > 0 && !support.matches(key) {
					return nil, polishInvalid("final_output_unanchored_group")
				}
			}
			result = append(result, draft[i])
		}
	}
	return result, nil
}
