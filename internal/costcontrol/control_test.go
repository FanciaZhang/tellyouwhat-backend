package costcontrol

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"
)

func TestCrossAppReservationsReconcileKnownCost(t *testing.T) {
	now := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	store := NewMemoryStore()
	controller, err := New(store, Limits{MaxConcurrent: 2, LeaseDuration: 15 * time.Minute}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	first, err := controller.Reserve(context.Background(), "health", "meal_photo_capture", "ark", 70)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	second, err := controller.Reserve(ctx, "journal", "journal.audio_story", "ark", 401*NanosPerCNY)
	if err != nil {
		t.Fatal(err)
	}
	month := "2026-09-01"
	if got := store.charged[month]; got != 401*NanosPerCNY+70 {
		t.Fatal(got)
	}
	if err := first.Settle(ctx, 20, true); err != nil {
		t.Fatal(err)
	}
	if err := second.Settle(ctx, 440*NanosPerCNY, true); err != nil {
		t.Fatal(err)
	}
	if got := store.charged[month]; got != 440*NanosPerCNY+20 {
		t.Fatal(got)
	}
}

func TestUnknownAndExpiredAttemptsRetainTheirConservativeCharge(t *testing.T) {
	now := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	store := NewMemoryStore()
	controller, _ := New(store, Limits{MaxConcurrent: 1, LeaseDuration: time.Minute}, func() time.Time { return now })
	lease, err := controller.Reserve(context.Background(), "health", "meal_text_capture", "ark", 60)
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Settle(context.Background(), 0, false); err != nil {
		t.Fatal(err)
	}
	if _, err := controller.Reserve(t.Context(), "health", "meal_text_capture", "ark", 50); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	second, err := controller.Reserve(t.Context(), "journal", "journal.organize", "ark", 40)
	if err != nil {
		t.Fatalf("expired concurrency lease did not release its slot: %v", err)
	}
	if err := second.Settle(t.Context(), 0, false); err != nil {
		t.Fatal(err)
	}
	if got := store.charged["2026-09-01"]; got != 150 {
		t.Fatal(got)
	}
	for _, a := range store.attempts {
		if a.status != "unknown" {
			t.Fatal(a.status)
		}
	}
}

func TestConcurrentAdmissionNeverExceedsProjectLimit(t *testing.T) {
	now := time.Date(2026, 9, 6, 12, 0, 0, 0, time.UTC)
	store := NewMemoryStore()
	controller, _ := New(store, Limits{MaxConcurrent: 1, LeaseDuration: time.Minute}, func() time.Time { return now })
	start := make(chan struct{})
	results := make(chan error, 2)
	var group sync.WaitGroup
	for i := 0; i < 2; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			_, err := controller.Reserve(context.Background(), "health", "meal_decision", "ark", 1)
			results <- err
		}()
	}
	close(start)
	group.Wait()
	close(results)
	accepted, rejected := 0, 0
	for err := range results {
		switch {
		case err == nil:
			accepted++
		case errors.Is(err, ErrConcurrencyExceeded):
			rejected++
		default:
			t.Fatalf("unexpected result: %v", err)
		}
	}
	if accepted != 1 || rejected != 1 {
		t.Fatalf("accepted=%d rejected=%d", accepted, rejected)
	}
}

func TestReservationOverflowCannotCorruptLedger(t *testing.T) {
	store := NewMemoryStore()
	c, err := New(store, Limits{MaxConcurrent: 2, LeaseDuration: time.Minute}, nil)
	if err != nil {
		t.Fatal(err)
	}
	first, err := c.Reserve(t.Context(), "health", "meal_decision", "ark", math.MaxInt64)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Reserve(t.Context(), "journal", "journal.organize", "ark", 1); !errors.Is(err, ErrInvalidAttempt) {
		t.Fatal(err)
	}
	if len(store.attempts) != 1 {
		t.Fatal("invalid attempt was recorded")
	}
	if err := first.Settle(t.Context(), 0, true); err != nil {
		t.Fatal(err)
	}
}

func TestProviderPricesUseExactIntegerCeilings(t *testing.T) {
	price := TokenPrice{InputNanosPerMillionTokens: 800_000_000, OutputNanosPerMillionTokens: 8_000_000_000}
	cost, err := price.Cost(1, 1)
	if err != nil || cost != 8_800 {
		t.Fatalf("token cost=%d err=%v", cost, err)
	}
	duration, err := (DurationPrice{NanosPerHour: 4_500_000_000}).Cost(15_000)
	if err != nil || duration != 18_750_000 {
		t.Fatalf("duration cost=%d err=%v", duration, err)
	}
}
