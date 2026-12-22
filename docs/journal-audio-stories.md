# 有声手记

iPhone 与 iPad 沿用手记的共享网关和统一云端授权。每一篇仅由用户主动提交。应用从已保存的正文提取可外发的短句，保留本机的原文位置。请求中没有标题、图片、录音、定位字段、其他手记或播放选项。正文仍可能含有身份信息。

## 服务配置

1. 在现有共享环境执行 `0088_journal_audio_stories.sql`。保留已有的手记文本模型、加密存储、设备校验、授权和项目用量保护。云端 AI 同意版本统一为 `2026-12-22`，涵盖原有三项范围。
2. 在网关私有配置中提供同一项目的 `JOURNAL_AUDIO_STORY_API_KEY` 和按服务合同配置的 `JOURNAL_AUDIO_STORY_NANOS_PER_SECOND`。后者仅用于内部额度预留和实际时长结算。两者都未设置时只有有声手记服务不可用。测试环境只能用 journal-development 的独立音频凭据。不要把密钥写进 App、源码、客户端请求或日志。
3. `journal.audio_story.script` 由方舟 Pro 阅读整篇生成分场、演绎语气及连续原文范围。`journal.audio_story` 按时间轴调用 Seed Audio 1.5，整篇固定同一参考音色。只向固定地址发凭据，仅从指定方舟对象存储域取回成品和字幕。参见[音频生成 API](https://console.volcengine.com/ark/region:cn-beijing/docs/generate-audio-api)和[提示词指南](https://docs.volcengine.com/docs/ark/seed-audio-1-5-prompt-guide?lang=zh)。
4. 长文按场景分段，逐段核对 MP3 帧、字幕、原句覆盖与实际时长。合并时保留声音标识，丢弃失效的单段定位表。原句可能经过含蓄处理，返回的时间点始终对应原文索引。拒绝或结果不完整时整篇失败，不自动跳段。

## 任务与资料生命周期

- `POST /v1/journal/audio-stories` 使用同一个 UUID 作为请求头和正文中的任务编号。请求仅接受当前授权版本和按顺序提供的正文短句。限制为每篇 6000 个 Unicode 标量、650 个短句，每句最多 240 个标量。复用同一编号但改变输入会被拒绝。
- `GET /v1/journal/audio-stories/{taskID}` 只查状态。`GET /v1/journal/audio-stories/{taskID}/result` 返回 MP3 与原文时间点。普通手记等本机原子写入成功、受保护手记等内存接收成功后才回执。断网重连继续查原任务。
- `DELETE /v1/journal/audio-stories/{taskID}` 可重复调用，兼作取消与领取回执。撤回同意和订阅失效后仍允许有权的任务所有者清理。若取消先于创建到达，取消记录阻止迟到请求恢复生成。
- 自有数据库中，等待处理的正文与等待领取的成品分用途加密。开始执行时清空输入，剧本、临时链接和供应商字幕只在内存中使用。执行超时后不重复提交。撤回授权在同一事务中销毁相关载荷，账户删除级联清理。任务创建满 24 小时后不可再访问，执行端定期清理，维护进程补清。供应商按其服务条款处理资料，下载链接时效不能作为资料删除承诺。
- 正常回归使用隔离 MySQL、合成正文和可控的生成器。仅经授权的测试项目可显式运行 `TestLiveAudioStory` 或 `TestLiveListeningSet`。长文用例需要较长超时。后者将每篇首次结果写入指定的私有评测目录，拒绝覆盖。不得在评测目录或仓库保存真实手记。
