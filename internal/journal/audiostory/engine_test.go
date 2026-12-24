package audiostory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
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
	s, err := draft(Input{Phrases: phrases}, raw)
	if err != nil {
		return nil, err
	}
	return plan(*s, true, true)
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
	if strings.Count(prompt, "[Sound Effect]") != 2 ||
		!strings.Contains(prompt, `台词 "我推门进去。"  [Sound Effect] 随"推门"同步叠入"门轴轻响"。`) ||
		!strings.Contains(prompt, `台词 "手机振了一下。"  [Sound Effect] 随"振"同步叠入"一声低振"。`) ||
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

func TestNarrationAndSceneVoicesStaySeparate(t *testing.T) {
	body := []string{"我推开小酒馆的门。", "他笑了。", "怎么是他？"}
	scene := provider.AudioScene{Ambience: "木吉他纯音乐和远处的谈笑声", Lines: []provider.AudioLine{
		{Through: 1, Action: "推开", Anchor: "推开", Sound: "门轴轻响，近处碰杯"},
		{Through: 2, Action: "他笑了", Anchor: "笑", Sound: "侧后方男声低笑", AlternateSound: "短促的笑声"},
		{Through: 3, Direction: "停半拍，疑惑地挑起尾音"},
	}}
	script, err := draft(Input{Phrases: body}, provider.AudioScript{Voice: "小何", Delivery: "自然", Scenes: []provider.AudioScene{scene}})
	if err != nil {
		t.Fatal(err)
	}
	approved := confirm(*script, body)
	parts, err := plan(*approved.Script, true, true)
	if err != nil || len(parts) != 1 {
		t.Fatalf("cannot plan scene: %v", err)
	}
	prompt := parts[0].prompt
	if strings.Count(prompt, scene.Ambience) != 1 || strings.Count(prompt, "[Sound Effect]") != 2 ||
		!strings.Contains(prompt, `台词 "他笑了。"  [Sound Effect] 随"笑"同步叠入"侧后方男声低笑"`) ||
		!strings.Contains(prompt, `语气 "停半拍，疑惑地挑起尾音"）台词 "怎么是他？"`) ||
		strings.Contains(prompt, scene.Lines[1].AlternateSound) {
		t.Fatal("scene, foreground reaction or narration direction was misplaced")
	}
}

func TestRewrittenNarrationKeepsSceneVoicesOnSharedWords(t *testing.T) {
	body := []string{"重逢那晚，", "我们拥在一起好久好久。"}
	reaction := "我长长呼出一口气，肩头传来她带着鼻音的轻笑"
	line := provider.AudioLine{Through: 2, Rewrite: "我们拥在一起好一会儿。", Direction: "放轻尾音",
		Action: "我们拥在一起", Anchor: "拥在一起", Sound: reaction}
	raw := provider.AudioScript{Voice: "小何", Delivery: "平静", Scenes: []provider.AudioScene{
		{Ambience: "窗外有远处的车流", Lines: []provider.AudioLine{{Through: 1}, line}},
	}}
	parts, err := planned(body, raw)
	if err != nil || len(parts) != 1 {
		t.Fatalf("could not plan rewritten scene: %v", err)
	}
	prompt := parts[0].prompt
	if !strings.Contains(prompt, `台词 "重逢那晚，我们拥在一起好一会儿。"`) ||
		!strings.Contains(prompt, `随"拥在一起"同步叠入"`+reaction+`"。旁白连读。`) ||
		strings.Count(prompt, reaction) != 1 || strings.Contains(prompt, "好久好久") {
		t.Fatal("scene voices interrupted or replaced the rewritten narration")
	}
	// A rewrite cannot manufacture an event or leave a dangling cue.
	raw.Scenes[0].Lines[1].Rewrite = "我们相处了一会儿。"
	parts, err = planned(body, raw)
	if err != nil || len(parts) != 1 || strings.Contains(parts[0].prompt, reaction) {
		t.Fatal("kept an effect whose anchor was no longer spoken")
	}
}

