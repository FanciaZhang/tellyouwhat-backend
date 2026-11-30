package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/attestation"
	"github.com/tellyouwhat/backend/internal/costcontrol"
	journalcontracts "github.com/tellyouwhat/backend/internal/journal/contracts"
	"github.com/tellyouwhat/backend/internal/journal/recordinghttp"
	"github.com/tellyouwhat/backend/internal/journal/voice"
	"github.com/tellyouwhat/backend/internal/platform/appregistry"
	"github.com/tellyouwhat/backend/internal/privacy"
	"github.com/tellyouwhat/backend/internal/storage/mysqlstore"
)

type recordingProofRecorder struct {
	proof RequestProof
	app   string
}

func (a *recordingProofRecorder) Authenticate(ctx context.Context, p RequestProof) (Principal, error) {
	a.proof = p
	return (fakeAuthenticator{appID: a.app}).Authenticate(ctx, p)
}

type recordingASRFixture struct {
	submits, queries atomic.Int32
	text, sourceID   string
	canFinish        func() bool
}

func (p *recordingASRFixture) SubmitFile(context.Context, string, string) error {
	p.submits.Add(1)
	return nil
}
func (p *recordingASRFixture) SubmitWAV(_ context.Context, _ string, input io.Reader, size int64) error {
	p.submits.Add(1)
	n, err := io.Copy(io.Discard, input)
	if n != size && err == nil {
		return io.ErrUnexpectedEOF
	}
	return err
}
func (p *recordingASRFixture) Query(_ context.Context, id string, ms int) (voice.RecordingAnalysis, error) {
	p.queries.Add(1)
	if p.canFinish != nil && !p.canFinish() {
		return voice.RecordingAnalysis{}, voice.ErrRecordingPending
	}
	result := voice.RecordingAnalysis{TaskID: id, Version: voice.RecordingAnalysisVersion, Milliseconds: ms, Text: p.text}
	if p.text != "" {
		result.Utterances = []voice.RecordingUtterance{{ID: p.sourceID, Speaker: "1", Text: p.text, EndMilliseconds: ms}}
	}
	return result, nil
}
func recordingWAVFixture(ms int) []byte {
	b := make([]byte, 44+ms*32)
	copy(b, "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(len(b)-8))
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1)
	binary.LittleEndian.PutUint16(b[22:], 1)
	binary.LittleEndian.PutUint32(b[24:], 16000)
	binary.LittleEndian.PutUint32(b[28:], 32000)
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(len(b)-44))
	return b
}
func recordingGatewayFixture(t *testing.T) (*Server, *voice.RecordingExecutor, *recordingASRFixture, *recordingProofRecorder) {
	t.Helper()
	store, err := voice.NewEnvironmentRecordingJobStore(filepath.Join(t.TempDir(), "development"), "development", time.Now)
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := mysqlstore.NewPayloadCipher(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{19}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	store.UseCipher(cipher)
	budget, err := costcontrol.New(costcontrol.NewMemoryStore(), costcontrol.Limits{MonthlyBudgetNanos: 1_000_000, MaxConcurrent: 2, LeaseDuration: time.Minute}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	provider := &recordingASRFixture{}
	executor := &voice.RecordingExecutor{Store: store, Provider: provider, Budget: budget, AppID: "journal", Price: costcontrol.DurationPrice{NanosPerHour: 3600}}
	auth := &recordingProofRecorder{app: "journal"}
	handler := recordinghttp.New(executor, recordingRewriterFixture{}, time.Now)
	handler.UseUploadSecret(bytes.Repeat([]byte{42}, 32))
	s := New(Dependencies{App: appregistry.App{ID: appregistry.Journal}, Authenticator: auth,
		Entitlements: fakeEntitlements{allowed: true}, Consent: fakeConsentGate{granted: true},
		JournalRecordings: handler, JournalRecordingStorage: store})
	return s, executor, provider, auth
}
func recordingUploadRequest(id string, b []byte) *http.Request {
	r := authorizedRequest(http.MethodPut, recordinghttp.Prefix+id, "")
	r.Body = io.NopCloser(bytes.NewReader(b))
	r.ContentLength = int64(len(b))
	r.Header.Set("Content-Type", "audio/wav")
	digest := sha256.Sum256(b)
	r.Header.Set(recordinghttp.DigestHeader, hex.EncodeToString(digest[:]))
	return r
}

func authorizeRecording(t *testing.T, router http.Handler, upload *http.Request, style string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"audioHash": upload.Header.Get(recordinghttp.DigestHeader),
		"sizeBytes": upload.ContentLength, "writingStyle": style})
	if err != nil {
		t.Fatal(err)
	}
	out := httptest.NewRecorder()
	router.ServeHTTP(out, authorizedRequest(http.MethodPost, upload.URL.Path+"/upload-authorization", string(body)))
	var grant struct{ Token string }
	if out.Code != 200 || json.Unmarshal(out.Body.Bytes(), &grant) != nil || grant.Token == "" {
		t.Fatal(out.Code, out.Body)
	}
	upload.Header.Set(recordinghttp.UploadTokenHeader, grant.Token)
}

