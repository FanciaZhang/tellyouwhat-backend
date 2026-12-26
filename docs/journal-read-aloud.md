# 手记全文朗读

手记使用一份精选目录，可以同时发布豆包 2.0 和 3.0 音色。App 只提交声音 ID 和能力版本，网关按已发布的音色调用对应服务，失败时不会换声音重试。供应商开通、服务发布、目录发布和用户实际听到声音需要分别验证。开发环境只用合成文字和测试身份。

## 配置与发布

测试和正式项目各自核对所选音色需要的火山引擎语音合成权限。发布混合目录前确认同一项目可使用 2.0 和 3.0。网关和管理后台各用本环境的 `JOURNAL_TTS_API_KEY_FILE`，指向私有纯文本文件，最多 8 KiB，禁止符号链接、组或其他用户读取以及请求头控制字符。客户端不接触项目密钥。读取公开候选无需云账号访问密钥或合成请求。

在[豆包语音控制台](https://docs.volcengine.com/docs/doubao-voice/console-guidance?lang=zh)切到目标项目，再核对服务和 API Key。正式环境使用手记项目自己的密钥。部署前后只核对项目、启用状态和密钥更新时间，不记录密钥值。轮换后确认网关与后台都已切换到同一份新凭据。

| 配置 | 用途 |
| --- | --- |
| `JOURNAL_TTS_WRITES_ENABLED=true` | 允许管理员操作音色目录 |
| `JOURNAL_TTS_PROBE_DAILY_CHARACTERS` | 共享每日验证字符额度，默认 33,333 |
| `JOURNAL_TTS_ENABLED=true` | 运行网关合成会话，须配费用保护与持久存储 |
| `JOURNAL_TTS_MONTHLY_CHARACTERS` | 启用合成时必填，每订阅周期正文字符额度 |
| `JOURNAL_TTS_PREVIEW_DAILY_CHARACTERS` | 每订阅每天个性化试听额度，默认 1,000 字符 |
| `JOURNAL_READ_ALOUD_SIMULATOR_CREDENTIALS_FILE` | 隔离开发环境可选的私有模拟器登记文件 |

每个环境单独操作。先更新网关、管理后台以及 iOS、macOS 客户端，再发布混合目录。仅识别 3.0 的旧客户端会拒绝整个混合目录。更新代码不会改动已发布内容。网关拒绝模型不符或未发布的目录，空列表不提供云朗读。执行发布需要单独授权。

1. 在「AI 管理 → 手记 · 朗读音色」点「挑选豆包音色」。备选库沿用[3.0 官方音色表](https://docs.volcengine.com/docs/doubao-voice/voice-list-3-0-1?lang=zh)中的 69 个独立 ID，只从[2.0 官方音色表](https://docs.volcengine.com/docs/doubao-voice/tone-list-3?lang=zh)补充熊二（`zh_male_xionger_uranus_bigtts`）。目录里已有的声音不重复列出。缺少熊二时预选它，允许取消。点击「加入草稿」只加入勾选项，标记为待核对计费，原有启用状态、排序及默认声音保持不变。手动添加或导入的音色仍需单独启用。
2. 核对项目权限及标准计费后，可使用公开样文逐一验证。批量验证默认只处理已启用且缺少验证的候选，未启用项要另行勾选。主样本保留完整预览，其余按语言、风格、方言和音调边界用短句检测。失败后用原幂等键查结果。管理员也可选「直接开放已选音色」，明确确认后跳过付费合成，不会启用未选候选或生成验证证据。
3. 预览差异，确认只增加选中的声音后点击「确认发布」。`0069` 的版本指针在事务中校验基准版本后切换。保留发布历史和审计，需要撤回时将前一版载入草稿并确认发布。审批与合成证据绑定资源、声音 ID、样文、语言和控制参数、计费类别的摘要。仅改展示名称或排序无需重新验证。
4. 检查 `GET /v1/journal/read-aloud/voices` 的默认值、顺序、语言、ETag 和 304。目录缓存最长四小时。`/api/v1/journal/read-aloud/catalog` 下的运营接口复用管理员权限、同源 CSRF 与审计，禁止从客户端写入验证凭证或复写模型。
5. 在对应环境用测试身份复核多语段落、预览、字幕、取消、断线恢复与用量。禁止在测试环境使用真实私人手记。正式项目合成、部署、发布和购买资源需要相应授权。

### 目录正常但合成失败

有付费验证授权时，先选一个默认音色，用公开样文验证。供应商拒绝项目或音色访问时，后台显示 `voice_provider_access_denied`，应核对密钥归属、模型和音色权限。供应商报告额度不足时显示 `voice_provider_credits_exhausted`，应检查余额及计费状态。两种情况都会停止后续批量验证并保留原请求。不要把供应商拒绝访问当作管理员登录失效，也不要重复购买验证。修复后分别记录后台合成和 App 的实际朗读结果。

## 声音与正文

3.0 备选库含中文 38 款、英文 31 款。熊二 2.0 先提供中文普通话。App 展示的数量和顺序取决于实际发布的选择。以同一篇三段共 399 字的虚构手记比较叙述、对话和结尾，再分别对照英文和日语样音。中文推荐依次为知性女声、云舟、团子、小何、温柔小雅、深夜播客。英文推荐依次为 Jamie、Stokie、Peter、Dacey、Hank、Scarlet。推荐顺序下中文和日语优先知性女声，英文优先 Jamie。日语显式传 `ja`。标明粤语、四川、河南或长沙口音的声音用相应语言代码。每个声音只声明审核过的语言集合。

App 按段识别可朗读文字，保留注音所对应的原字，拼音和假名注音只辅助判断。用户手动选择按语言独立保存。缺少对应云声音的段落用系统声音。语言随音色一起进入合成身份和缓存键。试听使用公开范文，服务端拒绝在试听中传入私人正文。

3.0 支持[行内语气标签](https://docs.volcengine.com/docs/doubao-voice/audio-emotion-tag-inline-best-practices?lang=zh)。`[laughs]`、`[轻笑]`、😂、🤭 等可生成声音，笑脸或泪脸可影响语气。已知心情贴纸只在所在段落没有明确提示时提供语气，图片不上传。普通括号文字如 `[雨伞]` 必须保留。2.0 只发送可朗读正文，跳过已识别的 3.0 标签和对应表情。仅有标签或表情不发起付费合成。

## 合成与计费

两种版本共用受限 HTTPS 客户端、24 kHz 单声道 PCM16、240 秒音频上限及项目预算。禁止重定向。供应商凭据、字幕原文和合成正文不进入日志。

| 音色 API | 请求与完成条件 | 用量和标准单价 |
| --- | --- | --- |
| [2.0 HTTP 单向流](https://docs.volcengine.com/docs/doubao-voice/unidirectional-streaming-text-to-speech-http?lang=zh) | 资源 `seed-tts-2.0`，正文指定 `speaker`，完整音频和 `code=20000000` 结束帧 | `usage.text_words`，一个汉字计一字符，3 元／万字符 |
| [3.0 HTTP 单向流](https://docs.volcengine.com/docs/doubao-voice/seed-tts-3-0-http-streaming?lang=zh) | 模型 `doubao-seed-tts-3.0`，URL 指定音色，`ready`、完整音频和正常关闭的 `final` | `usage.characters`，一个汉字计两字符，1.50 元／万字符 |

- 服务端从对齐事件恢复相对时间，依次映射到去除情感标签前、文字清洗前的 UTF-16 偏移。2.0 普通中英文使用字幕，方言和其他文字使用短句音频边界。3.0 对不支持字幕的显式语言同样按短句计算实际音频边界。短句最多 120 个 UTF-8 字节，不拆开标签。`timing` 为可替换的完整快照，重连按原 PCM 游标恢复。
- `0068` 以原始指纹和请求 UUID 保护一次订阅额度申请。用户额度采用清洗后字符数。项目按每段实际送出的文本和对应版本[标准价格](https://docs.volcengine.com/docs/doubao-voice/billing-instructions?lang=zh)预留，按供应商返回的用量结算。结果未知时保留预留，断线和取消仍执行结算。标价估算不体现免费额度、折扣或最终账单。

## 正文合成失败与恢复

诊断时以每次合成的最终状态为准。创建和事件流的 HTTP 200 只表示网关接收了请求。用 `journal_read_aloud_requests` 按 `purpose = 'journal'` 汇总时，分别列出成功、取消、失败和用量未知。多段手记会有多次请求，不能据此统计整篇播放完成率。

1. 网关先验证原请求的 900 字节上限并绑定原始指纹，再提取可以朗读的文字。去除不可见字符、装饰符号、网址、成对的代码围栏及其中的代码，保留链接标题、数字和普通文字。围栏须由同一符号闭合，结束标记至少与起始标记等长。App 在分段发送前跨正文段落匹配，网关在单次请求内复核。清洗后没有文字或数字，直接返回 422 和 `read_aloud_no_readable_text`，不申请额度。合成按清洗结果计量，字幕位置映射回请求原文的 UTF-16 偏移。
2. 正文只在首次尝试没有输出音频、字幕和计费用量时，针对建连失败、并发拒绝、临时网关错误或豆包内部错误退避重试一次。等待 300 到 550 毫秒，遵守更长的 `Retry-After`。要求等待超过两秒、剩余时间不足或请求已取消就停止。权限不足、预算保护、内容不适合朗读、响应中断或结算失败均不自动重试。试听与运营探测沿用单次请求。
3. 用户侧保留同一份字符申请。再次调用供应商前复查授权和音色策略，重新申请项目费用，每次不确定的供应商支出均保留。成功恢复只结算一次用户用量。重复提交相同业务 ID 只读取原来的状态。客户端断线从已收 PCM 字节游标继续，不能用新的 ID 自动重新消费。
4. 网关日志 `journal read aloud rejected` 记录清洗拦截，`journal read aloud attempt` 记录失败及第二次尝试。用 `request_id` 关联，按 `reason`、`provider_http`、`provider_code`、`attempt`、`retry`、`audio_bytes`、`usage_known` 和 `elapsed_ms` 区分原因。首轮 `retry=true` 只表示计划重试，二次 `recovered` 表示拿到完整音频，最终结算仍查字符账本。日志不含正文、上游消息、声音样本、用户标识或密钥。

## 会话与权限

| 方法与路径 | 行为 |
| --- | --- |
| `POST /v1/journal/read-aloud/syntheses` | 用请求 UUID 创建一次合成。同一身份不能用原 ID 更换文本或参数。JSON 上限 8 KiB |
| `GET /v1/journal/read-aloud/syntheses/{id}` | 查询持久请求状态及短期音频是否还可恢复 |
| `GET /v1/journal/read-aloud/syntheses/{id}/events?after=N` | SSE 读取 PCM16 音频和最终状态。N 为已接收的偶数、排他字节游标，独立于供应商分帧 |
| `DELETE /v1/journal/read-aloud/syntheses/{id}` | 停止在途合成并清除短期音频。重复取消不创建任务或重试供应商 |
| `GET /v1/journal/read-aloud/allowance?purpose=journal` | 查询正文或 preview 的独立字符额度和周期结束时间 |

每次创建均校验当前目录、音色版本和能力。实际付费调用前再次检查授权与启用状态。个性化试听只接受空文本，由服务端选择公开短句，不能通过试听额度上传私人正文。API 不接受供应商密钥、资源标识或客户端自报额度。

服务端只在内存中暂存音频，最多 32 个会话、每订阅 2 个会话及 64 MiB 音频载荷。最多同时处理 64 条音频读取流。合成任务最长一分钟，完成结果保留约 90 秒供断线恢复，未完成缓冲最长三分钟。上游极小或奇数字节分片先合并，客户端只收到完整 PCM16 采样，分帧数量不使内存无界增长。

HTTP 断开结束读取，不取消已经创建的付费任务。重新读取原字节游标不调用供应商。明确停止或撤回才取消任务并释放音频。授权状态暂不可核实时暂停输出，保留原任务。不会将连接取消或数据库故障当成用户撤回。进程重启或缓冲过期后仍保留请求及费用状态，但不重建音频，返回不可恢复信息，由用户明确决定是否创建新请求。

正文按原始购买日期的月周期计额，个性化试听按 UTC 日计额。同一订阅跨设备共享字符账户，各设备的授权独立。过期订阅不能发起新合成。统一云授权按 [Journal 开发授权](journal-development-entitlements.md) 一次写入三个作用域，缺失、混合或过期的选择无效。撤回后终止相应身份的在途会话并清除缓冲。

## 受限模拟器身份

服务端已接入 `internal/journal/simulatortest`。它只替换显式测试身份的认证与订阅来源。普通设备继续使用 App Attest 和真实 Apple Sandbox / Production 购买。默认关闭，`APP_ENV=production`、其他 App、正式 Bundle ID、其他或多个 Host 都不能启用。固定允许的身份为 `cn.tellyouwhat.journalapp.dev` 和 `api-test.journal.tellyouwhat.cn`。

登记文件是版本为 1 的 JSON，包含 `credentials`。每项保存 `keyID`（`simulator_` 加规范 UUID）、Ed25519 `publicKey`（标准 Base64）、`subjectID`（规范 UUID）、`issuedAt`、`expiresAt`、`revoked`、可空的 `subscriptionStartedAt` / `subscriptionExpiresAt`，以及 `journalCharacters` / `previewCharacters`。不保存私钥、Apple 交易或设备证明。文件及其直接父目录必须私有、无符号链接。文件最多 32 KiB、16 个身份，单个身份有效期不超过 24 小时。每次认证和流授权重读，撤销或文件异常后停止授权。

同一 `subjectID` 的多个测试密钥共享 `simulator:<UUID>` 字符账户，额度和订阅周期必须一致。各密钥的隐私授权独立。订阅日期全空表示未订阅，过去的到期时间表示已到期。测试字符上限由服务端登记，正文最多 100,000、试听最多 10,000，仍受现有项目总费用上限约束。

客户端沿用公开的 App Attest challenge 接口取得绑定 `keyID` 的随机 nonce，但不注册虚构的 Apple 密钥。业务请求显式增加 `X-Tellyouwhat-Authentication: journal-simulator-v1`，其余请求 UUID、Key ID、Nonce、Timestamp、Assertion 头沿用现有名称。Assertion 是以下 UTF-8 文本的 Ed25519 签名，使用标准 Base64 编码。各行之间仅一个换行，末尾没有换行。

```text
journal-simulator-v1
cn.tellyouwhat.journalapp.dev
api-test.journal.tellyouwhat.cn
<keyID>
<RequestBindingDigest>
```

`RequestBindingDigest` 使用既有规范。使用大写 HTTP 方法、包含原始查询串的请求 URI、请求 UUID、nonce、RFC3339 时间和正文 SHA-256，以换行连接后计算 SHA-256 十六进制摘要。正常 App Attest 的路径绑定不变。签名有效后才原子消费既有 nonce。过期、未知 nonce 和重放被拒绝，未知或重复认证类型不回退普通认证。

受限模拟器使用 `0071` 的独立授权表，不写入 App Attest 或真实购买记录。测试网关从 `compose.platform-read-aloud-test.yaml` 的只读挂载读取 `simulators.json`。凭据列表可为空，必须显式提供。测试完成后撤销身份，清理测试资料。不得随备份还原重新授权临时身份。

### 同一测试身份的整理与配图

已登记且具有有效开发授权的模拟器可用合成手记验证保存后的整理、创建配图、查询进度、取图和取消。仍需统一授权，仍由测试网关调用实际模型并执行项目费用控制。整理在预留阶段被预算挡下时返回 `failed / project_budget_exceeded`。只有结果不明的上游调用才按 `uncertain` 处理，不能自动重放。

模拟器没有 Apple 设备记录。配图任务按测试密钥隔离，使用网关的载荷加密和测试 Redis，每个临时凭据最多 16 个不同请求。领取任务和取消均校验版本。撤回同意会清除该密钥的输入、图片和队列，仅保留已用请求 UUID 防止再次消费。临时记录最迟随凭据过期。测试结束先在 App 撤回云授权，再移除该凭据和开发授权。普通设备沿用原有存储和身份验证。
