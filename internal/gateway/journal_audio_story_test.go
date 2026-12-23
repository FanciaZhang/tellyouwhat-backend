package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tellyouwhat/backend/internal/attestation"
	"github.com/tellyouwhat/backend/internal/journal/audiostore"
	"github.com/tellyouwhat/backend/internal/journal/audiostory"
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
