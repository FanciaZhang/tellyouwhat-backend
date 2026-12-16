package readaloud

import (
	"context"
	"errors"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tellyouwhat/backend/internal/costcontrol"
)

// V3 costs CNY 1.50 per 10,000 billable characters. Subscriber
// allowances continue to use actual text length, independent of vendor pricing.
const StandardCharacterNanos int64 = 150_000

func billableCharacters(text string) int {
	count := 0
	for _, r := range text {
		count++
		if unicode.Is(unicode.Han, r) {
			count++
		}
	}
	return count
}

var ErrSettlement = errors.New("read-aloud cost settlement unavailable")

type MeteredSynthesizer struct {
	provider          Synthesizer
	costs             *costcontrol.Controller
	nanosPerCharacter int64
}

func NewMeteredSynthesizer(provider Synthesizer, costs *costcontrol.Controller, nanosPerCharacter int64) (*MeteredSynthesizer, error) {
	if provider == nil || costs == nil || nanosPerCharacter <= 0 || nanosPerCharacter > costcontrol.NanosPerCNY {
		return nil, ErrInput
	}
	return &MeteredSynthesizer{provider: provider, costs: costs, nanosPerCharacter: nanosPerCharacter}, nil
}

func CharacterCount(text string) (int, error) {
	if !utf8.ValidString(text) {
		return 0, ErrInput
	}
	return utf8.RuneCountInString(text), nil
}

func (s *MeteredSynthesizer) Synthesize(ctx context.Context, input Synthesis, emit func([]byte) error) (SynthesisUsage, error) {
	if s == nil || !input.Valid() || !hasSpeech(input.Text) || emit == nil {
		return SynthesisUsage{}, ErrInput
	}
	if err := ctx.Err(); err != nil {
		return SynthesisUsage{}, err
	}
	var estimate int64
	for _, part := range input.phrases() {
		estimate += int64(billableCharacters(renderSpeech(part.text).wire)) * s.nanosPerCharacter
	}
	lease, err := s.costs.Reserve(ctx, "journal", "journal.read_aloud", ResourceID, estimate)
	if err != nil {
		return SynthesisUsage{}, err
	}
	usage, err := s.provider.Synthesize(ctx, input, emit)
	actual := int64(0)
	known := usage.UsageKnown && usage.BillableCharacters >= 0 && usage.BillableCharacters <= MaximumTextBytes*2 && (usage.BillableCharacters > 0 || err != nil)
	if known {
		actual = int64(usage.BillableCharacters) * s.nanosPerCharacter
	}
	// Never release a reservation merely because the client disconnected, the
	// provider response was truncated, or the result is unknown. Settle even when
	// the request context has been cancelled; the store retains unknown spending.
	settleContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	settleErr := lease.Finish(settleContext, actual, known, costcontrol.Outcome{
		Cancelled: costcontrol.IsCancellation(ctx, err), UsageKnown: known, Success: err == nil, Model: ResourceID,
	})
	if settleErr != nil {
		return usage, errors.Join(err, ErrSettlement)
	}
	return usage, err
}
