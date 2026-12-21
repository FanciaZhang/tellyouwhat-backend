package voice

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func finalOmissionPlan(texts ...string) OrganizationPlan {
	return OrganizationPlan{Version: FinalOrganizationVersion, Sections: []Snapshot{comparisonSnapshot(texts, false)}, Metadata: &FinalOrganizationContext{}}
}

func TestFinalSplitGroupRetainsDistinctRecordsAndRestoresOnlyMissingValues(t *testing.T) {
	plan := finalOmissionPlan("那天我去书展。收据编号是1001。", "那天我去书展。收据编号是1002。", "那天我去书展。收据编号是1003。", "还没付款。")
	const raw = `{"groups":[
		{"target":"T1","paragraphs":[{"text":"那天，我去书展。收据编号是1001、1002。"}],
		 "omissions":[{"source":2,"text":"那天我去书展。收据编号是1002。"}]},
		{"target":"T1","paragraphs":[{"text":"还没付款。"}],
		 "omissions":[{"source":3,"text":"那天我去书展。收据编号是1003。"}]}
	]}`
	selected := map[string][]PolishOmission{}
	result, err := decodeFinalOrganization(raw, plan, true, selected)
	if err != nil || !result.PreservedSource || len(result.Revisions) != 1 {
		t.Fatalf("lost split group: %v", err)
	}
	rev := result.Revisions[0]
	if len(rev.Paragraphs) != 3 || rev.Paragraphs[0].Text != "那天，我去书展。收据编号是1001、1002。" ||
		rev.Paragraphs[1].Text != "还没付款。" || rev.Paragraphs[2].Text != "收据编号是1003。" ||
		!slices.Equal(rev.Paragraphs[2].TargetIDs, []string{rev.Targets[2].ID}) ||
		len(rev.Omissions) != 1 || rev.Omissions[0].SourceID != rev.Targets[1].SourceIDs[0] || len(selected) != 1 {
		t.Fatal("separate values must survive once, in their own source context")
	}
}

func TestFinalOmissionRepairKeepsLongDraftInOneGroup(t *testing.T) {
	const opening = "我们今天早上去了排练室。"
	const detail = "周六还得在北门集合。"
	const aside = "到了以后记得先把药放进冰箱。"
	const closing = "下午一起去图书馆还书。"
	const first = "今天早上，我们去了排练室。"
	const last = "下午一起到图书馆还书。"
	plan := finalOmissionPlan(opening, detail+aside, "请把旁边的杯子拿走。", closing)
	// The current manuscript is stale. Do not put it or an excluded command back.
	target := &plan.Sections[0].Polish.Targets[1]
	target.Text, target.RetainedText = "旧稿里写的是南门。", "上次生成的文字。"
	target.Turns[0].Text = detail + "插入标题。" + aside
	target.Turns[0].ExcludedText = []string{"插入标题。"}
	const draft = `{"groups":[{"target":"T1","paragraphs":[{"text":"今天早上，我们去了排练室。周六还得在北门集合。"},{"text":"下午一起到图书馆还书。"}],
		"omissions":[{"source":2,"text":"记得把药放进去。"},{"source":3,"text":"请把旁边的杯子拿走。"}]}],"title":"去排练室"}`
	for _, retry := range []bool{false, true} {
		selected := map[string][]PolishOmission{}
		got, err := decodeFinalOrganization(draft, plan, retry, selected)
		if err != nil || !got.PreservedSource || len(got.Revisions) != 1 || got.Metadata.Title != "去排练室" {
			t.Fatalf("retry=%t: result=%+v err=%v", retry, got, err)
		}
		revision := got.Revisions[0]
		if len(revision.Targets) != 4 || len(revision.Paragraphs) != 3 || revision.Paragraphs[0].Text != first+detail ||
			revision.Paragraphs[1].Text != aside || revision.Paragraphs[2].Text != last ||
			!slices.Contains(revision.Paragraphs[1].TargetIDs, target.ID) {
			t.Fatalf("expected only the missing original sentence between the edited paragraphs: %+v", revision.Paragraphs)
		}
		whole := revision.Targets[2].Turns[0]
		if len(selected) != 1 || len(revision.Omissions) != 1 || revision.Omissions[0].SourceID != whole.ID ||
			revision.Omissions[0].Text != whole.Text || !slices.Equal(selected[whole.ID], revision.Omissions) {
			t.Fatalf("only the verified whole turn can leave the manuscript: %+v / %+v", selected, revision.Omissions)
		}
	}
}

