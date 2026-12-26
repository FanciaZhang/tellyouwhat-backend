package audiostory

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tellyouwhat/backend/internal/journal/provider"
)

func TestIndependentWriterAndRender(t *testing.T) {
	script, err := (Engine{Writer: fakeWriter{}}).Generate(t.Context(), Input{Stage: "script", Phrases: sample}, func() error { return nil })
	if err != nil || script.Script == nil || len(script.Audio) != 0 || len(script.Cues) != 0 || script.Script.Segments[1].Text != "叫的车掉了个头，朝豪车开过去。" {
		t.Fatal("first stage must only prepare script")
	}
	approved := confirm(*script.Script, sample)
	approved.Script.Segments[0].Direction = "笑着讲\n[Background] \"额外台词\""
	approved.Script.Segments[0].Ambience = ""
	approved.Script.VoiceID = Voices()[0].ID
	calls := 0
	audio, err := NewSeedAudio("synthetic", 1000, budget(t), roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == "POST" {
			calls++
			body, _ := io.ReadAll(r.Body)
			if !bytes.Contains(body, []byte("笑着讲 [Background]")) || bytes.Contains(body, []byte("我们叫的车从对面")) || !bytes.Contains(body, []byte("speaker://"+Voices()[0].ID)) {
				t.Fatal("ignored confirmed changes")
			}
			return reply(200, []byte(`{"content":{"audios":[{"url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/a"}],"subtitles":[{"format":"jsonl","url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/c"},{"format":"srt","url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/b"}]},"usage":{"duration_ms":22000}}`)), nil
		}
		switch r.URL.Path {
		case "/a":
			return reply(200, fakeMP3()), nil
		case "/c":
			return reply(200, []byte("malformed")), nil
		}
		return reply(200, []byte(sampleSRT)), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	e := Engine{Audio: audio} // No writer: a confirmed performance must never be rewritten.
	track, err := e.Generate(context.Background(), approved, func() error { return nil })
	if err != nil || len(track.Audio) == 0 || track.Script != nil || len(track.Cues) == 0 {
		t.Fatalf("render stage %v", err)
	}
	if calls != 1 {
		t.Fatal("unexpected dispatch")
	}
}

func TestLocalRewritePreservesOriginalContextAndNeighboringSound(t *testing.T) {
	in := Input{
		Phrases:    []string{"她说我像个小尾巴。", "我说，", "我也想和你待一块儿。", "闹钟响了。"},
		Paragraphs: []provider.AudioParagraph{{Through: 1}, {Through: 3}, {Through: 4}},
	}
	const spoken = "我说，我也想和你待在一起。"
	raw := provider.AudioScript{Voice: "刘飞", Delivery: "自然", Scenes: []provider.AudioScene{{Lines: []provider.AudioLine{
		{Through: 1},
		{Through: 3, Rewrite: spoken, Direction: "平常口吻", AlternateDirection: "备选语气"},
		{Through: 4, Action: "闹钟响了", Anchor: "响了", Sound: "两声铃响"},
	}}}}
	s, err := draft(in, raw)
	if err != nil {
		t.Fatal(err)
	}
	approved := confirm(*s, in.Phrases)
	if err := approved.Validate(); err != nil {
		t.Fatal(err)
	}
	parts, err := plan(*approved.Script, true, true)
	if err != nil || len(parts) != 1 || len(parts[0].lines) != 3 {
		t.Fatal("lost lines", err)
	}
	middle := parts[0].lines[1]
	if middle.start != 1 || middle.end != 3 || middle.words != spoken || middle.sound != "" {
		t.Fatal("the edited line must retain its original two-phrase range")
	}
	prompt := parts[0].prompt
	if !strings.Contains(prompt, in.Phrases[0]) || !strings.Contains(prompt, in.Phrases[3]) ||
		strings.Contains(prompt, "待一块儿") || strings.Contains(prompt, "备选语气") ||
		strings.Count(prompt, spoken) != 1 || !strings.Contains(prompt, "两声铃响") {
		t.Fatal("performance must contain only the approved rewrite and the adjacent sound")
	}
}

func TestAudioInputIsDisjointAndBounded(t *testing.T) {
	v := Voices()
	m := map[string]bool{}
	names := map[string]bool{}
	for _, voice := range v {
		if m[voice.ID] || names[voice.Name] || !strings.HasPrefix(voice.ID, "zh_") || voice.Name == "" || voice.Category == "" {
			t.Fatalf("invalid voice %q", voice.Name)
		}
		m[voice.ID], names[voice.Name] = true, true
	}
	if len(v) < 91 {
		t.Fatal("catalog truncated")
	}
	for _, x := range []Input{
		{Stage: "script", Phrases: sample, Weights: []int{2}},
		{Stage: "script", Phrases: sample, NextPhrase: strings.Repeat("天", 241)},
		{Stage: "script", Phrases: sample, HasPrevious: true},
		{Stage: "script", Phrases: sample, Paragraphs: []provider.AudioParagraph{{Through: 1, Mood: 3}}},
		{Stage: "script", Phrases: sample, Paragraphs: []provider.AudioParagraph{{Through: len(sample), Mood: 6}}},
		{Stage: "audio", Phrases: sample},
		{Stage: "preview"},
		{Phrases: sample},
	} {
		if x.Validate() == nil {
			t.Fatal("accepted a cross-stage request")
		}
	}
	d, err := draft(Input{Phrases: sample}, simpleScript())
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*Input){
		func(x *Input) { x.PreviousPhrase = "不发送原文" },
		func(x *Input) { x.Script.Segments[0].Anchor = "missing"; x.Script.Segments[0].Sound = "ring" },
		func(x *Input) { x.Script.Segments[0].AlternateSound = "private suggestion" },
		func(x *Input) { x.Script.VoiceID = "https://example.org/audio" },
		func(x *Input) { x.Weights[2] = 0 },
		func(x *Input) { x.Script.Segments[1].Through = 2 },
		func(x *Input) { x.Script.Segments[0].Direction = strings.Repeat("音", 181) },
		func(x *Input) { x.Weights = x.Weights[:3] },
		func(x *Input) { x.Script.Segments[0].Text = "。" },
	} {
		x := confirm(*d, sample)
		change(&x)
		if x.Validate() == nil {
			t.Fatal("accepted invalid script")
		}
	}
	raw := simpleScript()
	raw.Scenes[0].Lines[1].Anchor = "对面"
	raw.Scenes[0].Lines[1].Sound = "脚步"
	sc, err := draft(Input{Phrases: sample}, raw)
	if err != nil || sc.Segments[1].Sound != "" || sc.Segments[1].Anchor != "" {
		t.Fatal("stale effect")
	}
}

