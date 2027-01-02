package voice

import (
	"bufio"
	"encoding/json"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

// The response.completed envelope, not the last preview or a clean TCP close,
// is the authority for validation and usage settlement.
func readWrittenStream(body io.Reader, s Snapshot) ([]byte, string, error) {
	const limit = organizationResponseBytes
	scanner := bufio.NewScanner(io.LimitReader(body, 32<<20))
	scanner.Buffer(make([]byte, 64<<10), 2*limit)
	var frame, output, summary strings.Builder
	var last time.Time
	consume := func() ([]byte, error) {
		raw := strings.TrimSuffix(frame.String(), "\n")
		frame.Reset()
		if raw == "" || raw == "[DONE]" {
			return nil, nil
		}
		var event struct {
			Type, Delta string
			Response    json.RawMessage
		}
		if !utf8.ValidString(raw) || json.Unmarshal([]byte(raw), &event) != nil {
			return nil, ErrInvalid
		}
		switch event.Type {
		case "response.completed", "response.failed", "response.incomplete":
			if len(event.Response) == 0 {
				return nil, ErrInvalid
			}
			return event.Response, nil
		case "error", "response.refusal.delta", "response.refusal.done":
			return nil, polishInvalid("written_provider_refused")
		case "response.reasoning_summary_text.delta":
			// Only the provider's public summary channel is eligible for display.
			if s.publishManuscript != nil && summary.Len()+len(event.Delta) <= 4*MaxContextCharacters {
				summary.WriteString(event.Delta)
			}
		case "response.output_text.delta":
			if output.Len()+len(event.Delta) > limit {
				return nil, polishInvalid("written_output_limit")
			}
			output.WriteString(event.Delta)
			if s.publishWritten != nil && time.Since(last) >= 80*time.Millisecond {
				last = time.Now()
				if next, e := decodeWritten(output.String(), *s.finalOrganization, true); e == nil {
					if err := s.publishWritten(next); err != nil {
						return nil, err
					}
				}
			}
		}
		if s.publishManuscript != nil && (event.Type == "response.reasoning_summary_text.delta" || event.Type == "response.output_text.delta") &&
			time.Since(last) >= 100*time.Millisecond {
			last = time.Now()
			s.publishManuscript(summary.String(), output.String())
		}
		return nil, nil
	}
	defer func() {
		if s.publishManuscript != nil {
			s.publishManuscript(summary.String(), output.String())
		}
	}()
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			raw, err := consume()
			if raw != nil || err != nil {
				return raw, output.String(), err
			}
		} else if data, ok := strings.CutPrefix(line, "data:"); ok {
			if frame.Len()+len(data) > 2*limit {
				return nil, "", ErrInvalid
			}
			frame.WriteString(strings.TrimPrefix(data, " "))
			frame.WriteByte('\n')
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, "", err
	}
	raw, err := consume()
	if raw == nil && err == nil {
		err = io.ErrUnexpectedEOF
	}
	return raw, output.String(), err
}
