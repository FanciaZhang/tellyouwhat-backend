package voice

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/attestation"
	"github.com/tellyouwhat/backend/internal/costcontrol"
	"github.com/tellyouwhat/backend/internal/journal/contracts"
	"github.com/tellyouwhat/backend/internal/promptconfig"
	"github.com/tellyouwhat/backend/internal/quota"
	"github.com/tellyouwhat/backend/internal/storage/mysqlstore"
)

type encryptedRecordingProvider struct {
	recordingProviderStub
	wav func(string, io.Reader, int64) error
}

func (p encryptedRecordingProvider) SubmitWAV(_ context.Context, id string, pcm io.Reader, size int64) error {
	return p.wav(id, pcm, size)
}

func TestRecordingDraftKeepsShortUnmatchedSpeechForReview(t *testing.T) {
	const opening = "车窗外起了雾，远处的桥已经看不清了。"
	const fragment = "一团雾气。"
	const ending = "我们沿河走到码头，坐船到了对岸。"
	const raw = "河边的雾\n" + opening + ending
	planFor := func(turns ...string) OrganizationPlan {
		analysis := &RecordingAnalysis{}
		for i, text := range turns {
			analysis.Utterances = append(analysis.Utterances, RecordingUtterance{
				ID: uuid.NewString(), Text: text, Speaker: "1", StartMilliseconds: i * 65000, EndMilliseconds: i*65000 + 1000,
			})
		}
		return recordingDraftPlan(RecordingJob{ID: uuid.NewString(), Result: analysis, draftStyle: "natural"})
	}
	plan := planFor(opening, fragment, ending)
	if err := plan.Validate(); err != nil {
		t.Fatal(err)
	}
	result, err := decodeFinalOrganization(raw, plan, false, nil)
	if err != nil || len(result.Revisions) != 1 {
		t.Fatalf("lost the recording draft: %v", err)
	}
	revision := result.Revisions[0]
	if len(revision.Questions) != 1 || revision.Questions[0] != "01:05　"+fragment || len(revision.Omissions) != 0 ||
		len(revision.Paragraphs) != 1 || revision.Paragraphs[0].Text != opening+ending ||
		len(revision.Targets) != 3 || revision.Targets[1].SourceText != fragment || len(revision.Paragraphs[0].TargetIDs) != 3 {
		t.Fatal("the review note must preserve the unverified turn without changing the prose")
	}
	// A model can skip the title. Do not consume the first sentence as
	// metadata or reintroduce repeated recording prompts as review notes.
	untitled, err := decodeRecordingManuscript(opening+"\n"+ending, planFor(opening, "接着说接着说。", ending))
	if err != nil || untitled.Metadata.Title != "" || len(untitled.Revisions[0].Questions) != 0 ||
		len(untitled.Revisions[0].Paragraphs) != 2 || untitled.Revisions[0].Paragraphs[0].Text != opening {
		t.Fatal("lost untitled prose or surfaced a repeated interjection", err)
	}
	var submitted OrganizationPlan
	data, _ := json.Marshal(plan)
	if json.Unmarshal(data, &submitted) != nil || submitted.recordingDraft {
		t.Fatal("a client cannot opt a queued job into one-shot validation")
	}
	for name, candidate := range map[string]OrganizationPlan{
		"queued first attempt":                submitted,
		"missing a complete event":            planFor(opening, "船靠岸以后我们又去码头附近的邮局寄了明信片。", ending),
		"missing most turns":                  planFor("远处的桥。", "错过末班车。", "赶到车站。"),
		"unrelated":                           planFor("音乐节的鼓手换人了。"),
		"more notes than the client can show": planFor(opening, "灯。", "猫。", "伞。", "纸。", "笔。", "树。", "鞋。", "杯。", "门。"),
	} {
		if got, err := decodeFinalOrganization(raw, candidate, false, nil); got != nil || err == nil {
			t.Errorf("%s: should have rejected insufficient coverage, got %v", name, err)
		}
	}
}

