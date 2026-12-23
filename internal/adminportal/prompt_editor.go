package adminportal

import "github.com/tellyouwhat/backend/internal/promptconfig"

// The prompt editor owns content. Transport and routing settings stay on
// the server, including when loading history or reopening a local draft.
type editorRevision struct {
	promptconfig.Revision
	Policy editorPolicy `json:"policy"`
}
type editorPolicy struct {
	SystemPrompt string         `json:"systemPrompt"`
	Journal      *editorJournal `json:"journal,omitempty"`
}
type editorJournal struct {
	promptconfig.Journal
	Organize struct {
		Prompt string `json:"prompt"`
	} `json:"organize"`
	Voice struct {
		Prompt               string `json:"prompt"`
		PolishPrompt         string `json:"polishPrompt,omitempty"`
		RemoveRepetition     bool   `json:"removeRepetition"`
		AutomaticPunctuation bool   `json:"automaticPunctuation"`
		NormalizeNumbers     bool   `json:"normalizeNumbers"`
	} `json:"voice"`
}

func promptEditorRevision(r promptconfig.Revision) editorRevision {
	return editorRevision{Revision: r, Policy: promptEditorPolicy(r.Policy)}
}
func promptEditorPolicy(p promptconfig.Policy) editorPolicy {
	out := editorPolicy{SystemPrompt: p.SystemPrompt}
	if j := p.Journal; j != nil {
		view := &editorJournal{Journal: *j}
		view.Organize.Prompt = j.Organize.Prompt
		view.Voice.Prompt = j.Voice.Prompt
		view.Voice.PolishPrompt = j.Voice.PolishPrompt
		view.Voice.RemoveRepetition = j.Voice.RemoveRepetition
		view.Voice.AutomaticPunctuation = j.Voice.AutomaticPunctuation
		view.Voice.NormalizeNumbers = j.Voice.NormalizeNumbers
		out.Journal = view
	}
	return out
}

func resolveEditorPolicy(input, base promptconfig.Policy) (promptconfig.Policy, error) {
	if input.Journal == nil || base.Journal == nil {
		return promptconfig.Policy{}, promptconfig.ErrInvalid
	}
	j := *input.Journal
	j.Organize = base.Journal.Organize
	j.Organize.Prompt = input.Journal.Organize.Prompt
	j.Voice.Parameters = base.Journal.Voice.Parameters
	j.Voice.Lightweight = nil
	if params := base.Journal.Voice.Lightweight; params != nil {
		copy := *params
		j.Voice.Lightweight = &copy
	}
	j.BindTextModel()
	input.Journal = &j
	return input, input.Validate("journal")
}

func matchesServerSettings(draft, current promptconfig.Policy) bool {
	resolved, err := resolveEditorPolicy(draft, current)
	return err == nil && promptsDigest(draft) == promptsDigest(resolved)
}
