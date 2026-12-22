package audiostory

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

var timing = regexp.MustCompile(`^(\d\d):([0-5]\d):([0-5]\d)[,.](\d{3})\s*-->\s*(\d\d):([0-5]\d):([0-5]\d)[,.](\d{3})$`)

func timestamp(fields []string) int {
	h, _ := strconv.Atoi(fields[0])
	m, _ := strconv.Atoi(fields[1])
	s, _ := strconv.Atoi(fields[2])
	ms, _ := strconv.Atoi(fields[3])
	return ((h*60+m)*60+s)*1000 + ms
}

func symbols(s string) []rune {
	return []rune(strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, norm.NFKC.String(s)))
}

type transcript struct {
	chars []rune
	times []int
}

// Derive timings from the generated media, not the director's target times.
// SRT segments may split one line or span several. Never interpolate across a
// silent interval or advance the highlight while only ambient sound is playing.
func parseSRT(raw []byte, duration int) (transcript, error) {
	var result transcript
	if !utf8.Valid(raw) || duration < 1 {
		return result, ErrIncomplete
	}
	body := strings.TrimSpace(strings.ReplaceAll(strings.TrimPrefix(string(raw), "\ufeff"), "\r", ""))
	lines := strings.Split(body, "\n")
	for i := 0; i < len(lines); {
		if strings.TrimSpace(lines[i]) == "" {
			i++
			continue
		}
		if _, err := strconv.Atoi(strings.TrimSpace(lines[i])); err == nil {
			i++
		}
		if i >= len(lines) {
			return transcript{}, ErrIncomplete
		}
		m := timing.FindStringSubmatch(strings.TrimSpace(lines[i]))
		if m == nil {
			return transcript{}, ErrIncomplete
		}
		a, b := timestamp(m[1:5]), timestamp(m[5:])
		if a >= b || a >= duration || b > duration+1000 {
			return transcript{}, ErrIncomplete
		}
		if n := len(result.times); n > 0 && a < result.times[n-1]-100 {
			return transcript{}, ErrIncomplete
		}
		i++
		var words strings.Builder
		for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
			words.WriteString(lines[i])
			i++
		}
		runes := symbols(words.String())
		if len(result.chars)+len(runes) > 4096 {
			return transcript{}, ErrIncomplete
		}
		for j, r := range runes {
			result.chars = append(result.chars, r)
			result.times = append(result.times, a+j*(min(duration, b)-a)/len(runes))
		}
	}
	if len(result.chars) == 0 {
		return result, ErrIncomplete
	}
	return result, nil
}

// A monotone match disambiguates repeated sentences. Bound the matrix by one
// take, never by the length of the complete journal.
func match(expected []rune, heard transcript) ([]int, error) {
	n, m := len(expected), len(heard.chars)
	if n == 0 || n > 4096 || m == 0 || m > 4096 || abs(n-m) > max(3, n/9) {
		return nil, ErrIncomplete
	}
	d := make([]uint16, (n+1)*(m+1))
	for i, x := range expected {
		for j, y := range heard.chars {
			p := (i+1)*(m+1) + j + 1
			if x == y {
				d[p] = d[p-m-2] + 1
			} else {
				d[p] = max(d[p-1], d[p-m-1])
			}
		}
	}
	count := int(d[len(d)-1])
	if count == 0 || max(n, m)-count > max(1, n/16) {
		return nil, ErrIncomplete
	}
	positions := make([]int, n)
	for i := range positions {
		positions[i] = -1
	}
	for i, j := n, m; i > 0 && j > 0; {
		k := i*(m+1) + j
		if expected[i-1] == heard.chars[j-1] {
			positions[i-1] = heard.times[j-1]
			i--
			j--
		} else if d[k-1] > d[k-m-1] {
			j--
		} else {
			i--
		}
	}
	return positions, nil
}
func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func align(phrases []string, part take, srt []byte, duration int) ([]Cue, error) {
	heard, err := parseSRT(srt, duration)
	if err != nil {
		return nil, err
	}
	var expected []rune
	lengths := make([]int, len(part.lines))
	for i, l := range part.lines {
		s := symbols(l.words)
		lengths[i] = len(s)
		expected = append(expected, s...)
	}
	positions, err := match(expected, heard)
	if err != nil {
		return nil, err
	}
	var cues []Cue
	offset := 0
	for i, l := range part.lines {
		length := lengths[i]
		span := positions[offset : offset+length]
		offset += length
		matched, gap := 0, 0
		for _, ms := range span {
			if ms < 0 {
				gap++
				if gap >= 5 {
					return nil, ErrIncomplete
				}
			} else {
				matched++
				gap = 0
			}
		}
		if length == 0 || matched == 0 || matched*4 < length*3 || (i == len(lengths)-1 && gap > 0) {
			return nil, ErrIncomplete
		}
		// Rewritten lines stay inside their own source range even if several
		// original phrases have become a single shorter spoken sentence.
		total := 0
		weights := make([]int, l.end-l.start)
		for j, p := range phrases[l.start:l.end] {
			weights[j] = max(1, len(symbols(p)))
			total += weights[j]
		}
		at := 0
		for j, weight := range weights {
			target := at * length / total
			at += weight
			for target < length && span[target] < 0 {
				target++
			}
			if target >= length {
				continue
			}
			ms := span[target]
			if len(cues) > 0 && ms <= cues[len(cues)-1].StartMS {
				continue
			}
			cues = append(cues, Cue{Phrase: l.start + j, StartMS: ms})
		}
	}
	if len(cues) == 0 {
		return nil, ErrIncomplete
	}
	return cues, nil
}
