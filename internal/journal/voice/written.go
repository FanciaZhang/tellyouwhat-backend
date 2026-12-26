package voice

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/tellyouwhat/backend/internal/journal/contracts"
	"github.com/tellyouwhat/backend/internal/promptconfig"
)

const WrittenVersion = "journal-written-v1"

// All block numbers are one-based, relative to the immutable request. Byte ranges
// are half-open UTF-8 offsets. Neither offsets nor edit identities come from AI.
type WrittenResult struct {
	Version     string                     `json:"version"`
	Mode        string                     `json:"mode"`
	ActiveBlock int                        `json:"activeBlock,omitempty"`
	Checked     []int                      `json:"checked,omitempty"`
	Edits       []WrittenEdit              `json:"edits,omitempty"`
	Direction   string                     `json:"direction,omitempty"`
	Paragraphs  []WrittenParagraph         `json:"paragraphs,omitempty"`
	Summary     string                     `json:"summary,omitempty"`
	Tags        []string                   `json:"tags,omitempty"`
	Metadata    *FinalOrganizationMetadata `json:"metadata,omitempty"`
}
type WrittenEdit struct {
	ID     string `json:"id"`
	Block  int    `json:"block"`
	Start  int    `json:"start"`
	End    int    `json:"end"`
	Before string `json:"before"`
	After  string `json:"after"`
}
type WrittenParagraph struct {
	ID     int      `json:"id"`
	Group  int      `json:"group"`
	From   []int    `json:"from"`
	Note   string   `json:"note,omitempty"`
	Text   string   `json:"text"`
	Tags   []string `json:"tags,omitempty"`
	Closed bool     `json:"closed"`
}

const proofInstructions = `只校对确定的错别字、漏字、重复字和明显标点错误，不润色。保留人名、专名、原话、数字、单位、地址、网址及不确定的表达。通读所有块，按 checkOrder 每块恰好输出一次 id 和 edits。没错返回空数组，不重复输出正文。每处只改最短片段，按原文顺序互不交叠，before 和 after 各最多八字。left 和 right 必须是紧邻改动的原文，分别摘取足以唯一定位的上下文，最多各 24 字。插入时 before 为空，删除时 after 为空。不能改变换行或跨块。例：雨以经停了 → {"left":"雨","before":"以","after":"已","right":"经停了"}。`

const redraftInstructions = `先通读全文理清人物、事件、动作先后和感受，围绕指定写法另起一篇。重新选开头、重写句式和叙述节奏，连贯地重组全文，避免只移动原句或逐句换词。保留姓名、地点、称呼、时间、数字和原有的不确定性，动作、时长与原来的事件一一对应。会议拖延多久不代表某人等了多久。逐句核对动作、所见所闻、持续时长和后来状态，删掉没有原文依据的描写。例如「我关了窗」不能扩写为「我盯着窗外看了一会儿」。不得添加自我评价或揣测他人感受。只有作者已有的模糊感受可保留试探语气。每个原话连同引号原样写入正文一次，不能给新话加引号，数字和单位照抄。每块 protected 列出正文要逐字保留的片段，包括带引号的用词；改写完成后逐项核对，不要只在说明中提到。说明文字也遵守这些事实约束。每个输入组按原顺序恰好返回一次，id 原样复制。只能在同一组内改写。成稿严格按 G1、G2 等顺序连续呈现，不能跨组调序。若有多个组，写法仅在各组内部发挥，边注和总结不得声称调换了不同组的顺序。reflow 为真可以自由组织成 1 到 32 段，每段独立且非空；否则只能原位改成一段，保留原有换行。每个新段的 from 列出实际用到的 B 编号，覆盖全部原文，可拆分或合并。先写一句与本篇有关的 direction，每段先写 from 和一句简短编辑动作 note，再写正文 text 和最多两个编辑动作 changes。最后按已经写出的正文次序，用一句 summary 概括具体改法，changes 给一到三个实际改动。changes 只写编辑动作，例如「结尾前置」「合并两次道谢」「收短口头语」。主题和事件词仅供 metadata.tags 分类。简述和标签使用 language 指定语言，正文保持原文语言。direction、note、summary、changes 都直接写给手记作者，使用文中的人或事指代段落，禁用 B1、G2 等内部编号、字段名或“本组”之类的称呼。简述只讲读者能看到的编辑动作，例如「把回家的感受移到开头」，没有实质变化可留空，不输出推理过程、步骤、统计或寒暄。metadata 根据新稿给出简洁标题和至多三个备选。只在 suggestLibrary 为真时给出分类和书册建议，已有书册只引用提供的编号。`

type writtenSchema = map[string]any

