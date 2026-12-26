package contracts

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestInspirationBoundsAndGrounding(t *testing.T) {
	quote, highlight := strings.Repeat("柠", 80), strings.Repeat("橙", 120)
	f := InspirationFollowup{SourceQuote: quote, Question: strings.Repeat("🌱", 56) + "发芽吗？", AfterDays: 365, UntilDays: 540, StickerID: "lemon"}
	body := []string{quote + "。", highlight + "。"}
	input := &Inspiration{Followups: []InspirationFollowup{f}, Highlights: []string{highlight, highlight + "。"}}
	valid := input.ForBody(body, nil)
	if valid == nil || !slices.Equal(valid.Followups, []InspirationFollowup{f}) || !slices.Equal(valid.Highlights, []string{highlight}) {
		t.Fatal("Unicode character limits must be inclusive")
	}
	for _, change := range []func(*InspirationFollowup){
		func(v *InspirationFollowup) { v.AfterDays = 0 },
		func(v *InspirationFollowup) { v.AfterDays = 366 },
		func(v *InspirationFollowup) { v.UntilDays = 364 },
		func(v *InspirationFollowup) { v.UntilDays = 541 },
		func(v *InspirationFollowup) { v.Question += "？" },
		func(v *InspirationFollowup) { v.Question = " " },
		func(v *InspirationFollowup) { v.Question = "后来呢？" },
		func(v *InspirationFollowup) { v.Question = "第一行\n第二行？" },
		func(v *InspirationFollowup) { v.SourceQuote += "。" },
		func(v *InspirationFollowup) { v.SourceQuote = "柠。橙" },
		func(v *InspirationFollowup) { v.SourceQuote = "没写过的句子" },
		func(v *InspirationFollowup) { v.SourceQuote = "" },
	} {
		bad := f
		change(&bad)
		if got := (&Inspiration{Followups: []InspirationFollowup{bad}}).ForBody(body, nil); got != nil {
			t.Fatalf("invalid suggestion survived: %+v", bad)
		}
	}
	for _, id := range []string{"lemon", "peaks", "hopeful", "newLeaf", "auto", "", "../../photo.jpg"} {
		f.StickerID, f.AfterDays, f.UntilDays = id, 1, 1
		got := (&Inspiration{Followups: []InspirationFollowup{f}}).ForBody(body, nil)
		if got == nil || len(got.Followups) != 1 || got.Highlights == nil {
			t.Fatalf("one-day window or empty sibling list lost for %s", id)
		}
		expected := id
		if id == "auto" || id == "../../photo.jpg" {
			expected = ""
		}
		if got.Followups[0].StickerID != expected {
			t.Errorf("sticker = %q, want %q", got.Followups[0].StickerID, expected)
		}
	}
}

func TestInspirationSalvagesIndividualItemsAndOmitsEmptyResults(t *testing.T) {
	const valid = `{"sourceQuote":"种下柠檬籽","question":"柠檬籽发芽了吗？","afterDays":14,"untilDays":45,"stickerID":"lemon"}`
	const another = `{"sourceQuote":"开始学琴","question":"最近还在弹琴吗？","afterDays":30,"untilDays":60,"stickerID":"music"}`
	const extra = `{"sourceQuote":"去面试","question":"那场面试怎么样了？","afterDays":3,"untilDays":7,"stickerID":"auto"}`
	body := []string{"种下柠檬籽。开始学琴。去面试。"}
	decode := func(value string) *Inspiration {
		t.Helper()
		var model ModelResult
		if err := json.Unmarshal([]byte(`{"tags":[{"name":"种植","type":"topic"}],"inspiration":`+value+`}`), &model); err != nil || len(model.Tags) != 1 {
			t.Fatal("advice broke the main payload", err)
		}
		return model.Inspiration.ForBody(body, model.Tags)
	}
	for _, bad := range []string{"null", "true", "42", `"oops"`, "[]", "{}", `{"followups":[],"highlights":[]}`, `{"followups":[null,{}],"highlights":[12,"拼接内容"]}`} {
		if got := decode(bad); got != nil {
			t.Fatalf("empty advice should be omitted: %+v", got)
		}
	}
	unknown := strings.Replace(valid, "}", `,"extra":true}`, 1)
	wrongType := strings.Replace(valid, "14", `"14"`, 1)
	got := decode(`{"followups":[` + strings.Join([]string{unknown, wrongType, "false", valid, valid, another, extra}, ",") +
		`],"highlights":[{},null,"开始学琴","开始学琴","种下柠檬籽","去面试"]}`)
	if got == nil || len(got.Followups) != 2 || got.Followups[0].StickerID != "lemon" || got.Followups[1].StickerID != "music" ||
		!slices.Equal(got.Highlights, []string{"开始学琴", "种下柠檬籽"}) {
		t.Fatalf("failed to retain the first two distinct, valid candidates: %+v", got)
	}
	only := decode(`{"followups":{},"highlights":["去面试"]}`)
	if only == nil || only.Followups == nil || len(only.Highlights) != 1 {
		t.Fatal("invalid followups discarded valid highlights")
	}
	only = decode(`{"followups":[` + extra + `],"highlights":"not a list"}`)
	if only == nil || only.Highlights == nil || len(only.Followups) != 1 {
		t.Fatal("invalid highlights discarded an ordinary interview")
	}
}

func TestInspirationRejectsExposedPersonalOrSensitiveMaterial(t *testing.T) {
	tags := []Tag{{Name: "小林", Type: "person"}}
	for _, text := range []string{
		"给小林打电话", "门牌号", "预约手术", "准备考试", "亲人去世", "失去了孩子后住院", "刚分手",
		"138 0000 1234", "试着写信给me@example.test", "https://example.test", "在合成路12号", "验证码为１２３４５６",
		"family funeral", "exam results", "hospital visit", "号码\u202e被遮住",
	} {
		body := []string{text, "开始学琴"}
		input := &Inspiration{Followups: []InspirationFollowup{
			{SourceQuote: text, Question: "最近学琴还顺利吗？", AfterDays: 7, UntilDays: 10, StickerID: "music"},
			{SourceQuote: "开始学琴", Question: text + "怎么样了？", AfterDays: 7, UntilDays: 10, StickerID: "music"},
		}, Highlights: []string{text, "开始学琴"}}
		got := input.ForBody(body, tags)
		if got == nil || len(got.Followups) != 0 || !slices.Equal(got.Highlights, []string{"开始学琴"}) {
			t.Fatalf("sensitive material was not isolated: %q", text)
		}
	}
}
