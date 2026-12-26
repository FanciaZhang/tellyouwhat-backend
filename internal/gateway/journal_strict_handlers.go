package gateway

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/contracts"
	"github.com/tellyouwhat/backend/internal/costcontrol"
	journalcontracts "github.com/tellyouwhat/backend/internal/journal/contracts"
	journalprovider "github.com/tellyouwhat/backend/internal/journal/provider"
	"github.com/tellyouwhat/backend/internal/journalhttpapi"
	"github.com/tellyouwhat/backend/internal/promptconfig"
	"github.com/tellyouwhat/backend/internal/quota"
)

var _ journalhttpapi.StrictServerInterface = (*Server)(nil)

func journalErrorResponse(failure *apiFailure) journalhttpapi.ErrorResponse {
	return journalhttpapi.ErrorResponse{Error: journalhttpapi.ErrorDetail{
		Code: failure.code, Message: failure.message, RequestID: failure.requestID,
	}}
}

func postOrganizationResponse(input journalcontracts.OrganizeRequest, response journalcontracts.OrganizeResponse, id uuid.UUID) (journalhttpapi.PostOrganizationResponse, *apiFailure) {
	if response.SuggestedTitle != nil && (!input.GenerateTitle || !journalcontracts.ValidEntryTitle(*response.SuggestedTitle)) ||
		(!input.IllustrationSuggestionsEnabled && len(response.IllustrationSuggestions) > 0) || !response.IllustrationSuggestions.Valid() {
		return journalhttpapi.PostOrganizationResponse{}, newAPIFailure(502, "invalid_model_result", "invalid post-organization result", id.String())
	}
	output := journalhttpapi.PostOrganizationResponse{RequestID: id, ContentHash: response.ContentHash, Title: response.SuggestedTitle, AnalysisVersion: response.AnalysisVersion, Quota: journalhttpapi.OrganizeQuota{DailyTokensRemaining: response.Quota.DailyTokensRemaining, MonthlyTokensRemaining: response.Quota.MonthlyTokensRemaining, Available: response.Quota.Available}}
	output.IllustrationSuggestions = make([]journalhttpapi.IllustrationSuggestion, 0, len(response.IllustrationSuggestions))
	for _, scene := range response.IllustrationSuggestions {
		output.IllustrationSuggestions = append(output.IllustrationSuggestions, journalhttpapi.IllustrationSuggestion{Summary: scene.Summary, Subject: scene.Subject, Setting: scene.Setting, Composition: scene.Composition, Style: scene.Style, SourceQuotes: scene.SourceQuotes, Reason: scene.Reason})
	}
	return output, nil
}

// Only classify errors that the cost controller returns before dispatch.
func journalReservationFailure(err error, requestID string) *apiFailure {
	switch {
	case errors.Is(err, costcontrol.ErrBudgetExceeded):
		return newAPIFailure(http.StatusTooManyRequests, "project_budget_exceeded", "managed AI project budget exhausted", requestID)
	case errors.Is(err, costcontrol.ErrConcurrencyExceeded):
		return newAPIFailure(http.StatusTooManyRequests, "concurrency_limit_exceeded", "managed AI requests are already in progress", requestID)
	case errors.Is(err, costcontrol.ErrProtectionActive), errors.Is(err, costcontrol.ErrPaused):
		return newAPIFailure(http.StatusServiceUnavailable, "ai_paused", "managed AI service is paused", requestID)
	case errors.Is(err, costcontrol.ErrConfigurationConflict), errors.Is(err, costcontrol.ErrInvalidAttempt):
		return newAPIFailure(http.StatusServiceUnavailable, "ai_config_unavailable", "AI configuration unavailable", requestID)
	default:
		return nil
	}
}