func TestShortEffectsNeverSeparateWordsOrClauses(t *testing.T) {
	body := []string{"我把大闸蟹掰开，", "蘸了一点醋。", "味道真好。"}
	raw := provider.AudioScript{Voice: "小何", Delivery: "自然", Scenes: []provider.AudioScene{{Lines: []provider.AudioLine{
		{Through: 1, Action: "掰开", Anchor: "掰", Sound: "蟹壳啪一声裂开", Direction: "句尾停一下，等壳响完再接"},
		{Through: 2, Action: "蘸了", Anchor: "蘸了", Sound: "碟沿轻碰", Direction: "带着笑意"},
		{Through: 3, Direction: "满足地叹口气"},
	}}}}
	parts, err := planned(body, raw)
	if err != nil || len(parts) != 1 {
		t.Fatal(err)
	}
	lines := parts[0].lines
	if len(lines) != 3 || lines[0].anchor != "掰开" || lines[1].start != 1 {
		t.Fatal("changed the original cue ranges or split a verb")
	}
	p := parts[0].prompt
	if !strings.Contains(p, `台词 "我把大闸蟹掰开，蘸了一点醋。"  [Sound Effect] 第1分句随"掰开"同步叠入"蟹壳啪一声裂开"。旁白连读。`) ||
		!strings.Contains(p, `第2分句随"蘸了"同步叠入"碟沿轻碰"。旁白连读。`) ||
		strings.Contains(p, "读完整句后才等此声结束") || strings.Contains(p, "等壳响完") || strings.Count(p, "[Sound Effect]") != 2 {
		t.Fatal("ordinary effects interrupted the narration")
	}
}

func TestLegacyMidWordWaitIsIgnoredWithoutLosingExpression(t *testing.T) {
	l := line{words: "把包装拆开了。", anchor: "拆开", sound: "纸张撕裂声", direction: "语气轻快，‘拆’字后停一下，等纸声响完再接，末尾带笑"}
	p := compile("自然", []line{l}, true, true)
	if strings.Contains(p, "‘拆’") || strings.Contains(p, "等纸声") || !strings.Contains(p, "语气轻快，末尾带笑") || !strings.Contains(p, l.sound) || !strings.Contains(p, l.words) {
		t.Fatal("conflicting old direction or lost performance")
	}
	l.direction = "犹豫地停一下，等车时放低声音"
	if l.narrationDirection(false) != l.direction || l.waitsForSound() {
		t.Fatal("non-sound pause changed")
	}
}

func TestOnlyAnExplicitSentenceBreakCanWaitForAnExistingSound(t *testing.T) {
	for _, tc := range []struct {
		words, direction, sound string
		wait                    bool
	}{
		{"他敲门。", "句末等最后一下敲完再接", "三下敲门", true},
		{"“听！”", "句尾稍停，等信号声落下", "信号声", true},
		{"他敲门，", "句末等敲完再接", "三下敲门", false},
		{"他敲门。", "句末不用等声音", "三下敲门", false},
		{"他敲门。", "句尾停一下，等敲完再接", "", false},
		{"他敲门。", "读到敲字等一下", "三下敲门", false},
	} {
		l := line{words: tc.words, direction: tc.direction, sound: tc.sound}
		if l.waitsForSound() != tc.wait {
			t.Errorf("incorrect timing for %+v", tc)
		}
	}
}

