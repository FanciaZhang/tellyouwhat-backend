package development

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tellyouwhat/backend/internal/costcontrol"
)

func TestCostHistorySurvivesRetiredSettingsAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cost.json")
	now := time.Date(2026, 9, 30, 22, 0, 0, 0, time.UTC)
	limits := costcontrol.Limits{MaxConcurrent: 1, LeaseDuration: time.Minute}
	open := func() *costcontrol.Controller {
		t.Helper()
		store, err := NewFileCostStore(path)
		if err != nil {
			t.Fatal(err)
		}
		c, err := costcontrol.New(store, limits, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	read := func() []json.RawMessage {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var events []json.RawMessage
		if err = json.Unmarshal(data, &events); err != nil {
			t.Fatal(err)
		}
		return events
	}
	c := open()
	first, err := c.Reserve(t.Context(), "journal-development", "voice", "tokens", 70)
	if err != nil {
		t.Fatal(err)
	}
	if err = first.Settle(t.Context(), 30, true); err != nil {
		t.Fatal(err)
	}
	events := read()
	events[0] = bytes.Replace(events[0], []byte(`"limits":{`), []byte(`"limits":{"MonthlyBudgetNanos":100,`), 1)
	events = append(events, json.RawMessage(`{"budget":{"month_start":"2026-09-01T00:00:00Z","monthly_budget_nanos":200},"now":"2026-09-30T22:00:00Z"}`))
	legacy, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	c = open()
	if _, err = c.Reserve(t.Context(), "journal-development", "voice", "tokens", 500*costcontrol.NanosPerCNY); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Reserve(t.Context(), "journal-development", "voice", "tokens", 1); !errors.Is(err, costcontrol.ErrConcurrencyExceeded) {
		t.Fatal(err)
	}
	// The original process disappeared while the second call was in flight.
	c = open()
	after := read()
	if len(after) != 5 {
		t.Fatal("restart must close the outstanding lease exactly once", len(after))
	}
	for i, event := range events {
		if !bytes.Equal(event, after[i]) {
			t.Fatal("historical event changed", i)
		}
	}
	if bytes.Contains(after[3], []byte("MonthlyBudgetNanos")) {
		t.Fatal("new calls must not persist a spending limit")
	}
	var reservation, unknown costEvent
	if json.Unmarshal(after[3], &reservation) != nil || json.Unmarshal(after[4], &unknown) != nil || reservation.Reserve == nil || unknown.ID != reservation.Reserve.ID || unknown.Known || reservation.Reserve.ReservedNanos != 500*costcontrol.NanosPerCNY {
		t.Fatal("unknown call was lost or refunded")
	}
	now = now.Add(24 * time.Hour)
	next, err := c.Reserve(t.Context(), "journal-development", "voice", "tokens", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err = next.Settle(t.Context(), 5, true); err != nil {
		t.Fatal(err)
	}
	open()
	if len(read()) != 7 {
		t.Fatal("restart duplicated events or removed prior months")
	}
}

func TestCostStoreRejectsCorruptedLedger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cost.json")
	for _, data := range []string{"invalid", `[{}]`, `[{"reserve":{}}]`, `[{"id":"orphan"}]`} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := NewFileCostStore(path); err == nil {
			t.Fatal("corrupt ledger accepted")
		}
	}
}
