# 有声手记

iPhone 与 iPad 沿用手记的共享网关和统一云端授权。每一篇仅由用户主动提交。应用从已保存的正文提取可外发的短句，保留本机的原文位置。请求中没有手记标题、图片、录音、位置元数据、其他手记或播放偏好。正文仍可能含有身份信息。

## 服务配置

1. 在现有共享环境执行 `0088_journal_audio_stories.sql`。保留已有的手记文本模型、加密存储、设备校验、授权和项目用量保护。云端 AI 同意版本统一为 `2026-12-22.2`，涵盖原有三项范围。
2. 在网关私有配置中提供同一项目的 `JOURNAL_AUDIO_STORY_API_KEY` 和按服务合同配置的 `JOURNAL_AUDIO_STORY_NANOS_PER_SECOND`。后者仅用于内部额度预留和实际时长结算。两者都未设置时只有有声手记服务不可用。测试环境只能用 journal-development 的独立音频凭据。不要把密钥写进 App、源码、客户端请求或日志。
3. 本版复用四个 HTTP 操作和原有加密队列。客户端、网关、授权说明与中英文政策应配套交付。更新后须重新取得统一同意。不能把原有同意当成对新内容的授权。

### 生产环境

在 GitHub 的 `production` 环境设置 Secret `JOURNAL_AUDIO_STORY_API_KEY` 和变量 `JOURNAL_AUDIO_STORY_NANOS_PER_SECOND`。使用方舟 `journal` 项目独立密钥，仅授权 Doubao Seed Audio 1.5，取消默认全选和自定义接入点。无视频参考的每分钟 1 元折算为每秒 `16666667` 纳元。合同单价变化时更新变量并重新发布。

发布时两项一起覆盖候选版本的私有环境文件，保留其他设置。单独提供一项或费率无效会中止发布。只有生产网关接收实际值，其他服务和运维容器将这两项置空。不要修改活动版本的环境文件。

### 共享测试环境

由发布运维账号将测试项目的专用 Key 和每秒计价写入主机 `/opt/tellyouwhat/backend/.platform-test/journal-audio.env`（0600）。仅包含上面两项，禁止放进公共 `runtime.env`。Key 仅授权 Seed Audio 1.5。当前仅用文字和声音参考，[按输出时长计费](https://docs.volcengine.com/docs/ark/model-pricing?lang=zh)，按每分钟 1 元折算，预留取整到 16,666,667 纳元/秒。以实际合同为准。

下一次受管发布将其纳入测试版本的私有 `compose.env` 和摘要，只有测试网关接收这两项。发布会核对来源、实际容器和旧版配置。不要原地修改已登记的发布文件，已配置后的缺失或更换会中止晋升。生产独立配置，不继承测试凭据。

## 编剧、合成与试听

`POST /v1/journal/audio-stories` 的请求头和正文使用同一 UUID。同一阶段重连应通过原编号查询，不能用旧编号提交改动后的内容。三个用途的输入互斥。

| stage | 附带资料 | 结果 |
| --- | --- | --- |
| `script` | 顺序短句 `phrases`，并给出自然段末句编号 `through` 和心情等级 `mood`。0 表示未贴，1 到 5 对应五档心情。 | `script` 和 `voices`，不触发合成。 |
| `audio` | 已确认的 `script` 与原文短句的 Unicode 标量数 `weights`。不附原文、心情和备选建议。 | `recording` 中的 MP3、实际时长和原文短句起点。 |
| `preview` | `previewVoiceID`，使用固定合成示例，不接收手记内容。 | `recording` 中的试听样声。 |

- `journal.audio_story.script` 通过方舟 Pro 读完整篇。默认沿用原句，必要时给出完整替代台词。受限内容无法忠实表达时返回受限状态。每个演绎段按原文顺序覆盖到 `through`（从 1 开始）。客户端用本机原文计算差异。推荐声音与试听、合成共用[中文音色目录](https://docs.volcengine.com/docs/doubao-voice/tone-list-3?lang=zh)。更新目录需保持名称与声音编号唯一。
- `journal.audio_story` 将确认稿直接编排为 Seed Audio 1.5 声音脚本。每次演绎固定同一 `speaker://` 音色。台词与描述分开引用，环境声随场景变化。编剧给出的动作词须能在原文证据和台词中找到，否定、险些发生和静音设置不会自动补出设备操作。递物、夹菜、点头等动作没有明确声响依据时不自动配碰撞或摩擦声。用户可另写动作描述。按词提示音效叠入，不要求旁白停顿。提示词无法保证每次响声的时机与数量。
- 上限为 6,000 个 Unicode 标量、650 个短句，每句最多 240 个标量。单个提示最多 10,000 字符，结合预估时长优先在场景边界切分，最多 8 段。只向固定地址发凭据，仅从指定方舟对象存储域取回成品和字幕。详见[音频生成 API](https://docs.volcengine.com/docs/ark/generate-audio-api?lang=zh)和[提示词指南](https://docs.volcengine.com/docs/ark/seed-audio-1-5-prompt-guide?lang=zh)。
- 请求 44.1 kHz MP3 与 JSONL、SRT 双字幕。所有分段（包括末段）均显式传入 `watermark: false`，关闭 [Seed Audio 的片尾节奏标识](https://docs.volcengine.com/docs/ark/seed-audio-1-5?lang=zh)，不裁剪末句或环境声。先核对台词顺序、内容与末句，优先使用字级时间点，不可用时回退到句级。再按原文权重近似定位，`phrase` 从 0 开始。合并时按实际帧时长偏移，保留开头的 ID3 元数据和全部音频帧，移除无效的单段定位表。缺段、中断或字幕无法对齐时不交付半成品。

## 任务与资料生命周期

- `GET /v1/journal/audio-stories/{taskID}` 仅提供状态。`GET /v1/journal/audio-stories/{taskID}/result` 领取对应结果。普通手记在本机写入成功、受保护手记在内存接收成功后再回执。
- `DELETE /v1/journal/audio-stories/{taskID}` 可重复调用，兼作取消与领取回执。撤回同意和订阅失效后仍允许任务所有者清理。取消先于创建时，取消记录阻止迟到请求恢复生成。
- 在自有数据库中，待处理的正文或确认稿与待领取的剧本或音频按用途分开加密。开始执行时清空输入，临时链接和供应商字幕只在内存中使用。发生执行超时不重复提交。撤回授权在同一事务中销毁相关载荷，账户删除级联清理。任务创建满 24 小时后不可再访问，执行端定期清理，维护进程补清。供应商按其服务条款处理资料。
- 常规回归使用隔离 MySQL、合成正文和可控生成器。仅经授权的手记测试项目可显式运行 `TestLiveAudioStory` 或 `TestLiveListeningSet`。后者要求 `JOURNAL_LIVE_LISTENING_SET=1` 和空的私有 `JOURNAL_AUDIO_STORY_EVIDENCE` 目录，逐篇保存首次结果并拒绝覆盖。长篇用例需留足超时。评测目录与代码仓库均不得存储真实手记或密钥。