// Schema property order is also the preferred streaming order. encoding/json
// otherwise sorts map keys and puts the manuscript before its introduction.
func writtenObject(keys []string, fields ...writtenSchema) writtenSchema {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, key := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		raw, _ := json.Marshal(fields[i])
		fmt.Fprintf(&b, "%q:%s", key, raw)
	}
	b.WriteByte('}')
	return writtenSchema{"type": "object", "additionalProperties": false, "required": keys, "properties": json.RawMessage(b.Bytes())}
}
func writtenFormat(proof bool) writtenSchema {
	str := func(n int) writtenSchema { return writtenSchema{"type": "string", "maxLength": n} }
	arr := func(n int, item writtenSchema) writtenSchema {
		return writtenSchema{"type": "array", "maxItems": n, "items": item}
	}
	if proof {
		edit := writtenObject([]string{"left", "before", "after", "right"}, str(24), str(8), str(8), str(24))
		block := writtenObject([]string{"id", "edits"}, str(5), arr(128, edit))
		return writtenObject([]string{"blocks"}, arr(1024, block))
	}
	para := writtenObject([]string{"from", "note", "text", "changes"}, arr(32, str(5)), str(64), str(6000), arr(2, str(18)))
	group := writtenObject([]string{"id", "paragraphs"}, str(5), arr(32, para))
	meta := contracts.ResponseSchema()
	contracts.AddInspirationSchema(meta)
	props := meta["properties"].(map[string]any)
	props["title"], props["alternativeTitles"] = str(120), arr(3, str(120))
	meta["required"] = append(meta["required"].([]string), "title", "alternativeTitles")
	return writtenObject([]string{"direction", "groups", "summary", "changes", "metadata"}, str(64), arr(1024, group), str(180), arr(3, str(18)), meta)
}
func writtenOutputEstimate(plan OrganizationPlan, count int) int {
	n := len(plan.Sections[0].Polish.Targets)
	if plan.Sections[0].WritingStyle == writtenProofreadStyle {
		return 2048 + n*14 + count/2
	}
	return count + n*32 + 2048
}

const maxWrittenRetries = 3

func prepareWritten(plan OrganizationPlan, retries int, settings *promptconfig.Journal, version string) (PreparedRewrite, error) {
	if plan.Validate() != nil {
		return PreparedRewrite{}, ErrInvalid
	}
	section := plan.Sections[0]
	targets := section.Polish.Targets
	proof := section.WritingStyle == writtenProofreadStyle
	input := map[string]any{"language": plan.Language}
	var groups []map[string]any
	count := 0
	for i, span := range finalTargetRanges(targets, true) {
		blocks := make([]map[string]any, 0, span.end-span.start)
		for j := span.start; j < span.end; j++ {
			t := targets[j]
			block := map[string]any{"id": "B" + strconv.Itoa(j+1), "text": t.Text, "style": t.Style}
			if !proof {
				if facts := writtenProtected.FindAllString(t.Text, -1); len(facts) > 0 {
					block["protected"] = facts
				}
			}
			blocks = append(blocks, block)
			count += utf8.RuneCountInString(t.Text)
		}
		groups = append(groups, map[string]any{"id": "G" + strconv.Itoa(i+1), "blocks": blocks, "reflow": targets[span.start].ReflowGroup > 0})
	}
	input["groups"] = groups
	instructions := finalEditorialInstructions + "\n"
	if proof {
		order := make([]string, len(targets))
		for i := range targets {
			order[i] = "B" + strconv.Itoa((max(plan.FirstBlock, 1)-1+i)%len(targets)+1)
		}
		input["checkOrder"] = order
		instructions += proofInstructions
	} else {
		context := *plan.Metadata
		context.BodyContext = ""
		context.Books = slices.Clone(context.Books)
		for i := range context.Books {
			context.Books[i].ID = strconv.Itoa(i + 1)
		}
		input["context"] = context
		style := writtenRewritePrompts[section.WritingStyle]
		if len(groups) > 1 && section.WritingStyle == "rewrite-reverse" {
			style = "局部倒叙。保留全文各组顺序，仅在素材足够的组里先写结果再回到起因。direction、summary 和 changes 只写局部调整，用具体原文点明在哪个场景里倒叙。单句未变时留空 note 和 changes。"
		}
		instructions += redraftInstructions + "\n" + strings.ReplaceAll(writtenRewriteExample, "current", "本次输入的 blocks") + "\n本次写法：" + style
		if context.SuggestLibrary {
			instructions += "\n仅对 metadata.tags 使用以下分类规则：" + strings.ReplaceAll(promptconfig.TagSelectionPrompt, "在 tags ", "在 metadata.tags ")
		}
		instructions += "\nmetadata.inspiration 只参考本次输出 groups 中 paragraphs 的 text，与 suggestLibrary 无关。" + promptconfig.InspirationPrompt
	}
	raw, err := json.Marshal(input)
	if err != nil || len(raw) > MaxOrganizationBytes {
		return PreparedRewrite{}, ErrInvalid
	}
	params := settings.Voice.Parameters
	params.ReasoningEffort = "disabled"
	estimate := max(writtenOutputEstimate(plan, count), params.MaxOutputTokens)
	if retries > 0 && !proof {
		instructions += "\n根据本次完整原稿重新写一篇。发送前对照所有组逐项检查 protected 原话、数字和单位是否完整且次数相同，from 是否覆盖每一块原稿，再检查段落与 JSON 是否完整。"
		params.ReasoningEffort = "medium"
		if retries > 1 {
			params.ReasoningEffort = "high"
		}
		// Reasoning is metered as output, even when it isn't shown in the draft.
		estimate += 2048 * retries
	}
	payload := map[string]any{"store": false, "stream": true, "instructions": instructions, "input": string(raw), "text": map[string]any{"format": map[string]any{"type": "json_schema", "name": "journal_written", "strict": true, "schema": writtenFormat(proof)}}}
	params.ApplyJournalText(payload, false)
	body, err := json.Marshal(payload)
	return PreparedRewrite{Body: body, Parameters: params, Version: version, TimeoutSeconds: organizationTimeoutSeconds, EstimatedOutputTokens: estimate}, err
}

