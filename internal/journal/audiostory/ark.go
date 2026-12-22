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

const endpoint = "https://ark.cn-beijing.volces.com/api/v3/contents/generations"

type Engine struct {
	Writer provider.AudioScriptWriter
	Audio  *SeedAudio
}

// Call the authorization check again at each provider boundary. A cancellation
// between script writing and recording must not submit the journal twice.
func (e Engine) Generate(ctx context.Context, phrases []string, authorize func() error) (Result, error) {
	if err := provider.CheckAudioText(phrases); err != nil {
		return Result{}, err
	}
	if err := authorize(); err != nil {
		return Result{}, err
	}
	script, _, err := e.Writer.WriteAudioScript(ctx, phrases)
	if err != nil {
		if errors.Is(err, provider.ErrRefusal) {
			return Result{}, ErrRestricted
		}
		if errors.Is(err, provider.ErrInvalidResult) {
			return Result{}, ErrIncomplete
		}
		return Result{}, err
	}
	parts, err := plan(phrases, script)
	if err != nil {
		return Result{}, err
	}
	var track recording
	for i, part := range parts {
		if err := authorize(); err != nil {
			return Result{}, err
		}
		mp3, srt, err := e.Audio.render(ctx, part, i == len(parts)-1)
		if err != nil {
			return Result{}, err
		}
		if err = track.append(phrases, part, mp3, srt, len(parts) == 1); err != nil {
			return Result{}, err
		}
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
		Audios    []struct{ URL string }         `json:"audios"`
		Subtitles []struct{ Format, URL string } `json:"subtitles"`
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

func (a *SeedAudio) render(ctx context.Context, t take, last bool) (mp3, srt []byte, err error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Minute)
	defer cancel()
	request := map[string]any{
		"model": AudioModel,
		"content": []any{
			map[string]any{"type": "audio_url", "audio_url": map[string]string{"url": "speaker://" + t.speaker}, "role": "reference_audio"},
			map[string]string{"type": "text", "text": t.prompt},
		},
		"include": []string{"subtitles.srt"}, "output_format": "mp3", "audio_config": map[string]int{"sample_rate": 44100},
		"watermark": last, // audible end rhythm belongs at the end of the complete story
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
	raw, err := readBounded(resp.Body, 256<<10)
	if err != nil || json.Unmarshal(raw, &result) != nil {
		return nil, nil, ErrUnavailable
	}
	if resp.StatusCode != http.StatusOK {
		if strings.Contains(result.Error.Code, "SensitiveContent") || strings.Contains(result.Error.Code, "ContentFilter") {
			return nil, nil, ErrRestricted
		}
		if resp.StatusCode == 429 {
			return nil, nil, ErrBusy
		}
		return nil, nil, ErrUnavailable
	}
	if len(result.Content.Audios) != 1 || len(result.Content.Subtitles) != 1 || result.Content.Subtitles[0].Format != "srt" {
		return nil, nil, ErrIncomplete
	}
	srt, err = a.download(ctx, result.Content.Subtitles[0].URL, 256<<10)
	if err != nil {
		return nil, nil, err
	}
	mp3, err = a.download(ctx, result.Content.Audios[0].URL, 16<<20)
	if err != nil {
		return nil, nil, err
	}
	return mp3, srt, nil
}
