package readaloud

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/costcontrol"
)

func transientFailure(err error) (time.Duration, bool) {
	if errors.Is(err, ErrSettlement) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return 0, false
	}
	if errors.Is(err, costcontrol.ErrConcurrencyExceeded) || errors.Is(err, errProviderDial) {
		return 0, true
	}
	var e *ProviderError
	if !errors.As(err, &e) || e.retryAfter > 2*time.Second {
		return 0, false
	}
	switch e.Status {
	case http.StatusBadRequest:
		return e.retryAfter, e.Code == "concurrent_limit_exceeded"
	case http.StatusOK, http.StatusTooManyRequests, http.StatusInternalServerError,
		http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		switch e.Code {
		case "rate_limit_exceeded", "concurrent_limit_exceeded", "internal_error":
			return e.retryAfter, true
		case "":
			return e.retryAfter, e.Status != http.StatusOK
		}
	}
	return 0, false
}

func attemptReason(err error) string {
	var upstream *ProviderError
	errors.As(err, &upstream)
	switch {
	case err == nil:
		return "recovered"
	case errors.Is(err, ErrSettlement):
		return "settlement"
	case errors.Is(err, errProviderDial):
		return "dial"
	case errors.Is(err, errProviderTimeout):
		return "provider_timeout"
	case errors.Is(err, ErrIncomplete):
		return "incomplete_audio"
	case upstream != nil && upstream.AccessDenied():
		return "provider_access_denied"
	case upstream != nil && upstream.Code == "concurrent_limit_exceeded":
		return "provider_concurrency"
	case upstream != nil && (upstream.Code == "empty_text" || upstream.Code == "invalid_text"):
		return "no_readable_text"
	case errors.Is(err, ErrProvider):
		return "provider_error"
	default:
		return sessionProblem(err)
	}
}

// One durable customer claim; every attempt re-enters authorization, voice
// policy and project cost admission. The project retains each uncertain cost.
// No replay after PCM/subtitle delivery or a lost upstream response.
func (s *AccountSynthesizer) attempts(ctx context.Context, input Synthesis, emit func([]byte) error) (SynthesisUsage, error) {
	id := input.RequestID
	output := false
	if onTimings := input.OnTimings; onTimings != nil {
		input.OnTimings = func(cues []Timing) error {
			output = true
			return onTimings(cues)
		}
	}
	priorUnknown := false
	for attempt := 1; ; attempt++ {
		start := time.Now()
		usage, err := s.provider.Synthesize(ctx, input, func(data []byte) error {
			output = true
			return emit(data)
		})
		// The project controller denied this particular call before dispatch.
		if errors.Is(err, costcontrol.ErrBudgetExceeded) || errors.Is(err, costcontrol.ErrConcurrencyExceeded) ||
			errors.Is(err, costcontrol.ErrProtectionActive) || errors.Is(err, costcontrol.ErrPaused) {
			usage = SynthesisUsage{UsageKnown: true}
		}
		if err == nil && attempt == 1 {
			return usage, nil
		}
		delay, transient := transientFailure(err)
		retry := attempt == 1 && s.grant.Purpose == "journal" && transient && ctx.Err() == nil &&
			!output && usage.AudioBytes == 0 && usage.Characters == 0 && usage.BillableCharacters == 0
		if retry {
			delay = max(delay, time.Duration(300+rand.IntN(251))*time.Millisecond)
			if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < delay+time.Second {
				retry = false
			}
		}
		// Allowlist fields only: no provider messages, text, credentials or identities.
		var status int
		var code string
		var upstream *ProviderError
		if errors.As(err, &upstream) {
			status, code = upstream.Status, upstream.Code
		}
		s.logger.InfoContext(ctx, "journal read aloud attempt", "request_id", id, "purpose", s.grant.Purpose,
			"attempt", attempt, "reason", attemptReason(err), "retry", retry, "provider_http", status,
			"provider_code", code, "audio_bytes", usage.AudioBytes, "usage_known", usage.UsageKnown,
			"elapsed_ms", time.Since(start).Milliseconds())
		if !retry {
			if err != nil && priorUnknown {
				usage.UsageKnown = false
			}
			return usage, err
		}
		priorUnknown = !usage.UsageKnown
		select {
		case <-ctx.Done():
			return usage, ctx.Err()
		case <-time.After(delay):
		}
		// A new upstream trace ID must never replace the client's business ID.
		input.RequestID = uuid.NewString()
	}
}