func (server *Server) runJournalAnalysis(ctx context.Context, input journalcontracts.OrganizeRequest, principal Principal, ip string) (journalcontracts.OrganizeResponse, *apiFailure) {
	requestID := input.RequestID
	if server.journalOrganizer == nil || server.journalAnalysisVersion == "" || server.entitlements == nil || server.quota == nil || server.quotaReader == nil || server.usage == nil {
		return journalcontracts.OrganizeResponse{}, newAPIFailure(http.StatusServiceUnavailable, "not_ready", "service dependencies are unavailable", requestID)
	}
	if !server.app.AllowsOperation("journal.organize") {
		failure := newAPIFailure(http.StatusUnprocessableEntity, "contract_violation", "operation is not available for this application", requestID)
		return journalcontracts.OrganizeResponse{}, failure
	}
	if failure := server.apiRequireManagedEntitlement(ctx, principal, requestID); failure != nil {
		return journalcontracts.OrganizeResponse{}, failure
	}
	if failure := server.apiRequireConsents(ctx, principal, server.requiredConsentScopes, requestID); failure != nil {
		return journalcontracts.OrganizeResponse{}, failure
	}
	transactionID := principal.TransactionID
	if transactionID == "" {
		transactionID = principal.KeyID
	}
	estimatedTokens := journalReservationTokens(input)
	analysisVersion := server.journalAnalysisVersion
	if server.promptConfig != nil {
		var configErr error
		ctx, configErr = promptconfig.Freeze(ctx, server.promptConfig)
		if configErr != nil {
			failure := newAPIFailure(503, "prompt_config_unavailable", "AI configuration unavailable", requestID)
			return journalcontracts.OrganizeResponse{}, failure
		}
		lite, _, _ := journalprovider.PrepareOrganize(ctx, input, false, journalprovider.Config{})
		pro, _, _ := journalprovider.PrepareOrganize(ctx, input, true, journalprovider.Config{})
		estimatedTokens = len(lite.Body) + len(pro.Body) + lite.Parameters.MaxOutputTokens + pro.Parameters.MaxOutputTokens + 2048
		analysisVersion = lite.Version
	}
	if failure := server.operationsFailure(ctx, "journal.organize", requestID); failure != nil {
		return journalcontracts.OrganizeResponse{}, failure
	}
	lease, err := server.quota.Acquire(ctx, quota.Identity{
		DeviceID: principal.DeviceID, TransactionID: transactionID,
		IP: ip,
	}, contracts.Operation("journal.organize"), estimatedTokens, "", server.now())
	if err != nil {
		var failure *apiFailure
		if errors.Is(err, quota.ErrExceeded) {
			server.recordOperationRejection(ctx, "journal.organize", "quota")
			code, message := journalQuotaExceededResponse(err)
			failure = newAPIFailure(http.StatusTooManyRequests, code, message, requestID)
		} else {
			failure = newAPIFailure(http.StatusServiceUnavailable, "quota_unavailable", "quota service unavailable", requestID)
		}
		return journalcontracts.OrganizeResponse{}, failure
	}
	ctx = costcontrol.WithAccess(ctx, principal.KeyID, true)
	result, err := server.journalOrganizer.Organize(ctx, input)
	// A rejected Pro reservation may follow a metered Lite attempt. Only
	// retain the estimate when dispatch was possible and usage is unknown.
	actualTokens, known := result.KnownTokenTotal()
	var failure *apiFailure
	if err != nil {
		failure = journalReservationFailure(err, requestID)
		if failure == nil {
			failure = newAPIFailure(http.StatusBadGateway, "upstream_error", "managed AI provider failed", requestID)
			if !known {
				actualTokens = estimatedTokens
			}
		}
	}
	if known && !server.isMetadataSimulator(principal) {
		settlement, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		request := contracts.Request{RequestID: requestID, Operation: "journal.organize"}
		if err := server.recordUsage(settlement, principal, request, true, result.InputTokens, result.OutputTokens); err != nil {
			slog.ErrorContext(settlement, "Journal organization usage record failed")
		}
		cancel()
	}
	lease.Release(actualTokens)
	if failure != nil {
		return journalcontracts.OrganizeResponse{}, failure
	}
	snapshot, snapshotErr := server.quotaReader.Snapshot(ctx, transactionID, server.now())
	response := journalcontracts.OrganizeResponse{
		RequestID: input.RequestID, ContentHash: input.ContentHash,
		AnalysisVersion:             analysisVersion,
		Tags:                        result.Value.Tags,
		ExistingBookRecommendations: result.Value.ExistingBookRecommendations,
		RatingTemplate:              result.Value.RatingTemplate,
		NewBookSuggestions:          result.Value.NewBookSuggestions,
		SuggestedTitle:              result.Value.SuggestedTitle,
		IllustrationSuggestions:     result.Value.IllustrationSuggestions,
		Quota: journalcontracts.Quota{
			DailyTokensRemaining:   max(0, snapshot.DailyLimit-snapshot.DailyUsed),
			MonthlyTokensRemaining: max(0, snapshot.MonthlyLimit-snapshot.MonthlyUsed),
			Available:              snapshotErr == nil,
		},
	}
	if !input.PostOrganization && !input.IllustrationSuggestionsEnabled {
		response.Inspiration = result.Value.Inspiration.ForBody([]string{input.Body}, result.Value.Tags)
	}
	bookIDs := make(map[string]bool, len(input.Books))
	for _, book := range input.Books {
		bookIDs[book.ID] = true
	}
	if err := response.Validate(bookIDs); err != nil {
		failure := newAPIFailure(http.StatusBadGateway, "invalid_model_result", "managed AI returned an invalid result", input.RequestID)
		return journalcontracts.OrganizeResponse{}, failure
	}
	return response, nil
}