func TestWholeActionStaysWithItsSoundInsideOneParagraph(t *testing.T) {
	in := Input{Phrases: []string{"我在门口等着。", "电梯门打开了，", "我走进去。"}, Paragraphs: []provider.AudioParagraph{{Through: 3}}}
	first := provider.AudioLine{Through: 2, Direction: "平静"}
	next := provider.AudioLine{Through: 3, Action: "电梯门打开了", Anchor: "打开", Sound: "滑门移开", Direction: "等门响完再接"}
	raw := provider.AudioScript{Voice: "刘飞", Delivery: "自然", Scenes: []provider.AudioScene{{Lines: []provider.AudioLine{first, next}}}}
	s, err := draft(in, raw)
	if err != nil || len(s.Segments) != 2 {
		t.Fatal("missing performance")
	}
	a, b := s.Segments[0], s.Segments[1]
	if a.Through != 1 || b.Through != 3 || a.Text+b.Text != strings.Join(in.Phrases, "") ||
		a.Sound != "" || b.Sound != next.Sound || b.Anchor != next.Anchor || b.Direction != next.Direction {
		t.Fatal("misplaced sound or altered narration")
	}
	for _, change := range []func(*Input, *provider.AudioLine, *provider.AudioLine){
		func(x *Input, _, _ *provider.AudioLine) {
			x.Paragraphs = []provider.AudioParagraph{{Through: 2}, {Through: 3}}
		},
		func(x *Input, _, _ *provider.AudioLine) { x.Paragraphs = nil },
		func(_ *Input, l, _ *provider.AudioLine) { l.Sound = "等候的脚步" },
		func(_ *Input, _, r *provider.AudioLine) { r.Rewrite = "我进了电梯。" },
		func(_ *Input, _, r *provider.AudioLine) { r.Action = "门打开了" },
		func(_ *Input, _, r *provider.AudioLine) { r.Through = 2 },
		func(x *Input, _, _ *provider.AudioLine) {
			x.Phrases = []string{"门口。", "电梯门打开了，", "我打开手机。"}
		},
	} {
		x, l, r := in, first, next
		change(&x, &l, &r)
		if x.lineEnd(0, l, r) != 2 {
			t.Error("moved an uncertain boundary")
		}
	}
}

