package audiostory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tellyouwhat/backend/internal/costcontrol"
	"github.com/tellyouwhat/backend/internal/journal/provider"
)

const arkBase = "https://ark.cn-beijing.volces.com/api/v3"
const endpoint = arkBase + "/contents/generations"

type Engine struct {
	Writer provider.AudioScriptWriter
	Audio  *SeedAudio
}

// Both stages use the dedicated Journal audio project credential. Keep
// script token reservations separate from Seed Audio duration charges.
func NewEngine(key string, nanosPerSecond int64, tokens costcontrol.TokenPrice, controller *costcontrol.Controller, transport http.RoundTripper) (Engine, error) {
	if !tokens.Valid() {
		return Engine{}, ErrInvalid
	}
	audio, err := NewSeedAudio(key, nanosPerSecond, controller, transport)
	if err != nil {
		return Engine{}, err
	}
	writer := provider.New(provider.Config{BaseURL: arkBase, APIKey: key}, audio.client)
	return Engine{Writer: provider.NewBudgetedClient(writer, controller, "journal", tokens), Audio: audio}, nil
}

func (e Engine) Generate(ctx context.Context, in Input, authorize func() error) (Result, error) {
	if err := in.Validate(); err != nil {
		return Result{}, err
	}
	if in.Stage == "script" {
		return e.write(ctx, in, authorize)
	}
	parts, err := plan(*in.Script, !in.HasPrevious, !in.HasNext)
	if err != nil {
		return Result{}, err
	}
	var track recording
	for len(parts) > 0 {
		part := parts[0]
		parts = parts[1:]
		if err := authorize(); err != nil {
			return Result{}, err
		}
		mp3, subs, err := e.Audio.render(ctx, part)
		if err == nil {
			err = track.append(in.Weights, part, mp3, subs, track.samples == 0 && len(parts) == 0)
		}
		if errors.Is(err, errTakeLimit) {
			pair := splitTake(part, in.Weights, in.Script.Delivery, !in.HasPrevious && track.samples == 0, !in.HasNext && len(parts) == 0)
			if len(pair) == 0 {
				return Result{}, ErrIncomplete
			}
			parts = append(pair, parts...)
			continue
		}
		if err != nil {
			return Result{}, err
		}
	}
	if track.untimedReason != "" {
		// One fixed reason per batch. Never log provider errors, links or text.
		slog.Info("journal audio recording without cues", "reason", track.untimedReason)
	}
	return track.result, nil
}

type SeedAudio struct {
	key            string
	client         *http.Client
	budget         *costcontrol.Controller
	nanosPerSecond int64
}

