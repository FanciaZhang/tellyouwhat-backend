package voice

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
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
	const raw = `{"groups":[{"target":"T1","paragraphs":[{"text":"车窗外起了雾，远处的桥已经看不清了。我们沿河走到码头，坐船到了对岸。"}]}]}`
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
		if got, err := decodeFinalOrganization(raw, candidate, false, nil); got != nil || polishValidationCode(err) != "final_output_unanchored_group" {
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
	prepared, err := prepareFinalOrganization(plan, false, nil, settings, "test")
	if err != nil {
		t.Fatal(err)
	}
	var payload struct{ Instructions, Input string }
	var input struct{ Sections [][]finalOrganizationTarget }
	if json.Unmarshal(prepared.Body, &payload) != nil || json.Unmarshal([]byte(payload.Input), &input) != nil ||
		len(input.Sections) != 1 || len(input.Sections[0]) != 2 ||
		len(input.Sections[0][0].Sources) != 10 || len(input.Sections[0][1].Sources) != 4 || strings.Contains(payload.Input, job.ID) ||
		!strings.Contains(payload.Instructions, recordingDraftInstructions) || !strings.Contains(payload.Instructions, finalOrganizationInstructions) {
		t.Fatal("expected a single dialogue with anonymous speaker labels and the file draft instructions")
	}
	for i, turn := range job.Result.Utterances {
		group := input.Sections[0][i/10]
		line := group.Sources[i%10]
		if group.ID != finalTargetID(i/10+1) || line.Number != i%10+1 || line.Text != turn.Text || line.Speaker != turn.Speaker {
			t.Fatalf("wrong speaker, text or local source number at turn %d", i+1)
		}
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
	for _, imported := range []bool{true, false} {
		plan.recordingDraft = imported
		result, err := decodeFinalOrganization(raw, plan, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		revision := result.Revisions[0]
		morning, afternoon := 0, 2
		if !imported {
			morning, afternoon = 1, 0
		}
		targets := plan.Sections[0].Polish.Targets
		if len(revision.Paragraphs) != 3 || len(revision.Targets) != len(targets) ||
			revision.Targets[0].ID != targets[0].ID || len(revision.Omissions) != 4 ||
			revision.Omissions[0].SourceID != targets[1].ID ||
			!strings.HasPrefix(revision.Paragraphs[morning].Text, "上午") ||
			!strings.HasPrefix(revision.Paragraphs[morning+1].Text, "后来") ||
			revision.Paragraphs[morning].TargetIDs[0] != targets[10].ID ||
			revision.Paragraphs[afternoon].TargetIDs[0] != targets[0].ID {
			t.Fatalf("wrong reading order or source links for imported=%v", imported)
		}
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
