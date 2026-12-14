package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image/jpeg"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/contracts"
	"github.com/tellyouwhat/backend/internal/costcontrol"
	model "github.com/tellyouwhat/backend/internal/journal/provider"
	api "github.com/tellyouwhat/backend/internal/journalhttpapi"
	"github.com/tellyouwhat/backend/internal/privacy"
	"github.com/tellyouwhat/backend/internal/quota"
	"github.com/tellyouwhat/backend/internal/usage"
)

func validRatingPhoto(value string) bool {
	if len(value) > 819200 {
		return false
	}
	data, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil {
		return false
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || min(cfg.Width, cfg.Height) < 15 || max(cfg.Width, cfg.Height) > 1280 {
		return false
	}
	_, err = jpeg.Decode(bytes.NewReader(data))
	return err == nil
}

func (s *Server) RecognizeJournalRatingItems(ctx context.Context, r api.RecognizeJournalRatingItemsRequestObject) (api.RecognizeJournalRatingItemsResponseObject, error) {
	id := r.Params.XTellyouwhatRequestID
	key := id.String()
	gin := strictGinContext(ctx)
	gin.Header("Cache-Control", "no-store")
	deny := func(f *apiFailure) (api.RecognizeJournalRatingItemsResponseObject, error) {
		return api.RecognizeJournalRatingItemsdefaultJSONResponse{StatusCode: f.status, Body: journalErrorResponse(f)}, nil
	}
	p, f := s.apiAuthenticate(ctx, id)
	if f != nil {
		return deny(f)
	}
	if s.journalRatings == nil || s.quota == nil || s.usage == nil || !s.app.AllowsOperation(model.RatingOperation) {
		return deny(newAPIFailure(503, "not_ready", "rating recognition unavailable", key))
	}
	if f = s.apiRequireManagedEntitlement(ctx, p, key); f != nil {
		return deny(f)
	}
	scopes := s.requiredConsentScopes
	if !slices.Contains(scopes, privacy.ManagedAIScope) {
		scopes = append(slices.Clone(scopes), privacy.ManagedAIScope)
	}
	if f = s.apiRequireConsents(ctx, p, scopes, key); f != nil {
		return deny(f)
	}
	if f = s.operationsFailure(ctx, model.RatingOperation, key); f != nil {
		return deny(f)
	}
	if id == uuid.Nil || r.Body == nil || !validRatingPhoto(r.Body.JpegBase64) {
		return deny(newAPIFailure(422, "contract_violation", "invalid rating photo", key))
	}
	owner := p.TransactionID
	if owner == "" {
		owner = p.KeyID
	}
	request, cancel := context.WithTimeout(apiRequestContext(ctx), 45*time.Second)
	defer cancel()
	// Each attempt must pass quota and cost protection independently. A
	// repaired or partially usable result never reaches the retry path.
	identity := quota.Identity{DeviceID: p.DeviceID, TransactionID: owner, IP: s.ipResolver(gin.Request)}
	var rows []model.RatingItem
	for attempt := 0; attempt < 2; attempt++ {
		attemptID := key
		if attempt > 0 {
			select {
			case <-request.Done():
				return deny(newAPIFailure(502, "upstream_error", "rating recognition failed", key))
			case <-time.After(500 * time.Millisecond):
			}
			attemptID = uuid.NewString()
		}
		var err error
		rows, f, err = s.ratingAttempt(request, identity, p.KeyID, key, attemptID, r.Body.JpegBase64)
		if f != nil {
			return deny(f)
		}
		if err == nil {
			break
		}
		if attempt != 0 || !model.RetryRating(err) {
			return deny(newAPIFailure(502, "upstream_error", "rating recognition failed", key))
		}
	}
	items := make([]api.RatingPhotoItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, api.RatingPhotoItem{Type: api.RatingPhotoItemType(row.Type), Name: row.Name, Bbox: row.Box})
	}
	return api.RecognizeJournalRatingItems200JSONResponse{Items: items}, nil
}

func (s *Server) ratingAttempt(request context.Context, identity quota.Identity, keyID, key, attemptID, jpeg string) ([]model.RatingItem, *apiFailure, error) {
	const reserve = model.RatingInput + model.RatingOutput
	const op = contracts.Operation(model.RatingOperation)
	lease, err := s.quota.Acquire(request, identity, op, reserve, "", s.now())
	if err != nil {
		if errors.Is(err, quota.ErrExceeded) {
			s.recordOperationRejection(request, model.RatingOperation, "quota")
			code, msg := journalQuotaExceededResponse(err)
			return nil, newAPIFailure(429, code, msg, key), nil
		}
		return nil, newAPIFailure(503, "quota_unavailable", "quota service unavailable", key), nil
	}
	rows, result, err := s.journalRatings.RatingItems(costcontrol.WithAccess(request, keyID, true), jpeg)
	if errors.Is(err, costcontrol.ErrProtectionActive) || errors.Is(err, costcontrol.ErrBudgetExceeded) {
		lease.Release(0)
		return nil, newAPIFailure(503, "ai_paused", "service protection active", key), nil
	}
	tokens, known := result.KnownTokenTotal()
	if known {
		settlement, cancel := context.WithTimeout(context.WithoutCancel(request), 2*time.Second)
		defer cancel()
		if s.usage.Record(settlement, usage.Record{RequestID: attemptID, KeyID: keyID, DeviceID: identity.DeviceID, TransactionID: identity.TransactionID, Operation: op, InputTokens: result.InputTokens, OutputTokens: result.OutputTokens, OccurredAt: s.now()}) != nil {
			tokens = reserve
		}
	} else {
		tokens = reserve
	}
	lease.Release(tokens)
	return rows, nil, err
}
