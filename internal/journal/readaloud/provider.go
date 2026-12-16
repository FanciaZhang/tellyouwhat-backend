// Package readaloud provides bounded, verbatim text-to-speech for Journal.
package readaloud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	Endpoint          = "https://voice.cn-beijing.volces.com/api/v3/text-to-speech"
	ResourceID        = "doubao-seed-tts-3.0"
	SampleRate        = 24_000
	MaximumTextBytes  = 900
	MaximumAudioBytes = SampleRate * 2 * 240
)

var (
	ErrInput           = errors.New("invalid read-aloud input")
	ErrProvider        = errors.New("read-aloud provider unavailable")
	errProviderDial    = fmt.Errorf("%w: dial failed", ErrProvider)
	errProviderTimeout = fmt.Errorf("%w: timeout", ErrProvider)
	ErrIncomplete      = errors.New("incomplete read-aloud audio")
	voiceIDPattern     = regexp.MustCompile(`^multi_(female|male)_[a-zA-Z0-9_-]{1,94}_v3_uranus_bigtts$`)
)

// The provider message, request body and unknown error codes can echo private
// journal text. Only keep documented machine codes for retry and diagnostics.
type ProviderError struct {
	Status      int
	Code, LogID string
	retryAfter  time.Duration
}

func (e *ProviderError) Error() string {
	return fmt.Sprintf("read-aloud provider failed (HTTP %d, code %s)", e.Status, e.Code)
}
func (e *ProviderError) Unwrap() error { return ErrProvider }

// The speech provider can reject access before streaming or in a stream
// error frame. Neither is a failure of the administrator's login.
func (e *ProviderError) AccessDenied() bool {
	switch e.Code {
	case "invalid_api_key", "missing_api_key", "invalid_authorization_header",
		"unauthorized", "forbidden", "insufficient_permissions", "voice_access_denied", "model_access_denied":
		return true
	case "insufficient_credits":
		return false
	}
	return e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden
}

func providerFailure(response *http.Response, code, logID string) *ProviderError {
	switch code {
	case "", "invalid_parameters", "missing_required_field", "invalid_voice_id", "invalid_voice_settings", "unsupported_model",
		"text_too_long", "empty_text", "invalid_text", "invalid_output_format", "bad_request", "malformed_json",
		"invalid_content_type", "request_too_large", "invalid_api_key", "missing_api_key", "invalid_authorization_header",
		"unauthorized", "insufficient_credits", "forbidden", "insufficient_permissions", "voice_access_denied",
		"model_access_denied", "voice_not_found", "model_not_found", "pronunciation_dictionary_not_found",
		"rate_limit_exceeded", "concurrent_limit_exceeded", "internal_error":
	default:
		code = "unknown"
	}
	e := &ProviderError{Status: response.StatusCode, Code: code, LogID: logID}
	if raw := response.Header.Get("Retry-After"); raw != "" {
		if seconds, err := strconv.ParseUint(raw, 10, 32); err == nil {
			e.retryAfter = time.Duration(seconds) * time.Second
		} else if until, err := http.ParseTime(raw); err == nil {
			e.retryAfter = time.Until(until)
		} else {
			e.retryAfter = time.Minute // Malformed delay: do not retry immediately.
		}
	}
	return e
}

type Synthesis struct {
	RequestID string
	Text      string
	VoiceID   string
	Pitch     int
	Style     string
	Dialect   string
	Language  string
	OnTimings func([]Timing) error `json:"-"`
}

type SynthesisUsage struct {
	BillableCharacters int // Supplier units; Han characters count twice.
	Characters         int
	UsageKnown         bool
	AudioBytes         int
	LogID              string
}

type Synthesizer interface {
	Synthesize(context.Context, Synthesis, func([]byte) error) (SynthesisUsage, error)
}

type Provider struct {
	endpoint, apiKey string
	client           *http.Client
}

