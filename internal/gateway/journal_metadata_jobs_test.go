package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tellyouwhat/backend/internal/costcontrol"
	"github.com/tellyouwhat/backend/internal/journal/contracts"
	"github.com/tellyouwhat/backend/internal/journal/provider"
	"github.com/tellyouwhat/backend/internal/journal/service"
	"github.com/tellyouwhat/backend/internal/journal/simulatortest"
	"github.com/tellyouwhat/backend/internal/journalhttpapi"
	"github.com/tellyouwhat/backend/internal/platform/appregistry"
	"github.com/tellyouwhat/backend/internal/promptconfig"
	"github.com/tellyouwhat/backend/internal/quota"
	"github.com/tellyouwhat/backend/internal/usage"
)

const metadataMainBody = `{"requestID":"` + metadataTestID + `","contractVersion":"journal-organize-v1","contentHash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","title":"","body":"散步。","existingTags":[],"rejectedTagNames":[],"books":[]}`
const metadataPostBody = `{"postOrganization":{"requestID":"` + metadataTestID + `","contentHash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","title":"","body":"散步。","generateTitle":true,"illustrationSuggestionsEnabled":true}}`

// Exercise both the real cost gate and the organizer's Lite-to-Pro retry.
type metadataCosts struct {
	denyFrom, attempts int
	denial             error
	settled            []int64
}

func (m *metadataCosts) Reserve(_ context.Context, _ costcontrol.Attempt, _ costcontrol.Limits) error {
	m.attempts++
	if m.denial != nil && m.attempts >= m.denyFrom {
		return fmt.Errorf("reserve: %w", m.denial)
	}
	return nil
}

func (m *metadataCosts) Settle(_ context.Context, _ string, actual int64, known bool, _ time.Time) error {
	if !known {
		actual = -1
	}
	m.settled = append(m.settled, actual)
	return nil
}

type metadataModel struct{ fakeJournalOrganizer }

func (m *metadataModel) Organize(ctx context.Context, input contracts.OrganizeRequest, _ bool) (provider.Result, error) {
	return m.fakeJournalOrganizer.Organize(ctx, input)
}

type metadataUsage []usage.Record

func (u *metadataUsage) Record(_ context.Context, record usage.Record) error {
	*u = append(*u, record)
	return nil
}

func metadataAccountingServer(t *testing.T, costs *metadataCosts, model *metadataModel, ledger usage.Recorder) *Server {
	t.Helper()
	controller, err := costcontrol.New(costs, costcontrol.Limits{MonthlyBudgetNanos: 1_000_000, MaxConcurrent: 2, LeaseDuration: time.Minute}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	price := costcontrol.TokenPrice{InputNanosPerMillionTokens: 1_000_000, OutputNanosPerMillionTokens: 2_000_000}
	budgeted := provider.NewBudgetedClient(model, controller, "journal", price)
	cache := promptconfig.NewJournalCache(catalogFixture{})
	if err := cache.Refresh(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	limiter := quota.NewMemoryLimiter(quota.Limits{DailyTokensPerTransaction: 1_000_000, MonthlyTokensPerTransaction: 2_000_000})
	return New(Dependencies{
		App:           appregistry.App{ID: appregistry.Journal, BundleID: simulatortest.BundleID, AllowedOperationPrefix: "journal."},
		Authenticator: fakeAuthenticator{appID: "journal"}, ReadAloudSimulatorAuthenticator: signedTestOwner{},
		Entitlements: fakeEntitlements{allowed: true}, Media: newFakeMediaAuthorizer(), PromptConfig: cache,
		Quota: limiter, QuotaReader: limiter, Usage: ledger, JournalVoiceOrganizations: testMetadataService(),
		JournalOrganizer: service.Organizer{Model: budgeted, Config: cache}, JournalAnalysisVersion: "test",
	})
}

func TestJournalMetadataReservationFailures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		problem string
	}{
		{"budget", costcontrol.ErrBudgetExceeded, "project_budget_exceeded"},
		{"concurrency", costcontrol.ErrConcurrencyExceeded, "concurrency_limit_exceeded"},
		{"protection", costcontrol.ErrProtectionActive, "ai_paused"},
		{"paused", costcontrol.ErrPaused, "ai_paused"},
		{"configuration", costcontrol.ErrConfigurationConflict, "ai_config_unavailable"},
		{"invalid", costcontrol.ErrInvalidAttempt, "ai_config_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			costs := &metadataCosts{denyFrom: 1, denial: tc.err}
			model, ledger := &metadataModel{}, &metadataUsage{}
			server := metadataAccountingServer(t, costs, model, ledger)
			for _, simulator := range []bool{false, true} {
				owner, status := "transaction-1", http.StatusOK
				var rec *httptest.ResponseRecorder
				if simulator {
					owner, status = "simulator_"+metadataTestID, http.StatusAccepted
					rec = submitSimulatorMetadata(server, metadataPostBody)
				} else {
					rec = testMetadataRequest(t, server, "organization", metadataMainBody, true)
				}
				var job journalhttpapi.MetadataJob
				if rec.Code != status || json.Unmarshal(rec.Body.Bytes(), &job) != nil || job.State != "failed" ||
					job.Problem == nil || *job.Problem != tc.problem || job.Organization != nil || job.PostOrganization != nil {
					t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
				}
				snapshot, err := server.quotaReader.Snapshot(t.Context(), owner, server.now())
				if err != nil || snapshot.DailyUsed != 0 || snapshot.MonthlyUsed != 0 || model.calls != 0 || len(*ledger) != 0 || len(costs.settled) != 0 {
					t.Fatalf("rejected request consumed usage: %+v err=%v calls=%d", snapshot, err, model.calls)
				}
			}
		})
	}
}

