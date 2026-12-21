package readaloud

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// V2 takes a speaker and stringified additions. It does not interpret V3
// inline expressions, so send only spoken text and retain its offset map.
func (provider *Provider) requestV2(ctx context.Context, input Synthesis, spoken string) (*http.Request, error) {
	additions := map[string]any{"post_process": map[string]int{"pitch": input.Pitch}}
	if input.Dialect != "" {
		additions["explicit_dialect"] = input.Dialect
	}
	if input.Language != "" {
		additions["explicit_language"] = input.Language
	}
	if instructions := input.instructions(); instructions != nil {
		additions["context_texts"] = instructions
	}
	extra, _ := json.Marshal(additions)
	body, _ := json.Marshal(map[string]any{"req_params": map[string]any{
		"text": spoken, "speaker": input.VoiceID, "additions": string(extra),
		"audio_params": map[string]any{"format": "pcm", "sample_rate": SampleRate, "speech_rate": 0, "enable_subtitle": input.OnTimings != nil},
	}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, provider.endpointV2, bytes.NewReader(body))
	if err != nil {
		return nil, ErrInput
	}
	req.Header.Set("X-Api-Resource-Id", ResourceIDV2)
	req.Header.Set("X-Api-Request-Id", input.RequestID)
	req.Header.Set("X-Control-Require-Usage-Tokens-Return", "*")
	return req, nil
}

type v2Frame struct {
	Code     *int      `json:"code"`
	Message  string    `json:"message"`
	Data     []byte    `json:"data"`
	Sentence *subtitle `json:"sentence"`
	Usage    struct {
		TextWords *int `json:"text_words"`
	} `json:"usage"`
}

// Do not forward vendor messages. Code 45000000 is also used for permanent
// errors, so only the specific concurrency rejection is retryable.
func (frame v2Frame) failure(response *http.Response, logID string) error {
	code, _ := strconv.Atoi(response.Header.Get("X-Api-Status-Code"))
	if frame.Code != nil {
		code = *frame.Code
	}
	message := frame.Message
	if message == "" {
		message = response.Header.Get("X-Api-Message")
	}
	reason := "unknown"
	switch code {
	case 0:
		reason = ""
	case 45000000:
		switch strings.ToLower(strings.TrimSpace(message)) {
		case "quota exceeded for types: concurrency":
			reason = "concurrent_limit_exceeded"
		case "speaker permission denied: get resource id: access denied":
			reason = "voice_access_denied"
		}
	case 45002001:
		reason = "invalid_text"
	case 55000000:
		reason = "internal_error"
	}
	return providerFailure(response, reason, logID)
}

func readV2Stream(ctx context.Context, response *http.Response, input Synthesis, spoken speechText, logID string, emit func([]byte) error) (SynthesisUsage, error) {
	result := SynthesisUsage{LogID: logID}
	if response.StatusCode != http.StatusOK {
		var failure v2Frame
		_ = json.NewDecoder(io.LimitReader(response.Body, 8192)).Decode(&failure)
		if err := result.recordUsage(failure.Usage.TextWords, true); err != nil {
			return result, err
		}
		return result, failure.failure(response, logID)
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, int64(MaximumAudioBytes*2)))
	var subtitles []subtitle
	const done = 20_000_000
	for {
		var frame v2Frame
		if err := decodeFrame(ctx, decoder, &frame); err != nil {
			return result, err
		}
		if frame.Code == nil {
			return result, ErrIncomplete
		}
		if err := result.recordUsage(frame.Usage.TextWords, *frame.Code != 0); err != nil {
			return result, err
		}
		if *frame.Code != 0 && *frame.Code != done {
			return result, frame.failure(response, logID)
		}
		if input.OnTimings != nil && frame.Sentence != nil && len(frame.Sentence.Words) <= MaximumTextBytes && len(subtitles) < MaximumTextBytes {
			subtitles = append(subtitles, *frame.Sentence)
			if cues := alignedTimings(spoken.text, subtitles); len(cues) > 0 {
				if err := input.OnTimings(spoken.originalTimings(cues)); err != nil {
					return result, err
				}
			}
		}
		if len(frame.Data) > 0 {
			if len(frame.Data) > MaximumAudioBytes-result.AudioBytes {
				return result, ErrIncomplete
			}
			result.AudioBytes += len(frame.Data)
			if err := emit(frame.Data); err != nil {
				return result, err
			}
		}
		if *frame.Code == done {
			if result.AudioBytes == 0 || result.AudioBytes%2 != 0 || (frame.Usage.TextWords != nil && *frame.Usage.TextWords == 0) {
				return result, ErrIncomplete
			}
			result.Characters, _ = CharacterCount(input.Text)
			return result, nil
		}
	}
}