func NewSeedAudio(key string, price int64, controller *costcontrol.Controller, transport http.RoundTripper) (*SeedAudio, error) {
	if key == "" || len(key) > 4096 || strings.IndexFunc(key, func(r rune) bool { return r < 33 || r > 126 }) >= 0 || controller == nil || price <= 0 || price > costcontrol.NanosPerCNY {
		return nil, ErrInvalid
	}
	return &SeedAudio{key: key, budget: controller, nanosPerSecond: price, client: &http.Client{
		Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

type audioResponse struct {
	Content struct {
		Audios    []struct{ URL string } `json:"audios"`
		Subtitles json.RawMessage        `json:"subtitles"`
	} `json:"content"`
	Usage struct {
		DurationMS int `json:"duration_ms"`
	} `json:"usage"`
	Error struct{ Code string } `json:"error"`
}

func readBounded(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || len(b) < 1 || int64(len(b)) > limit {
		return nil, ErrIncomplete
	}
	return b, nil
}

func (a *SeedAudio) download(ctx context.Context, raw string, limit int64) ([]byte, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Host != "ark-acg-cn-beijing.tos-cn-beijing.volces.com" {
		return nil, ErrIncomplete
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, ErrIncomplete
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, ErrUnavailable
	}
	return readBounded(resp.Body, limit)
}

func (a *SeedAudio) render(parent context.Context, t take) (mp3 []byte, subs *subtitles, err error) {
	ctx, cancel := context.WithTimeout(parent, 8*time.Minute)
	defer cancel()
	request := map[string]any{
		"model": AudioModel,
		"content": []any{
			map[string]any{"type": "audio_url", "audio_url": map[string]string{"url": "speaker://" + t.speaker}, "role": "reference_audio"},
			map[string]string{"type": "text", "text": t.prompt},
		},
		"include": []string{"subtitles.jsonl", "subtitles.srt"}, "output_format": "mp3", "audio_config": map[string]int{"sample_rate": 44100},
		"watermark": false, // Seed Audio otherwise appends an audible rhythm when enabled.
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return nil, nil, ErrInvalid
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, nil, ErrInvalid
	}
	req.Header.Set("Authorization", "Bearer "+a.key)
	req.Header.Set("Content-Type", "application/json")
	if err = ctx.Err(); err != nil {
		return nil, nil, err
	}
	lease, err := a.budget.Reserve(ctx, "journal", Operation, "ark_audio", a.nanosPerSecond*360)
	if err != nil {
		return nil, nil, err
	}
	var result audioResponse
	defer func() {
		settle, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
		ms := result.Usage.DurationMS
		known := ms > 0 && ms <= 360000
		var used int64
		if known {
			used = (int64(ms)*a.nanosPerSecond + 999) / 1000
		}
		if e := lease.Finish(settle, used, known, costcontrol.Outcome{Model: AudioModel, Cancelled: costcontrol.IsCancellation(ctx, err), Success: err == nil}); e != nil {
			slog.Error("journal audio settlement failed")
		}
	}()
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, nil, ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusRequestEntityTooLarge {
		return nil, nil, errTakeLimit
	}
	raw, err := readBounded(resp.Body, 256<<10)
	if err != nil || json.Unmarshal(raw, &result) != nil {
		return nil, nil, ErrUnavailable
	}
	if strings.Contains(result.Error.Code, "SensitiveContent") || strings.Contains(result.Error.Code, "ContentFilter") {
		return nil, nil, ErrRestricted
	}
	if resp.StatusCode != http.StatusOK {
		if (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity) && provider.IsLengthCode(result.Error.Code) {
			return nil, nil, errTakeLimit
		}
		if resp.StatusCode == 429 {
			return nil, nil, ErrBusy
		}
		return nil, nil, ErrUnavailable
	}
	if len(result.Content.Audios) != 1 {
		return nil, nil, ErrIncomplete
	}
	mp3, err = a.download(ctx, result.Content.Audios[0].URL, 16<<20)
	if err != nil {
		return nil, nil, err
	}
	subs = a.downloadSubtitles(ctx, result.Content.Subtitles)
	if err := parent.Err(); err != nil {
		return nil, nil, err
	}
	return mp3, subs, nil
}

// Decode optional metadata separately so a malformed file cannot invalidate
// the paid recording or the other format. Keep the same download bounds.
func (a *SeedAudio) downloadSubtitles(ctx context.Context, raw json.RawMessage) *subtitles {
	var files []json.RawMessage
	if len(raw) == 0 {
		return nil
	}
	if json.Unmarshal(raw, &files) != nil || len(files) > 2 {
		return &subtitles{}
	}
	if len(files) == 0 {
		return nil
	}
	var subs subtitles
	for _, rawFile := range files {
		var file struct{ Format, URL string }
		if ctx.Err() != nil || json.Unmarshal(rawFile, &file) != nil {
			continue
		}
		// A stalled file must leave time for the other format and later takes.
		call, cancel := context.WithTimeout(ctx, 10*time.Second)
		switch strings.ToLower(file.Format) {
		case "jsonl":
			if subs.jsonl == nil {
				subs.jsonl, _ = a.download(call, file.URL, 1<<20)
			}
		case "srt":
			if subs.srt == nil {
				subs.srt, _ = a.download(call, file.URL, 256<<10)
			}
		}
		cancel()
	}
	return &subs
}
