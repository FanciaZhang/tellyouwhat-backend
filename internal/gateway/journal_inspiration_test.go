package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/tellyouwhat/backend/internal/attestation"
	"github.com/tellyouwhat/backend/internal/journal/contracts"
	"github.com/tellyouwhat/backend/internal/journal/provider"
	"github.com/tellyouwhat/backend/internal/journal/service"
	"github.com/tellyouwhat/backend/internal/journal/voice"
	"github.com/tellyouwhat/backend/internal/journalhttpapi"
	"github.com/tellyouwhat/backend/internal/platform/appregistry"
	"github.com/tellyouwhat/backend/internal/promptconfig"
	"github.com/tellyouwhat/backend/internal/quota"
	"github.com/tellyouwhat/backend/internal/usage"
)

const syntheticInspiration = `{"followups":[
	{"sourceQuote":"我今天在阳台上种下了柠檬籽。","question":"原稿里的种子发芽了吗？","afterDays":14,"untilDays":45,"stickerID":"lemon"},
	{"sourceQuote":"阳台上种下了柠檬籽。","question":"阳台的柠檬籽发芽了吗？","afterDays":14,"untilDays":45,"stickerID":"lemon"}
],"highlights":["我今天在阳台上种下了柠檬籽。","种下了柠檬籽。"]}`

type inspirationSchema struct {
	Required   []string
	Properties map[string]json.RawMessage
}

// Keep the actual organizer, worker, serialized job and strict Gin handlers.
// Only the remote model and external access/storage dependencies are fixtures.
func inspirationServer(t *testing.T, operation, output string) *Server {
	t.Helper()
	var calls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var request struct {
			Input, Instructions string
			Stream, Store       bool
			Text                struct {
				Format struct {
					Name   string
					Strict bool
					Schema inspirationSchema
				}
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		format := request.Text.Format
		if r.URL.Path != "/responses" || format.Name != operation || !format.Strict || request.Store ||
			strings.Contains(request.Input, "input_image") || strings.Contains(request.Input, "image_url") {
			t.Error("unexpected provider route, input or storage policy", format.Name)
		}
		want := operation != "journal_post_organization"
		schema := format.Schema
		if operation == "journal_written" {
			var metadata inspirationSchema
			if schema.Properties["inspiration"] != nil || json.Unmarshal(schema.Properties["metadata"], &metadata) != nil {
				t.Error("written inspiration must live inside metadata")
			}
			schema = metadata
		}
		if strings.Contains(request.Instructions, promptconfig.InspirationPrompt) != want ||
			(schema.Properties["inspiration"] != nil) != want || slices.Contains(schema.Required, "inspiration") != want {
			t.Error("prompt/schema misrouted for", operation)
		}
		encoded, _ := json.Marshal(output)
		envelope := fmt.Sprintf(`{"status":"completed","usage":{"input_tokens":32,"output_tokens":67},"output":[{"content":[{"type":"output_text","text":%s}]}]}`, encoded)
		if request.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%s}\n\ndata: {\"type\":\"response.completed\",\"response\":%s}\n\n", encoded, envelope)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, envelope)
	}))
	t.Cleanup(func() {
		model.Close()
		if calls.Load() != 1 {
			t.Errorf("got %d provider calls, want one", calls.Load())
		}
	})
	queue := testMetadataService()
	queue.Model = voice.ArkRewriter{BaseURL: model.URL, Model: "synthetic", HTTP: model.Client()}
	queue.Authorize = func(context.Context, string) bool { return true }
	queue.Admit = func(context.Context, attestation.Principal, string) (func(), error) { return func() {}, nil }
	limiter := quota.NewMemoryLimiter(quota.Limits{DailyTokensPerTransaction: 1_000_000, MonthlyTokensPerTransaction: 2_000_000})
	organizer := service.Organizer{LiteMaxCharacters: 6000, Model: provider.New(provider.Config{
		BaseURL: model.URL, LiteModel: "synthetic", ProModel: "synthetic-pro",
	}, model.Client())}
	return New(Dependencies{
		App:           appregistry.App{ID: appregistry.Journal, AllowedOperationPrefix: "journal."},
		Authenticator: fakeAuthenticator{appID: "journal"}, Entitlements: fakeEntitlements{allowed: true}, Consent: fakeConsentGate{granted: true},
		Quota: limiter, QuotaReader: limiter, Usage: usage.NewMemoryRecorder(), JournalAnalysisVersion: "synthetic",
		JournalOrganizer: organizer, JournalVoiceOrganizations: queue,
	})
}

