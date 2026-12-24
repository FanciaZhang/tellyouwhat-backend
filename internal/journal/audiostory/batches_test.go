package audiostory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/tellyouwhat/backend/internal/journal/provider"
)

type writingFunc func(provider.AudioManuscript) (provider.AudioScript, error)

func (f writingFunc) WriteAudioScript(_ context.Context, m provider.AudioManuscript) (provider.AudioScript, provider.Result, error) {
	r, err := f(m)
	return r, provider.Result{}, err
}

func verbatim(m provider.AudioManuscript) provider.AudioScript {
	sc := provider.AudioScene{Title: "路上"}
	for i := range m.Phrases {
		sc.Lines = append(sc.Lines, provider.AudioLine{Through: i + 1, Direction: "自然"})
	}
	return provider.AudioScript{Voice: m.Narrators[0], Delivery: "平稳", Scenes: []provider.AudioScene{sc}}
}

func TestLongScriptPreservesPhrasesMoodsAndOnlyRecutsFailedBatch(t *testing.T) {
	var in Input
	in.Stage = "script"
	for i := range 738 {
		in.Phrases = append(in.Phrases, fmt.Sprintf("我看见第%d盏灯亮了。", i))
	}
	in.Paragraphs = []provider.AudioParagraph{{Through: 83, Mood: 3}, {Through: 738, Mood: 5}}
	calls, success, checks := 0, 0, 0
	var complete []string
	e := Engine{Writer: writingFunc(func(m provider.AudioManuscript) (provider.AudioScript, error) {
		calls++
		if len(m.Phrases) > batchPhrases || len([]rune(strings.Join(m.Phrases, ""))) > batchChars {
			t.Fatal("unbounded batch")
		}
		if len(m.Paragraphs) != 1 || m.Paragraphs[0].Through != len(m.Phrases) || m.Paragraphs[0].Mood != map[bool]int{true: 3, false: 5}[calls == 1] {
			t.Fatalf("incorrect context %v", m.Paragraphs)
		}
		if calls == 2 || calls == 3 {
			return provider.AudioScript{}, provider.ErrAudioTextTooLong
		}
		success++
		complete = append(complete, m.Phrases...)
		r := verbatim(m)
		if calls > 1 {
			r.Voice = m.Narrators[1]
		}
		return r, nil
	})}
	res, err := e.Generate(t.Context(), in, func() error { checks++; return nil })
	if err != nil || res.Script == nil || res.Script.VoiceID != voices[0].ID || success+2 != calls || checks < calls || len(res.Script.Segments) != 738 || strings.Join(in.Phrases, "") != strings.Join(complete, "") {
		t.Fatalf("coverage %v calls %d", err, calls)
	}
	for i, l := range res.Script.Segments {
		if l.Through != i+1 || l.Text != in.Phrases[i] {
			t.Fatalf("bad offset %d", i)
		}
	}
	signed := confirm(*res.Script, in.Phrases)
	if err = signed.Validate(); err != nil {
		t.Fatal(err)
	}
	takes, err := plan(*signed.Script, true, true)
	if err != nil || len(takes) <= 8 || takes[len(takes)-1].lines[len(takes[len(takes)-1].lines)-1].end != 738 {
		t.Fatal("recording tail missing")
	}
}

