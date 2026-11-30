package gateway

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/journal/recordinghttp"
	"github.com/tellyouwhat/backend/internal/journalhttpapi"
	"github.com/tellyouwhat/backend/internal/privacy"
)

func (s *Server) serveRecording(ctx context.Context, requestID, recordingID uuid.UUID, digest string) {
	c := strictGinContext(ctx)
	c.Header("Cache-Control", "no-store")
	fail := func(status int, code string) { writeTransportError(c, status, code, "recording request denied") }
	if s.journalRecordings == nil {
		fail(503, "recording_not_enabled")
		return
	}
	if requestID == uuid.Nil || recordingID == uuid.Nil {
		fail(422, "recording_invalid_id")
		return
	}
	if c.Request.Method == http.MethodPut && len(c.Request.Header.Values(recordinghttp.UploadTokenHeader)) != 0 {
		grant, err := s.journalRecordings.VerifyUpload(c.Request, recordingID.String(), digest)
		if err != nil {
			fail(401, "recording_upload_authorization_invalid")
			return
		}
		if f := s.recordingAccess(ctx, grant.Owner, requestID); f != nil {
			fail(f.status, f.code)
			return
		}
		s.journalRecordings.ServeUpload(c.Writer, c.Request, grant)
		return
	}
	proof := apiRequestProof(ctx, requestID)
	if c.Request.Method == http.MethodPut {
		value, err := hex.DecodeString(digest)
		if err != nil || len(value) != 32 || digest != strings.ToLower(digest) {
			fail(422, "recording_digest_required")
			return
		}
		proof.BodySHA256 = digest
	}
	p, f := s.apiAuthenticateProof(ctx, requestID, proof)
	if f != nil {
		fail(f.status, f.code)
		return
	}
	if c.Request.Method != http.MethodGet {
		if f = s.apiRequireManagedEntitlement(ctx, p, requestID.String()); f != nil {
			fail(f.status, f.code)
			return
		}
		operation := "journal.voice.recording"
		if strings.HasSuffix(c.Request.URL.Path, "/preview") {
			operation = "journal.voice.rewrite"
		}
		if f = s.operationsFailure(ctx, operation, requestID.String()); f != nil {
			fail(f.status, f.code)
			return
		}
	}
	if f = s.apiRequireConsents(ctx, p, []string{privacy.ManagedAIScope}, requestID.String()); f != nil {
		fail(f.status, f.code)
		return
	}
	if c.Request.Method != http.MethodPut {
		// Strict JSON binding consumed its reader; reuse the authenticated bytes.
		c.Request.Body = io.NopCloser(bytes.NewReader(rawRequestBody(c)))
	}
	s.journalRecordings.ServeAuthorized(c.Writer, c.Request, p.KeyID, digest)
}

func (s *Server) UploadJournalRecording(ctx context.Context, r journalhttpapi.UploadJournalRecordingRequestObject) (journalhttpapi.UploadJournalRecordingResponseObject, error) {
	s.serveRecording(ctx, r.Params.XTellyouwhatRequestID, r.RecordingID, r.Params.XTellyouwhatContentSHA256)
	return nil, nil
}
func (s *Server) GetJournalRecording(ctx context.Context, r journalhttpapi.GetJournalRecordingRequestObject) (journalhttpapi.GetJournalRecordingResponseObject, error) {
	s.serveRecording(ctx, r.Params.XTellyouwhatRequestID, r.RecordingID, "")
	return nil, nil
}
func (s *Server) RetryJournalRecording(ctx context.Context, r journalhttpapi.RetryJournalRecordingRequestObject) (journalhttpapi.RetryJournalRecordingResponseObject, error) {
	s.serveRecording(ctx, r.Params.XTellyouwhatRequestID, r.RecordingID, "")
	return nil, nil
}
func (s *Server) PreviewJournalRecording(ctx context.Context, r journalhttpapi.PreviewJournalRecordingRequestObject) (journalhttpapi.PreviewJournalRecordingResponseObject, error) {
	s.serveRecording(ctx, r.Params.XTellyouwhatRequestID, r.RecordingID, "")
	return nil, nil
}

func (s *Server) recordingAccess(ctx context.Context, p Principal, id uuid.UUID) *apiFailure {
	if failure := s.apiRequireManagedEntitlement(ctx, p, id.String()); failure != nil {
		return failure
	}
	if failure := s.apiRequireConsents(ctx, p, []string{privacy.ManagedAIScope}, id.String()); failure != nil {
		return failure
	}
	return s.operationsFailure(ctx, "journal.voice.recording", id.String())
}

func (s *Server) AuthorizeJournalRecordingUpload(ctx context.Context, r journalhttpapi.AuthorizeJournalRecordingUploadRequestObject) (journalhttpapi.AuthorizeJournalRecordingUploadResponseObject, error) {
	id := r.Params.XTellyouwhatRequestID
	strictGinContext(ctx).Header("Cache-Control", "no-store")
	deny := func(f *apiFailure) (journalhttpapi.AuthorizeJournalRecordingUploadResponseObject, error) {
		return journalhttpapi.AuthorizeJournalRecordingUploaddefaultJSONResponse{StatusCode: f.status, Body: journalErrorResponse(f)}, nil
	}
	if s.journalRecordings == nil {
		return deny(newAPIFailure(503, "recording_not_enabled", "recording processing is unavailable", id.String()))
	}
	p, failure := s.apiAuthenticate(ctx, id)
	if failure != nil {
		return deny(failure)
	}
	if failure = s.recordingAccess(ctx, p, id); failure != nil {
		return deny(failure)
	}
	if r.Body == nil || r.RecordingID == uuid.Nil {
		return deny(newAPIFailure(422, "recording_invalid", "invalid recording upload", id.String()))
	}
	var style string
	if r.Body.WritingStyle != nil {
		style = *r.Body.WritingStyle
	}
	token, expires, err := s.journalRecordings.IssueUpload(p, r.RecordingID.String(), r.Body.AudioHash, r.Body.SizeBytes, style)
	if err != nil {
		return deny(newAPIFailure(422, "recording_invalid", "invalid recording upload", id.String()))
	}
	return journalhttpapi.AuthorizeJournalRecordingUpload200JSONResponse{Token: token, ExpiresAt: expires}, nil
}

func (s *Server) CancelJournalRecording(ctx context.Context, r journalhttpapi.CancelJournalRecordingRequestObject) (journalhttpapi.CancelJournalRecordingResponseObject, error) {
	id := r.Params.XTellyouwhatRequestID
	strictGinContext(ctx).Header("Cache-Control", "no-store")
	deny := func(f *apiFailure) (journalhttpapi.CancelJournalRecordingResponseObject, error) {
		return journalhttpapi.CancelJournalRecordingdefaultJSONResponse{StatusCode: f.status, Body: journalErrorResponse(f)}, nil
	}
	if s.journalRecordings == nil {
		return deny(newAPIFailure(503, "recording_not_enabled", "recording processing is unavailable", id.String()))
	}
	p, failure := s.apiAuthenticate(ctx, id)
	if failure != nil {
		return deny(failure)
	}
	if err := s.journalRecordings.Cancel(p.KeyID, r.RecordingID.String()); err != nil {
		return deny(newAPIFailure(503, "recording_cancel_unavailable", "recording cancellation unavailable", id.String()))
	}
	return journalhttpapi.CancelJournalRecording204Response{}, nil
}