func NewProvider(endpoint, apiKey string, client *http.Client) (*Provider, error) {
	if endpoint == "" {
		endpoint = Endpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.TrimSpace(apiKey) == "" {
		return nil, ErrInput
	}
	if client == nil {
		client = &http.Client{Timeout: 45 * time.Second}
	}
	// A provider redirect must not forward the key to another origin.
	copy := *client
	copy.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Provider{endpoint: endpoint, apiKey: apiKey, client: &copy}, nil
}

func (input Synthesis) Valid() bool {
	if id, err := uuid.Parse(input.RequestID); err != nil || id == uuid.Nil {
		return false
	}
	if !utf8.ValidString(input.Text) || len(input.Text) > MaximumTextBytes || strings.TrimSpace(input.Text) == "" ||
		!voiceIDPattern.MatchString(input.VoiceID) || input.Pitch < -12 || input.Pitch > 12 {
		return false
	}
	switch input.Style {
	case "", "natural", "calm", "storytelling":
	default:
		return false
	}
	switch input.Dialect {
	case "", "changsha", "beijing", "dongbei", "henan", "shaanxi", "shanghai", "sichuan", "tianjin", "yue":
	default:
		return false
	}
	switch input.Language {
	case "", "zh-cn", "en", "en-gb", "yue", "ja", "ko", "fr", "de", "es-mx", "es-es", "pt-br", "pt", "id", "it", "th", "vi", "ru", "fil", "ms", "ar", "pl", "tr", "sv", "nl", "no", "uk", "fi", "da", "cs", "hu", "el", "ro", "hi":
	default:
		return false
	}
	return true
}

func (provider *Provider) Synthesize(ctx context.Context, input Synthesis, emit func([]byte) error) (result SynthesisUsage, err error) {
	if provider == nil || !input.Valid() || !hasSpeech(input.Text) || emit == nil {
		return result, ErrInput
	}
	if input.OnTimings != nil && !supportsSubtitles(input) {
		return provider.synthesizePhrases(ctx, input, emit)
	}
	return provider.synthesize(ctx, input, emit)
}

func (provider *Provider) synthesize(ctx context.Context, input Synthesis, emit func([]byte) error) (result SynthesisUsage, err error) {
	if provider == nil || !input.Valid() || !hasSpeech(input.Text) || emit == nil {
		return result, ErrInput
	}
	script := renderSpeech(input.Text)
	settings := map[string]any{"pitch": input.Pitch, "fidelity_boost": true}
	switch input.Style {
	case "calm":
		settings["instructions"] = []string{"请平静、舒缓地忠实朗读，不增删文字。"}
	case "storytelling":
		settings["instructions"] = []string{"请用自然讲述的语气忠实朗读，不增删文字。"}
	}
	body, _ := json.Marshal(map[string]any{
		"model_id": ResourceID, "text": script.wire, "language_code": input.languageCode(),
		"output_format":  map[string]any{"format": "pcm", "sample_rate": SampleRate},
		"voice_settings": settings, "enable_subtitle": input.OnTimings != nil,
		"enable_inline_tag": script.inline,
	})
	endpoint := strings.TrimRight(provider.endpoint, "/") + "/" + url.PathEscape(input.VoiceID) + "/streaming"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return result, ErrInput
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Api-Key", provider.apiKey)
	request.Header.Set("X-Request-Id", input.RequestID)
	response, err := provider.client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return SynthesisUsage{UsageKnown: true}, errProviderDial
		}
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			return result, errProviderTimeout
		}
		return result, ErrProvider
	}
	defer response.Body.Close()
	logID := response.Header.Get("X-Tt-Logid")
	if len(logID) <= 128 && !strings.ContainsAny(logID, "\r\n") {
		result.LogID = logID
	}
	if response.StatusCode != http.StatusOK {
		var failure streamFrame
		_ = json.NewDecoder(io.LimitReader(response.Body, 8192)).Decode(&failure)
		if err := result.recordUsage(failure, false); err != nil {
			return result, err
		}
		return result, providerFailure(response, failure.Error.Code, result.LogID)
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, int64(MaximumAudioBytes*2)))
	var subtitles []subtitle
	ready := false
	for {
		var frame streamFrame
		if err := decoder.Decode(&frame); err != nil {
			if ctx.Err() != nil {
				return result, ctx.Err()
			}
			var timeout net.Error
			if errors.As(err, &timeout) && timeout.Timeout() {
				return result, errProviderTimeout
			}
			return result, ErrIncomplete
		}
		if err := result.recordUsage(frame, frame.Event == "final" && frame.IsFinal && frame.Reason == "TTS_STREAM_FINAL_REASON_CLOSED"); err != nil {
			return result, err
		}
		if frame.Event == "error" {
			return result, providerFailure(response, frame.Error.Code, result.LogID)
		}
		if !ready {
			if frame.Event != "ready" {
				return result, ErrIncomplete
			}
			ready = true
			continue
		}
		switch frame.Event {
		case "audio":
			if len(frame.Audio) == 0 || len(frame.Audio) > MaximumAudioBytes-result.AudioBytes {
				return result, ErrIncomplete
			}
			result.AudioBytes += len(frame.Audio)
			if err := emit(frame.Audio); err != nil {
				return result, err
			}
		case "alignment":
			if input.OnTimings != nil && len(frame.Words) > 0 && len(frame.Words) <= MaximumTextBytes && len(subtitles) < MaximumTextBytes {
				subtitles = append(subtitles, frame.subtitle)
				if timings := alignedTimings(script.spoken.text, subtitles); len(timings) > 0 {
					if err := input.OnTimings(script.spoken.originalTimings(timings)); err != nil {
						return result, err
					}
				}
			}
		case "final":
			if !frame.IsFinal || frame.Reason != "TTS_STREAM_FINAL_REASON_CLOSED" || result.AudioBytes == 0 || result.AudioBytes%2 != 0 {
				return result, ErrIncomplete
			}
			// Subscriber quota uses original code points, never provider units.
			result.Characters, _ = CharacterCount(input.Text)
			return result, nil
		default:
			return result, ErrIncomplete
		}
	}
}

