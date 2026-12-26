package voice

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestWrittenInspirationFollowsFinalQuoteRepairAndStaysOutOfPreviews(t *testing.T) {
	p := writtenFixture(false, "花了12元，我走进「回声」。")
	p.Metadata.SuggestLibrary = true
	const output = `{"groups":[{"id":"G1","paragraphs":[{"from":["B1"],"text":"走进回声。我花了12元。"}]}],
		"metadata":{"title":"回声","tags":[{"name":"展览","type":"topic"}],
		"inspiration":{"followups":[{"_invalid":1}],"highlights":["走进回声。","走进「回声」。"]}}}`
	result, err := decodeWritten(output, p, false)
	if err != nil || result.Metadata == nil || result.Metadata.Title != "回声" || len(result.Metadata.Tags) != 1 ||
		result.Paragraphs[0].Text != "走进「回声」。我花了12元。" {
		t.Fatal("malformed optional object affected the manuscript or its main metadata", err)
	}
	if i := result.Metadata.Inspiration; i == nil || len(i.Followups) != 0 || !slices.Equal(i.Highlights, []string{"走进「回声」。"}) {
		t.Fatal("inspiration did not reflect quote repair")
	}
	repaired := strings.Replace(output, "走进回声。", "走进「回声」。", 1)
	for _, preview := range []string{repaired[:strings.Index(repaired, "highlights")], repaired} {
		out, err := decodeWritten(preview, p, true)
		if err != nil || len(out.Paragraphs) != 1 || out.Metadata != nil {
			t.Fatal("metadata escaped into a preview or disrupted streaming", err)
		}
	}
}

func TestInspirationExcludedFromBothProofreadingProtocols(t *testing.T) {
	for _, version := range []string{WrittenVersion, FinalOrganizationVersion} {
		p := writtenFixture(true, "种下了柠檬籽。")
		p.Version, p.Language = version, ""
		prepared, err := PrepareRewrite(t.Context(), Snapshot{finalOrganization: &p}, 0, "synthetic")
		if err != nil || strings.Contains(string(prepared.Body), "inspiration") {
			t.Fatal("proofreading asked for inspiration", version, err)
		}
		const unsolicited = `"inspiration":{"followups":[],"highlights":["种下了柠檬籽。"]}`
		if version == WrittenVersion {
			out, err := decodeWritten(`{"blocks":[{"id":"B1","edits":[]}],"metadata":{`+unsolicited+`}}`, p, false)
			if err != nil || out.Metadata != nil {
				t.Fatal("unexpected proofreading metadata", err)
			}
			continue
		}
		out, err := decodeFinalOrganization(`{"groups":[{"target":"T1","paragraphs":[{"text":"种下了柠檬籽。"}]}],`+unsolicited+`}`, p, false, nil)
		if err != nil || out.Metadata.Inspiration != nil {
			t.Fatal("unexpected final proofreading inspiration", err)
		}
	}
}

func TestFinalInspirationCannotQuoteRemovedSpeechOrBlockARewrite(t *testing.T) {
	p := finalOmissionPlan("我重新说一遍，今天去了河边。")
	p.Metadata.SuggestLibrary = true
	const main = `{"groups":[{"target":"T1","paragraphs":[{"text":"我重新说一遍，今天去了河边。","style":"body"}]}],
		"title":"河边","tags":[{"name":"散步","type":"topic"}],"inspiration":`
	for _, raw := range []string{`{"followups":[false],"highlights":["我重新说一遍","草地"]}`, `42`, `[]`, `null`} {
		out, err := decodeFinalOrganization(main+raw+"}", p, false, nil)
		if err != nil || out.Metadata.Title != "河边" || len(out.Metadata.Tags) != 1 ||
			out.Revisions[0].Paragraphs[0].Text != "今天去了河边。" {
			t.Fatal("optional suggestion broke final voice organization", err)
		}
		data, err := json.Marshal(out)
		if err != nil || strings.Contains(string(data), `"inspiration"`) {
			t.Fatal("unusable suggestion was not omitted")
		}
	}
}

func TestFinalInspirationProtectsKnownSpeakersWithoutLibraryTags(t *testing.T) {
	p := finalOmissionPlan("小林想去海边。我在阳台种花。")
	p.Sections[0].Polish.Targets[0].Turns[0].Person = "小林"
	const output = `{"groups":[{"target":"T1","paragraphs":[{"text":"小林想去海边。我在阳台种花。"}]}],
		"inspiration":{"followups":[{"sourceQuote":"想去海边","question":"小林去海边了吗？","afterDays":7,"untilDays":21,"stickerID":"sunset"}],
		"highlights":["小林想去海边。","我在阳台种花。"]}}`
	out, err := decodeFinalOrganization(output, p, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if i := out.Metadata.Inspiration; i == nil || len(i.Followups) != 0 || !slices.Equal(i.Highlights, []string{"我在阳台种花。"}) {
		t.Fatal("a known speaker was exposed or an ordinary first-person sentence was filtered")
	}
}
