package voice

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

const OrganizationVersion = "journal-voice-organization-v1"
const FinalOrganizationVersion = "journal-voice-organization-v2"
const MaxOrganizationBytes = 2 * 1024 * 1024

// The client accepts up to 8 MiB of base64 for a task result. Bound transport
// memory using that envelope, independent of manuscript length and token usage.
const organizationResponseBytes = 8 * 1024 * 1024 / 4 * 3
const writtenOrganizationSource = "written"
const dictationSource = "dictation"
const writtenProofreadStyle = "proofread"

// Each section is separated by a manual or non-text block in the manuscript.
// Models may combine speech within a section, never across those boundaries.
type OrganizationPlan struct {
	AutomaticNarrator bool                      `json:"automaticNarrator,omitempty"`
	Version           string                    `json:"version"`
	FirstBlock        int                       `json:"firstBlock,omitempty"`
	Language          string                    `json:"language,omitempty"`
	Source            string                    `json:"source,omitempty"`
	Sections          []Snapshot                `json:"sections"`
	Metadata          *FinalOrganizationContext `json:"metadata,omitempty"`

	// The worker derives these from raw turns or a validated dictation plan.
	// The client cannot supply the first pass or bypass its validation.
	recordingDraft bool
	recordingCopy  string
}

type OrganizationState struct {
	Section              int
	Next                 int
	Results              []PolishRevision
	Paragraphs           []PolishParagraph
	Questions            []string
	Clarifications       []Clarification
	Omitted              map[string][]PolishOmission
	InvalidResultRetries int
	PreservedSource      bool
	CompletedFragments   int
	TotalFragments       int
	Manuscript           *Manuscript                `json:",omitempty"`
	Written              *WrittenResult             `json:",omitempty"`
	Sequence             int                        `json:",omitempty"`
	FinalMetadata        *FinalOrganizationMetadata `json:",omitempty"`
}

type organizationFragment struct {
	Target    PolishTarget
	Originals []string
}

type OrganizationWork struct {
	Snapshot  Snapshot
	Next      int
	mapping   map[string][]string
	retained  int
	fragments []organizationFragment
}

