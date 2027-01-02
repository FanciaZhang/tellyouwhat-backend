package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tellyouwhat/backend/internal/journal/voice"
	"github.com/tellyouwhat/backend/internal/journalhttpapi"
)

func manuscriptUpdate(previous, next *voice.Manuscript) (journalhttpapi.VoiceManuscript, bool) {
	full := journalhttpapi.VoiceManuscript(*next)
	if previous == nil || previous.Stage != next.Stage ||
		!strings.HasPrefix(next.WritingSummary, previous.WritingSummary) || !strings.HasPrefix(next.Draft, previous.Draft) ||
		!strings.HasPrefix(next.ReviewSummary, previous.ReviewSummary) || !strings.HasPrefix(next.FinalText, previous.FinalText) {
		return full, true
	}
	full.WritingSummary = next.WritingSummary[len(previous.WritingSummary):]
	full.Draft = next.Draft[len(previous.Draft):]
	full.ReviewSummary = next.ReviewSummary[len(previous.ReviewSummary):]
	full.FinalText = next.FinalText[len(previous.FinalText):]
	return full, false
}

// SSE only observes an existing authenticated job. No subscription, retry,
// disconnect or read of this endpoint can start a model request.
func (s *Server) StreamJournalVoiceManuscript(ctx context.Context, r journalhttpapi.StreamJournalVoiceManuscriptRequestObject) (journalhttpapi.StreamJournalVoiceManuscriptResponseObject, error) {
	id := r.Params.XTellyouwhatRequestID
	deny := func(f *apiFailure) (journalhttpapi.StreamJournalVoiceManuscriptResponseObject, error) {
		return journalhttpapi.StreamJournalVoiceManuscriptdefaultJSONResponse{StatusCode: f.status, Body: journalErrorResponse(f)}, nil
	}
	p, f := s.organizationPrincipal(ctx, id, false)
	if f != nil {
		return deny(f)
	}
	request := apiRequestContext(ctx)
	service := s.journalVoiceOrganizations
	owner, task := p.KeyID, r.TaskID.String()
	feeds := &service.Manuscripts
	load := func() (*voice.Manuscript, bool, error) {
		if r.Params.Recording {
			if s.journalRecordingStorage == nil {
				return nil, false, voice.ErrOrganizationNotFound
			}
			feeds = &s.journalRecordingStorage.Manuscripts
			job, err := s.journalRecordingStorage.Get(owner, task)
			if err != nil || job.Expired(time.Now()) || job.State == voice.RecordingCancelled || job.State == voice.RecordingFailed {
				return nil, false, voice.ErrOrganizationNotFound
			}
			return job.Manuscript, job.State == voice.RecordingCompleted, nil
		}
		job, err := service.Get(request, owner, task)
		if err != nil {
			return nil, false, err
		}
		if job.Metadata || (job.Plan == nil || job.Plan.Source != "dictation") && job.Progress.Manuscript == nil {
			return nil, false, voice.ErrOrganizationNotFound
		}
		return job.Progress.Manuscript, job.State != "running" && job.State != "queued", nil
	}
	saved, done, err := load()
	if err != nil {
		return deny(organizationFailure(err, id.String()))
	}
	select {
	case s.writtenStreams <- struct{}{}:
		defer func() { <-s.writtenStreams }()
	default:
		return deny(newAPIFailure(429, "voice_session_busy", "stream capacity reached", id.String()))
	}
	c := strictGinContext(ctx)
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-store")
	c.Header("X-Accel-Buffering", "no")
	writer := http.NewResponseController(c.Writer)
	defer writer.SetWriteDeadline(time.Time{})
	write := func(frame string) bool {
		_ = writer.SetWriteDeadline(time.Now().Add(15 * time.Second))
		if _, err := fmt.Fprint(c.Writer, frame); err != nil {
			return false
		}
		c.Writer.Flush()
		return true
	}
	if !write(": connected\n\n") {
		return nil, nil
	}
	tick := time.NewTicker(120 * time.Millisecond)
	defer tick.Stop()
	refresh := time.NewTicker(2 * time.Second)
	defer refresh.Stop()
	heartbeat := time.NewTicker(8 * time.Second)
	defer heartbeat.Stop()
	var previous *voice.Manuscript
	for request.Err() == nil {
		next := saved
		if !done {
			if latest := feeds.Latest(owner, task); latest != nil {
				next = latest
			}
		}
		if next != nil && (previous == nil || *previous != *next) {
			patch, replace := manuscriptUpdate(previous, next)
			data, e := json.Marshal(journalhttpapi.VoiceManuscriptEvent{TaskID: r.TaskID, Replace: replace, Manuscript: patch})
			if e != nil || !write("data: "+string(data)+"\n\n") {
				return nil, nil
			}
			previous = next
		}
		if done {
			return nil, nil
		}
		select {
		case <-request.Done():
			return nil, nil
		case <-tick.C:
		case <-heartbeat.C:
			if !write(": alive\n\n") {
				return nil, nil
			}
		case <-refresh.C:
			if service.Authorize == nil || !service.Authorize(request, owner) {
				return nil, nil
			}
			saved, done, err = load()
			if err != nil {
				return nil, nil
			}
		}
	}
	return nil, nil
}
