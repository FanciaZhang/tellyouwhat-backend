package voice

import (
	"encoding/json"
	"testing"

	"github.com/tellyouwhat/backend/internal/promptconfig"
)

func TestDeepSeekVoiceOmitsThinkingOnFirstAttemptAndRetries(t *testing.T) {
	s, _ := spokenCommandFixture(t, "table")
	w := writtenFixture(false, "今天起风了。")
	f := finalOmissionPlan("上周和小林去了书店。")
	for _, item := range []Snapshot{s, {finalOrganization: &w}, {finalOrganization: &w, invalidResultRetries: 2}, {finalOrganization: &f, invalidResultRetries: 1}} {
		p, err := PrepareRewrite(t.Context(), item, 1, promptconfig.JournalTextModel)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(p.Body, &body); err != nil {
			t.Fatal(err)
		}
		if body["model"] != promptconfig.JournalTextModel || p.Parameters.ReasoningEffort != "" {
			t.Error("wrong model or effort")
		}
		for _, key := range []string{"thinking", "reasoning", "reasoning_effort"} {
			if _, ok := body[key]; ok {
				t.Error("unexpected", key)
			}
		}
		cap, ok := body["max_output_tokens"]
		if item.finalOrganization != nil && ok || item.finalOrganization == nil && cap != float64(100000) {
			t.Error("output cap", cap)
		}
	}
}