func journalOrganizeRequest(body *journalhttpapi.OrganizeRequest, requestID uuid.UUID) (journalcontracts.OrganizeRequest, *apiFailure) {
	if body == nil {
		return journalcontracts.OrganizeRequest{}, newAPIFailure(http.StatusUnprocessableEntity, "contract_violation", "request body is required", requestID.String())
	}
	if body.RequestID != requestID {
		return journalcontracts.OrganizeRequest{}, newAPIFailure(http.StatusUnauthorized, "authentication_failed", "request authentication failed", requestID.String())
	}
	input := journalcontracts.OrganizeRequest{
		RequestID: body.RequestID.String(), ContractVersion: string(body.ContractVersion),
		ContentHash: body.ContentHash, Title: body.Title, Body: body.Body,
		ExistingTags:     append([]string(nil), body.ExistingTags...),
		RejectedTagNames: append([]string(nil), body.RejectedTagNames...),
		Books:            make([]journalcontracts.BookContext, 0, len(body.Books)),
	}
	for _, book := range body.Books {
		input.Books = append(input.Books, journalcontracts.BookContext{
			ID: book.Id.String(), Name: book.Name, Description: book.Description, ContainsEntry: book.ContainsEntry,
		})
	}
	if err := input.Validate(); err != nil {
		return journalcontracts.OrganizeRequest{}, newAPIFailure(http.StatusUnprocessableEntity, "contract_violation", "request violates the journal organization contract", requestID.String())
	}
	return input, nil
}

func journalOrganizeResponse(response journalcontracts.OrganizeResponse, requestID uuid.UUID) (journalhttpapi.OrganizeResponse, error) {
	output := journalhttpapi.OrganizeResponse{
		RequestID: requestID, ContentHash: response.ContentHash, AnalysisVersion: response.AnalysisVersion,
		Tags:                        make([]journalhttpapi.Tag, 0, len(response.Tags)),
		ExistingBookRecommendations: make([]journalhttpapi.ExistingBookRecommendation, 0, len(response.ExistingBookRecommendations)),
		NewBookSuggestions:          make([]journalhttpapi.NewBookSuggestion, 0, len(response.NewBookSuggestions)),
		Quota: journalhttpapi.OrganizeQuota{
			DailyTokensRemaining:   response.Quota.DailyTokensRemaining,
			MonthlyTokensRemaining: response.Quota.MonthlyTokensRemaining,
			Available:              response.Quota.Available,
		},
	}
	if response.RatingTemplate != "" {
		id := string(response.RatingTemplate)
		output.RatingTemplate = &id
	}
	if i := response.Inspiration; i != nil {
		output.Inspiration = &journalhttpapi.Inspiration{
			Followups:  make([]journalhttpapi.InspirationFollowup, 0, len(i.Followups)),
			Highlights: append([]string{}, i.Highlights...),
		}
		for _, f := range i.Followups {
			followup := journalhttpapi.InspirationFollowup{
				SourceQuote: f.SourceQuote, Question: f.Question, AfterDays: f.AfterDays, UntilDays: f.UntilDays,
			}
			if f.StickerID != "" {
				followup.StickerID = &f.StickerID
			}
			output.Inspiration.Followups = append(output.Inspiration.Followups, followup)
		}
	}
	for _, tag := range response.Tags {
		output.Tags = append(output.Tags, journalhttpapi.Tag{Name: tag.Name, Type: journalhttpapi.TagType(tag.Type)})
	}
	for _, recommendation := range response.ExistingBookRecommendations {
		bookID, err := uuid.Parse(recommendation.BookID)
		if err != nil {
			return journalhttpapi.OrganizeResponse{}, err
		}
		output.ExistingBookRecommendations = append(output.ExistingBookRecommendations, journalhttpapi.ExistingBookRecommendation{
			BookID: bookID, Reason: recommendation.Reason,
		})
	}
	for _, suggestion := range response.NewBookSuggestions {
		output.NewBookSuggestions = append(output.NewBookSuggestions, journalhttpapi.NewBookSuggestion{
			Name: suggestion.Name, Description: suggestion.Description, Reason: suggestion.Reason,
			RelatedTags: append([]string{}, suggestion.RelatedTags...),
		})
	}
	return output, nil
}