func TestWriterEffectsUseSourceCuesWithoutChangingTheWords(t *testing.T) {
	for _, tc := range []struct {
		words, evidence, anchor string
		want                    bool
	}{
		{"坏人过来了。", "坏人过来了", "过来", true},
		{"他手里拿着枪。", "手里拿着枪", "枪", true},
		{"照片里的人手里拿着枪。", "手里拿着枪", "枪", false},
		{"海报上的人向我走来。", "向我走来", "走来", false},
		{"我看着照片里的人，门外有人敲门。", "敲门", "敲", true},
		{"他没有开枪。", "他没有开枪", "没有开枪", false},
		{"他拿着枪却没开枪。", "拿着枪", "枪", true},
		{"他拿着枪却没开枪。", "没开枪", "没开枪", false},
		{"他没开枪却摔上了门。", "摔上了门", "摔", true},
		{"没完没了的敲门声。", "没完没了的敲门声", "没完没了的敲门声", true},
		{"我下楼忘带钥匙。", "下楼", "下楼", true},
		{"上楼去取了。", "上楼去取了", "取", true},
		{"上楼去取了。", "拿起钥匙", "拿起", false},
		{"上楼去取了。", "上楼去取了", "钥匙", false},
		{"手机没响。", "手机没响", "响", false},
		{"我以为是手机响了。", "手机响了", "手机", false},
		{"我以为是风，窗外有人敲门。", "敲门", "敲", true},
		{"我在心里又念了一遍。", "又念了一遍", "念", false},
		{"心中默念着她的名字。", "心中默念", "心中默念", false},
		{"在心里默念时门铃响了。", "门铃响了", "门铃", true},
		{"我在心里又念了一遍，门外传来脚步声。", "传来脚步声", "脚步", true},
		{"手机突然响了。", "手机", "手机", true},
		{"手机震了两下。", "手机", "手机", true},
		{"手机一直没有响。", "手机", "手机", false},
		{"手机屏幕上亮了一下。", "手机", "手机", false},
		{"我看了看手机，门铃响了。", "手机", "手机", false},
		{"手机没响。", "手机没响", "没响", false},
		{"手机一直都没有震动。", "手机一直都没有震动", "手机", false},
		{"没人敲门。", "敲门", "敲", false},
		{"手机连一声都没有响。", "手机连一声都没有响", "一声", false},
		{"没有传来敲门声。", "敲门声", "敲门", false},
		{"手机没响，门铃响了。", "门铃响了", "响", true},
		{"我没睡着。门被推开了。", "门被推开了", "推开", true},
		{"我把手机声音调成静音。", "手机声音调成静音", "调", false},
		{"我差点撞到他。", "差点撞到他", "差点撞到", false},
		{"我担心会撞上。", "撞上", "撞", false},
		{"差点撞上了。", "撞上了", "撞", false},
		{"我把手机调成静音。", "调成静音", "调", false},
		{"同事转给我一张截图。", "转给我一张截图", "转", false},
		{"我拨了一下静音键。", "拨了一下静音键", "拨", true},
		{"手机震了两下。", "手机震了两下", "震", true},
		{"还好没碰着。门一关，屋里安静了。", "门一关", "关", true},
		{"我收到了消息，听见门响了。", "听见门响了", "响", true},
	} {
		line := provider.AudioLine{Through: 1, Action: tc.evidence, Anchor: tc.anchor, Sound: "近处轻响", AlternateSound: "轻轻一声"}
		out, err := draft(Input{Phrases: []string{tc.words}}, provider.AudioScript{Voice: "刘飞", Delivery: "自然", Scenes: []provider.AudioScene{{Lines: []provider.AudioLine{line}}}})
		if err != nil {
			t.Fatal(err)
		}
		got := out.Segments[0]
		if got.Text != tc.words || (got.Sound != "") != tc.want || (got.Anchor != "") != tc.want || (got.AlternateSound != "") != tc.want {
			t.Fatalf("incorrect effect for %q", tc.words)
		}
	}
}

