# Journal 标签与书册建议质量

智能整理通过 `internal/journal/provider/responses.go` 的 `PrepareOrganize` 读取请求冻结的 Prompt 配置，生成结果经结构校验和质量筛选后返回 App。

## 生成规则

- 标签服务于检索：通常 2–4 个，最多 5 个；信息不足允许 0–1 个，不填满上限。
- 不使用“生活、日常、记录、手记、感悟、心情、其他”等空泛标签；人名、地点、机构必须来自原文。
- 同义、同一主题的时间或范围变体只选一个。用户手动标签与已拒绝标签不再生成。
- 优先推荐匹配的已有书册，已收录的书册不再推荐。仅在有明确持续主题、没有适合的已有书册时建议一个新书册。
- 新书册用简短主题名，例如“思考与复盘”“情侣出游”；不带“手记”，不添加“记录、合集”等冗余后缀。

默认 Prompt 位于 `internal/promptconfig/defaults.go`。结构化生成限制位于 `organizationSchema`。公共 `journal-organize-v1` 请求不变，成功响应可包含 `inspiration`。

## 后续提问和代表性摘句

`POST /v1/journal/metadata-jobs` 的 `organization` 任务在现有标签与书册调用中同时提炼灵感。成功时从 `organization.inspiration` 读取。`postOrganization` 和单独配图请求没有此字段。队列把标题与配图选项一同纳入任务摘要并保存在加密载荷中，避免出队后错误地执行普通整理。缺失选项的历史待处理标题或配图任务以 `metadata_options_unavailable` 结束，需重新提交新任务。

书面改写和录音终稿复用同一组规则，见[成稿任务](journal-voice-organization.md)。`promptconfig.InspirationPrompt` 与当前冻结的托管指令一起组装，无需覆盖已发布策略。没有新增请求、图片输入、数据库列或独立留存。模型的严格 Schema 使用可空的必填属性。公开结果只有在至少一条建议通过检查时才带 `inspiration`，其中两个数组始终存在。

- `followups` 通常 0 或 1 条，最多 2 条。`sourceQuote` 是最终正文同一段内的连续原文，最多 80 字。`question` 须独立可读、语气温和，中文建议 12 至 22 字，最多 60 字。提问以日后展示为准，不照搬原文的相对日期。`stickerID` 可选。模型在同一次请求中从客户端内置拼贴标识里选择。没有贴切选项时选 `auto`。服务端移除 `auto` 和未知标识，保留有效追问。客户端仅使用本机内置拼贴，缺少匹配时使用通用装饰。
- `afterDays` 和 `untilDays` 为相对手记日期的整数天数，首尾均包含。范围为 `1 ≤ afterDays ≤ 365`、`afterDays ≤ untilDays ≤ 540`。
- `highlights` 最多 2 条，每条是最多 120 字的连续正文原文。
- 两组逐条解码、核对引用、去重。错误类型、越界值、缺少正文依据和明显敏感内容仅影响相关建议，不触发主任务重试。模型负责语境判断，服务端另行过滤人名标签、已知说话人姓名、明显联系方式及敏感关键词。客户端应用前仍须核对当前正文、展示授权和隐藏或保护状态。

## 返回结果筛选

`internal/journal/provider/organization_quality.go` 仅处理 AI 生成结果：

- 按 App 的大小写、宽度与变音符号忽略规则去重，过滤空泛标签、手动/拒绝标签及无原文依据的人名、地点、机构。
- 合并少量明确的常见主题变体；不按任意后缀合并“旅行/时间旅行”“工作复盘/游戏复盘”等不同主题。
- 清理生成书册名的冗余后缀；清理后名称为空、仍含“手记”或过长时舍弃建议。
- 如新名称对应已有书册，转为已有书册推荐；已收录或存在歧义时舍弃重复建议。保留用户原有书册名。
- 关联标签只保留本次有效标签及用户手动标签，避免已过滤标签再次出现在书册建议中。
- 保留配图建议及计费信息。结构错误、未知书册别名和模型拒绝仍按原有错误/升级重试流程处理。

## 验证与发布边界

日常验证使用 provider、contracts、service、promptconfig、development、gateway 的相关测试与 `go vet`。

普通整理的单次真实验收由操作者显式开启。仅发送固定的阳台柠檬籽合成段落。测试调用当前 `promptconfig.JournalTextModel`，要求返回同一模型、正数输入和输出 token 及通过过滤且指向该事件的有效追问。用量来自供应商响应，不代表已核对账单。

```sh
JOURNAL_INSPIRATION_LIVE_CHECK=1 go test ./internal/journal/provider -run '^TestLiveJournalInspiration$' -count=1 -v
```

沿用隔离测试环境的 `JOURNAL_ARK_BASE_URL`（默认方舟北京官方地址）和 `JOURNAL_ARK_API_KEY`。仅官方地址优先使用可选的 `JOURNAL_AUDIO_STORY_API_KEY`。可用 `JOURNAL_ORGANIZE_POLICY_FILE` 加载已发布的 Journal revision JSON，保留提示词及参数并绑定当前文本模型。设置 `JOURNAL_INSPIRATION_OUTPUT` 为新的绝对文件路径，可导出仅含 `followups` 与 `highlights` 的 JSON，权限为 `0600`。已有文件不会被覆盖。默认不写文件。

`TestLiveJournalOrganizationQuality` 需显式设置 `JOURNAL_ORGANIZE_LIVE_CHECK=1`，使用真实配置的 Lite/Pro 模型和固定合成文本覆盖五种场景：持续复盘、情侣出游、一句短内容、复用带“手记”后缀的用户书册、已经收录且包含手动/拒绝标签。检查未经过筛选的模型输出，不能仅凭筛选后的结果判断 Prompt 合格。通过 `JOURNAL_ORGANIZE_EVIDENCE_DIR` 保留每次生成结果和失败诊断；不得使用私人手记替代合成素材。

可通过 `JOURNAL_ORGANIZE_POLICY_FILE` 载入线上已发布配置的快照；验收仅覆盖整理 Prompt，保留其模型参数和其他写作配置。这属于本地候选验证，不会发布线上配置。

App 的 `JournalOrganizationRealResultTests` 重放真实返回的生成字段，经实际分析服务写入磁盘，再重新打开 SwiftData 存储检查标签、建议和用户书册名。需要 `JOURNAL_ORGANIZE_APP_EVIDENCE_DIR` 与 `JOURNAL_ORGANIZE_APP_WORK_DIR`。Debug 书册 UI 验收入口可通过 `JOURNAL_ORGANIZE_REAL_RESULT` 展示同一真实结果；正式 App 不包含该入口。

线上 Prompt 有独立的已发布版本：部署新代码或修改默认值不会替换已有发布配置。发布时从当时的 current revision 创建新草稿，仅替换 `policy.journal.organize.prompt`，通过后台已有的预检、版本冲突检查及发布流程启用。不得用旧快照覆盖其余配置。

App 不因服务端模型版本改变而批量重做旧手记分析。用户主动“智能整理”可重新生成当前手记；无需重新上传历史内容或修改用户手动名称。
