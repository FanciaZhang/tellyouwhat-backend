package promptconfig

const (
	JournalTextModel = "deepseek-v4-1-flash-261214"
	// A provider ceiling is not a cost estimate for a short metadata request.
	JournalTextOutputLimit = 100_000
)

// CurrentJournalText binds the app's text model before freezing or persisting
// a job. Keep published prompts, styles, timeouts and reservation estimates.
// A saved job or an explicit evaluation revision retains its own selection.
func (c *Cache) CurrentJournalText() (Revision, error) {
	r, err := c.Current("journal")
	if err != nil {
		return Revision{}, err
	}
	r.Policy.Journal.BindTextModel()
	return r, nil
}

// BindTextModel also applies to admin previews, so editing a prompt never
// reactivates an endpoint from a historical revision.
func (j *Journal) BindTextModel() {
	for _, p := range []*Parameters{&j.Organize.Lite, &j.Organize.Pro, &j.Voice.Parameters, j.Voice.Lightweight} {
		if p == nil {
			continue
		}
		// The previous endpoint's tariff must not be charged for a different
		// model. Use the Journal Ark token rate, as for the audio script.
		if p.Model != JournalTextModel {
			p.Price = nil
		}
		p.Model = JournalTextModel
		p.FoundationModel = "deepseek-v4-1-flash"
		p.ModelVersion = "261214"
		p.ReasoningEffort = ""
	}
}

// ApplyJournalText keeps the transport ceiling separate from MaxOutputTokens,
// which is also used for reservations. Long manuscripts do not get a local cap.
func (p *Parameters) ApplyJournalText(body map[string]any, limitOutput bool) {
	if p.Model != JournalTextModel {
		if limitOutput {
			p.Apply(body)
		} else {
			p.ApplyWithoutOutputLimit(body)
		}
		return
	}
	// Ignore historical Seed settings, including escalation on rewrite retries.
	p.ReasoningEffort = ""
	p.ApplyWithoutOutputLimit(body)
	if limitOutput {
		body["max_output_tokens"] = JournalTextOutputLimit
	} else {
		delete(body, "max_output_tokens")
	}
}