var writtenProtected = regexp.MustCompile(`(?i)https?://[^\s，。！？]+|[\w.-]+@[\w.-]+|[「『“"][^」』”"\n]*[」』”"]|[0-9０-９]+([.,:：][0-9０-９]+)*[年月日时分秒元公里斤岁个%％]*`)

func unsafeWrittenRune(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\ufffc' || r == '\ufffd' || r == '\u2028' || r == '\u2029'
}
func safeBoundary(s string, pos int) bool {
	if pos == 0 || pos == len(s) {
		return true
	}
	a, _ := utf8.DecodeLastRuneInString(s[:pos])
	b, _ := utf8.DecodeRuneInString(s[pos:])
	return !unicode.IsMark(b) && a != '\u200d' && b != '\u200d' && !(b >= 0x1f3fb && b <= 0x1f3ff)
}
func locateEdit(text string, block int, raw map[string]any, protected [][]int) (WrittenEdit, bool) {
	left, l := raw["left"].(string)
	right, r := raw["right"].(string)
	before, b := raw["before"].(string)
	after, a := raw["after"].(string)
	if !l || !r || !b || !a || before == after || utf8.RuneCountInString(left) > 24 || utf8.RuneCountInString(right) > 24 ||
		utf8.RuneCountInString(before) > 8 || utf8.RuneCountInString(after) > 8 || strings.IndexFunc(before+after, func(r rune) bool { return unsafeWrittenRune(r) || unicode.IsNumber(r) }) >= 0 {
		return WrittenEdit{}, false
	}
	key := left + before + right
	start := strings.Index(text, key)
	if key == "" || start < 0 || start != strings.LastIndex(text, key) {
		return WrittenEdit{}, false
	}
	start += len(left)
	// Match the full suggestion first. Models often return a whole word for one typo.
	for before != "" && after != "" {
		x, n := utf8.DecodeRuneInString(before)
		y, _ := utf8.DecodeRuneInString(after)
		if x != y {
			break
		}
		start += n
		before, after = before[n:], after[n:]
	}
	for before != "" && after != "" {
		x, n := utf8.DecodeLastRuneInString(before)
		y, _ := utf8.DecodeLastRuneInString(after)
		if x != y {
			break
		}
		before, after = before[:len(before)-n], after[:len(after)-n]
	}
	end := start + len(before)
	if !safeBoundary(text, start) || !safeBoundary(text, end) || !safeBoundary(text[:start]+after+text[end:], start) {
		return WrittenEdit{}, false
	}
	for _, span := range protected {
		if start < span[1] && end > span[0] {
			return WrittenEdit{}, false
		}
	}
	return WrittenEdit{ID: fmt.Sprintf("%d-%d-%d", block, start, end), Block: block, Start: start, End: end, Before: before, After: after}, true
}

// Complete only unambiguous punctuation the model missed, after its block closes.
func completeChineseCommas(text string, block int, protected [][]int, edits []WrittenEdit) []WrittenEdit {
	for pos, ch := range text {
		if ch != ',' || len(edits) >= 128 {
			continue
		}
		left, _ := utf8.DecodeLastRuneInString(text[:pos])
		right, _ := utf8.DecodeRuneInString(text[pos+1:])
		if !unicode.Is(unicode.Han, left) || !unicode.Is(unicode.Han, right) ||
			slices.ContainsFunc(protected, func(span []int) bool { return pos >= span[0] && pos < span[1] }) ||
			slices.ContainsFunc(edits, func(e WrittenEdit) bool { return e.Start == pos || e.Start < pos && e.End > pos }) {
			continue
		}
		edits = append(edits, WrittenEdit{ID: fmt.Sprintf("%d-%d-%d", block, pos, pos+1), Block: block, Start: pos, End: pos + 1, Before: ",", After: "，"})
	}
	return edits
}
