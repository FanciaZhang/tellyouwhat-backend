package audiostory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tellyouwhat/backend/internal/costcontrol"
	"github.com/tellyouwhat/backend/internal/journal/provider"
)

var sample = []string{"吃完饭，", "我们在门口等车。", "我们叫的车从对面掉头，", "直奔那辆豪车去了。", "还好，停住了。", "我心想，这要撞上，半个月就白干了。", "司机倒是淡定得很。"}

func simpleScript() provider.AudioScript {
	return provider.AudioScript{Voice: "刘飞", Delivery: "轻松", Scenes: []provider.AudioScene{{Ambience: "远处有车流", Lines: []provider.AudioLine{
		{Through: 2, Direction: "说得慢些"}, {Through: 4, Rewrite: "叫的车掉了个头，朝豪车开过去。", Direction: "语速渐快"}, {Through: 7, Direction: "带着笑意"},
	}}}}
}

func weights(phrases []string) []int {
	var result []int
	for _, p := range phrases {
		result = append(result, len([]rune(p)))
	}
	return result
}

func planned(phrases []string, raw provider.AudioScript) ([]take, error) {
	s, err := draft(phrases, raw)
	if err != nil {
		return nil, err
	}
	return plan(*s)
}

func confirm(s Script, phrases []string) Input {
	s.Segments = append([]Segment(nil), s.Segments...)
	for i := range s.Segments {
		p := &s.Segments[i]
		p.AlternateDirection, p.AlternateSound, p.AlternateAmbience = "", "", ""
	}
	return Input{Stage: "audio", Script: &s, Weights: weights(phrases)}
}

func runStory(ctx context.Context, e Engine, phrases []string, check func() error) (Result, error) {
	d, err := e.Generate(ctx, Input{Stage: "script", Phrases: phrases}, check)
	if err != nil {
		return Result{}, err
	}
	return e.Generate(ctx, confirm(*d.Script, phrases), check)
}

func TestSoundBelongsToOneSpokenLine(t *testing.T) {
	body := []string{"雨还在下。", "我推门进去。", "没有人敲窗。", "手机振了一下。"}
	scene := provider.AudioScene{Ambience: "远处的雨声", Lines: []provider.AudioLine{
		{Through: 1}, {Through: 2, Action: "我推门", Anchor: "推门", Sound: "门轴轻响"}, {Through: 3}, {Through: 4, Action: "手机振了一下", Anchor: "振", Sound: "一声低振"},
	}}
	script := provider.AudioScript{Voice: "刘飞", Delivery: "自然", Scenes: []provider.AudioScene{scene}}
	parts, err := planned(body, script)
	if err != nil || len(parts) != 1 {
		t.Fatal("missing audio story")
	}
	prompt := parts[0].prompt
	if strings.Count(prompt, "叠加音效") != 2 ||
		!strings.Contains(prompt, "读到 \"推门\" 的同时响起 \"门轴轻响\"，别等句尾）台词 \"我推门进去。\"") ||
		!strings.Contains(prompt, "读到 \"振\" 的同时响起 \"一声低振\"，别等句尾）台词 \"手机振了一下。\"") ||
		strings.Contains(prompt, "00:") || strings.Count(prompt, "[Background]") != 1 {
		t.Fatal("atmosphere or one-shot was duplicated or displaced")
	}
	script.Scenes[0].Lines[0].Anchor = "雨"
	script.Scenes[0].Lines[0].Action = "雨还在下"
	script.Scenes[0].Lines[0].Sound = strings.Repeat("雨", 161)
	if _, err := planned(body, script); !errors.Is(err, ErrIncomplete) {
		t.Fatal("unexpected oversized sound")
	}
}

func TestScriptPreservesCoverageAndBoundaries(t *testing.T) {
	s := simpleScript()
	takes, err := planned(sample, s)
	if err != nil || len(takes) != 1 {
		t.Fatal(err)
	}
	p := takes[0].prompt
	if !strings.Contains(p, "我们在门口等车。") || !strings.Contains(p, "叫的车掉了个头") || strings.Contains(p, "我们叫的车从对面") || !strings.Contains(p, "司机倒是淡定得很。") {
		t.Fatal("unfaithful prompt")
	}
	for _, n := range []int{0, 4, 6, 8} {
		s.Scenes[0].Lines[2].Through = n
		if _, err := planned(sample, s); !errors.Is(err, ErrIncomplete) {
			t.Fatal("accepted missing or duplicate source")
		}
	}
	s = provider.AudioScript{Voice: "小何", Delivery: "平静"}
	var text []string
	for i := 1; i <= 44; i++ {
		text = append(text, strings.Repeat("雨", 90))
		s.Scenes = append(s.Scenes, provider.AudioScene{Ambience: "下雨", Lines: []provider.AudioLine{{Through: i, Direction: "自然"}}})
	}
	takes, err = planned(text, s)
	if err != nil || len(takes) < 2 {
		t.Fatal("long story not split")
	}
	next := 0
	for _, part := range takes {
		if len([]rune(part.prompt)) > maxPrompt || part.speaker != takes[0].speaker || part.lines[0].start != next {
			t.Fatal("invalid take")
		}
		next = part.lines[len(part.lines)-1].end
	}
	if next != len(text) {
		t.Fatal("tail omitted")
	}
}

