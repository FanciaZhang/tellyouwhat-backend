package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tellyouwhat/backend/internal/attestation"
	"github.com/tellyouwhat/backend/internal/costcontrol"
	"github.com/tellyouwhat/backend/internal/journal/audiostore"
	"github.com/tellyouwhat/backend/internal/journal/audiostory"
	"github.com/tellyouwhat/backend/internal/journalhttpapi"
	"github.com/tellyouwhat/backend/internal/platform/appregistry"
	"github.com/tellyouwhat/backend/internal/privacy"
	"github.com/tellyouwhat/backend/internal/quota"
	"github.com/tellyouwhat/backend/internal/storage/mysqlstore"
	"github.com/tellyouwhat/backend/internal/testutil"
)

type storyTestAuth struct{ fakeAuthenticator }

func (a storyTestAuth) Authenticate(ctx context.Context, p RequestProof) (Principal, error) {
	// The shared fixture only accepts the writer ID. Authenticate the second
	// known request from the same device as well.
	if p.RequestID == storyRenderID {
		p.RequestID = "19be2f9e-bd92-4699-b561-e3816092114c"
	}
	return a.fakeAuthenticator.Authenticate(ctx, p)
}

const storyRenderID = "58a3c64e-38a8-4ea7-8e4e-e81451decac8"

type testStoryGenerator struct{}

func (testStoryGenerator) Generate(_ context.Context, input audiostory.Input, check func() error) (audiostory.Result, error) {
	if input.Stage == "script" {
		if len(input.Paragraphs) != 1 || input.Paragraphs[0].Mood != 4 || input.PreviousPhrase != "昨夜下雨。" || input.NextPhrase != "推窗。" {
			return audiostory.Result{}, audiostory.ErrInvalid
		}
		return audiostory.Result{Script: &audiostory.Script{VoiceID: audiostory.Voices()[0].ID, Delivery: "自然", Segments: []audiostory.Segment{{Text: "天亮啦。我把闹钟关了。", Through: 2, Title: "清晨", Direction: "平静", AlternateDirection: "轻声", Ambience: "鸟鸣", Sound: "咔哒一声", Anchor: "关"}}}}, check()
	}
	if input.Stage == "audio" && (input.Script.Segments[0].Direction != "轻声" || input.Script.VoiceID != audiostory.Voices()[1].ID || len(input.Phrases) != 0 || !input.HasNext || !input.HasPrevious) {
		return audiostory.Result{}, audiostory.ErrInvalid
	}
	return audiostory.Result{Audio: []byte("synthetic audio"), DurationMS: 5300, Cues: []audiostory.Cue{{Phrase: 0, StartMS: 222}, {Phrase: 1, StartMS: 2190}}}, check()
}
func TestAudioStoryGatewayRequiresConsentAndReceipt(t *testing.T) {
	db := testutil.MySQL(t)
	ctx := t.Context()
	if err := mysqlstore.NewKeyRepository(db, "journal").Register(ctx, attestation.RegisteredKey{KeyID: "valid-key", DeviceID: "device-1", PublicKey: []byte("synthetic"), Environment: "production", Receipt: []byte("synthetic")}); err != nil {
		t.Fatal(err)
	}
	cipher, err := mysqlstore.NewPayloadCipher(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	store := audiostore.Store{DB: db, Cipher: cipher}
	consents := privacy.NewService(mysqlstore.NewPrivacyRepository(db, "journal"), nil, nil, time.Now)
	service := audiostory.NewService(store, testStoryGenerator{}, func(ctx context.Context, key string) bool {
		ok, err := consents.HasRequiredConsents(ctx, Principal{AppID: "journal", KeyID: key}, []string{privacy.ManagedAIScope, privacy.JournalReadAloudScope})
		return ok && err == nil
	})
	router := New(Dependencies{App: appregistry.App{ID: appregistry.Journal, AllowedOperationPrefix: "journal."},
		Authenticator: storyTestAuth{fakeAuthenticator{appID: "journal"}}, Entitlements: fakeEntitlements{allowed: true}, Privacy: consents, Consent: consents,
		Quota:               quota.NewMemoryLimiter(quota.Limits{RequestsPerMinutePerIP: 20}),
		JournalAudioStories: service}).Router()
	call := func(method, path, body string, status int, contains string) {
		t.Helper()
		w := httptest.NewRecorder()
		r := authorizedRequest(method, path, body)
		var payload struct{ RequestID string }
		if json.Unmarshal([]byte(body), &payload) == nil && payload.RequestID != "" {
			r.Header.Set("X-Tellyouwhat-Request-ID", payload.RequestID)
		}
		router.ServeHTTP(w, r)
		if w.Code != status || !strings.Contains(w.Body.String(), contains) || strings.Contains(w.Body.String(), "天亮了") {
			t.Fatalf("%s %s status=%d expected=%d, bytes=%d", method, path, w.Code, status, w.Body.Len())
		}
		if status == 200 && method == "GET" && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("unexpected cache policy")
		}
	}
	consent := func(granted bool) {
		t.Helper()
		b, _ := json.Marshal(map[string][]privacy.Consent{"consents": privacy.JournalCloudAIConsents(granted)})
		call("POST", "/v1/privacy/consents", string(b), 200, "")
	}
	const id = "19be2f9e-bd92-4699-b561-e3816092114c"
	const route = "/v1/journal/audio-stories"
	const task = route + "/" + id
	const body = `{"requestID":"` + id + `","consentVersion":"` + privacy.JournalCloudAIDocumentVersion + `","stage":"script","paragraphs":[{"through":2,"mood":4}],"phrases":["天亮了。","我把闹钟关了。"]}`
	call("POST", route, body, 403, "consent_required")
	consent(true)
	call("POST", route, strings.Replace(body, privacy.JournalCloudAIDocumentVersion, "2026-11-03", 1), 403, "consent_required")
	call("POST", route, strings.Replace(body, "天亮了。", strings.Repeat("甲", 241), 1), 422, "audio_too_long")
	call("POST", route, strings.Replace(body, `"phrases"`, `"hasNext":true,"phrases"`, 1), 422, "contract_violation")
	call("POST", route, strings.Replace(body, `"phrases"`, `"previousPhrase":"昨夜下雨。","nextPhrase":"推窗。","phrases"`, 1), 200, "queued")
	call("POST", route, strings.Replace(body, "天亮了。", "天黑了。", 1), 409, "audio_task_changed")
	call("GET", task+"/result", "", 409, "audio_task_changed")
	if err := service.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
	call("GET", task, "", 200, "succeeded")
	call("GET", task+"/result", "", 200, `"alternateDirection":"轻声"`)
	call("GET", task+"/result", "", 200, `"voices":[`)
	const renderID = storyRenderID
	const output = route + "/" + renderID
	confirmed := `{"requestID":"` + renderID + `","consentVersion":"` + privacy.JournalCloudAIDocumentVersion + `","stage":"audio","weights":[4,7],"script":{"voiceID":"` + audiostory.Voices()[1].ID + `","delivery":"自然","segments":[{"through":2,"text":"天亮啦。我把闹钟关了。","title":"清晨","direction":"轻声","sound":"","anchor":"","ambience":"鸟鸣"}]}}`
	call("POST", route, strings.Replace(confirmed, `"weights"`, `"phrases":["不该发送"],"weights"`, 1), 422, "contract_violation")
	call("POST", route, strings.Replace(confirmed, `"weights"`, `"previousPhrase":"不发送原文","weights"`, 1), 422, "contract_violation")
	call("POST", route, strings.Replace(confirmed, `"weights"`, `"hasPrevious":true,"hasNext":true,"weights"`, 1), 200, "queued")
	if err := service.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
	call("GET", output+"/result", "", 200, `"startMS":2190`)
	call("DELETE", output, "", 204, "")
	call("DELETE", task, "", 204, "")
	call("POST", route, body, 200, "cancelled")
	call("GET", task+"/result", "", 409, "audio_task_changed")
	consent(false)
	call("GET", task, "", 403, "consent_required")
	call("DELETE", task, "", 204, "")
}