type unreadRecordingBody struct{ reads int }

func (b *unreadRecordingBody) Read([]byte) (int, error) { b.reads++; return 0, io.EOF }
func (b *unreadRecordingBody) Close() error             { return nil }

func TestSharedRecordingRejectsBeforeReadingAudio(t *testing.T) {
	for _, mode := range []string{"missing authorization", "no entitlement", "no consent", "missing digest", "invalid digest", "not enabled"} {
		t.Run(mode, func(t *testing.T) {
			s, _, p, _ := recordingGatewayFixture(t)
			router := s.Router()
			r := recordingUploadRequest(uuid.NewString(), recordingWAVFixture(1000))
			authorizeRecording(t, router, r, "")
			body := &unreadRecordingBody{}
			r.Body = body
			switch mode {
			case "missing authorization":
				r.Header.Del(recordinghttp.UploadTokenHeader)
			case "no entitlement":
				s.entitlements = fakeEntitlements{}
			case "no consent":
				s.consent = fakeConsentGate{}
			case "missing digest":
				r.Header.Del(recordinghttp.DigestHeader)
			case "invalid digest":
				r.Header.Set(recordinghttp.DigestHeader, "bad")
			case "not enabled":
				s.journalRecordings = nil
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code < 400 || body.reads != 0 || p.submits.Load() != 0 {
				t.Fatal(mode, w.Code, body.reads, w.Body.String())
			}
		})
	}
}
func TestSharedRecordingWorkerRecoversOriginalTask(t *testing.T) {
	s, executor, p, _ := recordingGatewayFixture(t)
	store := executor.Store
	id := uuid.NewString()
	const duration = 200_000
	audio := recordingWAVFixture(duration)
	r := recordingUploadRequest(id, audio)
	router := s.Router()
	authorizeRecording(t, router, r, "")
	r.Header.Del("X-Tellyouwhat-Assertion")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	if w.Code != 202 || p.submits.Load() != 0 {
		t.Fatal(w.Code, w.Body.String())
	}
	var first voice.RecordingJob
	if err := json.Unmarshal(w.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("valid-key", id); err != nil {
		t.Fatal("authenticated owner was not used", err)
	}
	replay := recordingUploadRequest(id, audio)
	replay.Header.Set(recordinghttp.UploadTokenHeader, r.Header.Get(recordinghttp.UploadTokenHeader))
	w = httptest.NewRecorder()
	router.ServeHTTP(w, replay)
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body)
	}
	allowance := startRecordingWorker(t, executor)
	waitForRecordingResult(t, router, id)
	allowance(duration)
	if p.submits.Load() != 1 || p.queries.Load() != 1 {
		t.Fatal("duplicated paid request", p.submits.Load(), p.queries.Load())
	}
	s.entitlements = fakeEntitlements{}
	w = httptest.NewRecorder()
	s.Router().ServeHTTP(w, authorizedRequest(http.MethodGet, recordinghttp.Prefix+id, ""))
	if w.Code != 200 || !strings.Contains(w.Body.String(), first.ProviderTaskID) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("expired subscription lost owned result", w.Code, w.Body.String())
	}
	other := authorizedRequest(http.MethodGet, recordinghttp.Prefix+id, "")
	other.Header.Set("X-Tellyouwhat-Key-ID", "other-owner")
	w = httptest.NewRecorder()
	s.Router().ServeHTTP(w, other)
	if w.Code != 404 {
		t.Fatal("cross-owner result", w.Code)
	}
}
func TestSharedRecordingRejectsTamperedSignedBytes(t *testing.T) {
	s, executor, p, _ := recordingGatewayFixture(t)
	store := executor.Store
	id := uuid.NewString()
	audio := recordingWAVFixture(1000)
	r := recordingUploadRequest(id, audio)
	authorizeRecording(t, s.Router(), r, "")
	audio[len(audio)-1] = 1
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, r)
	if w.Code != 422 || p.submits.Load() != 0 {
		t.Fatal(w.Code, w.Body.String())
	}
	if _, err := store.Get("valid-key", id); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("tampered content persisted", err)
	}
}