func (p OrganizationPlan) Validate() error {
	final := p.Version == FinalOrganizationVersion || p.Version == WrittenVersion
	written := p.Source == writtenOrganizationSource
	if (!final && p.Version != OrganizationVersion) || len(p.Sections) == 0 || len(p.Sections) > 256 ||
		(p.Source != "" && !(p.Source == dictationSource && p.canDraftDictation()) && (!written || !final || len(p.Sections) != 1)) ||
		(!final && p.Metadata != nil) || (final && !p.Metadata.valid()) {
		return ErrInvalid
	}
	if p.Version == WrittenVersion {
		if !written || p.Metadata.SuggestIllustration || p.FirstBlock < 0 || len(p.Language) > 32 || strings.IndexFunc(p.Language, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-')
		}) >= 0 {
			return ErrInvalid
		}
		style := p.Sections[0].WritingStyle
		if style != writtenProofreadStyle && writtenRewritePrompts[style] == "" || style == writtenProofreadStyle && p.Metadata.SuggestLibrary {
			return ErrInvalid
		}
	} else if p.FirstBlock != 0 || p.Language != "" {
		return ErrInvalid
	}
	raw, err := json.Marshal(p)
	if err != nil || len(raw) > MaxOrganizationBytes {
		return ErrInvalid
	}
	ids, sources, count, targets := map[string]bool{}, map[string]SourceUtterance{}, 0, 0
	for _, section := range p.Sections {
		request := section.Polish
		rewrite := written && writtenRewritePrompts[section.WritingStyle] != ""
		if request == nil || request.Lightweight || request.Paused || request.Deferred || section.Identity != nil ||
			section.RecordingContext != nil || section.Revision < 0 || len(section.Words) > 32 ||
			len(request.Targets) == 0 || len(request.Context) > 2 || len(request.ReusableContextIDs) > 0 || validateNarrator(request.Narrator) != nil {
			return ErrInvalid
		}
		if written && (len(request.Context) != 0 || request.Narrator != nil || request.SelectionContext != nil || len(request.ConfirmedDetails) != 0) {
			return ErrInvalid
		}
		for _, t := range request.Targets {
			targets++
			if uuid.Validate(t.ID) != nil || ids[t.ID] || !validPolishStyle(t.Style) ||
				len(t.Turns) > 512 || len(t.SourceIDs) > 512 ||
				len(t.SourceKeys) != 0 && len(t.SourceKeys) != len(t.Turns) ||
				len(t.SourceOffsets) != 0 && len(t.SourceOffsets) != len(t.Turns) ||
				t.ReflowGroup != 0 && (!rewrite || t.Style != "body" || t.ReflowGroup < 1 || t.ReflowGroup > 1024) {
				return ErrInvalid
			}
			ids[t.ID] = true
			if written {
				length := utf8.RuneCountInString(t.Text)
				if strings.TrimSpace(t.Text) == "" || length > 6000 || t.SourceText != "" || t.RetainedText != "" ||
					len(t.SourceIDs)+len(t.Turns)+len(t.SourceKeys)+len(t.SourceOffsets) != 0 || t.IdentityCorrection || t.CompleteSource {
					return ErrInvalid
				}
				count += length
				continue
			}
			for _, id := range t.SourceIDs {
				if uuid.Validate(id) != nil {
					return ErrInvalid
				}
			}
			for _, text := range []string{t.Text, t.SourceText, t.RetainedText} {
				if utf8.RuneCountInString(text) > MaxContextCharacters {
					return ErrInvalid
				}
			}
			for _, key := range t.SourceKeys {
				if uuid.Validate(key) != nil {
					return ErrInvalid
				}
			}
			for _, offset := range t.SourceOffsets {
				if offset < 0 || offset > MaxContextCharacters {
					return ErrInvalid
				}
			}
			if len(t.Turns) == 0 {
				count += utf8.RuneCountInString(t.SourceText) + utf8.RuneCountInString(t.RetainedText)
			}
			for _, u := range t.Turns {
				if uuid.Validate(u.ID) != nil || !slices.Contains(t.SourceIDs, u.ID) || !validPersonID(u.PersonID) || !u.validExclusions() ||
					len(u.Person) > 240 || len(u.Speaker) > 200 || u.StartMilliseconds < 0 || u.EndMilliseconds < u.StartMilliseconds || u.EndMilliseconds > SessionMilliseconds {
					return ErrInvalid
				}
				if previous, found := sources[u.ID]; found {
					if !previous.Equal(u) {
						return ErrInvalid
					}
				} else {
					sources[u.ID] = u
					count += utf8.RuneCountInString(u.Text)
				}
			}
		}
		if final {
			continue
		}
		// Validate the same bounded requests that will actually reach a model.
		state := OrganizationState{}
		fragments := organizationFragments(section)
		if len(fragments) == 0 || len(fragments) > 1024 {
			return ErrInvalid
		}
		for state.Next < len(fragments) {
			work, err := state.work(section, fragments)
			if err != nil || work.Next <= state.Next || work.Snapshot.Validate() != nil {
				return ErrInvalid
			}
			state.Next = work.Next
		}
	}
	if p.FirstBlock > targets || targets > 1024 || count == 0 || count > MaxContextCharacters {
		return ErrInvalid
	}
	return nil
}

func (p OrganizationPlan) fragmentCount() int {
	count := 0
	for _, section := range p.Sections {
		count += len(organizationFragments(section))
	}
	return count
}

