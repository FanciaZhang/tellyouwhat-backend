package gateway

import (
	"context"
	"github.com/tellyouwhat/backend/internal/journal/simulatortest"
	"time"

	"github.com/google/uuid"
	journalcontracts "github.com/tellyouwhat/backend/internal/journal/contracts"
	"github.com/tellyouwhat/backend/internal/journal/voice"
	"github.com/tellyouwhat/backend/internal/journalhttpapi"
)

func (s *Server) metadataPrincipal(ctx context.Context, requestID uuid.UUID, cancelling bool) (Principal, *apiFailure) {
	strictGinContext(ctx).Header("Cache-Control", "no-store")
	if s.journalVoiceOrganizations == nil || s.journalOrganizer == nil {
		return Principal{}, newAPIFailure(503, "not_ready", "metadata jobs are unavailable", requestID.String())
	}
	principal, failure := s.apiAuthenticate(ctx, requestID)
	if failure != nil || cancelling {
		return principal, failure
	}
	if failure = s.apiRequireManagedEntitlement(ctx, principal, requestID.String()); failure != nil {
		return Principal{}, failure
	}
	return principal, s.apiRequireConsents(ctx, principal, s.requiredConsentScopes, requestID.String())
}

func (s *Server) executeMetadata(ctx context.Context, job voice.OrganizationJob) (*journalcontracts.OrganizeResponse, string, string) {
	input := *job.MetadataInput
	response, failure := s.runJournalAnalysis(ctx, input, job.Principal, job.IP)
	if failure != nil {
		if ctx.Err() != nil || failure.code == "upstream_error" {
			return nil, "uncertain", "metadata_execution_interrupted"
		}
		if failure.code == "consent_required" {
			return nil, "cancelled", failure.code
		}
		return nil, "failed", failure.code
	}
	if s.apiRequireConsents(ctx, job.Principal, s.requiredConsentScopes, job.ID) != nil {
		return nil, "cancelled", "invalid_consent"
	}
	id := uuid.MustParse(job.ID)
	if input.PostOrganization {
		if _, failure = postOrganizationResponse(input, response, id); failure != nil {
			return nil, "failed", failure.code
		}
	} else if _, err := journalOrganizeResponse(response, id); err != nil {
		return nil, "failed", "invalid_model_result"
	}
	return &response, "succeeded", ""
}

func metadataJobResponse(job voice.OrganizationJob) (journalhttpapi.MetadataJob, *apiFailure) {
	id, err := uuid.Parse(job.ID)
	if err != nil || !job.Metadata {
		return journalhttpapi.MetadataJob{}, organizationFailure(voice.ErrOrganizationNotFound, job.ID)
	}
	result := journalhttpapi.MetadataJob{Id: id, State: journalhttpapi.MetadataJobState(job.State), ExpiresAt: job.ExpiresAt}
	if job.Problem != "" {
		result.Problem = &job.Problem
	}
	if job.State == "succeeded" && job.MetadataResult != nil {
		if job.PostMetadata {
			output, failure := postOrganizationResponse(journalcontracts.OrganizeRequest{GenerateTitle: true, IllustrationSuggestionsEnabled: true}, *job.MetadataResult, id)
			if failure != nil {
				return journalhttpapi.MetadataJob{}, failure
			}
			result.PostOrganization = &output
		} else {
			output, err := journalOrganizeResponse(*job.MetadataResult, id)
			if err != nil {
				return journalhttpapi.MetadataJob{}, newAPIFailure(503, "metadata_unavailable", "metadata unavailable", job.ID)
			}
			result.Organization = &output
		}
	}
	return result, nil
}

