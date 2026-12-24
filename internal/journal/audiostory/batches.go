package audiostory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/tellyouwhat/backend/internal/journal/provider"
)

// Leave space for the sound, alternate performance and scene metadata of
// each phrase. These are per-call targets, not manuscript limits.
const (
	batchChars   = 1400
	batchPhrases = 110
)

var errMissingTail = fmt.Errorf("%w: missing tail", ErrIncomplete)
var errRepeatedBoundary = fmt.Errorf("%w: repeated phrase number", ErrIncomplete)

// Preserve the mood when a single paragraph spans two requests.
func (in Input) slice(start, end int) Input {
	sub := Input{Stage: "script", Phrases: in.Phrases[start:end]}
	sub.PreviousPhrase, sub.NextPhrase = in.PreviousPhrase, in.NextPhrase
	if start > 0 {
		sub.PreviousPhrase = in.Phrases[start-1]
	}
	if end < len(in.Phrases) {
		sub.NextPhrase = in.Phrases[end]
	}
	for _, p := range in.Paragraphs {
		if p.Through <= start {
			continue
		}
		p.Through = min(p.Through, end) - start
		sub.Paragraphs = append(sub.Paragraphs, p)
		if p.Through == end-start {
			break
		}
	}
	return sub
}

func (in Input) scriptEnd(start int) int {
	size, end := 0, start
	for end < len(in.Phrases) && end-start < batchPhrases {
		size += utf8.RuneCountInString(in.Phrases[end])
		if size > batchChars {
			break
		}
		end++
	}
	if end < len(in.Phrases) {
		for i := len(in.Paragraphs) - 1; i >= 0; i-- {
			n := in.Paragraphs[i].Through
			if n <= start+(end-start)/2 {
				break
			}
			if n <= end {
				return n
			}
		}
	}
	return end
}

// Splits are strictly smaller. Successful prefixes are never resubmitted.
// Every provider call goes through the budgeted writer, including recovery.
func (e Engine) write(ctx context.Context, in Input, authorize func() error) (Result, error) {
	var joined Script
	var visit func(int, int, bool) error
	visit = func(start, end int, canRepairBoundary bool) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		sub := in.slice(start, end)
		var raw provider.AudioScript
		var err error
		var restrictions restrictionBudget
		for {
			if err = authorize(); err != nil {
				return err
			}
			raw, _, err = e.Writer.WriteAudioScript(ctx, sub.manuscript())
			if !errors.Is(err, provider.ErrRefusal) && !raw.Declined {
				break
			}
			if retryErr := restrictions.retry(ctx); retryErr != nil {
				return retryErr
			}
		}
		var part *Script
		if err == nil {
			part, err = draft(sub, raw)
		}
		next := end
		if errors.Is(err, errMissingTail) && part != nil {
			next = start + part.Segments[len(part.Segments)-1].Through
			err = nil
		}
		// A duplicate through is ambiguous. Re-plan once at a smaller
		// range instead of guessing which line owns the original words.
		duplicate := errors.Is(err, errRepeatedBoundary) && canRepairBoundary && end-start > 1
		if errors.Is(err, provider.ErrAudioTextTooLong) || errors.Is(err, errMissingTail) || duplicate {
			if end-start > 1 {
				mid := start + (end-start)/2
				if err := visit(start, mid, canRepairBoundary && !duplicate); err != nil {
					return err
				}
				return visit(mid, end, canRepairBoundary && !duplicate)
			}
			// A length-only failure on one indivisible phrase may be reviewed
			// verbatim. Never promote partial JSON or auto-approve a recording.
			raw = provider.AudioScript{Voice: voices[0].Name, Delivery: "自然讲述", Scenes: []provider.AudioScene{
				{Title: "原文", Lines: []provider.AudioLine{{Through: 1, Direction: "按原文自然朗读"}}},
			}}
			part, err = draft(sub, raw)
		}
		if errors.Is(err, provider.ErrInvalidResult) {
			return ErrIncomplete
		}
		if err != nil {
			return err
		}
		if start == 0 {
			joined.VoiceID = part.VoiceID
			joined.Delivery = part.Delivery
		} else {
			joined.Delivery = "保持同一旁白，自然衔接各场，跟随每行的语气和停连。"
		}
		for _, s := range part.Segments {
			s.Through += start
			joined.Segments = append(joined.Segments, s)
		}
		if next < end {
			return visit(next, end, canRepairBoundary)
		}
		return nil
	}
	for start := 0; start < len(in.Phrases); {
		end := in.scriptEnd(start)
		if err := visit(start, end, true); err != nil {
			return Result{}, err
		}
		start = end
	}
	return Result{Script: &joined}, nil
}

var errTakeLimit = errors.New("audio take reached provider limit")

// Keep both halves on the same speaker. A single long line can be split
// inside its source range. Only the half containing the cue owns its sound.
func splitTake(part take, weights []int, tone string, first, last bool) []take {
	middle := len(part.lines) / 2
	left, right := part.lines[:middle], part.lines[middle:]
	if middle == 0 {
		a, b := right[0], right[0]
		words := []rune(a.words)
		cut := len(words) / 2
		if cut == 0 {
			return nil
		}
		// A grouped line can contain one short phrase and one very long
		// phrase. Cut speech and its cursor range at the same boundary.
		if a.end-a.start > 1 {
			sum, prefix := 0, 0
			for _, w := range weights[a.start:a.end] {
				sum += w
			}
			best, boundary := len(words), 0
			for i := a.start; i < a.end-1; i++ {
				prefix += weights[i]
				offset := (prefix*len(words) + sum/2) / sum
				if offset > 0 && offset < len(words) && abs(offset-len(words)/2) < best {
					cut, best, boundary = offset, abs(offset-len(words)/2), i+1
				}
			}
			if boundary == 0 {
				return nil
			}
			a.end, b.start = boundary, boundary
		}
		if a.anchor != "" {
			before, _, ok := strings.Cut(a.words, a.anchor)
			if !ok {
				return nil
			}
			pos := utf8.RuneCountInString(before)
			after := pos + utf8.RuneCountInString(a.anchor)
			if pos < cut && cut < after {
				if pos > 0 && len(symbols(string(words[:pos]))) > 0 {
					cut = pos
				} else if after < len(words) && len(symbols(string(words[after:]))) > 0 {
					cut = after
				} else {
					// The anchor spans the entire spoken line. Keep its onset
					// on the first half and never repeat the effect on the second.
					a.anchor = string(words[pos:cut])
				}
			}
		}
		a.words, b.words = string(words[:cut]), string(words[cut:])
		if len(symbols(a.words)) == 0 || len(symbols(b.words)) == 0 {
			return nil
		}
		if a.anchor != "" && !strings.Contains(a.words, a.anchor) {
			a.sound, a.anchor = "", ""
		} else {
			b.sound, b.anchor = "", ""
		}
		left, right = []line{a}, []line{b}
	}
	return []take{
		{speaker: part.speaker, lines: left, prompt: compile(tone, left, first, false)},
		{speaker: part.speaker, lines: right, prompt: compile(tone, right, false, last)},
	}
}