func organizationFragments(section Snapshot) []organizationFragment {
	targets := section.Polish.Targets
	parent := make([]int, len(targets))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	owners := map[string]int{}
	for i, t := range targets {
		for _, id := range t.SourceIDs {
			if prior, ok := owners[id]; ok {
				parent[find(i)] = find(prior)
			} else {
				owners[id] = i
			}
		}
	}
	groups := map[int][]int{}
	order := []int{}
	for i := range targets {
		key := find(i)
		if groups[key] == nil {
			order = append(order, key)
		}
		groups[key] = append(groups[key], i)
	}
	fragments := []organizationFragment{}
	for _, key := range order {
		originals, turns, seen := []string{}, []SourceUtterance{}, map[string]bool{}
		style, identityCorrection := "body", false
		retained := []string{}
		for _, i := range groups[key] {
			t := targets[i]
			if t.Style != "body" {
				style = t.Style
			}
			identityCorrection = identityCorrection || t.IdentityCorrection
			originals = append(originals, t.ID)
			if !t.CompleteSource && strings.TrimSpace(t.RetainedText) != "" {
				retained = append(retained, t.RetainedText)
			}
			for _, u := range t.Turns {
				if !seen[u.ID] {
					turns = append(turns, u)
					seen[u.ID] = true
				}
			}
			if len(t.Turns) == 0 && strings.TrimSpace(t.SourceText) != "" {
				turns = append(turns, SourceUtterance{ID: uuid.NewSHA1(uuid.NameSpaceOID, []byte(t.ID+"/source")).String(), Text: t.SourceText})
			}
		}
		for n, text := range retained {
			id := uuid.NewSHA1(uuid.NameSpaceOID, []byte(strings.Join(originals, "/")+fmt.Sprint("/retained/", n))).String()
			fragments = append(fragments, organizationFragment{Target: PolishTarget{ID: id, Text: text, RetainedText: text, Style: style, IdentityCorrection: identityCorrection}, Originals: originals})
		}
		for _, u := range turns {
			for offset, text := range splitOrganizationText(u.content()) {
				turn := u
				turn.Text = text
				turn.ExcludedText = nil
				id := uuid.NewSHA1(uuid.NameSpaceOID, []byte(strings.Join(originals, "/")+u.ID+fmt.Sprint("/", offset))).String()
				fragments = append(fragments, organizationFragment{Target: PolishTarget{ID: id, Text: text, SourceText: text, Turns: []SourceUtterance{turn}, SourceIDs: []string{turn.ID}, Style: style, IdentityCorrection: identityCorrection, CompleteSource: true}, Originals: originals})
			}
		}
	}
	// Generated paragraph positions are not the recording's chronology.
	if !slices.ContainsFunc(fragments, func(f organizationFragment) bool {
		return len(f.Target.Turns) != 1 || f.Target.Turns[0].EndMilliseconds <= f.Target.Turns[0].StartMilliseconds
	}) {
		slices.SortStableFunc(fragments, func(a, b organizationFragment) int {
			return cmp.Compare(a.Target.Turns[0].StartMilliseconds, b.Target.Turns[0].StartMilliseconds)
		})
	}
	return fragments
}

func splitOrganizationText(text string) []string {
	result := []string{}
	chars := []rune(text)
	for len(chars) > 0 {
		end := min(900, len(chars))
		if end < len(chars) {
			for i := end - 1; i >= end/2; i-- {
				if strings.ContainsRune("。！？.!?；;\n", chars[i]) {
					end = i + 1
					break
				}
			}
		}
		if strings.TrimSpace(string(chars[:end])) != "" {
			result = append(result, string(chars[:end]))
		}
		chars = chars[end:]
	}
	return result
}

func (s OrganizationState) Work(p OrganizationPlan) (OrganizationWork, error) {
	if p.Version == FinalOrganizationVersion || p.Version == WrittenVersion {
		if p.Source == dictationSource {
			p.recordingDraft = true
			if s.Manuscript != nil {
				p.recordingCopy = s.Manuscript.Draft
			}
		}
		return OrganizationWork{Snapshot: Snapshot{finalOrganization: &p, invalidResultRetries: s.InvalidResultRetries, finalOmissions: s.Omitted}}, nil
	}
	if s.Section < 0 || s.Section >= len(p.Sections) {
		return OrganizationWork{}, ErrInvalid
	}
	section := p.Sections[s.Section]
	return s.work(section, organizationFragments(section))
}

