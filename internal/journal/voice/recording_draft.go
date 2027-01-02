package voice

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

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
		// The prior process may have already sent the paid request.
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
	if callErr != nil || result.FinalOrganization == nil || result.FinalOrganization.Version != FinalOrganizationVersion ||
		len(result.FinalOrganization.Revisions) != 1 {
		return e.Store.Advance(job.owner, job.ID, job.Revision, RecordingCompleted, job.Result, "recording_draft_unavailable")
	}
	encoded, err := encodeRecordingDraft(*result.FinalOrganization)
	if err != nil {
		return e.Store.Advance(job.owner, job.ID, job.Revision, RecordingCompleted, job.Result, "recording_draft_unavailable")
	}
	return e.Store.publishDraft(job, encoded)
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

func (s *RecordingJobStore) publishDraft(job RecordingJob, draft []byte) (RecordingJob, error) {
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
	current.State, current.Draft, current.UpdatedAt = RecordingCompleted, draft, s.now()
	current.Revision++
	if err := s.write(path, current); err != nil {
		return current, err
	}
	return current, removeRecordingFile(filepath.Clean(path) + ".wav")
}
