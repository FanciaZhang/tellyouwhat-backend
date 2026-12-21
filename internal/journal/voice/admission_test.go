package voice

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tellyouwhat/backend/internal/attestation"
	"github.com/tellyouwhat/backend/internal/quota"
)

func TestOrganizationRetriesWithExhaustedTokenAllowance(t *testing.T) {
	plan := OrganizationPlan{Version: FinalOrganizationVersion, Metadata: &FinalOrganizationContext{},
		Sections: []Snapshot{comparisonSnapshot([]string{"下午去河边观察白鹭。"}, false)}}
	var calls atomic.Int32
	model := syntheticFinalModel(t, &calls, func(_ *http.Request, body map[string]json.RawMessage) string {
		if _, ok := body["max_output_tokens"]; ok {
			t.Error("unexpected provider output cap")
		}
		if calls.Load() == 1 {
			return `{"groups":[]}`
		}
		return `{"groups":[{"target":"T1","paragraphs":[{"text":"下午，我去河边观察白鹭。","style":"body"}]}]}`
	})
	service, store, now := syntheticFinalWorker(t, plan, model)
	*now = now.UTC().Truncate(time.Hour)
	store.job.AvailableAt = *now
	id := quota.Identity{DeviceID: "device", TransactionID: "account", IP: "203.0.113.1"}
	store.job.Principal = attestation.Principal{DeviceID: id.DeviceID, TransactionID: id.TransactionID}
	store.job.IP = id.IP
	limiter := quota.NewMemoryLimiter(quota.Limits{DailyTokensPerTransaction: 100000, MonthlyTokensPerTransaction: 2000000, MaxConcurrentPerDevice: 1})
	service.Admit = NewRewriteAdmission(limiter, service.Now)
	ctx := t.Context()
	lease, err := limiter.Acquire(ctx, id, "metered", 1, "", *now)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Process(ctx, store.job.OwnerID, store.job.ID); err != nil || store.job.State != "queued" || calls.Load() != 0 {
		t.Fatalf("should wait for the busy slot: state=%s err=%v", store.job.State, err)
	}
	lease.Release(2000001)
	used := 0
	service.Usage = func(_ context.Context, _, _ string, r RewriteResult) { used += r.InputTokens + r.OutputTokens }
	for range 2 {
		*now = now.Add(6 * time.Second)
		if err := service.Process(ctx, store.job.OwnerID, store.job.ID); err != nil {
			t.Fatal(err)
		}
	}
	if store.job.State != "succeeded" || calls.Load() != 2 || used != 900 {
		t.Fatalf("state=%s calls=%d metered=%d", store.job.State, calls.Load(), used)
	}
	if snapshot, err := limiter.Snapshot(ctx, id.TransactionID, *now); err != nil || snapshot.DailyUsed != 2000001 || snapshot.MonthlyUsed != 2000001 {
		t.Fatalf("allowance changed: %+v %v", snapshot, err)
	}
}

func TestWrittenProofUsesRequestSlotWhenTokenAllowanceIsSpent(t *testing.T) {
	var calls atomic.Int32
	model := syntheticFinalModel(t, &calls, func(_ *http.Request, body map[string]json.RawMessage) string {
		if body["max_output_tokens"] != nil {
			t.Error("unexpected proofreading cap")
		}
		return proofText
	})
	service, store, now := syntheticFinalWorker(t, writtenFixture(true, "雨以经停了", "今天"), model)
	service.Feeds = &WrittenFeeds{}
	store.job.Principal = attestation.Principal{KeyID: "account", DeviceID: "device"}
	store.job.IP = "203.0.113.1"
	limiter := quota.NewMemoryLimiter(quota.Limits{MonthlyTokensPerTransaction: 1})
	id := quota.Identity{TransactionID: "account", DeviceID: "device", IP: store.job.IP}
	lease, err := limiter.Acquire(t.Context(), id, "metered", 1, "", *now)
	if err != nil {
		t.Fatal(err)
	}
	lease.Release(2)
	service.Admit = NewRewriteAdmission(limiter, service.Now)
	if err := service.Process(t.Context(), store.job.OwnerID, store.job.ID); err != nil || store.job.State != "succeeded" || calls.Load() != 1 {
		t.Fatalf("state=%s calls=%d err=%v", store.job.State, calls.Load(), err)
	}
}
