package readaloud

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExpressionsKeepSpokenWordsAndBoundEffects(t *testing.T) {
	for _, tc := range []struct {
		raw, wire, spoken string
		inline            bool
	}{
		{"[明天]见", "[明天]见", "[明天]见", false},
		{"[明天]😂🤣再见", "［明天］[laughs]再见", "［明天］再见", true},
		{"他[轻笑]说，[laughs]好。", "他[轻笑]说，[laughs]好。", "他说，好。", true},
		{"好啊🤭", "好啊[chuckles]", "好啊", true},
		{"很开心！😊", "[happy]很开心！", "很开心！", true},
		{"😔今天下雨了。", "[sad]今天下雨了。", "今天下雨了。", true},
		{"[unknown]时间[叹气]等一下", "［unknown］时间[叹气]等一下", "［unknown］时间等一下", true},
		{"https://example.test/🔒 好啊🌿", "好啊", "好啊", false},
	} {
		script := renderSpeech(projectSpeech(tc.raw).text)
		if script.wire != tc.wire || script.spoken.text != tc.spoken || script.inline != tc.inline {
			t.Errorf("wrong script %#v", script)
		}
	}
	if hasSpeech(projectSpeech("😂[laughs] [轻笑]🌻").text) {
		t.Fatal("expression alone started a paid request")
	}
	if got := strings.Count(renderSpeech(strings.Repeat("笑😂", 80)).wire, "[laughs]"); got != 8 {
		t.Fatal(got)
	}
}

func TestProviderEmotionPreservesBracketContentAndUTF16ThroughBothProjections(t *testing.T) {
	raw := "🌿**𠮷**😂🤣[明天]见！"
	projected := projectSpeech(raw)
	input := validSynthesis()
	input.Text = projected.text
	var cues []Timing
	input.OnTimings = func(c []Timing) error { cues = projected.originalTimings(c); return nil }
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Text   string
			Inline bool `json:"enable_inline_tag"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Text != "𠮷[laughs]［明天］见！" || !req.Inline {
			t.Errorf("wrong wire text: %#v", req)
		}
		fmt.Fprintln(w, readyFrame+`{"event":"audio","audio":"AQI="}`)
		fmt.Fprintln(w, `{"event":"alignment","text":"𠮷［明天］见！","words":[{"word":"𠮷","startTime":0,"endTime":0.3},{"word":"明天","startTime":0.6,"endTime":1.0},{"word":"见","startTime":1.1,"endTime":1.5}]}`)
		fmt.Fprintln(w, closedFrame)
	}))
	defer server.Close()
	p, _ := NewProvider(server.URL, "example", server.Client())
	_, err := p.Synthesize(context.Background(), input, func([]byte) error { return nil })
	if err != nil || len(cues) != 3 || cues[0].UTF16Location != 4 || cues[0].UTF16Length != 2 || cues[1].UTF16Location != utf16Length("🌿**𠮷**😂🤣[") || cues[2].UTF16Location != utf16Length("🌿**𠮷**😂🤣[明天]") {
		t.Fatal(cues, err)
	}
}

func TestExpressionReservationUsesWireCostWithoutInflatingSubscriberUnits(t *testing.T) {
	store := &spendStore{}
	speaker := metered(t, store, &spendingProvider{usage: SynthesisUsage{UsageKnown: true, Characters: 2, BillableCharacters: 10, AudioBytes: 2}})
	input := validSynthesis()
	input.Text = "好😂"
	result, err := speaker.Synthesize(context.Background(), input, func([]byte) error { return nil })
	if err != nil || result.Characters != 2 || len(store.attempts) != 1 || store.attempts[0].ReservedNanos != 10*StandardCharacterNanos || store.actual != 10*StandardCharacterNanos {
		t.Fatal(result, err)
	}
}

func TestPreviewUsesSelectedLanguageWithoutAcceptingPrivateText(t *testing.T) {
	f := newSessionFixture(t)
	f.command.Purpose = "preview"
	f.grant.Purpose = "preview"
	f.command.Text = ""
	f.command.Language = "en"
	if _, err := f.s.Create(context.Background(), f.grant, f.command); err != nil {
		t.Fatal(err)
	}
	<-f.provider.started
	close(f.provider.release)
	waitSession(t, f.s, f.grant.Subject, f.command.RequestID, "succeeded")
	f.provider.textMu.Lock()
	defer f.provider.textMu.Unlock()
	if f.provider.text != languageProbeSamples["en"] {
		t.Fatal("preview did not use the selected language")
	}
}

func TestDedicatedNativeVoicesChooseTheirAdvertisedDialect(t *testing.T) {
	for id, want := range map[string]string{
		"multi_male_cantonesemalevoicedb_3_v3_uranus_bigtts":           "yue",
		"multi_female_cantonesefemalevoicedb_4_v3_uranus_bigtts":       "yue",
		"multi_female_sichuandialectfemalevoicedb_3_v3_uranus_bigtts":  "zh-CN-x-sichuan",
		"multi_female_henandialectfemalevoicedb_1_v3_uranus_bigtts":    "zh-CN-x-henan",
		"multi_female_changshadialectfemalevoicedb_1_v3_uranus_bigtts": "zh-CN-x-changsha",
	} {
		input := Synthesis{VoiceID: id, Language: "zh-cn"}
		if input.languageCode() != want {
			t.Errorf("incorrect output for %s", id)
		}
		input.Language = "ja"
		if input.languageCode() != "ja" {
			t.Error("incorrect language override")
		}
	}
}
func TestExpressionPhrasesKeepMultiwordTagsAndReserveExactWireCost(t *testing.T) {
	input := validSynthesis()
	input.Language = "sv"
	first := strings.Repeat("a", 107) + "😊"
	second := "[clears throat]Hej!😊"
	input.Text = first + second
	input.OnTimings = func([]Timing) error { return nil }
	phrases := input.phrases()
	if len(phrases) != 2 || phrases[0].text != first || phrases[1].text != second || phrases[1].start != len(first) {
		t.Fatal("split a tag or lost its position", phrases)
	}
	// The vendor receives one [happy] per generated phrase, independent of
	// where the smile originally appeared.
	units := len("[happy]") + 107 + len("[happy][clears throat]Hej!")
	store := &spendStore{}
	engine := &spendingProvider{usage: SynthesisUsage{UsageKnown: true, BillableCharacters: units, AudioBytes: 2}}
	speaker := metered(t, store, engine)
	if _, err := speaker.Synthesize(context.Background(), input, func([]byte) error { return nil }); err != nil || len(store.attempts) != 1 || store.attempts[0].ReservedNanos != int64(units)*StandardCharacterNanos || store.actual != store.attempts[0].ReservedNanos {
		t.Fatal(err, store)
	}
	input.Text = "[clears throat]😊"
	if _, err := speaker.Synthesize(context.Background(), input, func([]byte) error { return nil }); err != ErrInput || engine.calls != 1 || len(store.attempts) != 1 {
		t.Fatal("empty text reserved funds", err, engine.calls, store)
	}
}
