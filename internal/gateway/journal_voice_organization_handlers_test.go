package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/journal/voice"
	"github.com/tellyouwhat/backend/internal/platform/appregistry"
)

type organizationTestRewriter struct{}

func (organizationTestRewriter) Rewrite(context.Context, voice.Snapshot, int) (voice.RewriteResult, error) {
	return voice.RewriteResult{}, voice.ErrInvalid
}

type organizationStoreFixture struct {
	job   voice.OrganizationJob
	saved bool
}

func (f *organizationStoreFixture) Create(_ context.Context, j voice.OrganizationJob) (voice.OrganizationJob, error) {
	if f.saved && f.job.OwnerID == j.OwnerID && f.job.ID == j.ID {
		if f.job.Digest != j.Digest || f.job.Metadata != j.Metadata {
			return voice.OrganizationJob{}, voice.ErrOrganizationConflict
		}
		return f.job, nil
	}
	f.saved = true
	f.job = j
	return j, nil
}
func (f *organizationStoreFixture) Get(_ context.Context, owner, id string) (voice.OrganizationJob, error) {
	if owner != f.job.OwnerID || id != f.job.ID {
		return voice.OrganizationJob{}, voice.ErrOrganizationNotFound
	}
	return f.job, nil
}
func (f *organizationStoreFixture) Save(_ context.Context, j voice.OrganizationJob, previous uint64) error {
	if f.job.Revision != previous {
		return voice.ErrOrganizationConflict
	}
	f.job = j
	f.saved = true
	return nil
}
func (*organizationStoreFixture) Pending(context.Context, time.Time, int) ([][2]string, error) {
	return nil, nil
}
func (f *organizationStoreFixture) ForgetOwner(context.Context, string) error {
	f.job = voice.OrganizationJob{}
	return nil
}

func TestJournalVoiceOrganizationAdmissionAndOwnerBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, app                    string
		authenticated, paid, consent bool
		status                       int
	}{
		{"unauthenticated", "journal", false, true, true, 401}, {"wrong app", "health", true, true, true, 401},
		{"unpaid", "journal", true, false, true, 403}, {"no consent", "journal", true, true, false, 403}, {"authorized", "journal", true, true, true, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &organizationStoreFixture{}
			service := &voice.OrganizationService{Store: store, Model: organizationTestRewriter{}, Now: time.Now, Authorize: func(context.Context, string) bool { return true }}
			server := New(Dependencies{App: appregistry.App{ID: appregistry.Journal}, Authenticator: fakeAuthenticator{appID: tc.app}, Entitlements: fakeEntitlements{allowed: tc.paid}, Consent: fakeConsentGate{granted: tc.consent}, JournalVoiceOrganizations: service})
			id := "19be2f9e-bd92-4699-b561-e3816092114c"
			author := uuid.NewString()
			source := uuid.NewString()
			plan, _ := json.Marshal(voice.OrganizationPlan{Version: voice.OrganizationVersion, Sections: []voice.Snapshot{{DictationMode: true, Polish: &voice.PolishRequest{Narrator: &voice.Narrator{PersonID: author, Name: "我"}, Targets: []voice.PolishTarget{{ID: uuid.NewString(), Text: "今天还没付款。", SourceText: "今天还没付款。", SourceIDs: []string{source}, Turns: []voice.SourceUtterance{{ID: source, Text: "今天还没付款。", PersonID: author, Person: "我"}}, Style: "body", CompleteSource: true}}}}}})
			hash := sha256.Sum256(plan)
			body, _ := json.Marshal(map[string]any{"requestID": id, "inputSHA256": hex.EncodeToString(hash[:]), "plan": plan})
			request := authorizedRequest(http.MethodPost, "/v1/journal/voice/organizations", string(body))
			if !tc.authenticated {
				request.Header.Del("X-Tellyouwhat-Assertion")
			}
			response := httptest.NewRecorder()
			server.Router().ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Fatalf("status %d: %s", response.Code, response.Body.String())
			}
			if store.saved != (tc.status == 200) {
				t.Fatal("denied task saved or valid task lost")
			}
			if tc.status != 200 {
				return
			}
			if store.job.OwnerID != "valid-key" || response.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("owner or cache boundary")
			}
			for _, showProgress := range []bool{false, true} {
				status := authorizedRequest(http.MethodGet, "/v1/journal/voice/organizations/"+id, "")
				if showProgress {
					status.Header.Set("X-Tellyouwhat-Voice-Progress", "true")
				}
				response = httptest.NewRecorder()
				server.Router().ServeHTTP(response, status)
				if response.Code != 200 || strings.Contains(response.Body.String(), `"progress"`) != showProgress ||
					showProgress && !strings.Contains(response.Body.String(), `"progress":{"completedFragments":0,"totalFragments":1}`) {
					t.Fatalf("progress opt-in %v: %d %s", showProgress, response.Code, response.Body.String())
				}
			}
			store.job.OwnerID = "other"
			response = httptest.NewRecorder()
			server.Router().ServeHTTP(response, authorizedRequest(http.MethodGet, "/v1/journal/voice/organizations/"+id, ""))
			if response.Code != 404 {
				t.Fatalf("cross-owner result: %d %s", response.Code, response.Body.String())
			}
			var changed map[string]any
			_ = json.Unmarshal(body, &changed)
			changed["requestID"] = uuid.NewString()
			body, _ = json.Marshal(changed)
			response = httptest.NewRecorder()
			server.Router().ServeHTTP(response, authorizedRequest(http.MethodPost, "/v1/journal/voice/organizations", string(body)))
			if response.Code != 422 {
				t.Fatalf("unbound request ID: %d %s", response.Code, response.Body.String())
			}
		})
	}
}