func (s *Server) CreateJournalMetadataJob(ctx context.Context, r journalhttpapi.CreateJournalMetadataJobRequestObject) (journalhttpapi.CreateJournalMetadataJobResponseObject, error) {
	id := r.Params.XTellyouwhatRequestID
	deny := func(f *apiFailure) (journalhttpapi.CreateJournalMetadataJobResponseObject, error) {
		return journalhttpapi.CreateJournalMetadataJobdefaultJSONResponse{StatusCode: f.status, Body: journalErrorResponse(f)}, nil
	}
	p, failure := s.metadataPrincipal(ctx, id, false)
	if failure != nil {
		return deny(failure)
	}
	if r.Body == nil || id == uuid.Nil || (r.Body.Organization == nil) == (r.Body.PostOrganization == nil) {
		return deny(organizationFailure(voice.ErrInvalid, id.String()))
	}
	var input journalcontracts.OrganizeRequest
	if r.Body.Organization != nil {
		input, failure = journalOrganizeRequest(r.Body.Organization, id)
		if failure != nil {
			return deny(failure)
		}
	} else {
		value := r.Body.PostOrganization
		input = journalcontracts.OrganizeRequest{
			RequestID: value.RequestID.String(), ContractVersion: journalcontracts.ContractVersion, PostOrganization: true,
			ContentHash: value.ContentHash, Title: value.Title, Body: value.Body, GenerateTitle: value.GenerateTitle,
			IllustrationSuggestionsEnabled: value.IllustrationSuggestionsEnabled,
		}
		if input.RequestID != id.String() || input.Validate() != nil || (!input.GenerateTitle && !input.IllustrationSuggestionsEnabled) {
			return deny(organizationFailure(voice.ErrInvalid, id.String()))
		}
	}
	if failure = s.operationsFailure(ctx, "journal.organize", id.String()); failure != nil {
		return deny(failure)
	}
	// Signed development simulator identities intentionally have no App Attest
	// row. The durable queue requires that foreign key. Finish in this request,
	// retaining the same entitlement, consent, quota and provider checks.
	if s.readAloudSimulatorAuthenticator != nil && s.app.BundleID == simulatortest.BundleID && simulatortest.IsKey(p.KeyID) && p.DeviceID == p.KeyID {
		job := voice.OrganizationJob{ID: id.String(), Principal: p, IP: s.ipResolver(strictGinContext(ctx).Request), Metadata: true,
			MetadataInput: &input, PostMetadata: input.PostOrganization, ExpiresAt: s.now().Add(24 * time.Hour)}
		job.MetadataResult, job.State, job.Problem = s.executeMetadata(apiRequestContext(ctx), job)
		output, failure := metadataJobResponse(job)
		if failure != nil {
			return deny(failure)
		}
		return journalhttpapi.CreateJournalMetadataJob202JSONResponse(output), nil
	}
	job, err := s.journalVoiceOrganizations.CreateMetadata(apiRequestContext(ctx), p, input, s.ipResolver(strictGinContext(ctx).Request))
	if err != nil {
		return deny(organizationFailure(err, id.String()))
	}
	output, failure := metadataJobResponse(job)
	if failure != nil {
		return deny(failure)
	}
	return journalhttpapi.CreateJournalMetadataJob202JSONResponse(output), nil
}

func (s *Server) GetJournalMetadataJob(ctx context.Context, r journalhttpapi.GetJournalMetadataJobRequestObject) (journalhttpapi.GetJournalMetadataJobResponseObject, error) {
	id := r.Params.XTellyouwhatRequestID
	deny := func(f *apiFailure) (journalhttpapi.GetJournalMetadataJobResponseObject, error) {
		return journalhttpapi.GetJournalMetadataJobdefaultJSONResponse{StatusCode: f.status, Body: journalErrorResponse(f)}, nil
	}
	p, failure := s.metadataPrincipal(ctx, id, false)
	if failure != nil {
		return deny(failure)
	}
	job, err := s.journalVoiceOrganizations.Get(apiRequestContext(ctx), p.KeyID, r.TaskID.String())
	if err != nil {
		return deny(organizationFailure(err, id.String()))
	}
	output, failure := metadataJobResponse(job)
	if failure != nil {
		return deny(failure)
	}
	return journalhttpapi.GetJournalMetadataJob200JSONResponse(output), nil
}

func (s *Server) CancelJournalMetadataJob(ctx context.Context, r journalhttpapi.CancelJournalMetadataJobRequestObject) (journalhttpapi.CancelJournalMetadataJobResponseObject, error) {
	id := r.Params.XTellyouwhatRequestID
	deny := func(f *apiFailure) (journalhttpapi.CancelJournalMetadataJobResponseObject, error) {
		return journalhttpapi.CancelJournalMetadataJobdefaultJSONResponse{StatusCode: f.status, Body: journalErrorResponse(f)}, nil
	}
	p, failure := s.metadataPrincipal(ctx, id, true)
	if failure != nil {
		return deny(failure)
	}
	job, err := s.journalVoiceOrganizations.CancelMetadata(apiRequestContext(ctx), p, r.TaskID.String())
	if err != nil {
		return deny(organizationFailure(err, id.String()))
	}
	output, failure := metadataJobResponse(job)
	if failure != nil {
		return deny(failure)
	}
	return journalhttpapi.CancelJournalMetadataJob200JSONResponse(output), nil
}
