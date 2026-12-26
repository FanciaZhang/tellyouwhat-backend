package promptconfig

const (
	JournalTextModel = "deepseek-v4-1-flash-261214"
	// A provider ceiling is not a cost estimate for a short metadata request.
	JournalTextOutputLimit = 100_000
)

// Shared output rules are appended alongside the published instructions, like
// TagSelectionPrompt. Admin previews and workers use the same prepared request.
const InspirationPrompt = `只从指定的最终正文中挑选适合日后在桌面看到的内容。先完成正文和主要任务，不能为了建议修改正文。没有合适素材时 inspiration 为 null，否则同时给出 followups 和 highlights，缺少的一项用空数组。
followups 通常 0 或 1 条，最多 2 条不同的事。只挑明确发生或计划中、尚无结局、日后自然会有下文的小事，如播种、开始学琴或普通求职面试。sourceQuote 逐字摘取正文中同一段的连续原句或短语，最多 80 字。question 站在日后展示时提问。用正文语言写一句温和、不催促、能独立看懂的短问句，中文尽量 12 至 22 字，其他语言同样简短，最多 60 字。点明事情，不预设结果，不补造事实。只在 sourceQuote 保留原文的“今天、明天、下个月”等相对时间，提问时不要沿用。例如“最近学钢琴时，有没有特别喜欢的曲子？”，不要只问“后来呢？”。按事情所需时间给出相对手记日期的整数天数，afterDays 为 1 至 365，untilDays 不早于 afterDays 且不超过 540，首尾均包含。每条追问的 stickerID 从枚举中选最贴切的一张拼贴。先匹配问题中的具体物件，再考虑直接相关的场景或明确写出的心情。注意图中实物，lemon 是一颗柠檬，seed 是种子，fruit 仅指水果拼盘，cherry 是樱桃汽水，scoop 是冰淇淋，slice 是蛋糕，music 是耳机，record 是唱片。不要猜结果、暗示情绪或用另一种动植物代替。没有贴切选项时填 auto。
highlights 选 0 至 2 条不同的、能代表本篇具体场景或时刻的短句，每条最多 120 字，逐字复制同一段中连续的正文，不概括、不拼接、不加引号。所有摘句都不能取自标题、批注、示例、标签、书册或被删改的原稿。
两组内容都须避开医疗与健康隐私、丧亲、创伤、分手、考试或成绩压力、财务纠纷等敏感经历。不得包含真实姓名、联系方式、详细地址、账号、证件号码或其他私人身份信息。无法确定是否适合展示就跳过。`

// CurrentJournalText binds the app's text model before freezing or persisting
// a job. Keep published prompts, styles, timeouts and reservation estimates.
// A saved job or an explicit evaluation revision retains its own selection.
func (c *Cache) CurrentJournalText() (Revision, error) {
	r, err := c.Current("journal")
	if err != nil {
		return Revision{}, err
	}
	r.Policy.Journal.BindTextModel()
	return r, nil
}

// BindTextModel also applies to admin previews, so editing a prompt never
// reactivates an endpoint from a historical revision.
func (j *Journal) BindTextModel() {
	for _, p := range []*Parameters{&j.Organize.Lite, &j.Organize.Pro, &j.Voice.Parameters, j.Voice.Lightweight} {
		if p == nil {
			continue
		}
		// The previous endpoint's tariff must not be charged for a different
		// model. Use the Journal Ark token rate, as for the audio script.
		if p.Model != JournalTextModel {
			p.Price = nil
		}
		p.Model = JournalTextModel
		p.FoundationModel = "deepseek-v4-1-flash"
		p.ModelVersion = "261214"
		p.ReasoningEffort = ""
	}
}

// ApplyJournalText keeps the transport ceiling separate from MaxOutputTokens,
// which is also used for reservations. Long manuscripts do not get a local cap.
func (p *Parameters) ApplyJournalText(body map[string]any, limitOutput bool) {
	if p.Model != JournalTextModel {
		if limitOutput {
			p.Apply(body)
		} else {
			p.ApplyWithoutOutputLimit(body)
		}
		return
	}
	// Ignore historical Seed settings, including escalation on rewrite retries.
	p.ReasoningEffort = ""
	p.ApplyWithoutOutputLimit(body)
	if limitOutput {
		body["max_output_tokens"] = JournalTextOutputLimit
	} else {
		delete(body, "max_output_tokens")
	}
}