func TestSimilarRecordsKeepDifferentNumbersEvenWithPartialOrImplicitOmissions(t *testing.T) {
	const prefix = "到了书店，我收好发票。"
	plan := finalOmissionPlan(prefix+"发票编号是7101，还要核对。", prefix+"发票编号是7102，还要核对。", prefix+"发票编号是7103，还要核对。")
	const raw = `{"groups":[{"target":"T1","paragraphs":[{"text":"到了书店，我收好发票。发票编号是7101，还要核对。"}],
		"omissions":[{"source":2,"text":"发票编号是7102，"}]}]}`
	selected := map[string][]PolishOmission{}
	got, err := decodeFinalOrganization(raw, plan, false, selected)
	if err != nil || !got.PreservedSource || len(got.Revisions) != 1 || len(selected) != 0 {
		t.Fatalf("lost independent records: %v", err)
	}
	paragraphs := got.Revisions[0].Paragraphs
	if len(paragraphs) != 3 || paragraphs[1].Text != "发票编号是7102，还要核对。" || paragraphs[2].Text != "发票编号是7103，还要核对。" {
		t.Fatalf("expected both missing original sentences: %+v", paragraphs)
	}
}

func TestConsolidatedNumbersRemainGroundedInVerifiedSpeech(t *testing.T) {
	plan := finalOmissionPlan("收据编号是7101，还要核对。", "收据编号是7102，还要核对。")
	const raw = `{"groups":[{"target":"T1","paragraphs":[{"text":"收据编号是7101、7102，都还要核对。"}],
		"omissions":[{"source":1,"text":"收据编号是7101，还要核对。"},{"source":2,"text":"收据编号是7102，还要核对。"}]}]}`
	result, err := decodeFinalOrganization(raw, plan, false, nil)
	if err != nil || len(result.Revisions) != 1 || result.PreservedSource ||
		len(result.Revisions[0].Paragraphs) != 1 || result.Revisions[0].Paragraphs[0].Text != "收据编号是7101、7102，都还要核对。" {
		t.Fatalf("a valid consolidation should work without retry: %v", err)
	}
	if _, err := decodeFinalOrganization(strings.Replace(raw, "收据编号是7101、7102，都还要核对。", "我们去海边看日出。", 1), plan, false, nil); err == nil {
		t.Fatal("unrelated prose must not be validated by restored speech")
	}
}

