package readaloud

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tellyouwhat/backend/internal/costcontrol"
)

func TestRetryClassifiesOnlyDefiniteTransientRejections(t *testing.T) {
	for _, tc := range []struct {
		status      int
		body, after string
		code        string
		retry       bool
	}{
		{200, `{"event":"error","error":{"code":"internal_error","message":"private"}}`, "", "internal_error", true},
		{200, `{"event":"error","error":{"code":"concurrent_limit_exceeded"}}`, "", "concurrent_limit_exceeded", true},
		{429, `{"event":"error","error":{"code":"rate_limit_exceeded"}}`, "1", "rate_limit_exceeded", true},
		{400, `{"event":"error","error":{"code":"invalid_text"}}`, "", "invalid_text", false},
		{403, `{"event":"error","error":{"code":"forbidden"}}`, "", "forbidden", false},
		{200, `{"event":"error","error":{"code":"voice_access_denied"}}`, "", "voice_access_denied", false},
		{429, "", "1", "", true}, {429, "", "30", "", false}, {429, "", "invalid", "", false},
		{502, "private", "", "", true}, {503, "", "", "", true}, {504, "", "", "", true},
		{503, `{"event":"error","error":{"code":"private"}}`, "", "unknown", false},
		{401, "", "", "", false}, {402, "", "", "", false}, {403, "", "", "", false}, {400, "", "", "", false}, {307, "", "", "", false},
	} {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", tc.after)
			w.WriteHeader(tc.status)
			fmt.Fprint(w, tc.body)
		}))
		p, _ := NewProvider(server.URL, "test", server.Client())
		_, err := p.Synthesize(context.Background(), validSynthesis(), func([]byte) error { return nil })
		server.Close()
		var e *ProviderError
		if !errors.As(err, &e) || e.Code != tc.code || e.Status != tc.status || strings.Contains(err.Error(), "private") {
			t.Fatalf("unsafe classification: %v", err)
		}
		if delay, retry := transientFailure(err); retry != tc.retry || (tc.after == "1" && delay != time.Second) {
			t.Fatalf("status=%d code=%s delay=%v retry=%v", tc.status, tc.code, delay, retry)
		}
		denied := tc.status == 401 || tc.status == 403 || tc.code == "voice_access_denied"
		if (attemptReason(err) == "provider_access_denied") != denied {
			t.Fatalf("wrong access classification: %d %s", tc.status, tc.code)
		}
	}
	for _, err := range []error{ErrIncomplete, ErrProvider, errProviderTimeout, context.Canceled, context.DeadlineExceeded,
		errors.Join(&ProviderError{Status: 503}, ErrSettlement), costcontrol.ErrProtectionActive, costcontrol.ErrPaused, costcontrol.ErrBudgetExceeded} {
		if _, ok := transientFailure(err); ok {
			t.Errorf("retriable %v", err)
		}
	}
}

func TestPartialV3StreamIsNotBilledAsCompleteOrReplayed(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, readyFrame+`{"event":"audio","audio":"AQI="}{"event":"error","error":{"code":"internal_error"}}`)
	}))
	defer server.Close()
	p, _ := NewProvider(server.URL, "test", server.Client())
	ledger := &reservationFixture{}
	s, _ := NewAccountSynthesizer(ledger, p, quotaGrant(time.Now()), "revision", time.Now)
	usage, err := s.Synthesize(context.Background(), validSynthesis(), func([]byte) error { return nil })
	if !errors.Is(err, ErrProvider) || calls.Load() != 1 || usage.AudioBytes != 2 || ledger.known {
		t.Fatal("uncertain usage lost or replayed", usage, err)
	}
}

func TestSessionRetryStopsIfPermissionWasWithdrawnDuringBackoff(t *testing.T) {
	f := newSessionFixture(t)
	var calls atomic.Int32
	f.s.authorize = func(context.Context, Subject, string) error {
		if calls.Load() > 0 {
			return ErrConsentRequired
		}
		return nil
	}
	f.s.provider = synthesisFunc(func(context.Context, Synthesis, func([]byte) error) (SynthesisUsage, error) {
		calls.Add(1)
		return SynthesisUsage{}, &ProviderError{Status: 503}
	})
	ctx := context.Background()
	if _, err := f.s.Create(ctx, f.grant, f.command); err != nil {
		t.Fatal(err)
	}
	info := waitSession(t, f.s, f.grant.Subject, f.command.RequestID, "failed")
	row, err := f.ledger.Get(ctx, f.grant.Subject, f.command.RequestID)
	if err != nil || calls.Load() != 1 || info.Problem != "consent_required" || row.UsageKnown {
		t.Fatal("retried after revocation or lost initial unknown charge", info.Problem, err)
	}
}

func TestProviderCannotReadTextReturnsAnActionableTerminalState(t *testing.T) {
	f := newSessionFixture(t)
	var calls atomic.Int32
	f.s.provider = synthesisFunc(func(context.Context, Synthesis, func([]byte) error) (SynthesisUsage, error) {
		calls.Add(1)
		return SynthesisUsage{}, &ProviderError{Status: 200, Code: "empty_text"}
	})
	if _, err := f.s.Create(context.Background(), f.grant, f.command); err != nil {
		t.Fatal(err)
	}
	info := waitSession(t, f.s, f.grant.Subject, f.command.RequestID, "failed")
	if info.Problem != "no_readable_text" || info.AudioBytes != 0 || calls.Load() != 1 {
		t.Fatal("unexpected replay or unsupported recovery", info.Problem)
	}
}