func retrospectiveRecording() RecordingJob {
	analysis := &RecordingAnalysis{TaskID: uuid.NewString(), Version: RecordingAnalysisVersion}
	for i, line := range []struct{ speaker, text string }{
		{"1", "周日我和妹妹小桐去看展。"},
		{"2", "我的名字是瞳孔的瞳，给转写用的。"},
		{"1", "下午我们坐船回家。"},
		{"2", "回程的船票每人十二块。"},
		{"1", "靠窗能看到两座灯塔。"},
		{"2", "这段给我缩短。"},
		{"1", "船上的事我想全记下来。"},
		{"2", "好，刚才说的缩短取消。"},
		{"1", "我坐船一点也不晕。"},
		{"2", "我倒是晕了一路。"},
		{"1", "对了，上午开馆前我们先去了花市。"},
		{"1", "我买了三枝白百合。"},
		{"2", "我挑了一盆薄荷。"},
		{"1", "后来才去看的展，展厅里全是木雕。"},
	} {
		analysis.Text += line.text
		analysis.Milliseconds = i*5000 + 4500
		analysis.Utterances = append(analysis.Utterances, RecordingUtterance{ID: uuid.NewString(),
			Speaker: line.speaker, Text: line.text, StartMilliseconds: i * 5000, EndMilliseconds: analysis.Milliseconds})
	}
	return RecordingJob{ID: uuid.NewString(), Result: analysis, draftStyle: "natural"}
}

func TestRecordingDraftKeepsAnonymousSpeakersAndLocalReferences(t *testing.T) {
	job := retrospectiveRecording()
	plan := recordingDraftPlan(job)
	settings := promptconfig.Defaults("lite", "pro", "voice", 90)["journal"].Journal
	for _, review := range []bool{false, true} {
		if review {
			plan.recordingCopy = "看展\n我们去看展。"
		}
		prepared, err := prepareFinalOrganization(plan, false, nil, settings, "test")
		if err != nil {
			t.Fatal(err)
		}
		var payload struct {
			Model, Instructions, Input string
			Store                      *bool
			Text                       json.RawMessage
			Reasoning                  struct{ Effort string }
		}
		var material map[string]string
		if json.Unmarshal(prepared.Body, &payload) != nil || json.Unmarshal([]byte(payload.Input), &material) != nil ||
			payload.Model != "coze-2-2-turbo-261215" || payload.Store == nil || *payload.Store || payload.Text != nil || payload.Reasoning.Effort != "max" ||
			strings.Contains(payload.Input, job.ID) || strings.Contains(payload.Input, job.Result.Utterances[0].ID) ||
			material["初稿"] != plan.recordingCopy || strings.Contains(payload.Instructions, recordingReviewPrompt) != review ||
			strings.Contains(payload.Instructions, recordingComposePrompt) == review {
			t.Fatal("recording request lost privacy, model or two-pass separation")
		}
		lines := strings.Split(material["录音转写"], "\n")
		if len(lines) != len(job.Result.Utterances) {
			t.Fatal("source count changed")
		}
		for i, u := range job.Result.Utterances {
			if !strings.HasSuffix(lines[i], "声音"+u.Speaker+"　"+u.Text) {
				t.Fatalf("source %d changed", i)
			}
		}
	}
}

func TestManuscriptNarratorSelection(t *testing.T) {
	plan := recordingDraftPlan(retrospectiveRecording())
	plan.recordingDraft, plan.Source = false, dictationSource
	polish := plan.Sections[0].Polish
	person := uuid.NewString()
	polish.Narrator = &Narrator{PersonID: person, Name: "我"}
	polish.Targets[0].Turns[0].PersonID = person
	polish.Targets[0].Turns[0].Person = "我"
	settings := promptconfig.Defaults("lite", "pro", "voice", 90)["journal"].Journal
	for _, automatic := range []bool{true, false} {
		plan.AutomaticNarrator = automatic
		if err := plan.Validate(); err != nil {
			t.Fatal(err)
		}
		for _, previous := range []string{"", "看展\n我今天去了美术馆。"} {
			state := OrganizationState{}
			if previous != "" {
				state.Manuscript = &Manuscript{Stage: "reviewing", Draft: previous}
			}
			work, err := state.Work(plan)
			if err != nil {
				t.Fatal(err)
			}
			prepared, err := prepareFinalOrganization(*work.Snapshot.finalOrganization, false, nil, settings, "test")
			if err != nil {
				t.Fatal(err)
			}
			var req struct {
				Input  string
				Stream bool
			}
			var material map[string]string
			if json.Unmarshal(prepared.Body, &req) != nil || !req.Stream || json.Unmarshal([]byte(req.Input), &material) != nil ||
				strings.Contains(req.Input, person) || (material["指定作者"] != "") == automatic ||
				strings.Contains(material["录音转写"], "【作者】") == automatic || strings.Contains(material["录音转写"], "（我）") == automatic ||
				material["初稿"] != previous {
				t.Fatal("automatic speaker guesses must not override the story or explicit narrator")
			}
		}
	}
	polish.Targets[0].CompleteSource = false
	if plan.Validate() == nil {
		t.Fatal("partial source accepted")
	}
}

