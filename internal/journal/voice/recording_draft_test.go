package voice

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/storage/mysqlstore"
)

type encryptedRecordingProvider struct {
	recordingProviderStub
	wav func(string, io.Reader, int64) error
}

func (p encryptedRecordingProvider) SubmitWAV(_ context.Context, id string, pcm io.Reader, size int64) error {
	return p.wav(id, pcm, size)
}

func TestRecordingQueueResumesASRAndDraftFromEncryptedSpool(t *testing.T) {
	e, _ := recordingExecutorFixture(t, 50)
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
	job, err := e.Store.UploadAuthorized(ctx, "owner", uuid.NewString(), bytes.NewReader(data), time.Now(), "natural")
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

	submissions, drafts := 0, 0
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
			Revisions: []PolishRevision{{Targets: targets, Paragraphs: []PolishParagraph{{Text: raw, TargetIDs: []string{sourceID}, Style: "body"}}}}}}, nil
	})
	states := []RecordingJobState{RecordingProcessing, RecordingOrganizing, RecordingCompleted, RecordingCompleted}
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
	if err != nil || len(got.Draft) == 0 || got.Result.Text != raw || submissions != 1 || drafts != 1 {
		t.Fatal("background completion did not retain one result", submissions, drafts, err)
	}
	if _, err := os.Stat(spool); !os.IsNotExist(err) {
		t.Fatal("processed audio was not reclaimed", err)
	}
	if _, err := e.Store.Cancel("owner", job.ID); err != nil {
		t.Fatal(err)
	}
	got, err = e.Store.Get("owner", job.ID)
	if err != nil || got.Result != nil || len(got.Draft) != 0 {
		t.Fatal("cancel retained private payload", err)
	}
}