func (u *SynthesisUsage) recordUsage(frame streamFrame, closed bool) error {
	if frame.Usage.Characters == nil {
		return nil
	}
	count := *frame.Usage.Characters
	if count < 0 || count > MaximumTextBytes*2 || count < u.BillableCharacters {
		return ErrIncomplete
	}
	u.BillableCharacters = count
	u.UsageKnown = closed && count > 0
	return nil
}

type streamFrame struct {
	Usage struct {
		Characters *int `json:"characters"`
	} `json:"usage"`
	Event string `json:"event"`
	Audio []byte `json:"audio"`
	subtitle
	IsFinal bool   `json:"is_final"`
	Reason  string `json:"reason"`
	Error   struct {
		Code string `json:"code"`
	} `json:"error"`
}

func (input Synthesis) languageCode() string {
	// Sending plain "zh" neutralizes even the dedicated regional voices.
	if input.Dialect == "" && (input.Language == "" || input.Language == "zh-cn") {
		switch input.VoiceID {
		case "multi_male_cantonesemalevoicedb_3_v3_uranus_bigtts", "multi_female_cantonesefemalevoicedb_4_v3_uranus_bigtts":
			return "yue"
		case "multi_female_sichuandialectfemalevoicedb_3_v3_uranus_bigtts":
			return "zh-CN-x-sichuan"
		case "multi_female_henandialectfemalevoicedb_1_v3_uranus_bigtts":
			return "zh-CN-x-henan"
		case "multi_female_changshadialectfemalevoicedb_1_v3_uranus_bigtts":
			return "zh-CN-x-changsha"
		}
	}
	if input.Dialect == "yue" {
		return "yue"
	}
	if input.Dialect != "" {
		return "zh-CN-x-" + input.Dialect
	}
	switch input.Language {
	case "":
		return "auto"
	case "zh-cn":
		return "zh"
	case "en-gb":
		return "en-GB"
	case "es-es":
		return "es"
	case "es-mx":
		return "es-MX"
	case "pt-br":
		return "pt-BR"
	}
	return input.Language
}