type recordingRewriterFixture struct{}

func (recordingRewriterFixture) Rewrite(_ context.Context, s voice.Snapshot, revision int) (voice.RewriteResult, error) {
	return voice.RewriteResult{Revision: voice.Revision{BaseRevision: s.Revision, TranscriptRevision: revision, Patches: []voice.Patch{{ID: s.Blocks[0].ID, Text: "合成记录。"}}, Passages: []voice.PassageSource{{BlockID: s.Blocks[0].ID, ParagraphIndex: 0, SourceIDs: []string{s.RecordingContext.Analysis.Utterances[0].ID}}}, Questions: []string{}, Emotions: []voice.EmotionPlacement{}, OverallEmotion: "calm"}}, nil
}
func TestSharedRecordingJSONAdaptersPreserveAuthenticatedPreviewAndRetry(t *testing.T) {
	s, executor, _, a := recordingGatewayFixture(t)
	store := executor.Store
	id := uuid.NewString()
	router := s.Router()
	w := httptest.NewRecorder()
	upload := recordingUploadRequest(id, recordingWAVFixture(1000))
	authorizeRecording(t, router, upload, "")
	router.ServeHTTP(w, upload)
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body.String())
	}
	for range 2 {
		if _, err := executor.Process(t.Context(), "valid-key", id); err != nil {
			t.Fatal(err)
		}
	}
	job, err := store.Get("valid-key", id)
	if err != nil || job.Result == nil {
		t.Fatal(job, err)
	}
	analysis := *job.Result
	analysis.Text = "合成记录。"
	analysis.Utterances = []voice.RecordingUtterance{{ID: uuid.NewString(), Speaker: "1", Text: analysis.Text, StartMilliseconds: 0, EndMilliseconds: 900}}
	input := recordinghttp.PreviewRequest{RequestID: uuid.NewString(), AudioHash: job.AudioHash, ReviewRevision: 2, Snapshot: voice.Snapshot{Revision: 1, Transcript: analysis.Text, Blocks: []voice.Block{{ID: uuid.NewString(), Text: "原文"}}, RecordingContext: &voice.RecordingContext{Mode: "narrative", Analysis: analysis}}}
	body, _ := json.Marshal(input)
	w = httptest.NewRecorder()
	router.ServeHTTP(w, authorizedRequest(http.MethodPost, recordinghttp.Prefix+id+"/preview", string(body)))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "合成记录") {
		t.Fatal("preview reader lost after generated binding", w.Code, w.Body.String())
	}
	digest := sha256.Sum256(body)
	if a.proof.BodySHA256 != hex.EncodeToString(digest[:]) {
		t.Fatal("preview auth did not bind bytes")
	}
	w = httptest.NewRecorder()
	router.ServeHTTP(w, authorizedRequest(http.MethodPost, recordinghttp.Prefix+id+"/retry", `{"revision":1}`))
	if w.Code != 409 {
		t.Fatal("retry revision lost after generated binding", w.Code, w.Body.String())
	}
}

