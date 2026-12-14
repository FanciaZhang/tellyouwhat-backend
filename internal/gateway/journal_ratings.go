package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image/jpeg"
	"slices"
	"strings"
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

// Bound the model input before estimating cost. Do not reject long entries.
func ratingText(text string) string {
	n := 0
	for i := range text {
		if n == 10_000 {
			return text[:i]
		}
		n++
	}
	return text
}

func validRatingRequest(r api.RatingPhoto) bool {
	if len(r.Photos) > 5 || len(r.Targets) > 100 || len(r.Scene) > 32 || (r.Discover && (len(r.Photos) > 0 || (r.Scene != "dining" && r.Scene != "drinks"))) {
		return false
	}
	for _, photo := range r.Photos {
		if !validRatingPhoto(photo) {
			return false
		}
	}
	for _, target := range r.Targets {
		if strings.TrimSpace(target) == "" || len([]rune(target)) > 80 {
			return false
		}
	}
	return len(r.Photos) > 0 || (strings.TrimSpace(r.Excerpt) != "" && (len(r.Targets) > 0 || r.Discover))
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
	if id == uuid.Nil || r.Body == nil || !validRatingRequest(*r.Body) {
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
	input := model.RatingRequest{Photos: r.Body.Photos, Excerpt: ratingText(r.Body.Excerpt), Targets: r.Body.Targets, Scene: r.Body.Scene, Discover: r.Body.Discover}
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
		rows, f, err = s.ratingAttempt(request, identity, p.KeyID, key, attemptID, input)
		if f != nil {
			return deny(f)
		}
		if err == nil {
			break
		}
		// Let the caller salvage a smaller batch, without billing the full group twice.
		if len(input.Photos) > 1 && errors.Is(err, model.ErrInvalidResult) {
			return deny(newAPIFailure(502, "invalid_rating_group", "invalid rating group", key))
		}
		if attempt != 0 || !model.RetryRating(err) {
			return deny(newAPIFailure(502, "upstream_error", "rating recognition failed", key))
		}
	}
	items := make([]api.RatingPhotoItem, 0, len(rows))
	for _, row := range rows {
		item := api.RatingPhotoItem{Type: api.RatingPhotoItemType(row.Type), Name: row.Name, Bbox: row.Box, Score: row.Score}
		if row.Image > 0 {
			item.Image = &row.Image
		}
		if row.Target > 0 {
			item.Target = &row.Target
		}
		if row.Comment != "" {
			item.Comment = &row.Comment
		}
		items = append(items, item)
	}
	return api.RecognizeJournalRatingItems200JSONResponse{Items: items}, nil
}

func (s *Server) ratingAttempt(request context.Context, identity quota.Identity, keyID, key, attemptID string, input model.RatingRequest) ([]model.RatingItem, *apiFailure, error) {
	reserve := input.InputBudget() + model.RatingOutput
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
	rows, result, err := s.journalRatings.RatingItems(costcontrol.WithAccess(request, keyID, true), input)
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
