package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/journal/voice"
	"github.com/tellyouwhat/backend/internal/journalhttpapi"
	"github.com/tellyouwhat/backend/internal/privacy"
)

func (s *Server) organizationPrincipal(ctx context.Context, id uuid.UUID, cancellation bool) (Principal, *apiFailure) {
	if s.journalVoiceOrganizations == nil {
		return Principal{}, newAPIFailure(503, "not_ready", "voice organization is not configured", id.String())
	}
	proof := apiRequestProof(ctx, id)
	request := strictGinContext(ctx).Request
	if strings.HasSuffix(request.URL.Path, "/events") {
		proof.Path = request.URL.RequestURI()
	}
	p, f := s.apiAuthenticateProof(ctx, id, proof)
	if f != nil || cancellation {
		return p, f
	}
	if f = s.apiRequireManagedEntitlement(ctx, p, id.String()); f != nil {
		return Principal{}, f
	}
	if f = s.apiRequireConsents(ctx, p, []string{privacy.ManagedAIScope}, id.String()); f != nil {
		return Principal{}, f
	}
	if f = s.operationsFailure(ctx, "journal.voice.rewrite", id.String()); f != nil {
		return Principal{}, f
	}
	return p, nil
}

func organizationFailure(err error, id string) *apiFailure {
	switch {
	case errors.Is(err, privacy.ErrInvalidConsent):
		return newAPIFailure(403, "invalid_consent", "cloud AI consent is required", id)
	case errors.Is(err, voice.ErrOrganizationNotFound):
		return newAPIFailure(404, "voice_organization_not_found", "organization task not found", id)
	case errors.Is(err, voice.ErrOrganizationExpired):
		return newAPIFailure(410, "voice_organization_expired", "organization task expired", id)
	case errors.Is(err, voice.ErrOrganizationConflict):
		return newAPIFailure(409, "voice_organization_changed", "organization task changed", id)
	case errors.Is(err, voice.ErrInvalid):
		return newAPIFailure(422, "contract_violation", "invalid organization request", id)
	default:
		return newAPIFailure(503, "voice_organization_unavailable", "organization unavailable", id)
	}
}

func organizationResponse(job voice.OrganizationJob) (journalhttpapi.VoiceOrganizationTask, error) {
	id, err := uuid.Parse(job.ID)
	if err != nil {
		return journalhttpapi.VoiceOrganizationTask{}, err
	}
	if job.Metadata {
		return journalhttpapi.VoiceOrganizationTask{}, voice.ErrOrganizationNotFound
	}
	result := journalhttpapi.VoiceOrganizationTask{Id: id, InputSHA256: job.Digest, State: journalhttpapi.VoiceOrganizationTaskState(job.State), Revision: int64(job.Revision), ExpiresAt: job.ExpiresAt}
	result.Manuscript = (*journalhttpapi.VoiceManuscript)(job.Progress.Manuscript)
	if job.Problem != "" {
		problem := job.Problem
		result.Problem = &problem
	}
	if job.Progress.Written != nil || job.Plan != nil && job.Plan.Version == voice.WrittenVersion {
		result.Sequence = &job.Progress.Sequence
		if job.Progress.Written != nil {
			data, err := json.Marshal(job.Progress.Written)
			if err != nil {
				return result, err
			}
			if job.State == "succeeded" {
				result.Result = &data
			} else {
				result.Snapshot = &data
			}
		}
		return result, nil
	}
	if job.State == "succeeded" {
		var output any = job.Progress.Results
		if metadata := job.Progress.FinalMetadata; metadata != nil {
			output = voice.FinalOrganizationResult{Version: voice.FinalOrganizationVersion, Revisions: job.Progress.Results, Metadata: *metadata}
		}
		data, err := json.Marshal(output)
		if err != nil {
			return journalhttpapi.VoiceOrganizationTask{}, err
		}
		result.Result = &data
	}
	return result, nil
}