func TestSoundCanFinishInAPauseBeforeTheNextScene(t *testing.T) {
	body := []string{"我走进了楼道。", "大门关上了。", "四周突然静了。"}
	raw := provider.AudioScript{Voice: "小何", Delivery: "从轻快到迟疑", Scenes: []provider.AudioScene{
		{Title: "入楼", Ambience: "街上车流呼啸", Lines: []provider.AudioLine{
			{Through: 1, Direction: "自然连读", Action: "走进了楼道", Anchor: "走进", Sound: "脚步有了回声"},
			{Through: 2, Direction: "句尾停一下，等门锁扣紧再接", Action: "关上了", Anchor: "关上", Sound: "门锁咔哒扣紧"},
		}},
		{Title: "静处", Lines: []provider.AudioLine{{Through: 3, Direction: "开口放轻"}}},
	}}
	parts, err := planned(body, raw)
	if err != nil || len(parts) != 1 {
		t.Fatalf("cannot plan pause: %v", err)
	}
	prompt := parts[0].prompt
	if strings.Count(prompt, "读完整句后才等此声结束") != 1 {
		t.Fatal("only the explicitly directed sentence break may hold the narrator")
	}
	rest := prompt
	for _, want := range []string{"街上车流呼啸", "自然连读", body[0], "脚步有了回声",
		"句尾停一下，等门锁扣紧再接", body[1], "门锁咔哒扣紧", "安静，无背景声", "开口放轻", body[2]} {
		var found bool
		_, rest, found = strings.Cut(rest, want)
		if !found || strings.Contains(rest, want) {
			t.Fatalf("missing, repeated or misplaced %q", want)
		}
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
	parts, err := plan(s, true, true)
	if err != nil || len(parts) != 1 || len(parts[0].lines) != 2 || parts[0].lines[1].start != 2 {
		t.Fatal("unexpected range after removal")
	}
}

func TestAudioEngineUsesDedicatedCredentialAndBudgetForScript(t *testing.T) {
	price := costcontrol.TokenPrice{InputNanosPerMillionTokens: 1, OutputNanosPerMillionTokens: 1}
	control := budget(t)
	calls := 0
	transport := roundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		var request struct{ Model string }
		if r.Method != "POST" || r.URL.String() != arkBase+"/responses" ||
			r.Header.Get("Authorization") != "Bearer story-only" ||
			json.NewDecoder(r.Body).Decode(&request) != nil || request.Model != provider.AudioScriptModel {
			t.Fatal("unexpected script route")
		}
		draft, _ := json.Marshal(simpleScript())
		block := map[string]string{"type": "output_text", "text": string(draft)}
		body, _ := json.Marshal(map[string]any{"model": request.Model, "status": "completed",
			"output": []any{map[string]any{"content": []any{block}}},
			"usage":  map[string]int{"input_tokens": 12, "output_tokens": 42}})
		return reply(200, body), nil
	})
	engine, err := NewEngine("story-only", 1000, price, control, transport)
	if err != nil {
		t.Fatal(err)
	}
	in := Input{Stage: "script", Phrases: sample}
	allow := func() error { return nil }
	result, err := engine.Generate(t.Context(), in, allow)
	if err != nil || calls != 1 || result.Script == nil || len(result.Audio) > 0 {
		t.Fatalf("script generation calls=%d err=%v", calls, err)
	}
	// Exhaust the single concurrency slot. A raw client would send another request.
	lease, err := control.Reserve(t.Context(), "journal", provider.AudioScriptOperation, "ark", 1)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Finish(t.Context(), 0, true, costcontrol.Outcome{})
	if _, err = engine.Generate(t.Context(), in, allow); !errors.Is(err, costcontrol.ErrConcurrencyExceeded) || calls != 1 {
		t.Fatalf("script bypassed budget, calls=%d err=%v", calls, err)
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

func TestRenderRestrictionRetriesAtMostThreeAttempts(t *testing.T) {
	confirmed := confirm(*func() *Script {
		s, err := draft(Input{Phrases: sample}, simpleScript())
		if err != nil {
			t.Fatal(err)
		}
		return s
	}(), sample)
	allow := func() error { return nil }

	for _, recoverAt := range []int{2, 3} {
		t.Run(fmt.Sprintf("recover-%d", recoverAt), func(t *testing.T) {
			posts, checks := 0, 0
			audio, err := NewSeedAudio("synthetic", 1000, budget(t), roundTrip(func(r *http.Request) (*http.Response, error) {
				if r.Method == "POST" {
					posts++
					if posts < recoverAt {
						return reply(400, []byte(`{"error":{"code":"OutputAudioSensitiveContentDetected","message":"private"}}`)), nil
					}
					return reply(200, []byte(`{"content":{"audios":[{"url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/a"}],"subtitles":[{"format":"srt","url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/b"}]},"usage":{"duration_ms":21500}}`)), nil
				}
				if r.URL.Path == "/a" {
					return reply(200, fakeMP3()), nil
				}
				return reply(200, []byte(sampleSRT)), nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			result, err := (Engine{Audio: audio}).Generate(t.Context(), confirmed, func() error { checks++; return nil })
			if err != nil || posts != recoverAt || checks != recoverAt || result.DurationMS < 21000 || len(result.Cues) != 7 {
				t.Fatalf("recover at %d: posts=%d checks=%d err=%v", recoverAt, posts, checks, err)
			}
		})
	}

	t.Run("exhausted-and-cancelled", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			cancelOn  int
			wantPosts int
			wantCheck int
			wantErr   error
		}{
			{"exhausted", 0, 3, 3, ErrRestricted},
			{"cancelled", 2, 1, 2, context.Canceled},
			{"revoked", 4, 1, 2, ErrUnavailable},
		} {
			t.Run(tc.name, func(t *testing.T) {
				posts, checks := 0, 0
				audio, err := NewSeedAudio("synthetic", 1000, budget(t), roundTrip(func(r *http.Request) (*http.Response, error) {
					if r.Method != "POST" {
						t.Fatal("unexpected download after restriction")
					}
					posts++
					return reply(400, []byte(`{"error":{"code":"OutputAudioSensitiveContentDetected","message":"private"}}`)), nil
				}))
				if err != nil {
					t.Fatal(err)
				}
				_, err = (Engine{Audio: audio}).Generate(t.Context(), confirmed, func() error {
					checks++
					if tc.cancelOn != 0 && checks == tc.cancelOn {
						return context.Canceled
					}
					if tc.cancelOn == 4 && checks == 2 {
						return ErrUnavailable
					}
					return nil
				})
				if !errors.Is(err, tc.wantErr) || posts != tc.wantPosts || checks != tc.wantCheck || strings.Contains(err.Error(), "private") {
					t.Fatalf("posts=%d checks=%d err=%v", posts, checks, err)
				}
			})
		}
	})

	t.Run("non-restriction-is-not-retried", func(t *testing.T) {
		for _, status := range []int{400, 429, 502} {
			posts := 0
			audio, err := NewSeedAudio("synthetic", 1000, budget(t), roundTrip(func(r *http.Request) (*http.Response, error) {
				posts++
				code := "internal_error"
				if status == 400 {
					code = "InvalidParameter"
				}
				return reply(status, []byte(`{"error":{"code":"`+code+`"}}`)), nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			_, err = (Engine{Audio: audio}).Generate(t.Context(), confirmed, allow)
			if err == nil || errors.Is(err, ErrRestricted) || posts != 1 {
				t.Fatalf("status=%d posts=%d err=%v", status, posts, err)
			}
		}
	})
}

// Use explicitly provisioned Journal-development keys only. No fallback to a
// personal account, another project or the live journal library.
func liveEngine(t *testing.T, optIn string) Engine {
	t.Helper()
	if os.Getenv(optIn) != "1" {
		t.Skip("requires opt-in and isolated project credentials")
	}
	price := costcontrol.TokenPrice{InputNanosPerMillionTokens: 1, OutputNanosPerMillionTokens: 1}
	engine, err := NewEngine(os.Getenv("JOURNAL_AUDIO_STORY_API_KEY"), 1, price, budget(t), nil)
	if err != nil {
		t.Fatal("missing audio story configuration")
	}
	return engine
}

// Inspect only the reviewable script. No audio rendering.
func TestLiveScriptSoundDesign(t *testing.T) {
	engine := liveEngine(t, "JOURNAL_LIVE_AUDIO_STORY")
	for _, tc := range []struct {
		name    string
		phrases []string
		first   string
		second  string
	}{
		{"approach", []string{"坏人过来了，", "手里拿着枪。", "他没有开枪。"}, "步|鞋", "上膛|枪机|拉栓|枪栓|滑套[^。；]{0,10}(拉动|一拉一回|回弹|往复)"},
		{"keys", []string{"我下楼忘带钥匙，", "上楼去取了。"}, "步|鞋|梯|门|台阶", "钥匙|金属|叮当|叮铛"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := Input{Stage: "script", Phrases: tc.phrases, Paragraphs: []provider.AudioParagraph{{Through: len(tc.phrases)}}}
			result, err := engine.Generate(t.Context(), in, func() error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			segments := result.Script.Segments
			var spoken strings.Builder
			shot := regexp.MustCompile("枪响|枪声|射击|击发")
			for i, s := range segments {
				spoken.WriteString(s.Text)
				t.Logf("through=%d anchor=%q sound=%q", s.Through, s.Anchor, s.Sound)
				if shot.MatchString(s.Sound+s.AlternateSound+s.Ambience+s.AlternateAmbience) || (i >= 2 && s.Sound != "") {
					t.Error("unexpected cue for an unrealized event")
				}
			}
			if spoken.String() != strings.Join(tc.phrases, "") {
				t.Error("changed the narration")
			}
			if len(segments) < 2 || segments[0].Through != 1 {
				t.Fatal("merged distinct actions")
			}
			for i, pattern := range []string{tc.first, tc.second} {
				if !regexp.MustCompile(pattern).MatchString(segments[i].Sound) {
					t.Errorf("missing foreground cue in segment %d", i+1)
				}
			}
		})
	}
}

func TestLiveAudioStory(t *testing.T) {
	engine := liveEngine(t, "JOURNAL_LIVE_AUDIO_STORY")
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
