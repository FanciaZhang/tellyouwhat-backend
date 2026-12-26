package testutil

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/tellyouwhat/backend/internal/costcontrol"
)

// LiveCalls is for opt-in, paid tests only. An operator's authorization
// belongs to one test run, independent of calendar months or app policy.
func LiveCalls(authorized int64) costcontrol.Store {
	m := costcontrol.NewMemoryStore()
	return LiveLedger(m, m, authorized)
}

// LiveLedger includes previous calls when a test resumes its file ledger.
func LiveLedger(store costcontrol.Store, meter *costcontrol.MemoryStore, authorized int64) costcontrol.Store {
	return &liveCalls{store: store, meter: meter, authorized: authorized}
}

type liveCalls struct {
	mu         sync.Mutex
	store      costcontrol.Store
	meter      *costcontrol.MemoryStore
	authorized int64
}

func (s *liveCalls) Reserve(ctx context.Context, a costcontrol.Attempt, l costcontrol.Limits) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.authorized <= 0 || a.ReservedNanos > s.authorized-s.meter.RecordedNanos() {
		return errors.New("call exceeds the amount authorized for this live test")
	}
	return s.store.Reserve(ctx, a, l)
}

func (s *liveCalls) Settle(ctx context.Context, id string, actual int64, known bool, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.store.Settle(ctx, id, actual, known, now)
}
