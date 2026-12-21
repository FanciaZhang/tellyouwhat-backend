package voice

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

func writtenFixture(proof bool, text ...string) OrganizationPlan {
	style := WritingStyle("rewrite-reverse")
	group := 1
	if proof {
		style = writtenProofreadStyle
		group = 0
	}
	req := &PolishRequest{}
	for _, s := range text {
		req.Targets = append(req.Targets, PolishTarget{ID: uuid.NewString(), Text: s, Style: "body", ReflowGroup: group})
	}
	return OrganizationPlan{Source: "written", Version: WrittenVersion, Language: "zh-Hans", Metadata: &FinalOrganizationContext{}, Sections: []Snapshot{{WritingStyle: style, Polish: req}}}
}

const proofText = `{"blocks":[{"id":"B1","edits":[{"left":"雨","before":"以","after":"已","right":"经停了"}]},{"id":"B2","edits":[]}]}`
const draftText = `{"direction":"从袖口写起","groups":[{"id":"G1","paragraphs":[{"from":["B3"],"note":"把回家的感受放到开头","text":"回家时摸着缝好的袖口，我踏实了一点。","changes":["结尾前置"]},{"from":["B1","B2"],"note":"合写两段","text":"周六翻出毛衣，妈妈接过去缝好。","changes":["合并两段"]}]}],"summary":"先写回家，再回到周六。","changes":["合并两段","合并两段"]}`

func TestWrittenFullManuscriptHasNoEstimatedOutputGate(t *testing.T) {
	text := make([]string, 200)
	for i := range text {
		text[i] = strings.Repeat("清晨去河边。", 50)
	}
	p := writtenFixture(false, text...)
	for i := range p.Sections[0].Polish.Targets {
		p.Sections[0].Polish.Targets[i].ReflowGroup = i/32*32 + 1
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	prepared, err := PrepareRewrite(t.Context(), Snapshot{finalOrganization: &p}, 0, "demo")
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(prepared.Body, &body) != nil || body["max_output_tokens"] != nil || strings.Count(string(body["input"]), text[0]) != len(text) {
		t.Fatal("expected complete uncapped manuscript")
	}
}

func TestWrittenSinglePassProof(t *testing.T) {
	p := writtenFixture(true, "🌧️雨以经停了", "雨以经停了")
	p.FirstBlock = 2
	prepared, err := PrepareRewrite(context.Background(), Snapshot{finalOrganization: &p}, 0, "demo")
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Input, Instructions string
		Stream              bool
	}
	if json.Unmarshal(prepared.Body, &body) != nil || !body.Stream || !strings.Contains(body.Input, `"checkOrder":["B2","B1"]`) || strings.Contains(string(prepared.Body), "alternativeTitles") {
		t.Fatal("not a minimal proofread request")
	}
	result, err := decodeWritten(proofText, p, false)
	if err != nil || len(result.Edits) != 1 || result.Edits[0].Start != len("🌧️雨") || result.Edits[0].End != len("🌧️雨以") || result.Metadata != nil {
		t.Fatalf("wrong range %v %+v", err, result)
	}
	for _, wrong := range []string{proofText[:len(proofText)-1], strings.Replace(proofText, "B2", "B1", 1), strings.Replace(proofText, "B2", "B3", 1), strings.Replace(proofText, `"id":"B1"`, `"id":"B1","id":"B1"`, 1)} {
		if _, err := decodeWritten(wrong, p, false); err == nil {
			t.Fatal("unsafe proof result")
		}
	}
	for _, source := range []string{"雨以经停了，雨以经停了", "「雨以经停了」", "雨已经停了"} {
		p.Sections[0].Polish.Targets[0].Text = source
		got, e := decodeWritten(proofText, p, false)
		if e != nil || len(got.Edits) != 0 {
			t.Fatal("ambiguous/protected edit accepted")
		}
	}
}