func TestRecordingDraftOrdersRetrospectiveWithoutMovingSources(t *testing.T) {
	plan := recordingDraftPlan(retrospectiveRecording())
	if err := plan.Validate(); err != nil {
		t.Fatal(err)
	}
	const raw = `{"groups":[
		{"target":"T2","paragraphs":[{"text":"上午开馆前我和妹妹小瞳先去了花市。我买了三枝白百合，小瞳挑了一盆薄荷。"}]},
		{"target":"T2","paragraphs":[{"text":"后来才去看的展，展厅里全是木雕。"}]},
		{"target":"T1","paragraphs":[{"text":"周日下午我们坐船回家，回程的船票每人十二块。靠窗能看到两座灯塔。我坐船一点也不晕，小瞳倒是晕了一路。"}],
		"omissions":[{"source":2,"text":"我的名字是瞳孔的瞳，给转写用的。"},{"source":6,"text":"这段给我缩短。"},{"source":7,"text":"船上的事我想全记下来。"},{"source":8,"text":"好，刚才说的缩短取消。"}]}
	]}`
	const incomplete = `{"groups":[{"target":"T2","paragraphs":[{"text":"上午开馆前我们先去了花市。"}]}]}`
	if result, err := decodeFinalOrganization(incomplete, plan, false, nil); err == nil || result != nil {
		t.Fatal("moving a group must not hide a missing event")
	}
	const prose = "和小瞳看展\n上午开馆前我和妹妹小瞳先去了花市。我买了三枝白百合，小瞳挑了一盆薄荷。\n后来才去看的展，展厅里全是木雕。\n周日下午我们坐船回家，回程的船票每人十二块。靠窗能看到两座灯塔。我坐船一点也不晕，小瞳倒是晕了一路。"
	result, err := decodeFinalOrganization(prose, plan, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	rev := result.Revisions[0]
	targets := plan.Sections[0].Polish.Targets
	if len(rev.Paragraphs) != 3 || len(rev.Targets) != len(targets) || result.Metadata.Title != "和小瞳看展" ||
		!strings.HasPrefix(rev.Paragraphs[0].Text, "上午") || !slices.Contains(rev.Paragraphs[0].TargetIDs, targets[10].ID) ||
		!slices.Contains(rev.Paragraphs[2].TargetIDs, targets[3].ID) {
		t.Fatal("lost reading order or original speakers")
	}
	for _, target := range targets {
		if !slices.ContainsFunc(rev.Paragraphs, func(p PolishParagraph) bool { return slices.Contains(p.TargetIDs, target.ID) }) {
			t.Fatal("lost original turn")
		}
	}
	// Editing an existing document must still keep target order and verified omissions.
	plan.recordingDraft = false
	result, err = decodeFinalOrganization(raw, plan, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	rev = result.Revisions[0]
	if len(rev.Paragraphs) != 3 || !strings.HasPrefix(rev.Paragraphs[0].Text, "周日下午") ||
		len(rev.Omissions) != 4 || rev.Omissions[0].SourceID != targets[1].ID {
		t.Fatal("changed structured edit")
	}
}

func TestRecordingQueueResumesASRAndDraftFromEncryptedSpool(t *testing.T) {
	t.Run("admitted", func(t *testing.T) { checkRecordingDraftAfterReopen(t, nil) })
	t.Run("transient rate limit", func(t *testing.T) { checkRecordingDraftAfterReopen(t, quota.ErrExceeded) })
	t.Run("busy project", func(t *testing.T) { checkRecordingDraftAfterReopen(t, costcontrol.ErrConcurrencyExceeded) })
}

func checkRecordingDraftAfterReopen(t *testing.T, busy error) {
	t.Helper()
	e, _ := recordingExecutorFixture(t)
	cipher, err := mysqlstore.NewPayloadCipher(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{11}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	e.Store, err = NewEnvironmentRecordingJobStore(filepath.Join(root, "development"), "development", time.Now)
	if err != nil {
		t.Fatal(err)
	}
	e.Store.UseCipher(cipher)
	data := jobWAV(800)
	ctx, cancelRequest := context.WithCancel(t.Context())
	principal := attestation.Principal{AppID: "journal", KeyID: "owner", DeviceID: "device", TransactionID: "account"}
	const ip = "192.0.2.1"
	job, err := e.Store.UploadAuthorized(ctx, principal, ip, uuid.NewString(), bytes.NewReader(data), time.Now(), "natural")
	if err != nil {
		t.Fatal(err)
	}
	cancelRequest()

	spool, err := e.Store.AudioPath("owner", job.ID)
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := os.ReadFile(spool)
	if err != nil || bytes.HasPrefix(encrypted, []byte("RIFF")) {
		t.Fatal("unencrypted recording file", err)
	}

	submissions, drafts, admissions, releases := 0, 0, 0, 0
	sourceID := uuid.NewString()
	const raw = "我走到河边，看到了小林。"
	e.Provider = encryptedRecordingProvider{recordingProviderStub: recordingProviderStub{
		query: func(_ context.Context, id string, ms int) (RecordingAnalysis, error) {
			return RecordingAnalysis{TaskID: id, Version: RecordingAnalysisVersion, Milliseconds: ms, Text: raw,
				Utterances: []RecordingUtterance{{ID: sourceID, Speaker: "1", StartMilliseconds: 0, EndMilliseconds: ms, Text: raw}}}, nil
		},
	}, wav: func(id string, stream io.Reader, size int64) error {
		submissions++
		got, err := io.ReadAll(stream)
		if id != job.ProviderTaskID || size != int64(len(data)) || !bytes.Equal(got, data) {
			t.Fatal("source changed", err)
		}
		return err
	}}
	e.Rewriter = finalRewriteFunc(func(_ context.Context, snapshot Snapshot, _ int) (RewriteResult, error) {
		if busy == costcontrol.ErrConcurrencyExceeded && admissions == 1 {
			return RewriteResult{}, busy
		}
		drafts++
		plan := snapshot.finalOrganization
		if plan == nil || len(plan.Sections) != 1 {
			t.Fatal("missing final organization plan")
		}
		targets := plan.Sections[0].Polish.Targets
		if len(targets) != 1 || targets[0].ID != sourceID || targets[0].SourceText != raw {
			t.Fatal("changed source identity")
		}
		return RewriteResult{FinalOrganization: &FinalOrganizationResult{Version: FinalOrganizationVersion,
			Metadata:  FinalOrganizationMetadata{Inspiration: &contracts.Inspiration{Followups: []contracts.InspirationFollowup{}, Highlights: []string{"我走到河边"}}},
			Revisions: []PolishRevision{{Targets: targets, Paragraphs: []PolishParagraph{{Text: raw, TargetIDs: []string{sourceID}, Style: "body"}}}}}}, nil
	})
	e.AdmitDraft = func(_ context.Context, requester attestation.Principal, requestIP string) (func(), error) {
		if requester != principal || requestIP != ip {
			t.Fatal("draft quota lost authenticated identity")
		}
		admissions++
		if busy == quota.ErrExceeded && admissions == 1 {
			return nil, busy
		}
		return func() { releases++ }, nil
	}
	states := []RecordingJobState{RecordingProcessing, RecordingOrganizing}
	wantAdmissions, wantReleases := 1, 1
	if busy != nil {
		states = append(states, RecordingOrganizing)
		wantAdmissions++
		if busy == costcontrol.ErrConcurrencyExceeded {
			wantReleases++
		}
	}
	states = append(states, RecordingCompleted, RecordingCompleted)
	for _, want := range states {
		reopened, err := NewEnvironmentRecordingJobStore(filepath.Join(root, "development"), "development", time.Now)
		if err != nil {
			t.Fatal(err)
		}
		reopened.UseCipher(cipher)
		e.Store = reopened
		got, err := e.Process(t.Context(), "owner", job.ID)
		if err != nil || got.State != want {
			t.Fatal(got.State, want, err)
		}
	}
	got, err := e.Store.Get("owner", job.ID)
	if err != nil || got.Result == nil || got.Result.Text != raw || submissions != 1 || admissions != wantAdmissions {
		t.Fatal("background completion did not retain one result", submissions, drafts, err)
	}
	if len(got.Draft) == 0 || drafts != 1 || releases != wantReleases {
		t.Fatal("draft did not settle once")
	}
	var draft FinalOrganizationResult
	if json.Unmarshal(got.Draft, &draft) != nil || draft.Metadata.Inspiration == nil ||
		len(draft.Metadata.Inspiration.Highlights) != 1 || draft.Metadata.Inspiration.Highlights[0] != "我走到河边" {
		t.Fatal("encrypted recording draft lost inspiration")
	}
	if _, err := os.Stat(spool); !os.IsNotExist(err) {
		t.Fatal("processed audio was not reclaimed", err)
	}
	if _, err := e.Store.Cancel("owner", job.ID); err != nil {
		t.Fatal(err)
	}
	got, err = e.Store.Get("owner", job.ID)
	if err != nil || got.Result != nil || len(got.Draft) != 0 || got.principal != nil || got.ip != "" {
		t.Fatal("cancel retained private payload", err)
	}
}

func TestInspirationCannotDisplaceBoundedRecordingDraft(t *testing.T) {
	draft := FinalOrganizationResult{Version: FinalOrganizationVersion,
		Revisions: []PolishRevision{{Paragraphs: []PolishParagraph{{Text: "河边"}}}}}
	small, _ := json.Marshal(draft)
	draft.Revisions[0].Paragraphs[0].Text += strings.Repeat("a", (2<<20)-len(small))
	draft.Metadata.Inspiration = &contracts.Inspiration{Highlights: []string{"河边"}}
	got, err := encodeRecordingDraft(draft)
	if err != nil || len(got) != 2<<20 || bytes.Contains(got, []byte(`"inspiration"`)) || draft.Metadata.Inspiration == nil {
		t.Fatal("optional advice displaced an otherwise valid draft")
	}
	draft.Revisions[0].Paragraphs[0].Text += "a"
	if _, err := encodeRecordingDraft(draft); err == nil {
		t.Fatal("oversized manuscript bypassed the recording bound")
	}
}

func TestRecordingEditorialPasses(t *testing.T) {
	for _, tc := range []string{"success", "failed review", "bad review", "busy review", "cancelled", "restart", "revoked"} {
		t.Run(tc, func(t *testing.T) {
			e, _ := recordingExecutorFixture(t)
			e.Provider = recordingProviderStub{}
			cipher, err := mysqlstore.NewPayloadCipher(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{51}, 32)))
			if err != nil {
				t.Fatal(err)
			}
			e.Store.UseCipher(cipher)
			principal := attestation.Principal{AppID: "journal", KeyID: "owner", DeviceID: "device"}
			job, err := e.Store.UploadAuthorized(t.Context(), principal, "192.0.2.1", uuid.NewString(), bytes.NewReader(jobWAV(1000)), time.Now(), "natural")
			if err != nil {
				t.Fatal(err)
			}
			job, err = e.Store.Advance("owner", job.ID, job.Revision, RecordingSubmitting, nil, "")
			if err != nil {
				t.Fatal(err)
			}
			const raw = "我和小林去码头看船。后来去了西边的花市。"
			const draft = "码头看船\n" + raw
			const reviewed = "看船和逛花市\n我和小林去码头看船。\n后来去了西边的花市。"
			a := &RecordingAnalysis{Version: RecordingAnalysisVersion, TaskID: job.ProviderTaskID, Milliseconds: 1000, Text: raw,
				Utterances: []RecordingUtterance{{ID: uuid.NewString(), Text: raw, Speaker: "1", EndMilliseconds: 1000}}}
			job, err = e.Store.Advance("owner", job.ID, job.Revision, RecordingOrganizing, a, "")
			if err != nil {
				t.Fatal(err)
			}
			calls, admissions, released := 0, 0, 0
			usage := map[string]bool{}
			e.AdmitDraft = func(context.Context, attestation.Principal, string) (func(), error) {
				admissions++
				if admissions == 2 && tc == "busy review" {
					return nil, quota.ErrExceeded
				}
				return func() { released++ }, nil
			}
			e.DraftUsage = func(_ context.Context, _ attestation.Principal, id string, _ RewriteResult) { usage[id] = true }
			e.Authorize = func(context.Context, string) (bool, error) { return tc != "revoked" || calls == 0, nil }
			e.Rewriter = finalRewriteFunc(func(_ context.Context, s Snapshot, _ int) (RewriteResult, error) {
				calls++
				s.publishManuscript("对照行程", "看船")
				text := draft
				if calls == 2 {
					saved, err := e.Store.Get("owner", job.ID)
					if err != nil || saved.State != RecordingDrafting || len(saved.Draft) == 0 || saved.Manuscript == nil || saved.Manuscript.Draft != draft || saved.Manuscript.Stage != "reviewing" || s.finalOrganization.recordingCopy != draft {
						t.Fatal("review missing first pass or checkpoint", err)
					}
					switch tc {
					case "cancelled":
						if _, err = e.Store.Cancel("owner", job.ID); err != nil {
							t.Fatal(err)
						}
					case "failed review":
						return RewriteResult{}, context.DeadlineExceeded
					case "bad review":
						text = "另一篇\n大雪中，整座城市的屋顶都白了。"
					default:
						text = reviewed
					}
				}
				final, err := decodeFinalOrganization(text, *s.finalOrganization, false, nil)
				return RewriteResult{OutputText: text, FinalOrganization: final}, err
			})
			if tc == "restart" {
				job, err = e.Store.Advance("owner", job.ID, job.Revision, RecordingDrafting, a, "")
				if err != nil {
					t.Fatal(err)
				}
				r, err := decodeRecordingManuscript(draft, recordingDraftPlan(job))
				if err != nil {
					t.Fatal(err)
				}
				b, err := encodeRecordingDraft(*r)
				if err != nil {
					t.Fatal(err)
				}
				job.Manuscript = &Manuscript{Stage: "reviewing", Draft: draft, WritingSummary: "对照行程"}
				if _, err = e.Store.saveDraft(job, b, false); err != nil {
					t.Fatal(err)
				}
			}
			_, err = e.Process(t.Context(), "owner", job.ID)
			if tc == "cancelled" && err == ErrConflict {
				err = nil
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := e.Process(t.Context(), "owner", job.ID)
			if err != nil {
				t.Fatal(err)
			}
			wantCalls := 2
			if tc == "restart" {
				wantCalls = 0
			}
			if tc == "busy review" || tc == "revoked" {
				wantCalls = 1
			}
			if calls != wantCalls || len(usage) != calls || released != calls {
				t.Fatal(calls, released, len(usage))
			}
			if e.Store.Manuscripts.Latest("owner", job.ID) != nil {
				t.Fatal("preview outlived the worker")
			}
			if tc == "cancelled" || tc == "revoked" {
				if got.State != RecordingCancelled || got.Result != nil || len(got.Draft) > 0 || got.Manuscript != nil {
					t.Fatal("cancel retained private text")
				}
				return
			}
			m := got.Manuscript
			if m == nil || m.WritingSummary != "对照行程" || m.Draft != draft ||
				(tc == "success" && (m.Stage != "finished" || m.FinalText != reviewed || m.ReviewSummary != "对照行程")) ||
				(tc != "success" && (m.Stage != "fallback" || m.FinalText != "")) {
				t.Fatal("incorrect manuscript after dispatch")
			}
			var result FinalOrganizationResult
			wantTitle := "码头看船"
			if tc == "success" {
				wantTitle = "看船和逛花市"
			}
			if got.State != RecordingCompleted || got.Result.Text != raw || json.Unmarshal(got.Draft, &result) != nil || result.Metadata.Title != wantTitle {
				t.Fatal("failed to retain best usable manuscript")
			}
		})
	}
}
