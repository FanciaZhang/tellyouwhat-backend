package voice

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/tellyouwhat/backend/internal/attestation"
	"github.com/tellyouwhat/backend/internal/costcontrol"
	"github.com/tellyouwhat/backend/internal/promptconfig"
)

type RecordingProvider interface {
	SubmitFile(context.Context, string, string) error
	Query(context.Context, string, int) (RecordingAnalysis, error)
}

// RecordingExecutor advances a durable job by one provider operation. The
// authorized request/worker owns scheduling; no goroutine outlives its context.
// After process restart, a submitting job is queried, never blindly submitted.
// Uploaded jobs are admitted against the same voice allowance as live dictation.
type RecordingExecutor struct {
	Store      *RecordingJobStore
	Provider   RecordingProvider
	Budget     *costcontrol.Controller
	AppID      string
	Price      costcontrol.DurationPrice
	Authorize  func(context.Context, string) (bool, error)
	Admit      func(context.Context, string, RecordingJob) error
	Rewriter   Rewriter
	Prompts    *promptconfig.Cache
	AdmitDraft func(context.Context, attestation.Principal, string, Snapshot) (func(RewriteResult, error), error)
	DraftUsage func(context.Context, attestation.Principal, string, RewriteResult)
}

func (e *RecordingExecutor) Process(ctx context.Context, owner, id string) (RecordingJob, error) {
	return e.advance(ctx, owner, id, 0)
}

// Retry is an explicit, revision-fenced user operation, not a polling side effect.
// Query the original task first; only a confirmed missing, never-acknowledged
// submission can return to uploaded. The provider ID and audio hash do not change.
func (e *RecordingExecutor) Retry(ctx context.Context, owner, id string, revision int) (RecordingJob, error) {
	if revision < 1 {
		return RecordingJob{}, ErrInvalid
	}
	return e.advance(ctx, owner, id, revision)
}