func TestFinalOmissionRepairNeverGuessesDeletions(t *testing.T) {
	const first = "上午我去排练室试了灯光。"
	const edited = "上午，我去排练室试了灯光。"
	for _, tc := range []struct{ name, raw, items string }{
		{"ambiguous", "留一份。留一份。还没确定。", `{"source":2,"text":"留一份。"}`},
		{"overlap", "哈哈哈，门票还没买。", `{"source":2,"text":"哈哈"}`},
		{"empty", "药费要保留收据。", `{"source":2,"text":" \t　"}`},
		{"misnumbered", "复查时间改到周四。", `{"source":1,"text":"复查时间改到周四。"}`},
		{"out of range", "要带两把备用钥匙。", `{"source":38,"text":"要带两把备用钥匙。"}`},
		{"missing index", "明天先去洗相片。", `{"text":"明天要洗相片。"}`},
		{"conflicting", "快递到家了。不要放门口。", `{"source":2,"text":"快递到家了。"},{"source":2,"text":"快递到家了。不要放门口。"}`},
		{"number changed", "存了4.5元。", `{"source":2,"text":"存了45元。"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := finalOmissionPlan(first, tc.raw)
			draft := fmt.Sprintf(`{"groups":[{"target":"T1","paragraphs":[{"text":%q}],"omissions":[%s]}]}`, edited, tc.items)
			selected := map[string][]PolishOmission{}
			got, err := decodeFinalOrganization(draft, plan, false, selected)
			if err != nil || !got.PreservedSource || len(selected) != 0 || len(got.Revisions) != 1 {
				t.Fatalf("failed to protect the original: result=%+v err=%v selected=%+v", got, err, selected)
			}
			revision := got.Revisions[0]
			if len(revision.Omissions) != 0 || len(revision.Paragraphs) != 2 ||
				revision.Paragraphs[0].Text != edited || revision.Paragraphs[1].Text != tc.raw {
				t.Fatalf("unverified deletion or invented replacement: %+v", revision)
			}
		})
	}
}

func TestFinalOmissionRepairVerifiesWhitespaceAndPreviouslySelectedQuotes(t *testing.T) {
	const detail = "晚上去听音乐会。"
	const partial = "请关一下窗。"
	const whole = "雨伞　 在门口。"
	plan := finalOmissionPlan(detail+partial, whole)
	targets := plan.Sections[0].Polish.Targets
	selected := map[string][]PolishOmission{}
	const draft = `{"groups":[{"target":"T1","paragraphs":[{"text":"晚上去听音乐会。"}],"omissions":[
		{"source":1,"text":"  请关一下窗。\n"},{"source":2,"text":"\t雨伞 在门口。 "}]}]}`
	for _, retry := range []bool{false, true} {
		got, err := decodeFinalOrganization(draft, plan, retry, selected)
		if err != nil || got.PreservedSource || len(selected) != 2 || len(got.Revisions) != 1 {
			t.Fatalf("retry=%t: result=%+v err=%v selected=%+v", retry, got, err, selected)
		}
		revision := got.Revisions[0]
		if len(revision.Omissions) != 1 || revision.Omissions[0].Text != whole || revision.Omissions[0].SourceID != targets[1].Turns[0].ID ||
			len(revision.Paragraphs) != 1 || revision.Paragraphs[0].Text != detail ||
			selected[targets[0].Turns[0].ID][0].Text != partial {
			t.Fatalf("expected literal original quotes, only whole omissions on the wire: %+v", revision)
		}
	}
}

func TestFinalOmissionRepairCannotValidateItsOwnDraft(t *testing.T) {
	const raw = "我和小林约在东门见面。"
	const second = "西门还在修路。"
	plan := finalOmissionPlan(raw, second)
	for _, paragraphs := range []string{
		`[]`,
		`[{"text":"我和小林约在东门见面。"}]`, // restoring the other turn would leave the preview unchanged
		`[{"text":"今天有只松鼠爬上了屋顶。"}]`,
		`[{"text":"小林和我约在东门见面。"},{"text":"今天有只松鼠爬上了屋顶。"}]`,
	} {
		for _, retry := range []bool{false, true} {
			draft := fmt.Sprintf(`{"groups":[{"target":"T1","paragraphs":%s,"omissions":[{"source":2,"text":"路修好了。"}]}]}`, paragraphs)
			if got, err := decodeFinalOrganization(draft, plan, retry, nil); got != nil || err == nil {
				t.Fatalf("retry=%t: an unchanged or ungrounded draft passed: %+v", retry, got)
			}
		}
	}
}

func TestFinalOmissionRepairUsesTurnNumbersInsideOneLongTarget(t *testing.T) {
	texts := make([]string, 56)
	var edited []string
	for i := range texts {
		texts[i] = fmt.Sprintf("第%d天，我们走到河边，记录下白鹭的数量。", i+1)
		if i != 26 {
			edited = append(edited, fmt.Sprintf("第%d天，我们在河边记录白鹭的数量。", i+1))
		}
	}
	texts[26] = "周六的航班暂时不能改签。"
	plan := finalOmissionPlan(texts...)
	targets := plan.Sections[0].Polish.Targets
	for _, target := range targets[1:] {
		targets[0].Turns = append(targets[0].Turns, target.Turns...)
		targets[0].SourceIDs = append(targets[0].SourceIDs, target.SourceIDs...)
	}
	targets[0].Text = strings.Join(texts, "")
	plan.Sections[0].Polish.Targets = targets[:1]
	if err := plan.Validate(); err != nil {
		t.Fatal(err)
	}
	prose := strings.Join(edited, "")
	draft := fmt.Sprintf(`{"groups":[{"target":"T1","paragraphs":[{"text":%q}],"omissions":[{"source":27,"text":"航班改签了。"}]}]}`, prose)
	got, err := decodeFinalOrganization(draft, plan, false, nil)
	if err != nil || !got.PreservedSource || len(got.Revisions) != 1 {
		t.Fatalf("result=%+v err=%v", got, err)
	}
	revision := got.Revisions[0]
	if len(revision.Targets) != 1 || len(revision.Omissions) != 0 || len(revision.Paragraphs) != 2 ||
		revision.Paragraphs[0].Text != prose || revision.Paragraphs[1].Text != texts[26] ||
		!slices.Equal(revision.Paragraphs[1].TargetIDs, []string{targets[0].ID}) {
		t.Fatal("one bad quote must not replace or discard a long single-target draft")
	}
}

func TestFinalOmissionRepairKeepsSharedSourcesAtomic(t *testing.T) {
	const original = "这笔钱还没到账。"
	plan := finalOmissionPlan("我去银行交了材料。", original, "下午到公园散步。")
	targets := plan.Sections[0].Polish.Targets
	targets[0].SourceIDs = append(targets[0].SourceIDs, targets[1].SourceIDs...)
	targets[0].Turns = append(targets[0].Turns, targets[1].Turns...)
	for i := range targets {
		for range targets[i].Turns {
			targets[i].SourceKeys = append(targets[i].SourceKeys, uuid.NewString())
		}
	}
	const draft = `{"groups":[{"target":"T1","paragraphs":[{"text":"去银行交了材料。下午到公园散步。"}],
		"omissions":[{"source":2,"text":"这笔钱已经到账。"}]}]}`
	got, err := decodeFinalOrganization(draft, plan, false, nil)
	if err != nil || !got.PreservedSource || len(got.Revisions) != 1 {
		t.Fatalf("result=%+v err=%v", got, err)
	}
	revision := got.Revisions[0]
	before, _ := json.Marshal(targets)
	after, _ := json.Marshal(revision.Targets)
	if string(before) != string(after) || len(revision.Omissions) != 0 || len(revision.Paragraphs) != 2 ||
		revision.Paragraphs[1].Text != original || !slices.Contains(revision.Paragraphs[1].TargetIDs, targets[0].ID) ||
		!slices.Contains(revision.Paragraphs[1].TargetIDs, targets[1].ID) {
		t.Fatalf("shared evidence must remain linked once to both original targets: %+v", revision)
	}
}

func TestDisputedOmissionCannotDiscardIndependentLongRecordingEdits(t *testing.T) {
	first := comparisonSnapshot([]string{"下午我们在石桥下观察白鹭。"}, false)
	second := comparisonSnapshot([]string{"下周不一定有时间。", "还得看天气。"}, false)
	plan := OrganizationPlan{Version: FinalOrganizationVersion, Sections: []Snapshot{first, second}, Metadata: &FinalOrganizationContext{}}
	const draft = `{"groups":[
		{"target":"T1","paragraphs":[{"text":"下午，我们在石桥下观察白鹭。"}]},
		{"target":"T2","paragraphs":[{"text":"已经订好了周六的车票。"}],"omissions":[{"source":1,"text":"下周一定有时间。"}]}
	]}`
	result, err := decodeFinalOrganization(draft, plan, false, nil)
	if err != nil || !result.PreservedSource || len(result.Revisions) != 1 {
		t.Fatalf("expected independent edit and preserved original, got %v", err)
	}
	edited := result.Revisions[0]
	if len(edited.Targets) != 1 || edited.Targets[0].ID != first.Polish.Targets[0].ID ||
		len(edited.Omissions) != 0 || len(edited.Paragraphs) != 1 || edited.Paragraphs[0].Text != "下午，我们在石桥下观察白鹭。" {
		t.Fatal("unverified source must stay out of the applied edits")
	}
}
