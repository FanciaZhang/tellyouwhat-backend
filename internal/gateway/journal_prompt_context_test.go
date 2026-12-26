package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	journalcontracts "github.com/tellyouwhat/backend/internal/journal/contracts"
	journalprovider "github.com/tellyouwhat/backend/internal/journal/provider"
	"github.com/tellyouwhat/backend/internal/journal/voice"
	"github.com/tellyouwhat/backend/internal/platform/appregistry"
	"github.com/tellyouwhat/backend/internal/promptconfig"
	"github.com/tellyouwhat/backend/internal/quota"
	"github.com/tellyouwhat/backend/internal/usage"
)

type frozenJournalOrganizer struct {
	revision string
	input    journalcontracts.OrganizeRequest
}

func (o *frozenJournalOrganizer) Organize(ctx context.Context, input journalcontracts.OrganizeRequest) (journalprovider.Result, error) {
	r, _ := promptconfig.FromContext(ctx)
	o.revision = r.ID
	o.input = input
	return journalprovider.Result{InputTokens: 10, OutputTokens: 5}, nil
}

const metadataTestID = "19be2f9e-bd92-4699-b561-e3816092114c"

func testMetadataService() *voice.OrganizationService {
	return &voice.OrganizationService{Store: &metadataStoreFixture{}, Now: time.Now}
}

type metadataStoreFixture struct{ organizationStoreFixture }

// Exercise the same JSON boundary as the encrypted queue, both before the
// worker runs and when the gateway reads the finished job.
func (f *metadataStoreFixture) Get(ctx context.Context, owner, id string) (voice.OrganizationJob, error) {
	job, err := f.organizationStoreFixture.Get(ctx, owner, id)
	if err != nil {
		return job, err
	}
	raw, err := json.Marshal(job)
	if err != nil {
		return job, err
	}
	var saved voice.OrganizationJob
	err = json.Unmarshal(raw, &saved)
	return saved, err
}

func testMetadataRequest(t *testing.T, server *Server, kind, body string, execute bool) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, authorizedRequest(http.MethodPost, "/v1/journal/metadata-jobs", `{"`+kind+`":`+body+`}`))
	if response.Code != http.StatusAccepted || !execute {
		return response
	}
	if err := server.journalVoiceOrganizations.Process(context.Background(), "valid-key", metadataTestID); err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	server.Router().ServeHTTP(response, authorizedRequest(http.MethodGet, "/v1/journal/metadata-jobs/"+metadataTestID, ""))
	return response
}