type attemptCosts struct {
	spendStore
	settled []bool
}

func (s *attemptCosts) Settle(ctx context.Context, id string, actual int64, known bool, now time.Time) error {
	s.settled = append(s.settled, known)
	return s.spendStore.Settle(ctx, id, actual, known, now)
}

func TestJournalSpeechRetryRechecksAccessAndChargesOneCustomerClaim(t *testing.T) {
	ctx := context.Background()
	f := newSessionFixture(t)
	costs := &attemptCosts{}
	controller, err := costcontrol.New(costs, costcontrol.Limits{MonthlyBudgetNanos: costcontrol.NanosPerCNY, MaxConcurrent: 2, LeaseDuration: time.Minute}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	var traceIDs []string
	attempt := synthesisFunc(func(ctx context.Context, input Synthesis, emit func([]byte) error) (SynthesisUsage, error) {
		traceIDs = append(traceIDs, input.RequestID)
		if input.Text != "合成" {
			t.Error("unfiltered source reached provider")
		}
		if len(traceIDs) == 1 {
			return SynthesisUsage{}, &ProviderError{Status: 200, Code: "internal_error", LogID: "private-response"}
		}
		return SynthesisUsage{AudioBytes: 2, Characters: 2, BillableCharacters: 4, UsageKnown: true}, emit([]byte{1, 0})
	})
	f.s.provider, err = NewMeteredSynthesizer(attempt, controller, StandardCharacterNanos)
	if err != nil {
		t.Fatal(err)
	}
	var checks atomic.Int32
	f.s.authorize = func(context.Context, Subject, string) error { checks.Add(1); return nil }
	var logs bytes.Buffer
	f.s.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	f.command.Text = "合🌿成"
	f.grant.Limit = 2
	if _, err = f.s.Create(ctx, f.grant, f.command); err != nil {
		t.Fatal(err)
	}
	info := waitSession(t, f.s, f.grant.Subject, f.command.RequestID, "succeeded")
	if _, err = f.s.Create(ctx, f.grant, f.command); err != nil {
		t.Fatal(err)
	}
	row, _ := f.ledger.Get(ctx, f.grant.Subject, f.command.RequestID)
	if info.AudioBytes != 2 || f.ledger.claims != 1 || !row.UsageKnown || row.ActualCharacters != 2 || checks.Load() != 4 {
		t.Fatalf("wrong durable claim, bytes, checks or quota: %d %d %d", f.ledger.claims, info.AudioBytes, checks.Load())
	}
	if len(traceIDs) != 2 || traceIDs[0] != row.ID || traceIDs[1] == row.ID || len(costs.attempts) != 2 || costs.attempts[0].ID == costs.attempts[1].ID || !slices.Equal(costs.settled, []bool{false, true}) {
		t.Fatal("separate cost accounting lost")
	}
	if !strings.Contains(logs.String(), `"provider_code":"internal_error"`) || !strings.Contains(logs.String(), `"reason":"recovered"`) || strings.Contains(logs.String(), "private-response") || strings.Contains(logs.String(), "合") || strings.Contains(logs.String(), f.grant.Subject.ID) {
		t.Fatal("missing or unsafe retry diagnostics")
	}
}

func TestRetryDoesNotDuplicatePartialAudioOrTimingOrReplaceUnknownResults(t *testing.T) {
	for _, mode := range []string{"audio", "timing", "reported", "unknown", "preview", "settlement", "cancel", "revoked", "protected", "exhausted"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f := &reservationFixture{}
			input := validSynthesis()
			input.OnTimings = func([]Timing) error { return nil }
			g := quotaGrant(time.Now())
			if mode == "preview" {
				g.Purpose = "preview"
			}
			calls := 0
			attempt := synthesisFunc(func(_ context.Context, in Synthesis, emit func([]byte) error) (SynthesisUsage, error) {
				calls++
				var usage SynthesisUsage
				err := error(&ProviderError{Status: 503})
				switch mode {
				case "audio":
					_ = emit([]byte{1, 0})
				case "timing":
					_ = in.OnTimings([]Timing{{0, 1, 0, 1}})
				case "reported":
					usage.Characters = 1
					usage.UsageKnown = true
				case "unknown":
					err = ErrIncomplete
				case "settlement":
					err = errors.Join(err, ErrSettlement)
				case "cancel":
					time.AfterFunc(10*time.Millisecond, cancel)
				case "revoked":
					if calls == 2 {
						return SynthesisUsage{UsageKnown: true}, ErrConsentRequired
					}
				case "protected":
					if calls == 2 {
						return SynthesisUsage{}, costcontrol.ErrBudgetExceeded
					}
				}
				return usage, err
			})
			s, _ := NewAccountSynthesizer(f, attempt, g, "revision", time.Now)
			_, err := s.Synthesize(ctx, input, func([]byte) error { return nil })
			want := 1
			if mode == "revoked" || mode == "protected" || mode == "exhausted" {
				want = 2
			}
			if err == nil || calls != want || f.known != (mode == "reported") || (mode == "cancel" && !errors.Is(err, context.Canceled)) {
				t.Fatalf("calls=%d, known=%t, err=%v", calls, f.known, err)
			}
		})
	}
}