func TestBackgroundAudioGrantBindsFileAndCancelsAfterUpload(t *testing.T) {
	s, executor, provider, _ := recordingGatewayFixture(t)
	id := uuid.NewString()
	audio := recordingWAVFixture(3000)
	request := recordingUploadRequest(id, audio)
	body, _ := json.Marshal(map[string]any{"audioHash": request.Header.Get(recordinghttp.DigestHeader), "sizeBytes": len(audio)})
	out := httptest.NewRecorder()
	s.Router().ServeHTTP(out, authorizedRequest(http.MethodPost, recordinghttp.Prefix+id+"/upload-authorization", string(body)))
	var grant struct{ Token string }
	if out.Code != 200 || json.Unmarshal(out.Body.Bytes(), &grant) != nil || grant.Token == "" {
		t.Fatal(out.Code, out.Body)
	}
	put := func(recordingID string, data []byte) *httptest.ResponseRecorder {
		request := recordingUploadRequest(recordingID, data)
		request.Header.Set(recordinghttp.UploadTokenHeader, grant.Token)
		request.Header.Del("X-Tellyouwhat-Assertion")
		out := httptest.NewRecorder()
		s.Router().ServeHTTP(out, request)
		return out
	}
	if wrong := put(uuid.NewString(), audio); wrong.Code != 401 {
		t.Fatal(wrong.Code, wrong.Body)
	}
	if wrong := put(id, append(bytes.Clone(audio), 0)); wrong.Code != 401 {
		t.Fatal(wrong.Code, wrong.Body)
	}
	if out = put(id, audio); out.Code != 202 || provider.submits.Load() != 0 {
		t.Fatal(out.Code, out.Body)
	}
	inQueue, err := executor.Store.Get("valid-key", id)
	if err != nil || inQueue.State != voice.RecordingUploaded {
		t.Fatal(inQueue.State, err)
	}
	if out = put(id, audio); out.Code != 202 {
		t.Fatal("repeated transfer", out.Code, out.Body)
	}
	for range 2 {
		if _, err := executor.Process(t.Context(), "valid-key", id); err != nil {
			t.Fatal(err)
		}
	}
	if provider.submits.Load() != 1 || provider.queries.Load() != 1 {
		t.Fatal("duplicate speech dispatch", provider.submits.Load(), provider.queries.Load())
	}
	out = httptest.NewRecorder()
	s.Router().ServeHTTP(out, authorizedRequest(http.MethodDelete, recordinghttp.Prefix+id, ""))
	if out.Code != 204 {
		t.Fatal(out.Code, out.Body)
	}
	if out = put(id, audio); out.Code != 409 {
		t.Fatal("cancelled recording revived", out.Code, out.Body)
	}
}

