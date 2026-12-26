package testutil

import (
	"testing"
	"time"

	"github.com/tellyouwhat/backend/internal/costcontrol"
)

func TestLiveAuthorizationFollowsTestRunAcrossMonthsAndRestarts(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 1, 31, 23, 59, 0, 0, time.UTC)
	ledger := costcontrol.NewMemoryStore()
	resume := func() *costcontrol.Controller {
		t.Helper()
		c, err := costcontrol.New(LiveLedger(ledger, ledger, 100), costcontrol.Limits{
			MaxConcurrent: 2, LeaseDuration: time.Minute,
		}, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	c := resume()
	first, err := c.Reserve(ctx, "test", "one", "test", 80)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Reserve(ctx, "test", "two", "test", 21); err == nil {
		t.Fatal("pending calls also use the test authorization")
	}
	if err = first.Settle(ctx, 30, true); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	c = resume()
	second, err := c.Reserve(ctx, "test", "two", "test", 70)
	if err != nil {
		t.Fatal(err)
	}
	if err = second.Settle(ctx, 0, false); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Reserve(ctx, "test", "three", "test", 1); err == nil || ledger.RecordedNanos() != 100 {
		t.Fatal("an unknown outcome must consume the remaining authorization")
	}
}
