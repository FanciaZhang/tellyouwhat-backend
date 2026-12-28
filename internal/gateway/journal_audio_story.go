package gateway

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/contracts"
	story "github.com/tellyouwhat/backend/internal/journal/audiostory"
	"github.com/tellyouwhat/backend/internal/journal/provider"
	api "github.com/tellyouwhat/backend/internal/journalhttpapi"
	"github.com/tellyouwhat/backend/internal/privacy"
	"github.com/tellyouwhat/backend/internal/quota"
)

func (s *Server) audioStoryPrincipal(ctx context.Context, id uuid.UUID, erase bool) (Principal, *apiFailure) {
	strictGinContext(ctx).Header("Cache-Control", "no-store")
	p, f := s.apiAuthenticate(ctx, id)
	if f != nil {
		return Principal{}, f
	}
	if s.journalAudioStories == nil || !s.app.AllowsOperation(story.Operation) {
		return Principal{}, newAPIFailure(503, "not_ready", "audio service unavailable", id.String())
	}
	if erase {
		return p, nil
	}
	if f = s.apiRequireManagedEntitlement(ctx, p, id.String()); f != nil {
		return Principal{}, f
	}
	return p, s.apiRequireConsents(ctx, p, []string{privacy.ManagedAIScope, privacy.JournalReadAloudScope}, id.String())
}

func storyTask(j story.Job) api.AudioStoryTask {
	out := api.AudioStoryTask{Id: uuid.MustParse(j.ID), State: api.AudioStoryTaskState(j.State), ExpiresAt: j.ExpiresAt}
	if j.Problem != "" {
		problem := api.AudioStoryTaskProblem(j.Problem)
		out.Problem = &problem
	}
	return out
}

func storyFailure(err error, id string) *apiFailure {
	switch {
	case errors.Is(err, story.ErrNotFound):
		return newAPIFailure(404, "not_found", "audio task not found", id)
	case errors.Is(err, privacy.ErrInvalidConsent):
		return newAPIFailure(403, "consent_required", "current privacy consent required", id)
	case errors.Is(err, story.ErrInvalid):
		return newAPIFailure(422, "contract_violation", "invalid audio request", id)
	case errors.Is(err, story.ErrTooLong):
		return newAPIFailure(422, "audio_too_long", "audio text is too long", id)
	case errors.Is(err, story.ErrConflict):
		return newAPIFailure(409, "audio_task_changed", "audio task changed", id)
	case errors.Is(err, story.ErrBusy), errors.Is(err, quota.ErrExceeded):
		return newAPIFailure(429, "audio_busy", "audio service busy", id)
	default:
		return newAPIFailure(503, "audio_unavailable", "audio service unavailable", id)
	}
}

func (s *Server) CreateJournalAudioStory(ctx context.Context, r api.CreateJournalAudioStoryRequestObject) (api.CreateJournalAudioStoryResponseObject, error) {
	started := s.now()
	id := r.Params.XTellyouwhatRequestID
	deny := func(f *apiFailure) (api.CreateJournalAudioStoryResponseObject, error) {
		return api.CreateJournalAudioStorydefaultJSONResponse{StatusCode: f.status, Body: journalErrorResponse(f)}, nil
	}
	p, f := s.audioStoryPrincipal(ctx, id, false)
	if f != nil {
		return deny(f)
	}
	if f = s.operationsFailure(ctx, story.Operation, id.String()); f != nil {
		return deny(f)
	}
	if r.Body == nil || r.Body.RequestID != id || id == uuid.Nil {
		return deny(storyFailure(story.ErrInvalid, id.String()))
	}
	if r.Body.ConsentVersion != privacy.JournalCloudAIDocumentVersion {
		return deny(storyFailure(privacy.ErrInvalidConsent, id.String()))
	}
	limiter, ok := s.quota.(quota.RequestLimiter)
	if !ok {
		return deny(storyFailure(story.ErrUnavailable, id.String()))
	}
	owner := p.TransactionID
	if owner == "" {
		owner = p.KeyID
	}
	identity := quota.Identity{TransactionID: owner, DeviceID: p.DeviceID, IP: s.ipResolver(strictGinContext(ctx).Request)}
	release, err := limiter.AcquireRequest(apiRequestContext(ctx), identity, contracts.Operation(story.Operation), started)
	if err != nil {
		return deny(storyFailure(err, id.String()))
	}
	defer release()
	in := story.Input{Stage: string(r.Body.Stage)}
	if r.Body.PreviousPhrase != nil {
		in.PreviousPhrase = *r.Body.PreviousPhrase
	}
	if r.Body.NextPhrase != nil {
		in.NextPhrase = *r.Body.NextPhrase
	}
	in.HasPrevious = r.Body.HasPrevious != nil && *r.Body.HasPrevious
	in.HasNext = r.Body.HasNext != nil && *r.Body.HasNext
	if (in.Stage == "audio" && (r.Body.PreviousPhrase != nil || r.Body.NextPhrase != nil)) ||
		(in.Stage == "script" && (r.Body.HasPrevious != nil || r.Body.HasNext != nil)) {
		return deny(storyFailure(story.ErrInvalid, id.String()))
	}
	// The wire contract bounds one queued job, never the entry. Report a
	// size-specific error so the client can resubmit just this range.
	if r.Body.Phrases != nil {
		in.Phrases = *r.Body.Phrases
		if in.Stage == "script" && errors.Is(provider.CheckAudioText(in.Phrases), provider.ErrAudioTextTooLong) {
			return deny(storyFailure(story.ErrTooLong, id.String()))
		}
	}
	if r.Body.Paragraphs != nil {
		for _, part := range *r.Body.Paragraphs {
			in.Paragraphs = append(in.Paragraphs, provider.AudioParagraph{Through: part.Through, Mood: part.Mood})
		}
	}
	if r.Body.Weights != nil {
		in.Weights = *r.Body.Weights
		if in.Stage == "audio" {
			total := 0
			for _, w := range in.Weights {
				if w < 1 || w > 240 {
					return deny(storyFailure(story.ErrInvalid, id.String()))
				}
				total += w
			}
			if total > provider.AudioScriptMaxRunes || len(in.Weights) > provider.AudioScriptMaxPhrases {
				return deny(storyFailure(story.ErrTooLong, id.String()))
			}
		}
	}
	if sc := r.Body.Script; sc != nil {
		in.Script = &story.Script{VoiceID: sc.VoiceID, Delivery: sc.Delivery}
		for _, line := range sc.Segments {
			if line.AlternateDirection != nil || line.AlternateAmbience != nil || line.AlternateSound != nil {
				return deny(storyFailure(story.ErrInvalid, id.String()))
			}
			in.Script.Segments = append(in.Script.Segments, story.Segment{Through: line.Through, Title: line.Title, Text: line.Text, Direction: line.Direction, Ambience: line.Ambience, Sound: line.Sound, Anchor: line.Anchor})
		}
	}
	job, err := s.journalAudioStories.Create(apiRequestContext(ctx), p.KeyID, id.String(), in, started)
	if err != nil {
		return deny(storyFailure(err, id.String()))
	}
	return api.CreateJournalAudioStory200JSONResponse(storyTask(job)), nil
}