func TestCompletedPrefixOnlyRequestsTheMissingTail(t *testing.T) {
	in := Input{Stage: "script", Phrases: []string{"进门，", "关门。", "我停住了。", "谁呀？", "没动静。"},
		Paragraphs: []provider.AudioParagraph{{Through: 2, Mood: 3}, {Through: 5, Mood: 2}}, NextPhrase: "次日。"}
	calls := 0
	e := Engine{Writer: writingFunc(func(m provider.AudioManuscript) (provider.AudioScript, error) {
		calls++
		raw := verbatim(m)
		switch calls {
		case 1:
			raw.Scenes[0].Lines = raw.Scenes[0].Lines[:3]
			raw.Scenes[0].Lines[1].Direction = "门声后停一下"
		case 2:
			if len(m.Phrases) != 2 || m.Phrases[0] != in.Phrases[3] || m.PreviousPhrase != in.Phrases[2] || m.NextPhrase != in.NextPhrase ||
				len(m.Paragraphs) != 1 || m.Paragraphs[0] != (provider.AudioParagraph{Through: 2, Mood: 2}) {
				t.Fatal("invalid tail context")
			}
		default:
			t.Fatal("unexpected rewrite")
		}
		return raw, nil
	})}
	checks := 0
	out, err := e.Generate(t.Context(), in, func() error { checks++; return nil })
	if err != nil || calls != 2 || checks != 2 || out.Script == nil || len(out.Script.Segments) != 5 || out.Script.Segments[1].Direction != "门声后停一下" {
		t.Fatalf("prefix lost %v", err)
	}
	for i, seg := range out.Script.Segments {
		if seg.Through != i+1 || seg.Text != in.Phrases[i] {
			t.Fatalf("incorrect phrase %d", i)
		}
	}
	checks = 0
	calls = 0
	out, err = e.Generate(t.Context(), in, func() error {
		if checks > 0 {
			return context.Canceled
		}
		checks++
		return nil
	})
	if !errors.Is(err, context.Canceled) || out.Script != nil || calls != 1 || checks != 1 {
		t.Fatal("exposed prefix after cancellation")
	}
}

