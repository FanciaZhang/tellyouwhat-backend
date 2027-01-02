package voice

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/costcontrol"
	"github.com/tellyouwhat/backend/internal/promptconfig"
	"github.com/tellyouwhat/backend/internal/quota"
)

func recordingDraftPlan(job RecordingJob) OrganizationPlan {
	var targets []PolishTarget
	for _, item := range job.Result.Utterances {
		source := SourceUtterance{
			ID: item.ID, Text: item.Text, Speaker: job.ID + ":" + item.Speaker,
			StartMilliseconds: item.StartMilliseconds, EndMilliseconds: item.EndMilliseconds, AcousticEmotion: item.AcousticEmotion,
		}
		targets = append(targets, PolishTarget{ID: item.ID, Style: "body", SourceText: item.Text,
			SourceIDs: []string{item.ID}, Turns: []SourceUtterance{source}, SourceKeys: []string{item.ID}, CompleteSource: true})
	}
	return OrganizationPlan{Version: FinalOrganizationVersion, recordingDraft: true, Metadata: &FinalOrganizationContext{},
		Sections: []Snapshot{{WritingStyle: WritingStyle(job.draftStyle), Polish: &PolishRequest{Targets: targets}}}}
}

func (e *RecordingExecutor) finishDraft(ctx context.Context, job RecordingJob) (RecordingJob, error) {
	if job.State == RecordingDrafting {
		// A paid request may already have been sent. Recover the checked
		// first pass on interruption without replaying either request.
		if len(job.Draft) > 0 {
			return e.Store.saveDraft(job, job.Draft, true)
		}
		return e.Store.Advance(job.owner, job.ID, job.Revision, RecordingCompleted, job.Result, "recording_draft_interrupted")
	}
	plan := recordingDraftPlan(job)
	if e.Rewriter == nil || e.AdmitDraft == nil || job.principal == nil || plan.Validate() != nil {
		return e.Store.Advance(job.owner, job.ID, job.Revision, RecordingCompleted, job.Result, "recording_draft_unavailable")
	}
	work, err := (OrganizationState{}).Work(plan)
	if err != nil {
		return e.Store.Advance(job.owner, job.ID, job.Revision, RecordingCompleted, job.Result, "recording_draft_unavailable")
	}
	if e.Prompts != nil {
		ctx, err = promptconfig.Freeze(ctx, e.Prompts)
		if err != nil {
			return job, err
		}
	}
	job, err = e.Store.Advance(job.owner, job.ID, job.Revision, RecordingDrafting, job.Result, "")
	if err != nil {
		return job, err
	}
	release, err := e.AdmitDraft(ctx, *job.principal, job.ip)
	if errors.Is(err, quota.ErrExceeded) {
		return e.Store.Advance(job.owner, job.ID, job.Revision, RecordingOrganizing, job.Result, "")
	}
	if err != nil {
		next, saveErr := e.Store.Advance(job.owner, job.ID, job.Revision, RecordingOrganizing, job.Result, "")
		return next, errors.Join(err, saveErr)
	}
	if release == nil {
		return job, ErrInvalid
	}
	result, callErr := e.Rewriter.Rewrite(costcontrol.WithAccess(ctx, job.owner, true), work.Snapshot, 0)
	release()
	if errors.Is(callErr, costcontrol.ErrConcurrencyExceeded) {
		// Project concurrency is checked before dispatch. No provider work
		// needs to be repeated and the completed transcript stays available.
		return e.Store.Advance(job.owner, job.ID, job.Revision, RecordingOrganizing, job.Result, "")
	}
	if e.DraftUsage != nil {
		e.DraftUsage(context.WithoutCancel(ctx), *job.principal, job.ID, result)
	}
	encoded := usableRecordingDraft(result, callErr)
	if encoded == nil {
		return e.Store.Advance(job.owner, job.ID, job.Revision, RecordingCompleted, job.Result, "recording_draft_unavailable")
	}
	if strings.TrimSpace(result.OutputText) == "" {
		return e.Store.saveDraft(job, encoded, true)
	}

	// Fence cancellation and persist the usable first manuscript before
	// starting another metered request. Both passes use the frozen style.
	job, err = e.Store.saveDraft(job, encoded, false)
	if err != nil {
		return job, err
	}
	if e.Authorize != nil {
		allowed, authErr := e.Authorize(ctx, job.owner)
		if authErr != nil {
			return job, authErr
		}
		if !allowed {
			return e.Store.Cancel(job.owner, job.ID)
		}
	}
	if ctx.Err() == nil {
		work.Snapshot.finalOrganization.recordingCopy = result.OutputText
		if reviewed := e.reviewDraft(ctx, job, work.Snapshot); reviewed != nil {
			encoded = reviewed
		}
	}
	return e.Store.saveDraft(job, encoded, true)
}

func (e *RecordingExecutor) reviewDraft(ctx context.Context, job RecordingJob, snapshot Snapshot) []byte {
	release, err := e.AdmitDraft(ctx, *job.principal, job.ip)
	if err != nil || release == nil {
		return nil
	}
	result, err := e.Rewriter.Rewrite(costcontrol.WithAccess(ctx, job.owner, true), snapshot, 0)
	release()
	if e.DraftUsage != nil && !errors.Is(err, costcontrol.ErrConcurrencyExceeded) {
		e.DraftUsage(context.WithoutCancel(ctx), *job.principal, uuid.NewString(), result)
	}
	return usableRecordingDraft(result, err)
}

func usableRecordingDraft(result RewriteResult, callErr error) []byte {
	draft := result.FinalOrganization
	if callErr != nil || draft == nil || draft.Version != FinalOrganizationVersion ||
		len(draft.Revisions) != 1 || len(draft.Revisions[0].Paragraphs) == 0 {
		return nil
	}
	encoded, err := encodeRecordingDraft(*draft)
	if err != nil {
		return nil
	}
	return encoded
}

func encodeRecordingDraft(draft FinalOrganizationResult) ([]byte, error) {
	const maxDraftBytes = 2 << 20
	encoded, err := json.Marshal(draft)
	if len(encoded) > maxDraftBytes && draft.Metadata.Inspiration != nil {
		// Keep the original spool limit without losing a manuscript that fits
		// on its own. Only the local copy loses its optional suggestions.
		draft.Metadata.Inspiration = nil
		encoded, err = json.Marshal(draft)
	}
	if len(encoded) > maxDraftBytes {
		return nil, ErrInvalid
	}
	return encoded, err
}

func (s *RecordingJobStore) saveDraft(job RecordingJob, draft []byte, complete bool) (RecordingJob, error) {
	unlock, err := s.lock()
	if err != nil {
		return job, err
	}
	defer unlock()
	path, err := s.prefix(job.owner, job.ID)
	if err != nil {
		return job, err
	}
	current, err := s.read(path)
	if err != nil {
		return job, err
	}
	if current.Revision != job.Revision || current.State != RecordingDrafting {
		return current, ErrConflict
	}
	if current.Expired(s.now()) {
		return current, ErrConflict
	}
	current.Draft, current.UpdatedAt = draft, s.now()
	if complete {
		current.State = RecordingCompleted
	}
	current.Revision++
	if err := s.write(path, current); err != nil {
		return current, err
	}
	if !complete {
		return current, nil
	}
	return current, removeRecordingFile(filepath.Clean(path) + ".wav")
}
