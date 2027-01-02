package voice

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestManuscriptWorkerResumesForReview(t *testing.T) {
	for _, test := range []string{"complete", "disconnect", "restart", "cancel"} {
		t.Run(test, func(t *testing.T) {
			const raw = "今天我去了海边看灯塔。回家的路上买了两个苹果。"
			const draft = "海边\n" + raw
			const reviewed = "海边的灯塔\n今天我去了海边看灯塔。\n回家的路上买了两个苹果。"
			a := &RecordingAnalysis{Utterances: []RecordingUtterance{{ID: uuid.NewString(), Speaker: "1", Text: raw, EndMilliseconds: 1200}}}
			plan := recordingDraftPlan(RecordingJob{ID: uuid.NewString(), Result: a, draftStyle: "natural"})
			plan.recordingDraft = false
			plan.Source = dictationSource
			// Automatic speaker assignment and live cleanup both leave flags
			// on fresh, complete speech in a real dictation plan.
			plan.Sections[0].Polish.Targets[0].IdentityCorrection = true
			plan.Sections[0].Polish.Targets[0].RetainedText = raw
			if err := plan.Validate(); err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				var request struct {
					Stream bool
					Input  string
				}
				if json.NewDecoder(r.Body).Decode(&request) != nil || !request.Stream || r.Header.Get("Accept") != "text/event-stream" || (n == 2) != strings.Contains(request.Input, "初稿") {
					t.Error("incorrect pass")
				}
				val := draft
				if n == 2 {
					val = reviewed
				}
				data, _ := json.Marshal(val)
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "data: {\"type\":\"response.reasoning_text.delta\",\"delta\":\"not public\"}\n\n")
				fmt.Fprintf(w, "data: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"核对第%d版\"}\n\n", n)
				fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%s}\n\n", data)
				if n == 2 && test == "disconnect" {
					return
				}
				fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"content\":[{\"type\":\"output_text\",\"text\":%s}]}],\"usage\":{\"input_tokens\":25,\"output_tokens\":33}}}\n\n", data)
			}))
			defer srv.Close()
			svc, store, now := syntheticFinalWorker(t, plan, ArkRewriter{BaseURL: srv.URL, HTTP: srv.Client()})
			owner, id := store.job.OwnerID, store.job.ID
			store.job.Principal.KeyID = owner
			store.job.Principal.AppID = "journal"
			process := func() {
				t.Helper()
				if err := svc.Process(context.Background(), owner, id); err != nil {
					t.Fatal(err)
				}
			}
			process()
			first := store.job.Progress.Manuscript
			if store.job.State != "queued" || first == nil || first.Stage != "reviewing" || first.Draft != draft || first.WritingSummary != "核对第1版" || first.FinalText != "" {
				t.Fatal("incorrect first checkpoint", store.job.State)
			}
			if test == "restart" {
				store.job.State = "running"
				store.job.LeaseUntil = now.Add(-time.Minute)
			}
			if test == "cancel" {
				if _, err := svc.Cancel(t.Context(), store.job.Principal, id, store.job.Revision); err != nil {
					t.Fatal(err)
				}
			}
			process()
			process()
			m := store.job.Progress.Manuscript
			if svc.Manuscripts.Latest(owner, id) != nil {
				t.Fatal("live preview retained")
			}
			if test == "cancel" {
				if calls.Load() != 1 || store.job.State != "cancelled" || m != nil || len(store.job.Progress.Results) > 0 {
					t.Fatal("cancelled manuscript resurrected")
				}
				return
			}
			if store.job.State != "succeeded" || m == nil || m.Draft != draft || m.WritingSummary != "核对第1版" {
				t.Fatal("lost first draft")
			}
			if test == "complete" {
				if calls.Load() != 2 || m.FinalText != reviewed || m.ReviewSummary != "核对第2版" || m.Stage != "finished" || store.job.Progress.FinalMetadata.Title != "海边的灯塔" {
					t.Fatal("missing validated review")
				}
			} else if m.FinalText != "" || m.Stage != "fallback" || store.job.Progress.FinalMetadata.Title != "海边" || (test == "restart" && calls.Load() != 1) || (test == "disconnect" && calls.Load() != 2) {
				t.Fatal("lost draft after interruption or dispatched twice")
			}
		})
	}
}

func TestManuscriptLivePreviewIsBoundToTaskAndOwner(t *testing.T) {
	var feeds ManuscriptFeeds
	var snap Snapshot
	_, release := feeds.attach("A", "1", nil, &snap, func() {})
	snap.publishManuscript("核对天气", "周末")
	previous := feeds.Latest("A", "1")
	snap.publishManuscript("核对天气和时间", "周末的山")
	if previous == nil || previous.Draft != "周末" || feeds.Latest("A", "1").Draft != "周末的山" ||
		feeds.Latest("B", "1") != nil || feeds.Latest("A", "2") != nil {
		t.Fatal("preview isolation failed")
	}
	release()
	if feeds.Latest("A", "1") != nil {
		t.Fatal("retained live text")
	}
}