func TestJournalVoiceOrganizationCanCancelAfterConsentAndSubscriptionEnd(t *testing.T) {
	id := "19be2f9e-bd92-4699-b561-e3816092114c"
	store := &organizationStoreFixture{job: voice.OrganizationJob{ID: id, OwnerID: "valid-key", State: "running", Revision: 2, ExpiresAt: time.Now().Add(time.Hour)}}
	service := &voice.OrganizationService{Store: store, Now: time.Now}
	server := New(Dependencies{App: appregistry.App{ID: appregistry.Journal}, Authenticator: fakeAuthenticator{appID: "journal"}, Entitlements: fakeEntitlements{allowed: false}, Consent: fakeConsentGate{granted: false}, JournalVoiceOrganizations: service})
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, authorizedRequest(http.MethodPost, "/v1/journal/voice/organizations/"+id+"/cancel", `{"revision":1}`))
	if response.Code != 200 || store.job.State != "cancelled" || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cancellation: %d %s", response.Code, response.Body.String())
	}
}

func TestJournalWrittenStreamAdmissionAndTerminalRecovery(t *testing.T) {
	id := uuid.NewString()
	store := &organizationStoreFixture{saved: true, job: voice.OrganizationJob{
		OwnerID: "valid-key", ID: id, Digest: strings.Repeat("f", 64), Revision: 3, State: "succeeded", ExpiresAt: time.Now().Add(time.Hour),
		Progress: voice.OrganizationState{Sequence: 4, Written: &voice.WrittenResult{Version: voice.WrittenVersion, Mode: "proofread", Checked: []int{1}}},
	}}
	service := &voice.OrganizationService{Store: store, Now: time.Now, Authorize: func(context.Context, string) bool { return true }}
	for _, tc := range []struct {
		paid, consent, owned bool
		status               int
	}{{false, true, true, 403}, {true, false, true, 403}, {true, true, false, 404}, {true, true, true, 200}} {
		store.job.OwnerID = "valid-key"
		if !tc.owned {
			store.job.OwnerID = "another-key"
		}
		server := New(Dependencies{App: appregistry.App{ID: appregistry.Journal}, Authenticator: fakeAuthenticator{appID: "journal"}, Entitlements: fakeEntitlements{allowed: tc.paid}, Consent: fakeConsentGate{granted: tc.consent}, JournalVoiceOrganizations: service})
		router := server.Router()
		get := func(suffix string) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, authorizedRequest(http.MethodGet, "/v1/journal/voice/organizations/"+id+suffix, ""))
			return w
		}
		stream := get("/events?after=2")
		if stream.Code != tc.status {
			t.Fatalf("stream status %d, want %d: %s", stream.Code, tc.status, stream.Body)
		}
		if tc.status != 200 {
			continue
		}
		if stream.Header().Get("Cache-Control") != "no-store" || stream.Header().Get("Content-Type") != "text/event-stream" || !strings.Contains(stream.Body.String(), "id: 4\nevent: state") || !strings.Contains(stream.Body.String(), `"state":"succeeded"`) {
			t.Fatalf("missing SSE terminal: %s", stream.Body)
		}
		var body struct {
			Result, Snapshot []byte
			Sequence         int
		}
		if json.Unmarshal(get("").Body.Bytes(), &body) != nil || len(body.Snapshot) > 0 || !strings.Contains(string(body.Result), voice.WrittenVersion) || body.Sequence != 4 {
			t.Fatal("lost authoritative result")
		}
		store.job.State = "running"
		body.Result = nil
		if json.Unmarshal(get("").Body.Bytes(), &body) != nil || len(body.Result) != 0 || !strings.Contains(string(body.Snapshot), voice.WrittenVersion) {
			t.Fatal("preview incorrectly committed")
		}
	}
}