func (s *Server) CreateJournalVoiceOrganization(ctx context.Context, r journalhttpapi.CreateJournalVoiceOrganizationRequestObject) (journalhttpapi.CreateJournalVoiceOrganizationResponseObject, error) {
	id := r.Params.XTellyouwhatRequestID
	strictGinContext(ctx).Header("Cache-Control", "no-store")
	deny := func(f *apiFailure) (journalhttpapi.CreateJournalVoiceOrganizationResponseObject, error) {
		return journalhttpapi.CreateJournalVoiceOrganizationdefaultJSONResponse{StatusCode: f.status, Body: journalErrorResponse(f)}, nil
	}
	p, f := s.organizationPrincipal(ctx, id, false)
	if f != nil {
		return deny(f)
	}
	if r.Body == nil || r.Body.RequestID != id || id == uuid.Nil {
		return deny(organizationFailure(voice.ErrInvalid, id.String()))
	}
	job, err := s.journalVoiceOrganizations.Create(apiRequestContext(ctx), p, id.String(), r.Body.InputSHA256, r.Body.Plan, s.ipResolver(strictGinContext(ctx).Request))
	if err != nil {
		return deny(organizationFailure(err, id.String()))
	}
	body, err := organizationResponse(job)
	if err != nil {
		return deny(organizationFailure(err, id.String()))
	}
	strictGinContext(ctx).Header("Cache-Control", "no-store")
	return journalhttpapi.CreateJournalVoiceOrganization200JSONResponse(body), nil
}

func (s *Server) GetJournalVoiceOrganization(ctx context.Context, r journalhttpapi.GetJournalVoiceOrganizationRequestObject) (journalhttpapi.GetJournalVoiceOrganizationResponseObject, error) {
	id := r.Params.XTellyouwhatRequestID
	strictGinContext(ctx).Header("Cache-Control", "no-store")
	deny := func(f *apiFailure) (journalhttpapi.GetJournalVoiceOrganizationResponseObject, error) {
		return journalhttpapi.GetJournalVoiceOrganizationdefaultJSONResponse{StatusCode: f.status, Body: journalErrorResponse(f)}, nil
	}
	p, f := s.organizationPrincipal(ctx, id, false)
	if f != nil {
		return deny(f)
	}
	job, err := s.journalVoiceOrganizations.Get(apiRequestContext(ctx), p.KeyID, r.TaskID.String())
	if err != nil {
		return deny(organizationFailure(err, id.String()))
	}
	body, err := organizationResponse(job)
	if err != nil {
		return deny(organizationFailure(err, id.String()))
	}
	if r.Params.XTellyouwhatVoiceProgress != nil && *r.Params.XTellyouwhatVoiceProgress && job.Progress.TotalFragments > 0 {
		body.Progress = &journalhttpapi.VoiceOrganizationProgress{
			CompletedFragments: job.Progress.CompletedFragments,
			TotalFragments:     job.Progress.TotalFragments,
		}
	}
	strictGinContext(ctx).Header("Cache-Control", "no-store")
	return journalhttpapi.GetJournalVoiceOrganization200JSONResponse(body), nil
}

func (s *Server) RetryJournalVoiceOrganization(ctx context.Context, r journalhttpapi.RetryJournalVoiceOrganizationRequestObject) (journalhttpapi.RetryJournalVoiceOrganizationResponseObject, error) {
	id := r.Params.XTellyouwhatRequestID
	strictGinContext(ctx).Header("Cache-Control", "no-store")
	deny := func(f *apiFailure) (journalhttpapi.RetryJournalVoiceOrganizationResponseObject, error) {
		return journalhttpapi.RetryJournalVoiceOrganizationdefaultJSONResponse{StatusCode: f.status, Body: journalErrorResponse(f)}, nil
	}
	p, f := s.organizationPrincipal(ctx, id, false)
	if f != nil {
		return deny(f)
	}
	if r.Body == nil || r.Body.Revision < 1 {
		return deny(organizationFailure(voice.ErrInvalid, id.String()))
	}
	job, err := s.journalVoiceOrganizations.Retry(apiRequestContext(ctx), p.KeyID, r.TaskID.String(), uint64(r.Body.Revision))
	if err != nil {
		return deny(organizationFailure(err, id.String()))
	}
	body, err := organizationResponse(job)
	if err != nil {
		return deny(organizationFailure(err, id.String()))
	}
	return journalhttpapi.RetryJournalVoiceOrganization200JSONResponse(body), nil
}