func assertJournalInspiration(t *testing.T, i *journalhttpapi.Inspiration) {
	t.Helper()
	if i == nil || len(i.Followups) != 1 || len(i.Highlights) != 1 || i.Highlights[0] != "种下了柠檬籽。" {
		t.Fatalf("unexpected surviving advice: %+v", i)
	}
	f := i.Followups[0]
	if f.SourceQuote != "阳台上种下了柠檬籽。" || f.Question != "阳台的柠檬籽发芽了吗？" || f.AfterDays != 14 || f.UntilDays != 45 || f.StickerID == nil || *f.StickerID != "lemon" {
		t.Fatalf("lost or changed final follow-up: %+v", f)
	}
}

func TestJournalInspirationOrdinaryMetadataOnly(t *testing.T) {
	const main = `"tags":[{"name":"种植","type":"topic"}],"existingBookRecommendations":[],"newBookSuggestions":[],"ratingTemplate":"travel"`
	for _, tc := range []struct{ name, fields string }{
		{"grounded", main + `,"inspiration":` + syntheticInspiration},
		{"malformed", main + `,"inspiration":{"followups":42,"highlights":[{},"只存在于标题"]}`},
		{"missing", main},
		{"post", `"title":"播种","illustrationSuggestions":[]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kind, operation := "organization", "journal_organize"
			input := map[string]any{"requestID": metadataTestID, "contentHash": strings.Repeat("a", 64), "title": "只存在于标题", "body": "阳台上种下了柠檬籽。"}
			if tc.name == "post" {
				kind, operation = "postOrganization", "journal_post_organization"
				input["generateTitle"], input["illustrationSuggestionsEnabled"] = true, false
			} else {
				input["contractVersion"] = "journal-organize-v1"
				input["existingTags"], input["rejectedTagNames"], input["books"] = []string{}, []string{}, []any{}
			}
			server := inspirationServer(t, operation, "{"+tc.fields+"}")
			body, _ := json.Marshal(input)
			response := testMetadataRequest(t, server, kind, string(body), true)
			var job journalhttpapi.MetadataJob
			if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &job) != nil || job.State != "succeeded" {
				t.Fatalf("metadata did not survive the worker: %d %s", response.Code, response.Body)
			}
			if strings.Contains(response.Body.String(), `"inspiration"`) != (tc.name == "grounded") {
				t.Fatal("unexpected presence of inspiration")
			}
			if tc.name == "post" {
				if job.Organization != nil || job.PostOrganization == nil || job.PostOrganization.Title == nil || *job.PostOrganization.Title != "播种" {
					t.Fatal("lost post-organization title")
				}
				return
			}
			if o := job.Organization; o == nil || len(o.Tags) != 1 || o.Tags[0].Name != "种植" || o.RatingTemplate == nil || *o.RatingTemplate != "travel" {
				t.Fatal("main organization result lost")
			}
			if tc.name == "grounded" {
				assertJournalInspiration(t, job.Organization.Inspiration)
			}
		})
	}
}

func TestJournalInspirationNeverRunsForPostJobMissingOptions(t *testing.T) {
	queue := testMetadataService()
	queue.ExecuteMetadata = func(context.Context, voice.OrganizationJob) (*contracts.OrganizeResponse, string, string) {
		t.Fatal("a post job with missing options reached the provider")
		return nil, "", ""
	}
	job, err := queue.Store.Create(t.Context(), voice.OrganizationJob{
		ID: metadataTestID, OwnerID: "owner", State: "queued", Revision: 1, ExpiresAt: queue.Now().Add(time.Hour),
		Metadata: true, PostMetadata: true, MetadataInput: &contracts.OrganizeRequest{Body: "种下了柠檬籽。"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = queue.Process(t.Context(), job.OwnerID, job.ID); err != nil {
		t.Fatal(err)
	}
	got, err := queue.Get(t.Context(), job.OwnerID, job.ID)
	if err != nil || got.State != "failed" || got.Problem != "metadata_options_unavailable" || got.MetadataInput != nil || got.MetadataResult != nil {
		t.Fatal("post job with missing options was not safely terminated", err)
	}
}

func TestJournalInspirationSurvivesWrittenAndFinalVoiceWorkers(t *testing.T) {
	const source = "我今天在阳台上种下了柠檬籽。"
	const metadata = `"title":"播种","tags":[],"inspiration":` + syntheticInspiration
	for _, mode := range []string{"written", "voice"} {
		t.Run(mode, func(t *testing.T) {
			target := voice.PolishTarget{ID: uuid.NewString(), Style: "body", Text: source}
			plan := voice.OrganizationPlan{Version: voice.WrittenVersion, Source: "written", Metadata: &voice.FinalOrganizationContext{}}
			style := voice.WritingStyle("rewrite-scene")
			operation := "journal_written"
			output := `{"groups":[{"id":"G1","paragraphs":[{"from":["B1"],"text":"今天，我在阳台上种下了柠檬籽。"}]}],"metadata":{` + metadata + `}}`
			if mode == "voice" {
				style, operation = voice.StyleNatural, "journal_voice_full_recording"
				plan.Version, plan.Source = voice.FinalOrganizationVersion, ""
				sourceID := uuid.NewString()
				target.SourceIDs, target.CompleteSource = []string{sourceID}, true
				target.SourceText, target.Turns = source, []voice.SourceUtterance{{ID: sourceID, Text: source}}
				output = `{"groups":[{"target":"T1","paragraphs":[{"text":"今天，我在阳台上种下了柠檬籽。","style":"body"}],"omissions":[]}],` + metadata + `}`
			}
			plan.Sections = []voice.Snapshot{{WritingStyle: style, Polish: &voice.PolishRequest{Targets: []voice.PolishTarget{target}}}}
			data, _ := json.Marshal(plan)
			digest := sha256.Sum256(data)
			body, _ := json.Marshal(map[string]any{"requestID": metadataTestID, "inputSHA256": hex.EncodeToString(digest[:]), "plan": data})
			server := inspirationServer(t, operation, output)
			const path = "/v1/journal/voice/organizations"
			w := httptest.NewRecorder()
			server.Router().ServeHTTP(w, authorizedRequest(http.MethodPost, path, string(body)))
			if w.Code != 200 {
				t.Fatal(w.Code, w.Body)
			}
			for range 2 {
				if err := server.journalVoiceOrganizations.Process(t.Context(), "valid-key", metadataTestID); err != nil {
					t.Fatal(err)
				}
			}
			w = httptest.NewRecorder()
			server.Router().ServeHTTP(w, authorizedRequest(http.MethodGet, path+"/"+metadataTestID, ""))
			var task journalhttpapi.VoiceOrganizationTask
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &task) != nil || task.State != "succeeded" || task.Result == nil || task.Snapshot != nil {
				t.Fatal("lost authoritative result", w.Code, w.Body)
			}
			var result struct {
				Version  string
				Metadata struct {
					Title       string
					Inspiration *journalhttpapi.Inspiration
				}
			}
			if json.Unmarshal(*task.Result, &result) != nil || result.Version != plan.Version || result.Metadata.Title != "播种" {
				t.Fatal("lost final metadata")
			}
			assertJournalInspiration(t, result.Metadata.Inspiration)
		})
	}
}
