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

type testStoryGenerator struct{}

func (testStoryGenerator) Generate(_ context.Context, _ []string, check func() error) (audiostory.Result, error) {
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
		Authenticator: fakeAuthenticator{appID: "journal"}, Entitlements: fakeEntitlements{allowed: true}, Privacy: consents, Consent: consents,
		Quota:               quota.NewMemoryLimiter(quota.Limits{RequestsPerMinutePerIP: 20}),
		JournalAudioStories: service}).Router()
	call := func(method, path, body string, status int, contains string) {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, authorizedRequest(method, path, body))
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
	const body = `{"requestID":"` + id + `","consentVersion":"` + privacy.JournalCloudAIDocumentVersion + `","phrases":["天亮了。","我把闹钟关了。"]}`
	call("POST", route, body, 403, "consent_required")
	consent(true)
	call("POST", route, strings.Replace(body, privacy.JournalCloudAIDocumentVersion, "2026-11-03", 1), 403, "consent_required")
	call("POST", route, strings.Replace(body, "天亮了。", strings.Repeat("甲", 241), 1), 422, "audio_too_long")
	call("POST", route, body, 200, "queued")
	call("POST", route, strings.Replace(body, "天亮了。", "天黑了。", 1), 409, "audio_task_changed")
	call("GET", task+"/result", "", 409, "audio_task_changed")
	if err := service.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
	call("GET", task, "", 200, "succeeded")
	call("GET", task+"/result", "", 200, `"startMS":2190`)
	call("DELETE", task, "", 204, "")
	call("POST", route, body, 200, "cancelled")
	call("GET", task+"/result", "", 409, "audio_task_changed")
	consent(false)
	call("GET", task, "", 403, "consent_required")
	call("DELETE", task, "", 204, "")
}