func (s *Server) CancelJournalVoiceOrganization(ctx context.Context, r journalhttpapi.CancelJournalVoiceOrganizationRequestObject) (journalhttpapi.CancelJournalVoiceOrganizationResponseObject, error) {
	id := r.Params.XTellyouwhatRequestID
	strictGinContext(ctx).Header("Cache-Control", "no-store")
	deny := func(f *apiFailure) (journalhttpapi.CancelJournalVoiceOrganizationResponseObject, error) {
		return journalhttpapi.CancelJournalVoiceOrganizationdefaultJSONResponse{StatusCode: f.status, Body: journalErrorResponse(f)}, nil
	}
	p, f := s.organizationPrincipal(ctx, id, true)
	if f != nil {
		return deny(f)
	}
	if r.Body == nil || r.Body.Revision < 1 {
		return deny(organizationFailure(voice.ErrInvalid, id.String()))
	}
	job, err := s.journalVoiceOrganizations.Cancel(apiRequestContext(ctx), p, r.TaskID.String(), uint64(r.Body.Revision))
	if err != nil {
		return deny(organizationFailure(err, id.String()))
	}
	body, err := organizationResponse(job)
	if err != nil {
		return deny(organizationFailure(err, id.String()))
	}
	return journalhttpapi.CancelJournalVoiceOrganization200JSONResponse(body), nil
}

func (s *Server) StreamJournalWrittenOrganization(ctx context.Context, r journalhttpapi.StreamJournalWrittenOrganizationRequestObject) (journalhttpapi.StreamJournalWrittenOrganizationResponseObject, error) {
	id := r.Params.XTellyouwhatRequestID
	deny := func(f *apiFailure) (journalhttpapi.StreamJournalWrittenOrganizationResponseObject, error) {
		return journalhttpapi.StreamJournalWrittenOrganizationdefaultJSONResponse{StatusCode: f.status, Body: journalErrorResponse(f)}, nil
	}
	p, f := s.organizationPrincipal(ctx, id, false)
	if f != nil {
		return deny(f)
	}
	request := apiRequestContext(ctx)
	service := s.journalVoiceOrganizations
	task := r.TaskID.String()
	job, err := service.Get(request, p.KeyID, task)
	if err != nil {
		return deny(organizationFailure(err, id.String()))
	}
	if job.Metadata || job.Plan != nil && job.Plan.Version != voice.WrittenVersion || job.Plan == nil && job.Progress.Written == nil && job.Progress.Sequence == 0 {
		return deny(organizationFailure(voice.ErrOrganizationNotFound, id.String()))
	}
	after := 0
	if r.Params.After != nil {
		after = *r.Params.After
	}
	if after < 0 {
		return deny(organizationFailure(voice.ErrInvalid, id.String()))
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
	send := func(kind string, seq int, payload []byte) error {
		event := journalhttpapi.WrittenEvent{Kind: journalhttpapi.WrittenEventKind(kind), TaskID: r.TaskID, InputSHA256: job.Digest, Seq: seq, State: &job.State}
		if payload != nil {
			event.Payload = &payload
		}
		data, e := json.Marshal(event)
		if e != nil {
			return e
		}
		_ = writer.SetWriteDeadline(time.Now().Add(15 * time.Second))
		if _, e = fmt.Fprintf(c.Writer, "id: %d\nevent: %s\ndata: %s\n\n", seq, kind, data); e != nil {
			return e
		}
		c.Writer.Flush()
		return nil
	}
	if send("heartbeat", after, nil) != nil {
		return nil, nil
	}
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	heartbeat := time.NewTicker(10 * time.Second)
	defer heartbeat.Stop()
	local := false
	for request.Err() == nil {
		if job.State != "running" && job.State != "queued" {
			_ = send("state", max(after, job.Progress.Sequence), nil)
			return nil, nil
		}
		batch, changed := service.WrittenUpdates(p.KeyID, task, after)
		if local && changed == nil {
			// A local worker closed its feed after settlement. Reload once now
			// instead of waiting for the cross-replica fallback timer.
			local = false
			job, err = service.Get(request, p.KeyID, task)
			if err != nil {
				return nil, nil
			}
			continue
		}
		local = changed != nil
		if changed == nil && job.Progress.Sequence > after && job.Progress.Written != nil {
			data, e := json.Marshal(job.Progress.Written)
			if e != nil || send("snapshot", job.Progress.Sequence, data) != nil {
				return nil, nil
			}
			after = job.Progress.Sequence
		}
		for _, e := range batch {
			if request.Err() != nil || send(e.Kind, e.Seq, e.Data) != nil {
				return nil, nil
			}
			after = e.Seq
		}
		select {
		case <-request.Done():
			return nil, nil
		case <-changed:
			continue
		case <-heartbeat.C:
			if send("heartbeat", after, nil) != nil {
				return nil, nil
			}
		case <-poll.C:
			if service.Authorize == nil || !service.Authorize(request, p.KeyID) {
				return nil, nil
			}
			job, err = service.Get(request, p.KeyID, task)
			if err != nil {
				return nil, nil
			}
		}
	}
	return nil, nil
}