func TestJournalAnalysisPinsPublishedPromptAcrossSubmissionAndExecution(t *testing.T) {
	for _, kind := range []string{"organization", "postOrganization"} {
		t.Run(kind, func(t *testing.T) {
			cache := promptconfig.NewJournalCache(catalogFixture{})
			if err := cache.Refresh(context.Background(), time.Now()); err != nil {
				t.Fatal(err)
			}
			limiter := quota.NewMemoryLimiter(quota.Limits{DailyTokensPerTransaction: 1_000_000, MonthlyTokensPerTransaction: 2_000_000})
			organizer := &frozenJournalOrganizer{}
			queue := testMetadataService()
			queue.Prompts = cache
			server := New(Dependencies{
				App:           appregistry.App{ID: appregistry.Journal, AllowedOperationPrefix: "journal."},
				Authenticator: fakeAuthenticator{appID: "journal"}, Entitlements: fakeEntitlements{allowed: true},
				Quota: limiter, QuotaReader: limiter, Usage: usage.NewMemoryRecorder(),
				JournalOrganizer: organizer, JournalAnalysisVersion: "test", PromptConfig: cache, JournalVoiceOrganizations: queue,
			})
			body := map[string]any{"requestID": metadataTestID, "contentHash": strings.Repeat("a", 64), "title": "", "body": "今天在河边散步。"}
			if kind == "organization" {
				body["contractVersion"] = journalcontracts.ContractVersion
				body["existingTags"] = []string{}
				body["rejectedTagNames"] = []string{}
				body["books"] = []any{}
			} else {
				body["generateTitle"], body["illustrationSuggestionsEnabled"] = true, true
			}
			raw, _ := json.Marshal(body)
			receipt := testMetadataRequest(t, server, kind, string(raw), false)
			if receipt.Code != http.StatusAccepted || organizer.revision != "" || !strings.Contains(receipt.Body.String(), `"state":"queued"`) {
				t.Fatalf("submission ran the provider: %d %s", receipt.Code, receipt.Body)
			}
			response := testMetadataRequest(t, server, kind, string(raw), true)
			if response.Code != http.StatusOK || organizer.revision != "catalog-1" || !strings.Contains(response.Body.String(), `"state":"succeeded"`) {
				t.Fatalf("status=%d revision=%q body=%s", response.Code, organizer.revision, response.Body)
			}
			post := kind == "postOrganization"
			if organizer.input.PostOrganization != post || organizer.input.GenerateTitle != post || organizer.input.IllustrationSuggestionsEnabled != post {
				t.Fatal("worker lost the selected metadata operation or post-organization switches")
			}
			if post {
				body["generateTitle"] = false
				changed, _ := json.Marshal(body)
				if replay := testMetadataRequest(t, server, kind, string(changed), false); replay.Code != http.StatusConflict {
					t.Fatal("a changed operation reused a previous job")
				}
			}
			foreign := authorizedRequest(http.MethodGet, "/v1/journal/metadata-jobs/"+metadataTestID, "")
			foreign.Header.Set("X-Tellyouwhat-Key-ID", "another-owner")
			response = httptest.NewRecorder()
			server.Router().ServeHTTP(response, foreign)
			if response.Code != http.StatusNotFound {
				t.Fatalf("foreign response: %s", response.Body)
			}
			response = httptest.NewRecorder()
			server.Router().ServeHTTP(response, authorizedRequest(http.MethodDelete, "/v1/journal/metadata-jobs/"+metadataTestID, ""))
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"state":"cancelled"`) ||
				strings.Contains(response.Body.String(), `"contentHash"`) {
				t.Fatalf("cancellation response: %s", response.Body)
			}
			response = testMetadataRequest(t, server, kind, string(raw), true)
			if !strings.Contains(response.Body.String(), `"state":"cancelled"`) {
				t.Fatalf("replay restored cancelled data: %s", response.Body)
			}
		})
	}
}

type signedTestOwner struct{}

func (signedTestOwner) Authenticate(_ context.Context, proof RequestProof) (Principal, error) {
	return Principal{AppID: "journal", KeyID: proof.KeyID, DeviceID: proof.KeyID}, nil
}

func submitSimulatorMetadata(server *Server, body string) *httptest.ResponseRecorder {
	request := authorizedRequest(http.MethodPost, "/v1/journal/metadata-jobs", body)
	request.Header.Set("X-Tellyouwhat-Authentication", "journal-simulator-v1")
	request.Header.Set("X-Tellyouwhat-Key-ID", "simulator_"+metadataTestID)
	request.Host = "api-test.journal.tellyouwhat.cn"
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	return response
}

func TestSimulatorMetadataUsesAuthorizedProviderWithoutAttestationRow(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		limiter := quota.NewMemoryLimiter(quota.Limits{DailyTokensPerTransaction: 100000, MonthlyTokensPerTransaction: 200000})
		server := New(Dependencies{App: appregistry.App{ID: appregistry.Journal, BundleID: "cn.tellyouwhat.journalapp.dev", AllowedOperationPrefix: "journal."},
			Authenticator: fakeAuthenticator{appID: "journal"}, ReadAloudSimulatorAuthenticator: signedTestOwner{}, Entitlements: fakeEntitlements{allowed: allowed},
			Quota: limiter, QuotaReader: limiter, Usage: usage.NewMemoryRecorder(), Media: newFakeMediaAuthorizer(),
			JournalOrganizer: &frozenJournalOrganizer{}, JournalAnalysisVersion: "test", JournalVoiceOrganizations: testMetadataService()})
		body := map[string]any{"organization": map[string]any{"requestID": metadataTestID, "contractVersion": journalcontracts.ContractVersion, "contentHash": strings.Repeat("a", 64), "title": "", "body": "游泳水温舒适。", "existingTags": []string{}, "rejectedTagNames": []string{}, "books": []any{}}}
		raw, _ := json.Marshal(body)
		response := submitSimulatorMetadata(server, string(raw))
		if allowed && (response.Code != 202 || !strings.Contains(response.Body.String(), "succeeded")) || !allowed && response.Code != 403 {
			t.Fatal(response.Code, response.Body)
		}
	}
}

func TestMetadataEmptyRelatedTagsRemainJSONArray(t *testing.T) {
	response, err := journalOrganizeResponse(journalcontracts.OrganizeResponse{NewBookSuggestions: []journalcontracts.NewBookSuggestion{{Name: "餐饮"}}}, [16]byte{})
	raw, _ := json.Marshal(response)
	if err != nil || !strings.Contains(string(raw), "\"relatedTags\":[]") {
		t.Fatal(string(raw), err)
	}
}