func TestScriptRestrictionRetriesAtMostThreeAttempts(t *testing.T) {
	for _, failure := range []error{context.Canceled, context.DeadlineExceeded, ErrBusy, provider.ErrInvalidResult} {
		calls := 0
		e := Engine{Writer: writingFunc(func(provider.AudioManuscript) (provider.AudioScript, error) {
			calls++
			return provider.AudioScript{}, failure
		})}
		r, err := e.Generate(t.Context(), Input{Stage: "script", Phrases: sample}, func() error { return nil })
		if err == nil || calls != 1 || r.Script != nil {
			t.Fatalf("unexpected recovery for %v", failure)
		}
	}
	for _, recoverAt := range []int{2, 3} {
		calls, checks := 0, 0
		e := Engine{Writer: writingFunc(func(m provider.AudioManuscript) (provider.AudioScript, error) {
			calls++
			if calls < recoverAt {
				return provider.AudioScript{}, provider.ErrRefusal
			}
			return verbatim(m), nil
		})}
		r, err := e.Generate(t.Context(), Input{Stage: "script", Phrases: sample}, func() error { checks++; return nil })
		if err != nil || calls != recoverAt || checks != recoverAt || r.Script == nil {
			t.Fatalf("recovery at attempt %d: calls=%d checks=%d err=%v", recoverAt, calls, checks, err)
		}
	}
	calls, checks := 0, 0
	e := Engine{Writer: writingFunc(func(provider.AudioManuscript) (provider.AudioScript, error) {
		calls++
		return provider.AudioScript{}, provider.ErrRefusal
	})}
	_, err := e.Generate(t.Context(), Input{Stage: "script", Phrases: sample}, func() error { checks++; return nil })
	if !errors.Is(err, ErrRestricted) || calls != 3 || checks != 3 {
		t.Fatalf("wrong restriction retry budget: calls=%d checks=%d err=%v", calls, checks, err)
	}
	calls, checks = 0, 0
	e = Engine{Writer: writingFunc(func(provider.AudioManuscript) (provider.AudioScript, error) {
		calls++
		return provider.AudioScript{}, provider.ErrRefusal
	})}
	r, err := e.Generate(t.Context(), Input{Stage: "script", Phrases: sample}, func() error {
		checks++
		if checks > 1 {
			return context.Canceled
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) || r.Script != nil || calls != 1 || checks != 2 {
		t.Fatalf("retried after cancellation: calls=%d checks=%d err=%v", calls, checks, err)
	}
	count := 0
	e = Engine{Writer: writingFunc(func(provider.AudioManuscript) (provider.AudioScript, error) {
		count++
		return provider.AudioScript{}, provider.ErrAudioTextTooLong
	})}
	_, err = e.Generate(t.Context(), Input{Stage: "script", Phrases: sample}, func() error {
		if count > 0 {
			return context.Canceled
		}
		return nil
	})
	if count != 1 || !errors.Is(err, context.Canceled) {
		t.Fatal("continued after cancellation")
	}
	r, err = e.Generate(t.Context(), Input{Stage: "script", Phrases: sample[:1]}, func() error { return nil })
	if err != nil || r.Script.Segments[0].Text != sample[0] || len(r.Audio) != 0 {
		t.Fatal("lost final indivisible phrase")
	}
}

func TestRecordingRecutsOnlySizeFailureAndKeepsTimeline(t *testing.T) {
	reqs := 0
	texts := []string{"门打开了。", "小猫跑出来了。"}
	audio, err := NewSeedAudio("synthetic", 1, budget(t), roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method == "POST" {
			reqs++
			var q struct{ Content []struct{ Text string } }
			if json.NewDecoder(r.Body).Decode(&q) != nil || len(q.Content) != 2 {
				t.Fatal("request")
			}
			prompt := q.Content[1].Text
			if !strings.Contains(prompt, "直接接续上段") || strings.Contains(prompt, "环境声自然收束") {
				t.Fatal("a middle batch acquired an opening or ending")
			}
			if reqs == 1 {
				return reply(413, nil), nil
			}
			if reqs > 3 || !strings.Contains(q.Content[1].Text, texts[reqs-2]) || strings.Contains(q.Content[1].Text, texts[3-reqs]) {
				t.Fatal("wrong half")
			}
			return reply(200, []byte(`{"content":{"audios":[{"url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/a"}],"subtitles":[{"format":"srt","url":"https://ark-acg-cn-beijing.tos-cn-beijing.volces.com/b"}]},"usage":{"duration_ms":21500}}`)), nil
		}
		if r.URL.Path == "/a" {
			return reply(200, fakeMP3()), nil
		}
		return reply(200, []byte("1\n00:00:01,000 --> 00:00:05,000\n"+texts[reqs-2]+"\n")), nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	s := Script{VoiceID: voices[0].ID, Delivery: "平稳", Segments: []Segment{{Through: 1, Text: texts[0]}, {Through: 2, Text: texts[1]}}}
	in := confirm(s, texts)
	in.HasPrevious, in.HasNext = true, true
	r, err := (Engine{Audio: audio}).Generate(t.Context(), in, func() error { return nil })
	if err != nil || reqs != 3 || len(r.Audio) != 2*len(fakeMP3()) || len(r.Cues) != 2 || r.Cues[1].Phrase != 1 || r.Cues[1].StartMS <= 21000 {
		t.Fatalf("incorrect audio timeline %v %v", err, r.Cues)
	}
}

func TestNeighborsAndDuplicateBoundaryRepairDoNotRepeatWords(t *testing.T) {
	in := Input{Stage: "script", PreviousPhrase: "我下楼忘带钥匙，", NextPhrase: "我又下了楼。", Phrases: []string{"上楼去取了。", "关上门。"}}
	calls := 0
	e := Engine{Writer: writingFunc(func(m provider.AudioManuscript) (provider.AudioScript, error) {
		calls++
		r := verbatim(m)
		switch calls {
		case 1:
			r.Scenes[0].Lines[1].Through = 1
		case 2:
			if m.PreviousPhrase != in.PreviousPhrase || m.NextPhrase != in.Phrases[1] {
				t.Fatal("missing context around left half")
			}
		case 3:
			if m.PreviousPhrase != in.Phrases[0] || m.NextPhrase != in.NextPhrase {
				t.Fatal("missing context around right half")
			}
		}
		return r, nil
	})}
	r, err := e.Generate(t.Context(), in, func() error { return nil })
	if err != nil || calls != 3 || len(r.Script.Segments) != 2 || r.Script.Segments[1].Through != 2 ||
		r.Script.Segments[0].Text+r.Script.Segments[1].Text != strings.Join(in.Phrases, "") {
		t.Fatal("neighbor leaked or phrase lost", err)
	}
	calls = 0
	e.Writer = writingFunc(func(m provider.AudioManuscript) (provider.AudioScript, error) {
		calls++
		r := verbatim(m)
		r.Scenes[0].Lines = append(r.Scenes[0].Lines, provider.AudioLine{Through: len(m.Phrases)})
		return r, nil
	})
	in.Phrases = sample
	r, err = e.Generate(t.Context(), in, func() error { return nil })
	if !errors.Is(err, ErrIncomplete) || r.Script != nil || calls != 2 {
		t.Fatal("persistent duplicate caused unbounded retries")
	}
}

func TestRecutKeepsUnequalPhraseLengthsAndPerformanceBoundaries(t *testing.T) {
	short, long := "门开了。", "屋里的灯光照在我刚刚淋湿的鞋子上。"
	l := line{start: 1, end: 3, words: short + long, anchor: "鞋子", sound: "鞋底水声"}
	pair := splitTake(take{speaker: "one", lines: []line{l}}, weights([]string{"前句", short, long}), "轻声", true, true)
	if len(pair) != 2 || pair[0].lines[0].words != short || pair[1].lines[0].words != long ||
		pair[0].lines[0].end != 2 || pair[1].lines[0].start != 2 ||
		pair[0].lines[0].sound != "" || pair[1].lines[0].anchor != l.anchor ||
		strings.Contains(pair[0].prompt, "直接接续上段") || !strings.Contains(pair[1].prompt, "环境声自然收束") {
		t.Fatal("grouped speech and original cursor were cut at different positions")
	}
}

func TestWriterGroupingCannotBlockReviewOrRestoringVerbatim(t *testing.T) {
	text := strings.Repeat("车站", 120)
	in := Input{Stage: "script", Phrases: []string{text, text, text, text}}
	calls := 0
	e := Engine{Writer: writingFunc(func(m provider.AudioManuscript) (provider.AudioScript, error) {
		calls++
		r := verbatim(m)
		r.Scenes[0].Lines = []provider.AudioLine{{Through: len(m.Phrases)}}
		return r, nil
	})}
	r, err := e.Generate(t.Context(), in, func() error { return nil })
	if err != nil || calls != 3 || len(r.Script.Segments) != 2 || r.Script.Segments[1].Through != 4 ||
		r.Script.Segments[0].Text+r.Script.Segments[1].Text != strings.Join(in.Phrases, "") {
		t.Fatal("grouped words lost", err)
	}
}

func TestRecutInsideOneLineKeepsAnchorOnce(t *testing.T) {
	l := line{start: 2, end: 3, words: "我听见门铃响了才回头。", anchor: "门铃响了", sound: "叮咚"}
	pair := splitTake(take{lines: []line{l}, speaker: "one"}, nil, "温柔", true, true)
	if len(pair) != 2 || pair[0].lines[0].words+pair[1].lines[0].words != l.words || strings.Count(pair[0].prompt+pair[1].prompt, l.sound) != 1 {
		t.Fatal("cue split or duplicated")
	}
	l.anchor = l.words
	pair = splitTake(take{lines: []line{l}, speaker: "one"}, nil, "温柔", true, true)
	if len(pair) != 2 || pair[0].lines[0].sound != l.sound || pair[1].lines[0].sound != "" {
		t.Fatal("full line anchor blocked repartitioning")
	}
}

func TestPartialResultsAreReplacedAndNeverPublished(t *testing.T) {
	calls := 0
	e := Engine{Writer: writingFunc(func(m provider.AudioManuscript) (provider.AudioScript, error) {
		calls++
		r := verbatim(m)
		if calls == 1 {
			r.Scenes[0].Lines = r.Scenes[0].Lines[:2]
			r.Scenes[0].Lines[0].Direction = "discard"
		}
		return r, nil
	})}
	r, err := e.Generate(t.Context(), Input{Stage: "script", Phrases: sample}, func() error { return nil })
	if err != nil || calls != 3 || len(r.Script.Segments) != len(sample) || r.Script.Segments[0].Direction == "discard" {
		t.Fatal("partial script published", err)
	}
	var audio recording
	prefix := strings.Repeat("一路向前", 10)
	part := take{lines: []line{{end: 1, words: prefix + "终于到站。"}}}
	srt := func(text string) *subtitles {
		return &subtitles{srt: []byte("1\n00:00:01,000 --> 00:00:15,000\n" + text + "\n")}
	}
	if err := audio.append([]int{45}, part, fakeMP3(), srt(prefix), true); err != errTakeLimit || audio.samples != 0 {
		t.Fatal("truncated audio retained", err)
	}
	if err := audio.append([]int{45}, part, fakeMP3(), srt("无关"+prefix), true); err != ErrIncomplete {
		t.Fatal("unrelated transcript triggered a retry", err)
	}
}