const sampleSRT = "1\r\n00:00:01,000 --> 00:00:04,000\r\n吃完饭，我们在门口等车。\r\n\r\n" +
	"2\n00:00:06,000 --> 00:00:10,000\n叫的车掉了个头，朝豪车开过去。\n\n" +
	"3\n00:00:11,500 --> 00:00:14,000\n还好，停住了。\n\n" +
	"4\n00:00:15,000 --> 00:00:21,000\n我心想，这要撞上，半个月就白干了。司机倒是淡定得很。\n"

func TestAlignmentUsesRecordedSpeechAndKeepsRewritesInTheirSource(t *testing.T) {
	parts, _ := planned(sample, simpleScript())
	cues, err := align(weights(sample), parts[0], &subtitles{srt: []byte(sampleSRT)}, 21500)
	if err != nil || len(cues) != 7 || cues[0].StartMS != 1000 || cues[2].StartMS != 6000 || cues[3].StartMS < 6500 || cues[4].StartMS != 11500 || cues[5].StartMS != 15000 {
		t.Fatalf("timing %v %v", cues, err)
	}
	for i, c := range cues {
		if c.Phrase != i {
			t.Fatal("source replaced or skipped")
		}
	}
	for _, bad := range []string{"", strings.ReplaceAll(sampleSRT, "淡定得很。", "淡定得。"), strings.ReplaceAll(sampleSRT, "司机倒是淡定得很。", ""), strings.ReplaceAll(sampleSRT, "还好，停住了。", "杯子摔碎了。"), strings.ReplaceAll(sampleSRT, "00:00:21", "00:00:28"), strings.ReplaceAll(sampleSRT, "00:00:06", "00:00:00")} {
		if _, err := align(weights(sample), parts[0], &subtitles{srt: []byte(bad)}, 21500); !errors.Is(err, ErrIncomplete) {
			t.Fatal("accepted bad subtitles")
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func reply(code int, b []byte) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewReader(b))}
}
func budget(t *testing.T) *costcontrol.Controller {
	t.Helper()
	control, err := costcontrol.New(costcontrol.NewMemoryStore(), costcontrol.Limits{MonthlyBudgetNanos: 100 * costcontrol.NanosPerCNY, MaxConcurrent: 1, LeaseDuration: 15 * time.Minute}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return control
}

func fakeMP3() []byte {
	frame := make([]byte, 417)
	copy(frame, []byte{0xff, 0xfb, 0x90, 0x64})
	return bytes.Repeat(frame, 824)
}

type fakeWriter struct{}

func (fakeWriter) WriteAudioScript(context.Context, provider.AudioManuscript) (provider.AudioScript, provider.Result, error) {
	return simpleScript(), provider.Result{}, nil
}

func TestSilentRemovedPassageDoesNotShiftFollowingWords(t *testing.T) {
	s := Script{VoiceID: Voices()[0].ID, Delivery: "自然", Segments: []Segment{
		{Through: 1, Text: "出发。"}, {Through: 2, Text: ""}, {Through: 3, Text: "到了。"},
	}}
	if err := s.validate([]int{3, 3, 3}, true); err != nil {
		t.Fatal(err)
	}
	parts, err := plan(s)
	if err != nil || len(parts) != 1 || len(parts[0].lines) != 2 || parts[0].lines[1].start != 2 {
		t.Fatal("unexpected range after removal")
	}
}

func TestRecordingUsesOnlyScopedEndpoint(t *testing.T) {
	posts := 0
	control := budget(t)
	audio, err := NewSeedAudio("synthetic", 1000, control, roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == "POST" {
			posts++
			if r.URL.String() != endpoint || r.Header.Get("Authorization") != "Bearer synthetic" {
				t.Fatal("authorization")
			}
			raw, _ := io.ReadAll(r.Body)
			var request map[string]any
			if err := json.Unmarshal(raw, &request); err != nil || request["watermark"] != false {
				t.Fatal("Seed Audio must explicitly disable the audible ending")
			}
			if !bytes.Contains(raw, []byte("speaker://zh_male_liufei_uranus_bigtts")) || !bytes.Contains(raw, []byte("subtitles.srt")) || !bytes.Contains(raw, []byte("subtitles.jsonl")) || !bytes.Contains(raw, []byte(AudioModel)) {
				t.Fatal("wrong model contract")
			}
			return reply(200, []byte(`{"content":{"audios":[{"url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/a"}],"subtitles":[{"url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/b","format":"srt"}]},"usage":{"duration_ms":22000}}`)), nil
		}
		if r.Header.Get("Authorization") != "" {
			t.Fatal("credential sent to object storage")
		}
		if r.URL.Path == "/a" {
			return reply(200, fakeMP3()), nil
		}
		return reply(200, []byte(sampleSRT)), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	engine := Engine{Writer: fakeWriter{}, Audio: audio}
	allow := func() error { return nil }
	r, err := runStory(context.Background(), engine, sample, allow)
	if err != nil || r.DurationMS < 21000 || len(r.Cues) != 7 || posts != 1 {
		t.Fatalf("recording %v", err)
	}
	if !bytes.Equal(r.Audio, fakeMP3()) {
		t.Fatal("single-take recording was altered")
	}
	if _, err = audio.download(context.Background(), "https://invalid.example/audio.mp3", 300); !errors.Is(err, ErrIncomplete) {
		t.Fatal("unexpected download host")
	}
	n := 0
	_, err = runStory(context.Background(), engine, sample, func() error {
		n++
		if n == 1 {
			return nil
		}
		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) || posts != 1 {
		t.Fatal("dispatched after cancellation")
	}
	for _, code := range []int{400, 429, 502} {
		audio.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
			return reply(code, []byte(`{"error":{"code":"InputTextSensitiveContentDetected","message":"private"}}`)), nil
		})
		_, err = runStory(context.Background(), engine, sample, allow)
		if err == nil || strings.Contains(err.Error(), "private") {
			t.Fatal("error body leaked")
		}
	}
}

func TestMergeFrameTimesAndTruncation(t *testing.T) {
	parts, _ := planned(sample, simpleScript())
	var r recording
	b := fakeMP3()
	for range 2 {
		if err := r.append(weights(sample), parts[0], b, &subtitles{srt: []byte(sampleSRT)}, false); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.result.Audio) != 2*len(b) || r.result.Cues[7].StartMS != 1000+824*1152*1000/44100 {
		t.Fatal("wrong segment offset")
	}
	for _, bad := range [][]byte{b[:len(b)-1], []byte("not audio"), []byte("ID3\x04\x00\x00\x01\x00\x00\x01")} {
		if _, err := parseMP3(bad); !errors.Is(err, ErrIncomplete) {
			t.Fatal("accepted corrupt data")
		}
	}
}

// Use explicitly provisioned Journal-development keys only. No fallback to a
// personal account, another project or the live journal library.
func TestLiveAudioStory(t *testing.T) {
	if os.Getenv("JOURNAL_LIVE_AUDIO_STORY") != "1" {
		t.Skip("requires opt-in and isolated project credentials")
	}
	key, model := os.Getenv("JOURNAL_ARK_API_KEY"), os.Getenv("JOURNAL_ARK_PRO_MODEL_ID")
	if key == "" || model == "" {
		t.Fatal("missing script configuration")
	}
	writer := provider.New(provider.Config{BaseURL: "https://ark.cn-beijing.volces.com/api/v3", APIKey: key, ProModel: model}, nil)
	audio, err := NewSeedAudio(os.Getenv("JOURNAL_AUDIO_STORY_API_KEY"), 1, budget(t), nil)
	if err != nil {
		t.Fatal("missing audio configuration")
	}
	engine := Engine{Writer: writer, Audio: audio}
	result, err := runStory(context.Background(), engine, sample, func() error { return nil })
	if err != nil {
		t.Fatalf("audio story failed: %v", err)
	}
	if len(result.Audio) == 0 || len(result.Cues) < 1 || result.DurationMS < 3500 {
		t.Fatal("invalid recording")
	}
	t.Logf("audio duration=%d bytes=%d cues=%d", result.DurationMS, len(result.Audio), len(result.Cues))
	if dir := os.Getenv("JOURNAL_AUDIO_STORY_EVIDENCE"); dir != "" {
		data, _ := json.Marshal(result)
		for name, b := range map[string][]byte{"synthetic.mp3": result.Audio, "synthetic.json": data} {
			f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				t.Fatal("evidence destination unavailable")
			}
			if _, err = f.Write(b); err != nil {
				t.Fatal("evidence write failed")
			}
			if err = f.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}
