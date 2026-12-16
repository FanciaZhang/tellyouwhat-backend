package readaloud

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestSpeechTextKeepsReadableContentAndUTF16Positions(t *testing.T) {
	for _, test := range []struct{ raw, want string }{
		{"  ## 今日\t\t**小结** 🌻  ", "今日 小结"},
		{"\u200b早\u202e安\x00，今天\ufffc 128.50 元，降温 -3°C！", "早安，今天 128.50 元，降温 -3°C！"},
		{"读[这本书](https://example.org/token)\n\nSee HTTPS://EXAMPLE.ORG/a?q=abc。", "读这本书 See 。"},
		{"读[**这本书**](https://example.org/book(vol)/?private=123)。", "读这本书。"},
		{"说明[https://example.org/private](https://example.org/private)结束。", "说明结束。"},
		{"今天~~~明天", "今天明天"},
		{"12🌿34 hello👩‍💻world 好🌿啊", "12 34 hello world 好啊"},
		{"前文。\n```swift\nexample()\n```\n后文", "前文。 后文"},
		{"今日は café e\u0301，مرحبا、안녕 100% 2026/12/15", "今日は café e\u0301，مرحبا、안녕 100% 2026/12/15"},
		{"数字1\uFE0F\u20E3和家人👨‍👩‍👧‍👦。", "数字1和家人。"},
		{"零。。。\u200b。。一", "零。。一"},
	} {
		p := projectSpeech(test.raw)
		if p.text != test.want || !hasSpeech(p.text) || len(p.text) > len(test.raw) {
			t.Errorf("projection = %q, want %q", p.text, test.want)
		}
		if p.offsets != nil && (len(p.offsets) != utf16Length(p.text) || !slices.IsSorted(p.offsets)) {
			t.Errorf("inconsistent projection: %v", p.offsets)
		}
	}
	p := projectSpeech("🌱**𠮷**\u200b\t\t见🌸面")
	if p.text != "𠮷 见面" {
		t.Fatal("lost non-BMP letter or speaker words")
	}
	cues := p.originalTimings([]Timing{{0, 10, 0, 2}, {10, 20, 3, 2}})
	if !slices.Equal(cues, []Timing{{0, 10, 4, 2}, {10, 20, 11, 4}}) {
		t.Fatalf("wrong mapping: %+v", cues)
	}
}

func TestFencedCodeUsesTheOpeningMarkerAndKeepsFollowingOffsets(t *testing.T) {
	raw := "前文。\r\n````swift\r\nfirst()\r\n```\r\nsecond()\r\n~~~~\r\nthird()\r\n  ````` \r\n" +
		"🌿读[这本书](https://example.org/private)。\n~~~~sql\nSELECT 42\n~~~~\n回家。"
	p := projectSpeech(raw)
	if p.text != "前文。 读这本书。 回家。" {
		t.Fatalf("unexpected speech %q", p.text)
	}
	for _, label := range []string{"这本书", "回家"} {
		loc := utf16Length(p.text[:strings.Index(p.text, label)])
		original := utf16Length(raw[:strings.Index(raw, label)])
		got := p.originalTimings([]Timing{{0, 100, loc, utf16Length(label)}})[0]
		if got.UTF16Location != original || got.UTF16Length != utf16Length(label) {
			t.Fatalf("offset of %s: %v", label, got)
		}
	}
	if !strings.Contains(projectSpeech("````\n今天仍然去散步了。").text, "今天仍然去散步了。") {
		t.Fatal("unpaired marker removed subsequent prose")
	}
}

func TestJournalSpeechRejectsNonSpeechBeforeAdmissionAndBindsOriginal(t *testing.T) {
	f := newSessionFixture(t)
	ctx := context.Background()
	for _, raw := range []string{"|---|---|", " 👨‍👨‍👧\u200d\uFE0F！", "\u200b\ufffc\ufffd\u0301\ue123\u3164", "www.example.test/token", "[](/private)", "\n~~~go\nprivate\n~~~",
		"````\nexample\n```\nstill code\n`````"} {
		f.command.Text = raw
		if _, err := f.s.Create(ctx, f.grant, f.command); !errors.Is(err, ErrUnreadableText) {
			t.Fatalf("silent fragment reached admission: %v", err)
		}
	}
	f.command.Text = strings.Repeat("。", 300) + "日"
	if _, err := f.s.Create(ctx, f.grant, f.command); !errors.Is(err, ErrInput) {
		t.Fatal("cleanup bypassed raw byte limit")
	}
	if f.ledger.claims != 0 || f.provider.calls.Load() != 0 {
		t.Fatal("silent fragment consumed a claim")
	}
	f.grant.Limit = 2
	f.command.Text = "🌿**首**\u200b尾"
	f.provider.timings = []Timing{{0, 100, 0, 1}, {100, 200, 1, 1}}
	close(f.provider.release)
	if _, err := f.s.Create(ctx, f.grant, f.command); err != nil {
		t.Fatal(err)
	}
	result := waitSession(t, f.s, f.grant.Subject, f.command.RequestID, "succeeded")
	if !slices.Equal(result.Timings, []Timing{{0, 100, 4, 1}, {100, 200, 8, 1}}) {
		t.Fatal(result.Timings)
	}
	row, err := f.ledger.Get(ctx, f.grant.Subject, f.command.RequestID)
	if err != nil || row.Characters != 2 || row.ActualCharacters != 2 || f.provider.text != "首尾" {
		t.Fatal("wrong projected text or quota")
	}
	f.command.Text = "首尾"
	if _, err := f.s.Create(ctx, f.grant, f.command); !errors.Is(err, ErrRequestConflict) || f.provider.calls.Load() != 1 {
		t.Fatal("changed input reused receipt", err)
	}
}

func TestPhraseSplitNeverSubmitsAnEmptySuffix(t *testing.T) {
	calls := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		fmt.Fprint(w, readyFrame+`{"event":"audio","audio":"`+strings.Repeat("AAAA", 32)+`"}`+closedFrame)
	}))
	defer server.Close()
	p, _ := NewProvider(server.URL, "test", server.Client())
	input := validSynthesis()
	input.Language, input.Text = "hi", strings.Repeat("正", 40)+"。"
	input.OnTimings = func(cues []Timing) error {
		if len(cues) != 1 || cues[0].UTF16Length != 40 {
			t.Error("wrong phrase range")
		}
		return nil
	}
	usage, err := p.Synthesize(context.Background(), input, func([]byte) error { return nil })
	if err != nil || calls != 1 || usage.Characters != 40 {
		t.Fatal("punctuation-only synthesis", usage, err)
	}
}