func (s OrganizationState) work(section Snapshot, fragments []organizationFragment) (OrganizationWork, error) {
	if s.Next < 0 || s.Next >= len(fragments) {
		return OrganizationWork{}, ErrInvalid
	}
	// Short complete narratives need their beginning and ending in the same call.
	recovering := s.InvalidResultRetries > 0
	if !recovering && s.Next == 0 && section.Polish.Narrator != nil && len(section.Polish.Targets) <= 128 && section.Polish.SelectionContext == nil {
		request := *section.Polish
		sources := polishSources(request)
		characters := 0
		for _, source := range sources {
			characters += utf8.RuneCountInString(source.Text)
		}
		complete := characters > 0 && characters <= 3000 && !slices.ContainsFunc(request.Targets, func(t PolishTarget) bool {
			return !t.CompleteSource || t.Style != "body" || len(t.Turns) == 0 || len(t.Turns) > 12 || len(t.SourceIDs) > 12
		}) && !slices.ContainsFunc(sources, func(u SourceUtterance) bool {
			return u.PersonID != request.Narrator.PersonID || u.EndMilliseconds <= u.StartMilliseconds
		})
		if complete {
			request.wholeNarrative = true
			request.Targets = slices.Clone(request.Targets)
			start := func(t PolishTarget) int {
				n := SessionMilliseconds
				for _, u := range t.Turns {
					n = min(n, u.StartMilliseconds)
				}
				return n
			}
			slices.SortStableFunc(request.Targets, func(a, b PolishTarget) int { return cmp.Compare(start(a), start(b)) })
			work := OrganizationWork{Snapshot: section, Next: len(fragments), mapping: map[string][]string{}, fragments: fragments}
			work.Snapshot.Organization, work.Snapshot.Polish = true, &request
			work.Snapshot.Blocks = slices.Clone(request.Context)
			for _, t := range request.Targets {
				work.mapping[t.ID] = []string{t.ID}
				work.Snapshot.Blocks = append(work.Snapshot.Blocks, Block{ID: t.ID, Text: t.Text, Style: t.Style})
			}
			if err := work.Snapshot.Validate(); err == nil {
				return work, nil
			}
		}
	}
	request := PolishRequest{ConfirmedDetails: slices.Clone(section.Polish.ConfirmedDetails), Narrator: section.Polish.Narrator, Context: slices.Clone(section.Polish.Context), SelectionContext: section.Polish.SelectionContext}
	work := OrganizationWork{mapping: map[string][]string{}}
	characterLimit, targetLimit := 900, 8
	if recovering {
		// A rejected window retries from the same cursor without asking the
		// model to reproduce previously validated prose.
		request.Context, request.SelectionContext = nil, nil
		targetLimit = 4
	} else if request.Narrator != nil && !slices.ContainsFunc(fragments, func(fragment organizationFragment) bool {
		target := fragment.Target
		return target.Style != "body" || !target.CompleteSource || len(target.Turns) != 1 || target.Turns[0].PersonID != request.Narrator.PersonID
	}) {
		characterLimit, targetLimit = 1600, 12
	}
	// Keep only bounded, already validated prose editable for continuation.
	for i := len(s.Paragraphs) - 1; !recovering && i >= 0 && work.retained < 2; i-- {
		paragraph := s.Paragraphs[i]
		// Keep unanswered choices executable while later audio is organized.
		if slices.ContainsFunc(s.Clarifications, func(q Clarification) bool {
			return slices.ContainsFunc(q.Choices, func(c ClarificationChoice) bool {
				return slices.ContainsFunc(c.Edits, func(e ClarificationEdit) bool { return len(clarificationRanges(e.Anchor, paragraph.Text)) > 0 })
			})
		}) {
			break
		}
		if utf8.RuneCountInString(paragraph.Text) > 600 {
			break
		}
		id := uuid.NewSHA1(uuid.NameSpaceOID, []byte(fmt.Sprint("organization-context/", s.Section, "/", s.Next, "/", i))).String()
		request.Targets = append([]PolishTarget{{ID: id, Text: paragraph.Text, RetainedText: paragraph.Text, Style: paragraph.Style}}, request.Targets...)
		work.mapping[id] = slices.Clone(paragraph.TargetIDs)
		work.retained++
	}
	characters, seen := 0, map[string]bool{}
	for i := s.Next; i < len(fragments); i++ {
		f := fragments[i]
		n := utf8.RuneCountInString(f.Target.SourceText) + utf8.RuneCountInString(f.Target.RetainedText)
		duplicate := slices.ContainsFunc(f.Target.SourceIDs, func(id string) bool { return seen[id] })
		if len(work.fragments) > 0 && (characters+n > characterLimit || len(request.Targets) >= targetLimit || duplicate) {
			break
		}
		request.Targets = append(request.Targets, f.Target)
		work.fragments = append(work.fragments, f)
		work.mapping[f.Target.ID] = f.Originals
		for _, id := range f.Target.SourceIDs {
			seen[id] = true
		}
		characters += n
		work.Next = i + 1
	}
	work.Snapshot = Snapshot{Organization: true, Revision: section.Revision, WritingStyle: section.WritingStyle, Words: section.Words,
		DictationMode: true, Narrator: request.Narrator, Polish: &request, IllustrationSuggestionsEnabled: section.IllustrationSuggestionsEnabled}
	for _, b := range request.Context {
		work.Snapshot.Blocks = append(work.Snapshot.Blocks, b)
	}
	for _, t := range request.Targets {
		work.Snapshot.Blocks = append(work.Snapshot.Blocks, Block{ID: t.ID, Text: t.Text, Style: t.Style})
	}
	if err := work.Snapshot.Validate(); err != nil {
		return OrganizationWork{}, err
	}
	return work, nil
}

