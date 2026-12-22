package audiostory

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/costcontrol"
	"github.com/tellyouwhat/backend/internal/journal/provider"
	"github.com/tellyouwhat/backend/internal/lifecycle"
)

const (
	Lifetime = 24 * time.Hour
	// A crashed process cannot know whether Ark accepted an in-flight generation.
	// Fail that claim instead of re-submitting private material to a provider.
	RunLimit = 3*time.Minute + maxTakes*8*time.Minute
)

var (
	ErrNotFound = errors.New("audio story not found")
	ErrConflict = errors.New("audio story changed")
)

type Job struct {
	Owner, ID            string
	State, Problem       string
	CreatedAt, ExpiresAt time.Time
}

type Store interface {
	Enqueue(context.Context, Job, []string) (Job, error)
	Get(context.Context, string, string, time.Time) (Job, error)
	Result(context.Context, string, string, time.Time) (Result, error)
	Cancel(context.Context, string, string, time.Time) error
	Claim(context.Context, time.Time) (Job, []string, error)
	Finish(context.Context, Job, *Result, string, time.Time) error
	Expire(context.Context, time.Time) error
}

type Generator interface {
	Generate(context.Context, []string, func() error) (Result, error)
}

type claimKey struct{ owner, id string }
type Service struct {
	Store     Store
	Generator Generator
	Authorize func(context.Context, string) bool
	Now       func() time.Time
	wake      chan struct{}
	running   sync.Map
}

func NewService(store Store, generator Generator, authorize func(context.Context, string) bool) *Service {
	return &Service{Store: store, Generator: generator, Authorize: authorize, Now: time.Now, wake: make(chan struct{}, 2)}
}

func (s *Service) Create(ctx context.Context, owner, id string, phrases []string, receivedAt time.Time) (Job, error) {
	if s.Generator == nil || s.Authorize == nil {
		return Job{}, ErrUnavailable
	}
	parsed, err := uuid.Parse(id)
	if owner == "" || err != nil || parsed == uuid.Nil || parsed.String() != id {
		return Job{}, ErrInvalid
	}
	if err = provider.CheckAudioText(phrases); err != nil {
		if errors.Is(err, provider.ErrAudioTextTooLong) {
			return Job{}, ErrTooLong
		}
		return Job{}, ErrInvalid
	}
	now := receivedAt.UTC().Truncate(time.Microsecond)
	job, err := s.Store.Enqueue(ctx, Job{Owner: owner, ID: id, State: "queued", CreatedAt: now, ExpiresAt: now.Add(Lifetime)}, phrases)
	if err == nil && job.State == "queued" {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
	return job, err
}

func (s *Service) Cancel(ctx context.Context, owner, id string) error {
	if err := s.Store.Cancel(ctx, owner, id, s.Now().UTC()); err != nil {
		return err
	}
	if cancel, ok := s.running.Load(claimKey{owner, id}); ok {
		cancel.(context.CancelFunc)()
	}
	return nil
}

// Two small workers share durable claims across gateway releases. A notification
// reduces interactive latency. The database remains authoritative after a restart.
func (s *Service) Run(ctx context.Context) {
	var group sync.WaitGroup
	for n := range 2 {
		group.Go(func() {
			var nextCleanup time.Time
			for lifecycle.Wait(ctx) {
				done, ok := lifecycle.Begin(ctx)
				if !ok {
					continue
				}
				if n == 0 && !s.Now().Before(nextCleanup) {
					if err := s.Store.Expire(ctx, s.Now().UTC()); err != nil && ctx.Err() == nil {
						slog.Warn("Journal audio cleanup unavailable")
					}
					nextCleanup = s.Now().Add(time.Minute)
				}
				err := s.ProcessNext(ctx)
				done()
				if err == nil {
					continue
				}
				if !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrConflict) && ctx.Err() == nil {
					slog.Warn("Journal audio queue unavailable")
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(5 * time.Second):
				case <-s.wake:
				}
			}
		})
	}
	group.Wait()
}

func (s *Service) ProcessNext(ctx context.Context) error {
	job, phrases, err := s.Store.Claim(ctx, s.Now().UTC())
	if err != nil {
		return err
	}
	call, cancel := context.WithTimeout(ctx, RunLimit)
	key := claimKey{job.Owner, job.ID}
	s.running.Store(key, context.CancelFunc(cancel))
	defer s.running.Delete(key)
	defer cancel()
	check := func() error {
		if err := call.Err(); err != nil {
			return err
		}
		if s.Authorize == nil || !s.Authorize(call, job.Owner) {
			return ErrUnavailable
		}
		active, err := s.Store.Get(call, job.Owner, job.ID, s.Now().UTC())
		if err != nil {
			return err
		}
		if active.State != "running" || !active.CreatedAt.Equal(job.CreatedAt) {
			return ErrConflict
		}
		return nil
	}
	result, failure := s.Generator.Generate(costcontrol.WithAccess(call, job.Owner, true), phrases, check)
	if failure == nil {
		failure = check()
	}
	var output *Result
	problem := ""
	switch {
	case failure == nil:
		output = &result
	case errors.Is(failure, ErrTooLong):
		problem = "too_long"
	case errors.Is(failure, ErrRestricted):
		problem = "restricted"
	case errors.Is(failure, ErrIncomplete):
		problem = "incomplete"
	case errors.Is(failure, ErrBusy):
		problem = "busy"
	default:
		problem = "unavailable"
	}
	settle, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	return s.Store.Finish(settle, job, output, problem, s.Now().UTC())
}