func startRecordingWorker(t *testing.T, executor *voice.RecordingExecutor) func(int) {
	t.Helper()
	store := voice.NewMemoryStore()
	const limit = 600_000
	service := &voice.Service{Store: store, ResolveLimit: func(context.Context) (int, error) { return limit, nil }}
	identity := voice.Identity{Owner: "development:fixture", KeyID: "valid-key", Anchor: time.Now().Add(-time.Hour)}
	executor.Admit = func(ctx context.Context, owner string, job voice.RecordingJob) error {
		if owner != identity.KeyID {
			return voice.ErrInvalid
		}
		return service.AdmitRecording(ctx, identity, job)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		executor.Run(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	t.Cleanup(func() { cancel(); <-done })
	return func(milliseconds int) {
		t.Helper()
		period, _ := voice.Period(identity.Anchor, time.Now())
		available, err := store.Remaining(t.Context(), identity.Owner, period.Format(time.RFC3339), limit)
		if err != nil || available != limit-milliseconds {
			t.Fatal("unexpected recording allowance", available, err)
		}
	}
}

func waitForRecordingResult(t *testing.T, router http.Handler, id string) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, authorizedRequest(http.MethodGet, recordinghttp.Prefix+id, ""))
		if response.Code == 200 {
			return
		}
		if response.Code != 202 {
			t.Fatalf("recording status %d %s", response.Code, response.Body)
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("worker did not complete the recording")
}

func TestRecordingWithdrawalWorksWithProcessingDisabled(t *testing.T) {
	s, executor, _, _ := recordingGatewayFixture(t)
	s.privacy = privacy.NewService(privacy.NewMemoryRepository(), nil, nil, time.Now)
	id := uuid.NewString()
	audio := recordingWAVFixture(1000)
	upload := recordingUploadRequest(id, audio)
	authorizeRecording(t, s.Router(), upload, "")
	w := httptest.NewRecorder()
	s.Router().ServeHTTP(w, upload)
	if w.Code != 202 {
		t.Fatal(w.Code, w.Body)
	}
	handler := s.journalRecordings
	s.journalRecordings = nil
	values := []privacy.Consent{
		{Scope: privacy.ManagedAIScope, DocumentVersion: privacy.JournalCloudAIDocumentVersion},
		{Scope: privacy.JournalIllustrationScope, DocumentVersion: privacy.JournalCloudAIDocumentVersion},
		{Scope: privacy.JournalReadAloudScope, DocumentVersion: privacy.JournalCloudAIDocumentVersion},
	}
	body, err := json.Marshal(map[string]any{"consents": values})
	if err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	s.Router().ServeHTTP(w, authorizedRequest(http.MethodPost, "/v1/privacy/consents", string(body)))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	job, err := executor.Store.Get("valid-key", id)
	if err != nil || job.State != voice.RecordingCancelled || job.Result != nil {
		t.Fatal(job.State, err)
	}
	s.journalRecordings = handler
	replay := recordingUploadRequest(id, audio)
	replay.Header.Set(recordinghttp.UploadTokenHeader, upload.Header.Get(recordinghttp.UploadTokenHeader))
	w = httptest.NewRecorder()
	s.Router().ServeHTTP(w, replay)
	if w.Code != 409 {
		t.Fatal("revoked upload was accepted", w.Code, w.Body)
	}
}

type recordingAppDraftFixture struct{ source voice.SourceUtterance }

func (f recordingAppDraftFixture) Rewrite(context.Context, voice.Snapshot, int) (voice.RewriteResult, error) {
	source := f.source
	return voice.RewriteResult{FinalOrganization: &voice.FinalOrganizationResult{
		Version: voice.FinalOrganizationVersion,
		Revisions: []voice.PolishRevision{{
			ID: uuid.NewString(),
			Targets: []voice.PolishTarget{{ID: source.ID, Style: "body", SourceText: source.Text, CompleteSource: true,
				SourceIDs: []string{source.ID}, Turns: []voice.SourceUtterance{source}, SourceKeys: []string{source.ID}}},
			Paragraphs: []voice.PolishParagraph{{Text: "今天从图书馆走回家时，我顺路给小林买了一本新的故事书。", TargetIDs: []string{source.ID}, Style: "body"}},
			Questions:  []string{},
		}},
		Metadata: voice.FinalOrganizationMetadata{Title: "回家路上", AlternativeTitles: []string{},
			Tags: []journalcontracts.Tag{}, ExistingBookRecommendations: []journalcontracts.ExistingBookRecommendation{},
			NewBookSuggestions: []journalcontracts.NewBookSuggestion{}},
	}}, nil
}

// The iOS integration test runs against this isolated loopback fixture.
func TestRecordingRecoveryAppFixture(t *testing.T) {
	addressFile := os.Getenv("JOURNAL_RECORDING_FIXTURE_ADDRESS")
	if addressFile == "" {
		t.Skip("requires the iOS recording recovery integration test")
	}
	s, executor, provider, _ := recordingGatewayFixture(t)
	const duration = 3000
	provider.text, provider.sourceID = "今天我从图书馆走回家，沿途给小林买了一本新的故事书。", uuid.NewString()
	var lookups, transfers atomic.Int32
	provider.canFinish = func() bool { return lookups.Load() >= 2 }
	executor.Rewriter = recordingAppDraftFixture{voice.SourceUtterance{ID: provider.sourceID, Text: provider.text, EndMilliseconds: duration}}
	var settled atomic.Int32
	executor.AdmitDraft = func(context.Context, attestation.Principal, string, voice.Snapshot) (func(voice.RewriteResult, error), error) {
		return func(voice.RewriteResult, error) { settled.Add(1) }, nil
	}
	allowance := startRecordingWorker(t, executor)
	router := s.Router()
	resultRead := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			transfers.Add(1)
		}
		isLookup := r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, recordinghttp.Prefix)
		if isLookup {
			lookups.Add(1)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, r)
		for key, values := range response.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(response.Code)
		_, _ = w.Write(response.Body.Bytes())
		failed := response.Code >= http.StatusBadRequest
		if failed {
			t.Errorf("fixture rejected %s with HTTP %d", r.Method, response.Code)
		}
		if failed || isLookup && response.Code == http.StatusOK && strings.Contains(response.Body.String(), `"state":"completed"`) {
			select {
			case resultRead <- struct{}{}:
			default:
			}
		}
	}))
	defer server.Close()
	address, err := os.OpenFile(addressFile, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(addressFile)
	_, writeErr := address.WriteString(server.URL)
	if err := errors.Join(writeErr, address.Close()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-resultRead:
	case <-time.After(6 * time.Minute):
		t.Fatal("the reopened iOS client did not retrieve the completed recording")
	}
	allowance(duration)
	if transfers.Load() != 1 || provider.submits.Load() != 1 || settled.Load() != 1 {
		t.Fatal("pause and recovery duplicated work", transfers.Load(), provider.submits.Load(), settled.Load())
	}
}