func (w OrganizationWork) preservingSource() *PolishRevision {
	var paragraphs []PolishParagraph
	for _, fragment := range w.fragments {
		t := fragment.Target
		text := t.SourceText
		if text == "" {
			text = t.RetainedText
		}
		if strings.TrimSpace(text) != "" {
			paragraphs = append(paragraphs, PolishParagraph{Text: text, Style: t.Style, TargetIDs: []string{t.ID}})
		}
	}
	return &PolishRevision{Paragraphs: paragraphs}
}

func (s *OrganizationState) Advance(plan OrganizationPlan, work OrganizationWork, result *PolishRevision) error {
	copy := *s
	copy.Omitted, copy.Questions, copy.Results = maps.Clone(s.Omitted), slices.Clone(s.Questions), slices.Clone(s.Results)
	copy.Clarifications = slices.Clone(s.Clarifications)
	if err := copy.advance(plan, work, result); err != nil {
		return err
	}
	copy.InvalidResultRetries = 0
	copy.CompletedFragments += work.Next - s.Next
	*s = copy
	return nil
}

func (s *OrganizationState) advance(plan OrganizationPlan, work OrganizationWork, result *PolishRevision) error {
	if result == nil || result.Lightweight || result.RequiresFullOrganization || work.Next <= s.Next || s.Section >= len(plan.Sections) {
		return ErrInvalid
	}
	next := slices.Clone(s.Paragraphs[:len(s.Paragraphs)-work.retained])
	for _, p := range result.Paragraphs {
		ids := []string{}
		for _, id := range p.TargetIDs {
			originals, ok := work.mapping[id]
			if !ok {
				return ErrInvalid
			}
			for _, original := range originals {
				if !slices.Contains(ids, original) {
					ids = append(ids, original)
				}
			}
		}
		if len(ids) == 0 {
			return ErrInvalid
		}
		next = append(next, PolishParagraph{Text: p.Text, Style: p.Style, TargetIDs: ids})
	}
	if s.Omitted == nil {
		s.Omitted = map[string][]PolishOmission{}
	}
	for _, o := range result.Omissions {
		s.Omitted[o.SourceID] = append(slices.Clone(s.Omitted[o.SourceID]), o)
	}
	if err := validateClarifications(result); err != nil {
		return err
	}
	for _, q := range result.Clarifications {
		if len(s.Clarifications) < 8 {
			s.Clarifications = append(s.Clarifications, q)
		}
	}
	for _, q := range result.Questions {
		if len(s.Questions) < 8 && !slices.Contains(s.Questions, q) {
			s.Questions = append(s.Questions, q)
		}
	}
	s.Paragraphs, s.Next = next, work.Next
	section := plan.Sections[s.Section]
	if s.Next == len(organizationFragments(section)) {
		revision := PolishRevision{ID: uuid.NewString(), Targets: section.Polish.Targets, Paragraphs: append([]PolishParagraph{}, s.Paragraphs...), Questions: append([]string{}, s.Questions...), Narrator: section.Polish.Narrator, IllustrationSuggestion: result.IllustrationSuggestion, Omissions: []PolishOmission{}}
		// Separate windows can introduce the same quote later in a long
		// source. Keep the prose; never publish a choice that no longer binds.
		for _, q := range s.Clarifications {
			candidate := revision
			candidate.Clarifications = []Clarification{q}
			if validateClarifications(&candidate) == nil {
				revision.Clarifications = append(revision.Clarifications, q)
			}
		}
		sources := polishSources(*section.Polish)
		for _, source := range sources {
			omitted := s.Omitted[source.ID]
			parts := splitOrganizationText(source.content())
			complete, reason := len(omitted) == len(parts) && len(parts) > 0, ""
			for i, o := range omitted {
				if i >= len(parts) || strings.TrimSpace(o.Text) != strings.TrimSpace(parts[i]) {
					complete = false
				}
				if reason != "" && reason != o.Reason {
					return ErrInvalid
				}
				reason = o.Reason
			}
			if complete {
				revision.Omissions = append(revision.Omissions, PolishOmission{SourceID: source.ID, Text: source.Text, Reason: reason})
			}
		}
		s.Results = append(s.Results, revision)
		s.Section++
		s.Next = 0
		s.Paragraphs = nil
		s.Questions = nil
		s.Clarifications = nil
		s.Omitted = nil
	}
	return nil
}
