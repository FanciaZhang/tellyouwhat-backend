package voice

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/lifecycle"
)

func (s *RecordingJobStore) pending(after string) ([]RecordingJob, string, error) {
	files, err := os.ReadDir(s.root)
	if err != nil {
		return nil, after, err
	}
	var result []RecordingJob
	for _, file := range files {
		name := file.Name()
		if file.IsDir() || !strings.HasSuffix(name, ".json") || name <= after {
			continue
		}
		job, err := s.read(filepath.Join(s.root, strings.TrimSuffix(name, ".json")))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return result, name, err
		}
		if job.owner == "" || job.Expired(s.now()) {
			continue
		}
		switch job.State {
		case RecordingUploaded, RecordingSubmitting, RecordingProcessing, RecordingOrganizing, RecordingDrafting:
			result = append(result, job)
		}
		if len(result) == 8 {
			return result, name, nil
		}
	}
	return result, "", nil
}

func (e *RecordingExecutor) Run(ctx context.Context, logger *slog.Logger) {
	cursor := ""
	for lifecycle.Wait(ctx) {
		jobs, next, err := e.Store.pending(cursor)
		cursor = next
		if err != nil && ctx.Err() == nil {
			logger.Warn("Journal recording queue read failed")
		}
		for _, job := range jobs {
			done, ok := lifecycle.Begin(ctx)
			if !ok {
				return
			}
			timeout := 3 * time.Minute
			if job.State == RecordingOrganizing {
				timeout = 2 * organizationTimeout // one bounded request per editorial pass
			}
			call, stop := context.WithTimeout(ctx, timeout)
			_, err := e.Process(call, job.owner, job.ID)
			stop()
			done()
			if err != nil && !errors.Is(err, ErrConflict) && !errors.Is(err, ErrBusy) && !errors.Is(err, os.ErrNotExist) && ctx.Err() == nil {
				logger.Warn("Journal recording processing did not settle")
			}
		}
		timer := time.NewTimer(3 * time.Second)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return
		}
	}
}

func (s *Service) AdmitRecording(ctx context.Context, id Identity, job RecordingJob) error {
	limit := s.limit()
	if s.ResolveLimit != nil {
		var err error
		limit, err = s.ResolveLimit(ctx)
		if err != nil {
			return err
		}
	}
	fence := uuid.NewString()
	if err := s.Store.Lock(ctx, id.Owner, fence); err != nil {
		return err
	}
	defer s.Store.Unlock(context.WithoutCancel(ctx), id.Owner, fence)
	start, _ := Period(id.Anchor, time.Now())
	_, err := s.Store.Commit(ctx, id.Owner, job.ID, start.Format(time.RFC3339), fence,
		Receipt{SegmentID: job.ID, SHA256: job.AudioHash, Milliseconds: job.Milliseconds}, limit)
	return err
}