// Round-trip the same JSON as the encrypted store without requiring a DB or
// credentials. Only the single-job operations used below are implemented.
type storyTaskFixture struct {
	audiostory.Store
	job   audiostory.Job
	input audiostory.Input
	saved []byte
}

func (s *storyTaskFixture) Enqueue(_ context.Context, j audiostory.Job, in audiostory.Input) (audiostory.Job, error) {
	s.job, s.input = j, in
	return j, nil
}

func (s *storyTaskFixture) Claim(context.Context, time.Time) (audiostory.Job, audiostory.Input, error) {
	if s.job.State != "queued" {
		return audiostory.Job{}, audiostory.Input{}, audiostory.ErrNotFound
	}
	s.job.State = "running"
	return s.job, s.input, nil
}

func (s *storyTaskFixture) Get(_ context.Context, owner, id string, _ time.Time) (audiostory.Job, error) {
	if owner != s.job.Owner || id != s.job.ID {
		return audiostory.Job{}, audiostory.ErrNotFound
	}
	return s.job, nil
}

func (s *storyTaskFixture) Finish(_ context.Context, job audiostory.Job, result *audiostory.Result, problem string, _ time.Time) error {
	if s.job != job || job.State != "running" {
		return audiostory.ErrConflict
	}
	if result == nil {
		s.job.State, s.job.Problem = "failed", problem
		return nil
	}
	var err error
	s.job.State = "succeeded"
	s.saved, err = json.Marshal(result)
	return err
}

func (s *storyTaskFixture) Result(ctx context.Context, owner, id string, now time.Time) (audiostory.Result, error) {
	var out audiostory.Result
	if job, err := s.Get(ctx, owner, id, now); err != nil || job.State != "succeeded" {
		return out, audiostory.ErrConflict
	}
	err := json.Unmarshal(s.saved, &out)
	return out, err
}

type storyAudioTransport struct {
	posts int
	timed bool
	mp3   []byte
}