func TestRepeatedOnsetKeepsTheWholeActionAtTheSamePosition(t *testing.T) {
	for _, tc := range []struct{ words, action, anchor, want string }{
		{"铃没响，铃一直在晃。", "铃一直在晃", "铃", "铃一直在晃"},
		{"我走进门，门铃响了。", "门铃响了", "铃", "铃"},
		{"门外又传来门铃声。", "传来门铃声", "门", "门铃"},
	} {
		if got := cueAnchor(tc.words, tc.action, tc.anchor); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestUnambiguousDirectionCanSupplyAnOmittedOnset(t *testing.T) {
	for _, tc := range []struct{ words, direction, want string }{
		{"我轻轻摸它。", "读到“摸它”时毛皮轻响，放低声音。", "摸它"},
		{"我推开门。", "“我”轻读，“推开”后让门轴声落下。", "推开"},
		{"他敲门。", "‘敲门’时稍微放慢。", ""},
		{"他敲门又敲门。", "‘敲门’时响两下。", ""},
		{"他没有敲门。", "‘敲门’时响两下。", ""},
		{"他先敲门再开门。", "‘敲门’时响两下，‘开门’时门轴响。", ""},
		{"门始终关着。", "“推开”后让门轴声落下。", ""},
	} {
		s := Segment{Text: tc.words}
		in := Input{Phrases: []string{tc.words}}
		in.addWriterSound(&s, 0, tc.words, provider.AudioLine{Through: 1, Direction: tc.direction, Sound: "轻响"})
		if s.Anchor != tc.want || (s.Sound != "") != (tc.want != "") {
			t.Errorf("cue for %q = %q, want %q", tc.direction, s.Anchor, tc.want)
		}
	}
}

func TestSoundNamedAfterLeadInNeedsOneExplicitSource(t *testing.T) {
	for _, tc := range []struct {
		setup, phrase, after, sound string
		want                        bool
	}{
		{"临散场时，", "大厅的广播响了，", "我停了下来。", "广播响起，声音很远", true},
		{"临散场时，", "大厅的广播没响，", "我停了下来。", "广播响起", false},
		{"临散场时，", "大厅的广播响了，", "广播又停了。", "广播响起", false},
		{"临散场时，", "我看了一眼广播，", "我停了下来。", "广播响起", false},
		{"临散场时，", "大厅的广播响了，", "我停了下来。", "门铃响起", false},
		{"我以为，", "大厅的广播响了，", "其实听错了。", "广播响起", false},
		{"临散场时。", "大厅的广播响了，", "我停了下来。", "广播响起", false},
	} {
		phrases := []string{tc.setup, tc.phrase, tc.after}
		s := Segment{Text: strings.Join(phrases, "")}
		l := provider.AudioLine{Action: strings.TrimRight(tc.setup, "，。"), Anchor: "广播", Sound: tc.sound}
		l.Through = len(phrases)
		Input{Phrases: phrases}.addWriterSound(&s, 0, s.Text, l)
		if (s.Sound != "") != tc.want || (s.Anchor == l.Anchor) != tc.want {
			t.Errorf("incorrect cue for %q and %q", s.Text, tc.sound)
		}
	}
}

func TestQuietGesturesDoNotSupplyEvidenceForAnImpact(t *testing.T) {
	for _, c := range []struct {
		words, excerpt, anchor, effect string
		audible                        bool
	}{
		{"小周把她那碗里的一个也夹给了我。", "小周把她那碗里的一个也夹给了我", "夹", "筷子碰碗边一声轻响", false},
		{"她夹给了我一个荷包蛋。", "夹给了我一个荷包蛋", "夹给", "荷包蛋落进碗里发出轻软的一声碰响", false},
		{"他把票递给我。", "把票递给我", "递", "票根和桌面轻轻碰了一下", false},
		{"她点点头。", "点点头", "点", "衣领摩擦的声音", false},
		{"她微笑着朝我挥手。", "微笑着朝我挥手", "微笑", "响亮的笑声", false},
		{"她夹菜时筷子碰到碗边，叮了一声。", "夹菜时筷子碰到碗边", "碰", "筷子碰碗边叮一声", true},
		{"他把票递给我，旁边的门关上了。", "门关上了", "关", "门锁咔哒轻响", true},
		{"她笑出了声。", "笑出了声", "笑", "一声短笑", true},
	} {
		if got := groundedAction(c.words, c.words, c.excerpt, c.anchor, c.effect); got != c.audible {
			t.Errorf("effect for %q = %v, want %v", c.words, got, c.audible)
		}
	}
}

func TestVocalReactionWhenRestraintFails(t *testing.T) {
	for _, c := range []struct {
		words, excerpt, anchor, effect string
		audible                        bool
	}{
		{"我俩谁也没绷住。", "我俩谁也没绷住", "没绷住", "近处两人的笑声一前一后", true},
		{"我倒是没憋住。", "我倒是没憋住", "没憋住", "短促的喷笑", true},
		{"她最后没能忍住。", "没能忍住", "没能忍住", "一声哽咽", true},
		{"我没有忍住眼泪。", "没有忍住眼泪", "没有忍住眼泪", "低低抽泣", true},
		{"她未曾忍住。", "未曾忍住", "未曾忍住", "一阵抽噎", true},
		{"她没笑。", "她没笑", "没笑", "一声短笑", false},
		{"他差点笑出声。", "他差点笑出声", "差点笑出声", "笑声", false},
		{"他差点没忍住。", "没忍住", "没忍住", "一声笑", false},
		{"如果我没忍住呢？", "没忍住", "没忍住", "一声笑", false},
		{"我没绷住。", "没绷住", "没绷住", "玻璃砸在地上", false},
	} {
		if got := groundedAction(c.words, c.words, c.excerpt, c.anchor, c.effect); got != c.audible {
			t.Errorf("effect for %q = %v, want %v", c.words, got, c.audible)
		}
	}
}

func TestPhoneInPriorPhraseAllowsFabricButNoElectronicEvent(t *testing.T) {
	for _, tc := range []struct {
		prev, text, sound string
		want              bool
	}{
		{"我以为是手机响了。", "掏出来一看，", "从衣兜掏出手机，布料轻擦", true},
		{"我以为是手机响了。", "掏出来一看，", "衣兜里的手机铃声", false},
		{"明明带的是钥匙。", "掏出来一看，", "衣兜里掏出手机，布料窸窣", false},
		{"我的手机呢？", "我没掏出来。", "从衣兜掏出手机，布料轻擦", false},
	} {
		in := Input{Phrases: []string{tc.prev, tc.text}}
		s := Segment{Text: tc.text}
		in.addWriterSound(&s, 1, tc.text, provider.AudioLine{Through: 2, Action: "掏出来", Anchor: "掏", Sound: tc.sound})
		if (s.Sound != "") != tc.want {
			t.Errorf("incorrect handling of %q with %q", tc.text, tc.sound)
		}
	}
}

func TestADeviceInventedByTheWriterIsNotAnActionSource(t *testing.T) {
	words := "重新确认了一遍回程车票。"
	if groundedAction(words, words, "确认了一遍回程车票", "确认", "手指轻碰手机屏幕几下") {
		t.Fatal("the entry says nothing about a device or screen")
	}
	if !groundedAction("电话响了。", "电话响了。", "电话响了", "响", "手机铃声轻响") {
		t.Fatal("an audible device is in the entry")
	}
}

func TestCharacterAlignmentPrefersRecordedWordsAndFallsBack(t *testing.T) {
	part := take{lines: []line{{words: "关。灯。", start: 0, end: 2}}}
	srt := []byte("1\n00:00:00,400 --> 00:00:02,000\n关灯。")
	chars := `{"char":"关","start":0.56,"end":0.72}
{"char":"。","start":0.72,"end":0.72}
{"char":"灯","start":1.64,"end":1.92}
`
	check := func(sub *subtitles, first, second int) {
		t.Helper()
		cues, err := align([]int{2, 2}, part, sub, 2100)
		if err != nil || len(cues) != 2 || cues[0].StartMS != first || cues[1].StartMS != second {
			t.Fatalf("incorrect alignment %+v %v", cues, err)
		}
	}
	check(&subtitles{jsonl: []byte(chars), srt: srt}, 560, 1640)
	check(&subtitles{jsonl: []byte(chars)}, 560, 1640)
	for _, bad := range []string{"", "malformed", strings.Replace(chars, "1.64", "0.2", 1), strings.Replace(chars, "1.92", "8", 1), strings.Replace(chars, `"start":1.64,`, "", 1), strings.Replace(chars, "灯", "门", 1)} {
		check(&subtitles{jsonl: []byte(bad), srt: srt}, 400, 1200)
		if _, err := align([]int{2, 2}, part, &subtitles{jsonl: []byte(bad)}, 2100); !errors.Is(err, ErrIncomplete) {
			t.Fatal("accepted invalid subtitles")
		}
	}
}