func TestWrittenStreamingDraft(t *testing.T) {
	p := writtenFixture(false, "周六翻出毛衣。", "妈妈接过去缝好。", "回家时摸着袖口踏实了一点。")
	out, err := decodeWritten(draftText, p, false)
	if err != nil || len(out.Paragraphs) != 2 || !slices.Equal(out.Paragraphs[1].From, []int{1, 2}) || len(out.Tags) != 1 || out.Metadata == nil {
		t.Fatalf("wrong mapping %v %+v", err, out)
	}
	for _, part := range []string{"回家时摸", `回家时摸\uD83D\uDE0`, `回家时摸\uD83D\uDE00`, `回家时摸\\`, `回家时摸\`} {
		got, e := decodeWritten(strings.Split(draftText, "回家时摸着")[0]+part, p, true)
		if e != nil || len(got.Paragraphs) != 1 || !strings.HasPrefix(got.Paragraphs[0].Text, "回家时摸") || got.Paragraphs[0].Closed || strings.Contains(got.Paragraphs[0].Text, "�") {
			t.Fatalf("unsafe partial string %q %v %+v", part, e, got)
		}
	}
	for _, wrong := range []string{strings.Replace(draftText, "G1", "G2", 1), strings.Replace(draftText, `["B1","B2"]`, `["B1"]`, 1)} {
		if _, e := decodeWritten(wrong, p, false); e == nil {
			t.Fatal("malformed draft accepted")
		}
	}
	for style := range writtenRewritePrompts {
		p.Sections[0].WritingStyle = style
		req, err := PrepareRewrite(context.Background(), Snapshot{finalOrganization: &p}, 0, "demo")
		if err != nil || !strings.Contains(string(req.Body), `"stream":true`) || !strings.Contains(string(req.Body), writtenRewritePrompts[style]) {
			t.Fatalf("missing style %s: %v", style, err)
		}
	}
}

func TestWrittenRejectsWholeDraftWhenAnyGroupChangesFacts(t *testing.T) {
	reflow := writtenFixture(false, "周六翻出毛衣。", "妈妈接过去缝好。", "回家时摸着袖口踏实了一点。")
	fixed := writtenFixture(false, "票上写着12元。\n我把票收好。", "天黑了，我走回家。")
	for i := range fixed.Sections[0].Polish.Targets {
		fixed.Sections[0].Polish.Targets[i].ReflowGroup = 0
	}
	for _, tc := range []struct {
		plan  OrganizationPlan
		draft string
	}{
		{reflow, strings.Replace(draftText, "周六", "6月", 1)},
		{fixed, `{"groups":[{"id":"G1","paragraphs":[{"from":["B1"],"text":"票上写着21元。\n我把票收好。"}]},{"id":"G2","paragraphs":[{"from":["B2"],"text":"回家时天已经黑了。"}]}]}`},
	} {
		for _, preview := range []bool{false, true} {
			if out, err := decodeWritten(tc.draft, tc.plan, preview); out != nil || polishValidationCode(err) != "written_fact_changed" {
				t.Fatalf("accepted a draft with altered facts: %v", err)
			}
		}
	}
}

func TestWrittenRecoveryRestoresOnlyUnambiguousLiteralQuotes(t *testing.T) {
	plan := writtenFixture(false, "花了12元，我走进「回声」。")
	raw := func(body string) string {
		encoded, _ := json.Marshal(body)
		return `{"groups":[{"id":"G1","paragraphs":[{"from":["B1"],"text":` + string(encoded) + `}]}],"summary":"先写展厅。"}`
	}
	out, err := decodeWritten(raw("走进回声。我花了12元。"), plan, false)
	if err != nil || out.Paragraphs[0].Text != "走进「回声」。我花了12元。" || out.Summary != "先写展厅。" || out.Metadata == nil {
		t.Fatalf("unambiguous missing quote %v %+v", err, out)
	}
	for _, wrong := range []string{"走进回声时，我花了21元。", "走进回响时，我花了12元。", "听到回声，我又走进回声，花了12元。", "花了12元，我走进回声。"} {
		if got, err := decodeWritten(raw(wrong), plan, false); got != nil || polishValidationCode(err) != "written_fact_changed" {
			t.Fatalf("returned ambiguous, altered or unchanged rewrite for %q", wrong)
		}
	}
	if got := restoreWrittenQuotes(`It said "art".`, "She went to the party."); got != "She went to the party." {
		t.Fatal("quoted a fragment of another word")
	}

	if got := restoreWrittenQuotes("她写下「爱」。", "她说这只猫可爱。"); got != "她说这只猫可爱。" {
		t.Fatal("quoted part of a different Chinese word")
	}
	req, err := PrepareRewrite(context.Background(), Snapshot{finalOrganization: &plan}, 0, "demo")
	var payload struct{ Input string }
	if err != nil || json.Unmarshal(req.Body, &payload) != nil || !strings.Contains(payload.Input, `"protected":["12元","「回声」"]`) {
		t.Fatal("required original literals missing from model input")
	}
}

func TestWrittenSummaryArrivesBeforeMetadataOnlyOnce(t *testing.T) {
	plan := writtenFixture(false, "周六翻出毛衣。", "妈妈接过去缝好。", "回家时摸着袖口踏实了一点。")
	partial, _, _ := strings.Cut(draftText, `,"changes":["合并两段","合并两段"]`)
	next, err := decodeWritten(partial, plan, true)
	if err != nil || next.Summary == "" || next.Metadata != nil {
		t.Fatalf("expected real summary while awaiting metadata: %v", err)
	}
	feed := &writtenFeed{changed: make(chan struct{})}
	seq := feed.publish(next)
	last := feed.events[len(feed.events)-1]
	if last.Kind != "rewrite.note" || string(last.Data) != `"先写回家，再回到周六"` || feed.publish(next) != seq {
		t.Fatal("missing or repeated summary note")
	}
	long := *next
	long.Summary = "把等妹妹的场景放在开头，" + strings.Repeat("原文", 35)
	feed.publish(&long)
	if got := string(feed.events[len(feed.events)-1].Data); got != `"把等妹妹的场景放在开头"` {
		t.Fatalf("long summary dropped or split: %s", got)
	}
}

func TestWrittenProofJobIsSingleShotAndResumable(t *testing.T) {
	for _, tc := range []struct {
		name, text, state string
		truncate          bool
	}{
		{"success", proofText, "succeeded", false}, {"invalid", `{"blocks":[]}`, "failed", false}, {"lost connection", proofText, "uncertain", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				text, _ := json.Marshal(tc.text)
				fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":%s}\n\n", text)
				w.(http.Flusher).Flush()
				if !tc.truncate {
					fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"content\":[{\"type\":\"output_text\",\"text\":%s}]}],\"usage\":{\"input_tokens\":33,\"output_tokens\":44}}}\n\n", text)
				}
			}))
			defer server.Close()
			plan := writtenFixture(true, "雨以经停了", "今天")
			svc, store, _ := syntheticFinalWorker(t, plan, ArkRewriter{BaseURL: server.URL, Model: "demo", HTTP: server.Client()})
			svc.Feeds = &WrittenFeeds{}
			for range 2 {
				if err := svc.Process(context.Background(), store.job.OwnerID, store.job.ID); err != nil {
					t.Fatal(err)
				}
			}
			if store.job.State != tc.state || calls.Load() != 1 || store.job.Plan != nil || store.job.Progress.Sequence < 1 {
				t.Fatalf("state=%v calls=%d problem=%v", store.job.State, calls.Load(), store.job.Problem)
			}
			if tc.state == "succeeded" && (store.job.Progress.Written == nil || len(store.job.Progress.Written.Edits) != 1) {
				t.Fatal("lost final edits")
			}
			if events, ch := svc.WrittenUpdates(store.job.OwnerID, store.job.ID, 0); ch != nil || len(events) > 0 {
				t.Fatal("completed stream retained")
			}
			if _, err := svc.Retry(context.Background(), store.job.OwnerID, store.job.ID, store.job.Revision); err == nil {
				t.Fatal("replayed model")
			}
		})
	}
}
func TestWrittenRetryUsesOriginalManuscriptAndStyleUntilValidOrExhausted(t *testing.T) {
	for _, succeeds := range []bool{false, true} {
		t.Run(fmt.Sprint("succeeds=", succeeds), func(t *testing.T) {
			plan := writtenFixture(false, "周六翻出毛衣。", "妈妈接过去缝好。", "回家时摸着袖口踏实了一点。")
			var calls atomic.Int32
			var originalInput string
			model := syntheticFinalModel(t, &calls, func(_ *http.Request, body map[string]json.RawMessage) string {
				attempt := int(calls.Load())
				if attempt == 1 {
					originalInput = string(body["input"])
				}
				if string(body["input"]) != originalInput || !strings.Contains(string(body["instructions"]), writtenRewritePrompts["rewrite-reverse"]) {
					t.Error("retry changed source, grouping or style")
				}
				if _, capped := body["max_output_tokens"]; capped {
					t.Error("reasoning and manuscript must not share an application output limit")
				}
				effort := []string{"", "medium", "high", "high"}[attempt-1]
				if effort == "" && string(body["thinking"]) != `{"type":"disabled"}` ||
					effort != "" && string(body["reasoning"]) != fmt.Sprintf(`{"effort":%q}`, effort) {
					t.Error("unexpected reasoning effort")
				}
				if succeeds && attempt == 1+maxWrittenRetries {
					return draftText
				}
				return strings.Replace(draftText, "周六", "6月", 1)
			})
			svc, store, _ := syntheticFinalWorker(t, plan, model)
			id := store.job.ID
			charges := map[string]bool{}
			svc.Usage = func(_ context.Context, _, charge string, result RewriteResult) {
				if charges[charge] || result.OutputTokens == 0 {
					t.Error("invalid attempt accounting")
				}
				charges[charge] = true
			}
			for i := 0; i <= maxWrittenRetries; i++ {
				if err := svc.Process(t.Context(), store.job.OwnerID, id); err != nil {
					t.Fatal(err)
				}
				if i < maxWrittenRetries && (store.job.State != "queued" || store.job.Problem != "" || store.job.Plan == nil ||
					store.job.Progress.InvalidResultRetries != i+1) {
					t.Fatalf("retry exposed terminal failure: %s", store.job.State)
				}
			}
			if err := svc.Process(t.Context(), store.job.OwnerID, id); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 1+maxWrittenRetries || len(charges) != int(calls.Load()) || store.job.Plan != nil {
				t.Fatal("wrong attempt count or cleanup")
			}
			if succeeds {
				out := store.job.Progress.Written
				if store.job.State != "succeeded" || out == nil || len(out.Paragraphs) != 2 || !slices.Equal(out.Paragraphs[0].From, []int{3}) ||
					!slices.Equal(out.Paragraphs[1].From, []int{1, 2}) {
					t.Fatal("whole reordered rewrite missing")
				}
			} else if store.job.State != "failed" || store.job.Problem != "voice_rewrite_invalid_result" || store.job.Progress.Written != nil {
				t.Fatal("exhausted retries exposed a result")
			}
		})
	}
}

func TestWrittenRetryKeepsPreviewsSeparateAndRechecksAccess(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		plan := writtenFixture(false, "周六翻出毛衣。", "妈妈接过去缝好。", "回家时摸着袖口踏实了一点。")
		calls := 0
		model := finalRewriteFunc(func(_ context.Context, s Snapshot, _ int) (RewriteResult, error) {
			calls++
			if calls == 1 {
				preview, err := decodeWritten(strings.Split(draftText, "回家时摸着")[0]+"回家时摸", plan, true)
				if err != nil || s.publishWritten(preview) != nil {
					t.Fatal("could not deliver first preview")
				}
				return RewriteResult{Diagnostics: RewriteDiagnostics{Stage: "validate_written", ValidationCode: "written_fact_changed"}}, ErrInvalid
			}
			if s.publishWritten != nil {
				t.Fatal("retry would append to the rejected draft")
			}
			out, err := decodeWritten(draftText, plan, false)
			return RewriteResult{Written: out}, err
		})
		svc, store, _ := syntheticFinalWorker(t, plan, model)
		if err := svc.Process(t.Context(), store.job.OwnerID, store.job.ID); err != nil {
			t.Fatal(err)
		}
		seq := store.job.Progress.Sequence
		if store.job.State != "queued" || store.job.Progress.Written == nil || seq == 0 {
			t.Fatal("lost provisional state")
		}
		svc.Authorize = func(context.Context, string) bool { return !revoke }
		if err := svc.Process(t.Context(), store.job.OwnerID, store.job.ID); err != nil {
			t.Fatal(err)
		}
		if revoke {
			if calls != 1 || store.job.State != "cancelled" || store.job.Plan != nil || store.job.Progress.Written != nil {
				t.Fatal("retried after revocation")
			}
		} else if calls != 2 || store.job.State != "succeeded" || store.job.Progress.Sequence <= seq ||
			len(store.job.Progress.Written.Paragraphs) != 2 || store.job.Progress.Written.Paragraphs[0].Text != "回家时摸着缝好的袖口，我踏实了一点。" {
			t.Fatal("terminal snapshot did not replace the first preview")
		}
	}
}

func TestWrittenRetryOnlyForCorrectableResponses(t *testing.T) {
	for _, tc := range []struct {
		stage, code, status, reason string
		retry                       bool
	}{
		{"validate_written_stream", "written_provider_refused", "", "", false},
		{"provider_refusal", "", "", "", false},
		{"provider_completion_status", "", "incomplete", "content_filter", false},
		{"provider_completion_status", "", "incomplete", "max_output_tokens", true},
		{"http_transport", "", "", "", false},
		{"validate_written", "written_fact_changed", "", "", true},
	} {
		d := RewriteDiagnostics{Stage: tc.stage, ValidationCode: tc.code, ProviderStatus: tc.status, ProviderErrorCode: tc.reason}
		if retryableWrittenResult(RewriteResult{Diagnostics: d}, ErrInvalid) != tc.retry {
			t.Errorf("wrong retry policy for %#v", d)
		}
	}
}

func TestWrittenReplayAndSnapshotBound(t *testing.T) {
	f := &writtenFeed{changed: make(chan struct{})}
	s := OrganizationService{Feeds: &WrittenFeeds{}}
	s.Feeds.active.Store([2]string{"a", "b"}, f)
	for i := 1; i < 160; i++ {
		f.publish(&WrittenResult{Mode: "rewrite", Paragraphs: []WrittenParagraph{{ID: 1, Text: strings.Repeat("纸", i)}}})
	}
	if events, _ := s.WrittenUpdates("other", "b", 0); len(events) != 0 {
		t.Fatal("owner leak")
	}
	events, ch := s.WrittenUpdates("a", "b", 0)
	if len(events) != 1 || events[0].Kind != "snapshot" || len(f.events) > 128 {
		t.Fatal("no recovery snapshot")
	}
	after := events[0].Seq
	f.publish(&WrittenResult{Mode: "rewrite", Paragraphs: []WrittenParagraph{{ID: 1, Text: strings.Repeat("纸", 160), Closed: true}}})
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("listener stalled")
	}
	events, _ = s.WrittenUpdates("a", "b", after)
	if len(events) != 2 || events[0].Kind != "rewrite.delta" || events[0].Seq != after+1 || events[1].Kind != "rewrite.paragraph" || !strings.Contains(string(events[0].Data), `"offset":477`) {
		t.Fatalf("bad delta %v", events)
	}
}

func TestWrittenProofMarksOnlyChangedCharacters(t *testing.T) {
	source := "图书管门口，图书管门口。"
	edit, ok := locateEdit(source, 3, map[string]any{
		"left": "图", "before": "书管门", "after": "书馆门", "right": "口。",
	}, nil)
	if !ok || edit.Before != "管" || edit.After != "馆" || edit.Start != strings.LastIndex(source, "管") || edit.End != edit.Start+len("管") {
		t.Fatalf("unexpected correction: %+v", edit)
	}
}

func TestWrittenAnchoredRewriteScopesChangesToEditableGroups(t *testing.T) {
	p := writtenFixture(false, "天阴了。", "借伞。")
	p.Sections[0].Polish.Targets[0].ReflowGroup = 0
	p.Metadata.SuggestLibrary = true
	req, err := PrepareRewrite(context.Background(), Snapshot{finalOrganization: &p}, 0, "demo")
	if err != nil || !strings.Contains(string(req.Body), "局部倒叙") || !strings.Contains(string(req.Body), "metadata.tags") {
		t.Fatalf("incorrect anchored instructions: %v", err)
	}
	raw := `{"direction":"在G3倒叙","groups":[{"id":"G1","paragraphs":[{"from":["B1"],"text":"天阴了。","note":"移到末尾","changes":["调整顺序"]}]},{"id":"G2","paragraphs":[{"from":["B2"],"text":"我借了伞。","changes":["补全主语"]}]}],"changes":["补全主语"]}`
	out, err := decodeWritten(raw, p, false)
	if err != nil || out.Direction != "" || len(out.Paragraphs) != 2 || out.Paragraphs[0].Note != "" || len(out.Paragraphs[0].Tags) != 0 || !slices.Equal(out.Tags, []string{"补全主语"}) {
		t.Fatalf("unexpected notes: %+v %v", out, err)
	}
}

func TestWrittenNoteWaitsForAVisibleChange(t *testing.T) {
	const source = "雨停了，我才收起伞。"
	const note = "收紧收伞时的叙述"
	plan := writtenFixture(false, source)
	for _, tc := range []struct{ name, text string }{
		{"verbatim", source},
		{"changed", "雨停了，我收起了伞。"},
		{"shortened", "雨停了"},
		{"extended", source + "我走了。"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const start = `{"direction":"从雨停写起","groups":[{"id":"G1","paragraphs":[{"from":["B1"],"note":"` + note + `","text":"`
			feed := &writtenFeed{changed: make(chan struct{})}
			runes := []rune(tc.text)
			for size := range len(runes) + 1 {
				prefix := string(runes[:size])
				next, err := decodeWritten(start+prefix, plan, true)
				if err != nil || len(next.Paragraphs) != 1 {
					t.Fatalf("preview %q: %v", prefix, err)
				}
				p := next.Paragraphs[0]
				want := note
				if strings.HasPrefix(source, prefix) {
					want = ""
				}
				if p.Text != prefix || p.Closed || p.Note != want {
					t.Fatalf("unexpected preview: %+v", p)
				}
				feed.publish(next)
			}
			final, err := decodeWritten(start+tc.text+`"}]}]}`, plan, false)
			if err != nil {
				t.Fatal(err)
			}
			feed.publish(final)
			want, wantEvents := note, 1
			if tc.text == source {
				want, wantEvents = "", 0
			}
			p := final.Paragraphs[0]
			if !p.Closed || p.Text != tc.text || p.Note != want {
				t.Fatalf("unexpected final paragraph: %+v", p)
			}
			var notes int
			for _, event := range feed.events {
				if event.Kind == "rewrite.note" && string(event.Data) == fmt.Sprintf("%q", note) {
					notes++
				}
			}
			if notes != wantEvents {
				t.Fatalf("unexpected number of paragraph notes: %d", notes)
			}
		})
	}
}

func TestWrittenQuoteDelimitersDoNotChangeFacts(t *testing.T) {
	want := writtenFacts("等了7分钟，说「对不起」。")
	if !slices.Equal(want, writtenFacts("说“对不起”，等了7分钟。")) {
		t.Fatal("quote typography rejected")
	}
	for _, bad := range []string{"等了7分钟，说对不起。", "等了7分钟，说“谢谢”。", "等了8分钟，说“对不起”。", "等了7分钟，说“对不起。”", "等了7分钟，说“对不起」"} {
		if slices.Equal(want, writtenFacts(bad)) {
			t.Fatal("changed quote or number accepted")
		}
	}
}

func TestWrittenChineseCommaRespectsExistingEditsAndQuotes(t *testing.T) {
	p := writtenFixture(true, "图书管,借书。她说「好,再见」。1,000 https://example.org/你,好")
	for _, edits := range []string{`[]`, `[{"left":"管","before":",","after":"，","right":"借"}]`} {
		raw := `{"blocks":[{"id":"B1","edits":` + edits + `}]}`
		out, err := decodeWritten(raw, p, false)
		if err != nil || len(out.Edits) != 1 || out.Edits[0].Start != len("图书管") || out.Edits[0].After != "，" {
			t.Fatalf("wrong punctuation: %+v %v", out, err)
		}
	}
}

func TestWrittenMergeRecoversOnlyUniqueVerbatimSource(t *testing.T) {
	const sentence = "到了门口才发现，帆布包里只有两本，另外一本还躺在床头柜上。"
	const source = "周六的早晨，我去图书馆还书。" + sentence
	plan := writtenFixture(false, source, "我在门口等妹妹。")
	const merged = `{"groups":[{"id":"G1","paragraphs":[{"from":["B2"],"text":"我在门口等妹妹。周六的早晨本来是要去还书的，` + sentence + `"}]}]}`
	for _, preview := range []bool{true, false} {
		got, err := decodeWritten(merged, plan, preview)
		if err != nil || !slices.Equal(got.Paragraphs[0].From, []int{2, 1}) {
			t.Fatalf("lost a verified source: %v", err)
		}
	}
	for _, bad := range []string{
		strings.Replace(merged, sentence, "", 1),
		strings.Replace(merged, sentence, "没想到"+sentence, 1),
		strings.Replace(merged, `}]}`, `},{"from":["B2"],"text":"`+sentence+`"}]}`, 1),
	} {
		if _, err := decodeWritten(bad, plan, false); err == nil {
			t.Fatal("accepted missing or ambiguous evidence")
		}
	}
	plan.Sections[0].Polish.Targets[1].Text += sentence
	if _, err := decodeWritten(merged, plan, false); err == nil {
		t.Fatal("accepted duplicate source")
	}
}