func TestJournalVoiceManuscriptReadOnlyReconnect(t *testing.T) {
	id := uuid.NewString()
	preview := &voice.Manuscript{Stage: "finished", Draft: "初稿", FinalText: "今天去了海边。", WritingSummary: "核对人物"}
	store := &organizationStoreFixture{saved: true, job: voice.OrganizationJob{
		OwnerID: "valid-key", ID: id, Revision: 4, Digest: strings.Repeat("a", 64), State: "succeeded", ExpiresAt: time.Now().Add(time.Hour),
		Progress: voice.OrganizationState{Manuscript: preview}}}
	service := &voice.OrganizationService{Store: store, Now: time.Now, Authorize: func(context.Context, string) bool { return true }}
	for _, tc := range []struct {
		paid, consent, owned bool
		code                 int
	}{{false, true, true, 403}, {true, false, true, 403}, {true, true, false, 404}, {true, true, true, 200}} {
		store.job.OwnerID = "valid-key"
		if !tc.owned {
			store.job.OwnerID = "someone-else"
		}
		srv := New(Dependencies{App: appregistry.App{ID: appregistry.Journal}, Authenticator: fakeAuthenticator{appID: "journal"}, Entitlements: fakeEntitlements{allowed: tc.paid}, Consent: fakeConsentGate{granted: tc.consent}, JournalVoiceOrganizations: service})
		for range 2 {
			w := httptest.NewRecorder()
			srv.Router().ServeHTTP(w, authorizedRequest(http.MethodGet, "/v1/journal/voice/manuscripts/"+id+"/events?recording=false", ""))
			if w.Code != tc.code || (tc.code == 200) != strings.Contains(w.Body.String(), "核对人物") || store.job.Revision != 4 {
				t.Fatalf("status %d expected %d", w.Code, tc.code)
			}
			if tc.code == 200 && (!strings.Contains(w.Body.String(), `"replace":true`) || w.Header().Get("Cache-Control") != "no-store" || !w.Flushed) {
				t.Fatal("reconnect must flush the full snapshot")
			}
		}
	}
	next := *preview
	next.FinalText += "又看到了灯塔。"
	delta, replace := manuscriptUpdate(preview, &next)
	if replace || delta.FinalText != "又看到了灯塔。" || delta.WritingSummary != "" || delta.Draft != "" {
		t.Fatal("expected only new text")
	}
}