func TestJournalMetadataRejectedRetryRetainsLiteUsage(t *testing.T) {
	for _, denial := range []error{costcontrol.ErrBudgetExceeded, costcontrol.ErrConcurrencyExceeded, costcontrol.ErrProtectionActive} {
		t.Run(denial.Error(), func(t *testing.T) {
			costs := &metadataCosts{denyFrom: 2, denial: denial}
			model, ledger := &metadataModel{}, &metadataUsage{}
			model.result, model.err = provider.Result{InputTokens: 20, OutputTokens: 5}, provider.ErrInvalidResult
			server := metadataAccountingServer(t, costs, model, ledger)
			rec := testMetadataRequest(t, server, "organization", metadataMainBody, true)
			snapshot, err := server.quotaReader.Snapshot(t.Context(), "transaction-1", server.now())
			if err != nil || rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"failed"`) || model.calls != 1 ||
				costs.attempts != 2 || len(costs.settled) != 1 || costs.settled[0] != 30 || snapshot.DailyUsed != 25 || snapshot.MonthlyUsed != 25 ||
				len(*ledger) != 1 || (*ledger)[0].InputTokens != 20 || (*ledger)[0].OutputTokens != 5 {
				t.Fatalf("body=%s costs=%+v calls=%d quota=%+v ledger=%+v err=%v", rec.Body, costs, model.calls, snapshot, ledger, err)
			}
		})
	}
}

func TestJournalMetadataSimulatorSkipsOnlyAppleUsage(t *testing.T) {
	costs, model, ledger := &metadataCosts{}, &metadataModel{}, &metadataUsage{}
	model.result = provider.Result{InputTokens: 20, OutputTokens: 5}
	server := metadataAccountingServer(t, costs, model, ledger)
	rec := submitSimulatorMetadata(server, metadataPostBody)
	snapshot, err := server.quotaReader.Snapshot(t.Context(), "simulator_"+metadataTestID, server.now())
	if err != nil || rec.Code != 202 || !strings.Contains(rec.Body.String(), `"state":"succeeded"`) || len(*ledger) != 0 ||
		model.calls != 1 || len(costs.settled) != 1 || costs.settled[0] != 30 || snapshot.DailyUsed != 25 || snapshot.MonthlyUsed != 25 {
		t.Fatalf("body=%s costs=%+v quota=%+v ledger=%+v err=%v", rec.Body, costs, snapshot, ledger, err)
	}
}

func TestJournalMetadataLedgerFailurePreservesMeteredQuota(t *testing.T) {
	costs, model := &metadataCosts{}, &metadataModel{}
	model.result = provider.Result{InputTokens: 20, OutputTokens: 5}
	server := metadataAccountingServer(t, costs, model, failingUsageRecorder{})
	rec := testMetadataRequest(t, server, "organization", metadataMainBody, true)
	snapshot, err := server.quotaReader.Snapshot(t.Context(), "transaction-1", server.now())
	if err != nil || rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"succeeded"`) ||
		snapshot.DailyUsed != 25 || snapshot.MonthlyUsed != 25 || model.calls != 1 {
		t.Fatalf("body=%s calls=%d quota=%+v err=%v", rec.Body, model.calls, snapshot, err)
	}
}

func TestJournalMetadataInterruptedCallIsNotReplayed(t *testing.T) {
	costs, model, ledger := &metadataCosts{}, &metadataModel{}, &metadataUsage{}
	model.err = context.DeadlineExceeded
	server := metadataAccountingServer(t, costs, model, ledger)
	for range 2 {
		rec := testMetadataRequest(t, server, "organization", metadataMainBody, true)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"state":"uncertain"`) || !strings.Contains(rec.Body.String(), `"problem":"metadata_execution_interrupted"`) {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
		}
	}
	if rec := submitSimulatorMetadata(server, metadataPostBody); rec.Code != 202 || !strings.Contains(rec.Body.String(), `"state":"uncertain"`) {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	if replay := submitSimulatorMetadata(server, metadataPostBody); replay.Code != 409 || !strings.Contains(replay.Body.String(), "idempotency_conflict") {
		t.Fatalf("replay=%d body=%s", replay.Code, replay.Body)
	}
	if model.calls != 2 || costs.attempts != 2 || len(costs.settled) != 2 || costs.settled[0] != -1 || costs.settled[1] != -1 || len(*ledger) != 0 {
		t.Fatalf("calls=%d costs=%+v ledger=%+v", model.calls, costs, ledger)
	}
	for _, owner := range []string{"transaction-1", "simulator_" + metadataTestID} {
		snapshot, err := server.quotaReader.Snapshot(t.Context(), owner, server.now())
		if err != nil || snapshot.DailyUsed <= 0 || snapshot.DailyUsed != snapshot.MonthlyUsed {
			t.Fatalf("lost the unknown usage reservation: %+v err=%v", snapshot, err)
		}
	}
}