func (e *RecordingExecutor) advance(ctx context.Context, owner, id string, retryRevision int) (RecordingJob, error) {
	if e == nil || e.Store == nil || e.Provider == nil || e.Budget == nil || e.AppID == "" || e.Price.NanosPerHour <= 0 {
		return RecordingJob{}, ErrInvalid
	}
	unlock, err := e.Store.lockExecution(owner, id)
	if err != nil {
		return RecordingJob{}, err
	}
	defer unlock()
	if err = ctx.Err(); err != nil {
		return RecordingJob{}, err
	}
	job, err := e.Store.Get(owner, id)
	if err != nil {
		return job, err
	}
	if job.State == RecordingCancelled || job.Expired(e.Store.now()) {
		return job, nil
	}
	if e.Authorize != nil && job.owner != "" {
		allowed, err := e.Authorize(ctx, owner)
		if err != nil {
			return job, err
		}
		if !allowed {
			return e.Store.Cancel(owner, id)
		}
	}
	if retryRevision > 0 {
		if job.Revision != retryRevision {
			return job, ErrConflict
		}
		if job.State != RecordingFailed || job.ErrorCode != "analysis_submission_missing" {
			return job, ErrInvalid
		}
		result, queryErr := e.Provider.Query(ctx, job.ProviderTaskID, job.Milliseconds)
		switch {
		case queryErr == nil:
			return e.Store.Advance(owner, id, job.Revision, RecordingCompleted, &result, "")
		case errors.Is(queryErr, ErrRecordingPending):
			return e.Store.Advance(owner, id, job.Revision, RecordingProcessing, nil, "")
		case errors.Is(queryErr, ErrRecordingTaskMissing):
			// Failed-job cleanup removed temporary audio; the App must restore
			// the exact same bytes before requesting a retry.
			path, err := e.Store.AudioPath(owner, id)
			if err != nil {
				return job, err
			}
			if _, err = os.Stat(path); err != nil {
				return job, err
			}
			return e.Store.Advance(owner, id, job.Revision, RecordingUploaded, nil, "")
		default:
			return job, queryErr
		}
	}
	if job.State == RecordingOrganizing || job.State == RecordingDrafting {
		return e.finishDraft(ctx, job)
	}
	if job.State == RecordingCompleted || job.State == RecordingFailed {
		return job, nil
	}
	if job.State == RecordingUploaded {
		path, err := e.Store.AudioPath(owner, id)
		if err != nil {
			return job, err
		}
		reserved, err := e.Price.Cost(job.Milliseconds)
		if err != nil {
			return job, err
		}
		lease, err := e.Budget.Reserve(ctx, e.AppID, "journal.voice.recording", "speech", reserved)
		if err != nil {
			// Admission failure is retryable without reuploading or changing ID.
			return job, err
		}
		if e.Admit != nil && job.owner != "" {
			if err := e.Admit(ctx, owner, job); err != nil {
				settleCost(ctx, lease, 0, true, costcontrol.Outcome{})
				if errors.Is(err, ErrQuota) {
					return e.Store.Advance(owner, id, job.Revision, RecordingFailed, nil, "voice_quota_exhausted")
				}
				return job, err
			}
		}
		job, err = e.Store.Advance(owner, id, job.Revision, RecordingSubmitting, nil, "")
		if err != nil {
			settleCost(ctx, lease, 0, true, costcontrol.Outcome{})
			return job, err
		}
		providerErr := e.submit(ctx, job, path)
		// A duration price is a budget estimate, not a provider invoice. Retain
		// the reservation on an uncertain response, including cancellation.
		settleCost(ctx, lease, 0, false, costcontrol.Outcome{Success: providerErr == nil})
		code := ""
		if providerErr != nil {
			code = "analysis_submission_uncertain"
		}
		// Persist even if the HTTP caller disconnected during the upload. A
		// subsequent authenticated poll queries this exact provider task ID.
		next, saveErr := e.Store.Advance(owner, id, job.Revision, RecordingProcessing, nil, code)
		return next, errors.Join(providerErr, saveErr)
	}
	result, providerErr := e.Provider.Query(ctx, job.ProviderTaskID, job.Milliseconds)
	if errors.Is(providerErr, ErrRecordingPending) {
		if job.State == RecordingSubmitting || job.ErrorCode != "" {
			return e.Store.Advance(owner, id, job.Revision, RecordingProcessing, nil, "")
		}
		return job, nil
	}
	if providerErr != nil {
		if errors.Is(providerErr, ErrRecordingTaskMissing) && job.State == RecordingProcessing &&
			job.ErrorCode != "analysis_submission_uncertain" && e.Store.now().Sub(job.UpdatedAt) >= 30*time.Second {
			// An acknowledged task has disappeared. End polling explicitly, but
			// never turn this into permission to resubmit the old provider ID.
			return e.Store.Advance(owner, id, job.Revision, RecordingFailed, nil, "analysis_task_missing")
		}
		if errors.Is(providerErr, ErrRecordingTaskMissing) &&
			(job.State == RecordingSubmitting || job.ErrorCode == "analysis_submission_uncertain") &&
			e.Store.now().Sub(job.UpdatedAt) >= 30*time.Second {
			// Allow propagation time after an interrupted submit. A previously
			// acknowledged task disappearing is NOT permission to resubmit.
			return e.Store.Advance(owner, id, job.Revision, RecordingFailed, nil, "analysis_submission_missing")
		}
		if errors.Is(providerErr, ErrInvalid) {
			failed, saveErr := e.Store.Advance(owner, id, job.Revision, RecordingFailed, nil, "analysis_invalid_result")
			return failed, errors.Join(providerErr, saveErr)
		}
		// A failed query is NOT proof that the submission never reached the
		// provider. No new submission or cost reservation is made here.
		return job, providerErr
	}
	state := RecordingCompleted
	if e.Rewriter != nil && job.draftStyle != "" {
		state = RecordingOrganizing
	}
	next, err := e.Store.Advance(owner, id, job.Revision, state, &result, "")
	if errors.Is(err, ErrInvalid) {
		failed, saveErr := e.Store.Advance(owner, id, job.Revision, RecordingFailed, nil, "analysis_invalid_result")
		return failed, errors.Join(err, saveErr)
	}
	return next, err
}

func (e *RecordingExecutor) submit(ctx context.Context, job RecordingJob, path string) error {
	if e.Store.cipher == nil || job.wavBytes == 0 {
		return e.Provider.SubmitFile(ctx, job.ProviderTaskID, path)
	}
	provider, ok := e.Provider.(interface {
		SubmitWAV(context.Context, string, io.Reader, int64) error
	})
	if !ok {
		return ErrInvalid
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	reader := &recordingChunkReader{source: file, cipher: e.Store.cipher, scope: filepath.Base(path[:len(path)-len(".wav")])}
	return provider.SubmitWAV(ctx, job.ProviderTaskID, reader, job.wavBytes)
}

var _ RecordingProvider = RecordingASR{}
