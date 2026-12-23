package promptconfig

import (
	"testing"

	"github.com/tellyouwhat/backend/internal/costcontrol"
)

func TestNewJournalExecutionsBindTextModelWithoutMutatingPublishedOrSavedPolicies(t *testing.T) {
	r := Revision{Scope: "journal", ID: "original", Policy: Defaults("ep-lite", "ep-pro", "ep-voice", 90)["journal"]}
	j := r.Policy.Journal
	j.Voice.Parameters.ReasoningEffort = "high"
	j.Voice.Parameters.Price = &costcontrol.TokenPrice{InputNanosPerMillionTokens: 1, OutputNanosPerMillionTokens: 2}
	light := j.Organize.Lite
	j.Voice.Lightweight = &light
	c := new(Cache)
	c.snapshot.Store(&cacheSnapshot{revisions: map[string]Revision{"journal": r}})
	ctx, err := Freeze(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	frozen, ok := FromContext(ctx)
	if !ok || frozen.ID != r.ID || frozen.Policy.Validate("journal") != nil {
		t.Fatal("invalid frozen journal configuration")
	}
	f := frozen.Policy.Journal
	if f.Organize.Prompt != j.Organize.Prompt || f.Voice.Prompt != j.Voice.Prompt || f.Organize.Lite.MaxOutputTokens != j.Organize.Lite.MaxOutputTokens {
		t.Fatal("prompt or reservation estimate changed")
	}
	for _, p := range []Parameters{f.Organize.Lite, f.Organize.Pro, f.Voice.Parameters, *f.Voice.Lightweight} {
		if p.Model != JournalTextModel || p.ReasoningEffort != "" || p.Price != nil {
			t.Fatalf("wrong effective policy: %+v", p)
		}
	}
	raw, err := c.Current("journal")
	if err != nil || raw.Policy.Journal.Voice.Parameters.Model != "ep-voice" || raw.Policy.Journal.Voice.Parameters.Price == nil {
		t.Fatal("changed cache")
	}
	pinned, err := Freeze(WithRevision(t.Context(), r), c)
	saved, ok := FromContext(pinned)
	if err != nil || !ok || saved.Policy.Journal.Voice.Parameters.ReasoningEffort != "high" || saved.Policy.Journal.Organize.Pro.Model != "ep-pro" {
		t.Fatal("changed pinned request")
	}
}