func (s *Server) GetJournalAudioStory(ctx context.Context, r api.GetJournalAudioStoryRequestObject) (api.GetJournalAudioStoryResponseObject, error) {
	id := r.Params.XTellyouwhatRequestID
	deny := func(f *apiFailure) (api.GetJournalAudioStoryResponseObject, error) {
		return api.GetJournalAudioStorydefaultJSONResponse{StatusCode: f.status, Body: journalErrorResponse(f)}, nil
	}
	p, f := s.audioStoryPrincipal(ctx, id, false)
	if f != nil {
		return deny(f)
	}
	job, err := s.journalAudioStories.Store.Get(apiRequestContext(ctx), p.KeyID, r.TaskID.String(), s.now().UTC())
	if err != nil {
		return deny(storyFailure(err, id.String()))
	}
	return api.GetJournalAudioStory200JSONResponse(storyTask(job)), nil
}

func (s *Server) DeleteJournalAudioStory(ctx context.Context, r api.DeleteJournalAudioStoryRequestObject) (api.DeleteJournalAudioStoryResponseObject, error) {
	id := r.Params.XTellyouwhatRequestID
	deny := func(f *apiFailure) (api.DeleteJournalAudioStoryResponseObject, error) {
		return api.DeleteJournalAudioStorydefaultJSONResponse{StatusCode: f.status, Body: journalErrorResponse(f)}, nil
	}
	p, f := s.audioStoryPrincipal(ctx, id, true)
	if f != nil {
		return deny(f)
	}
	if err := s.journalAudioStories.Cancel(apiRequestContext(ctx), p.KeyID, r.TaskID.String()); err != nil {
		return deny(storyFailure(err, id.String()))
	}
	return api.DeleteJournalAudioStory204Response{}, nil
}

func (s *Server) GetJournalAudioStoryResult(ctx context.Context, r api.GetJournalAudioStoryResultRequestObject) (api.GetJournalAudioStoryResultResponseObject, error) {
	id := r.Params.XTellyouwhatRequestID
	deny := func(f *apiFailure) (api.GetJournalAudioStoryResultResponseObject, error) {
		return api.GetJournalAudioStoryResultdefaultJSONResponse{StatusCode: f.status, Body: journalErrorResponse(f)}, nil
	}
	p, f := s.audioStoryPrincipal(ctx, id, false)
	if f != nil {
		return deny(f)
	}
	result, err := s.journalAudioStories.Store.Result(apiRequestContext(ctx), p.KeyID, r.TaskID.String(), s.now().UTC())
	if err != nil {
		return deny(storyFailure(err, id.String()))
	}
	var out api.GetJournalAudioStoryResult200JSONResponse
	if sc := result.Script; sc != nil {
		catalog := []api.AudioStoryVoice{}
		for _, v := range story.Voices() {
			catalog = append(catalog, api.AudioStoryVoice{Id: v.ID, Name: v.Name, Category: v.Category})
		}
		out.Voices = &catalog
		out.Script = &api.AudioStoryScript{Delivery: sc.Delivery, VoiceID: sc.VoiceID}
		for _, line := range sc.Segments {
			out.Script.Segments = append(out.Script.Segments, api.AudioStorySegment{Through: line.Through, Title: line.Title, Text: line.Text, Direction: line.Direction, Ambience: line.Ambience, Sound: line.Sound, Anchor: line.Anchor,
				AlternateDirection: &line.AlternateDirection, AlternateAmbience: &line.AlternateAmbience, AlternateSound: &line.AlternateSound})
		}
	} else {
		cues := make([]api.AudioStoryCue, len(result.Cues))
		for i, cue := range result.Cues {
			cues[i] = api.AudioStoryCue{Phrase: cue.Phrase, StartMS: cue.StartMS}
		}
		out.Recording = &api.AudioStoryRecording{Audio: result.Audio, DurationMS: result.DurationMS, Cues: cues}
	}
	return out, nil
}