func (tr *storyAudioTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	const bucket = "https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/"
	var payload []byte
	switch {
	case req.Method == http.MethodPost:
		tr.posts++
		var files string
		if tr.timed {
			files = `,"subtitles":[{"format":"srt","url":"` + bucket + `sub"}]`
		}
		payload = []byte(`{"content":{"audios":[{"url":"` + bucket + `audio"}]` + files + `},"usage":{"duration_ms":117000}}`)
	case req.URL.String() == bucket+"audio":
		payload = tr.mp3
	case req.URL.String() == bucket+"sub":
		payload = []byte("1\n00:00:00,500 --> 00:00:02,000\n天亮了。")
	default:
		return nil, audiostory.ErrUnavailable
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(payload))}, nil
}

func TestAudioStoryGatewayDeliversRecordingWithOrWithoutCues(t *testing.T) {
	const id = "19be2f9e-bd92-4699-b561-e3816092114c"
	const route = "/v1/journal/audio-stories"
	const task = route + "/" + id
	body := `{"requestID":"` + id + `","consentVersion":"` + privacy.JournalCloudAIDocumentVersion + `","stage":"audio","weights":[4],"script":{"voiceID":"` + audiostory.Voices()[0].ID + `","delivery":"自然","segments":[{"through":1,"text":"天亮了。","title":"清晨","direction":"轻声","sound":"","anchor":"","ambience":""}]}}`
	frame := make([]byte, 104)
	copy(frame, []byte{0xff, 0xfb, 0x10, 0x64})
	const frames = 117 * 44100 / 1152
	mp3 := bytes.Repeat(frame, frames)
	for _, tc := range []struct {
		name        string
		timed       bool
		mp3         []byte
		wantFailure bool
	}{
		{"without-subtitles", false, mp3, false},
		{"with-subtitles", true, mp3, false},
		{"damaged", false, mp3[:len(mp3)-1], true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			controller, err := costcontrol.New(costcontrol.NewMemoryStore(), costcontrol.Limits{MaxConcurrent: 1, LeaseDuration: 15 * time.Minute}, time.Now)
			if err != nil {
				t.Fatal(err)
			}
			tr := &storyAudioTransport{timed: tc.timed, mp3: tc.mp3}
			audio, err := audiostory.NewSeedAudio("synthetic", 1, controller, tr)
			if err != nil {
				t.Fatal(err)
			}
			store := &storyTaskFixture{}
			service := audiostory.NewService(store, audiostory.Engine{Audio: audio}, func(_ context.Context, owner string) bool { return owner == "valid-key" })
			router := New(Dependencies{
				App:                 appregistry.App{ID: appregistry.Journal, AllowedOperationPrefix: "journal."},
				Authenticator:       fakeAuthenticator{appID: "journal"},
				Entitlements:        fakeEntitlements{allowed: true},
				Consent:             fakeConsentGate{granted: true},
				Quota:               quota.NewMemoryLimiter(quota.Limits{RequestsPerMinutePerIP: 5}),
				JournalAudioStories: service,
			}).Router()
			call := func(method, path, body string, status int, out any) {
				t.Helper()
				w := httptest.NewRecorder()
				router.ServeHTTP(w, authorizedRequest(method, path, body))
				if w.Code != status || w.Header().Get("Cache-Control") != "no-store" || (out != nil && json.Unmarshal(w.Body.Bytes(), out) != nil) {
					t.Fatalf("%s %s status=%d bytes=%d", method, path, w.Code, w.Body.Len())
				}
			}
			var job journalhttpapi.AudioStoryTask
			call("POST", route, body, 200, &job)
			if job.State != "queued" {
				t.Fatalf("admission: %s", job.State)
			}
			if err := service.ProcessNext(t.Context()); err != nil {
				t.Fatal(err)
			}
			call("GET", task, "", 200, &job)
			if tc.wantFailure {
				if job.State != "failed" || job.Problem == nil || *job.Problem != "incomplete" || len(store.saved) > 0 {
					t.Fatal("damaged recording accepted")
				}
				call("GET", task+"/result", "", 409, nil)
			} else {
				if job.State != "succeeded" || job.Problem != nil {
					t.Fatal("no recording available", job.State)
				}
				for range 2 {
					var result journalhttpapi.AudioStoryResult
					call("GET", task+"/result", "", 200, &result)
					r := result.Recording
					if r == nil || !bytes.Equal(r.Audio, mp3) || r.DurationMS != frames*1152*1000/44100 || r.Cues == nil {
						t.Fatal("lost MP3, frame duration or required cue array")
					}
					if tc.timed && (len(r.Cues) != 1 || r.Cues[0].StartMS != 500) || !tc.timed && len(r.Cues) != 0 {
						t.Fatalf("unexpected timing: %#v", r.Cues)
					}
				}
			}
			if service.ProcessNext(t.Context()) != audiostory.ErrNotFound || tr.posts != 1 {
				t.Fatal("task was resubmitted")
			}
		})
	}
}
