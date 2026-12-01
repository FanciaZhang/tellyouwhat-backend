# 相册环境与部署

**历史运维资料。** 现有备份和恢复工具继续按已登记版本使用。以下服务部署、COS 探针及镜像示例对应退役前的 Git 源码 `21c3bc69`。主干的共享网关已移除相册 API。

目标为每个环境一个共享 API 网关。`cmd/gateway` 直接装配相册路由，`cmd/albumworker` 继续独立处理媒体；以下独立 API 部署记录描述现存服务，迁移完成前保留其数据与恢复材料。`compose.albums-production.yaml` 现仅包含 MySQL、Redis、迁移及媒体 worker，不再创建独立生产 API。


`cmd/albumgateway` 装配 MySQL 账户、加密 Apple refresh grant、单次登录挑战、可撤销会话、Redis 限流、上传/分片/图库/日常副本和订阅接口。`cmd/albumworker` 执行归档验证和媒体处理。新登录账户容量为零；正式容量须验证订阅，独立开发身份只能获得明确账户、额度和有效期的测试授权。

`compose.albums-test.yaml` 是独立 Compose 项目：固定 `albums_test` 数据库、专用 MySQL 卷、专用 Redis 和网络、仅 `127.0.0.1:18090` 的 API 入口。迁移全部在这个新库运行。启动服务前检查身份表、上传/分片/派生/实况表与 COS 版本控制；运行中 `/readyz` 检查数据库、Redis 和退出状态。健康检查不等于 worker、Apple、转码或原件恢复通过。

当前 `tellyouwhat-albums-1251995834` 专用于相册开发联调；测试原件/派生前缀全部处于这个测试桶内。正式服务启用前配置独立正式桶与身份，正式数据不得接入此测试栈；不能通过复用这个数据库或桶把测试环境直接当作正式服务。

2026-10-14：测试域名已切到 `fb2cf96` 的 API/worker，Compose 项目 `tellyouwhat-albums-test-next`，本机端口 18091，独立数据库迁移至 0062。旧库备份完整恢复比对、迁移、新服务启动、公网鉴权及 Apple TEST 幂等重放通过。旧 API/worker 已停止，0040 数据库卷与配置保留；切换后产生的新数据不能通过回退旧卷丢弃。Sandbox 订阅核验开启，真实登录和购买未验收；媒体处理、分享、回收及正式销售保持关闭。[升级证据](../../docs/evidence/albums-test-upgrade-2026-10-14.json)。

## 凭据与准备

1. 服务器 `/opt/tellyouwhat/albums-test/` 专用目录，所有者为部署用户，权限 `0700`。核对现有服务内存/磁盘余量、18090 端口和 Docker 子网，默认子网 `172.29.90.0/24`；实际 host gateway 必须与 `ALBUM_TEST_PROXY_CIDR` 一致。
2. `test.env.example` 复制为私有 `.env.compose-albums-test`，只供 Compose 插值；`runtime.env.example` 复制为独立 `.env.albums-test`，只供应用 `env_file`。两个文件均 `0600`；前者的 root 数据库密码不能传给 API/worker。密码分别生成，数据库/Redis 密码使用随机十六进制，避免 DSN/URL/Compose 转义问题。
3. Apple Sign in `.p8` 必须实际授权团队 `T6DD96HY2B` 与 App ID `cn.tellyouwhat.albums`。加密密钥、登录 IP HMAC 密钥各生成独立随机 32 字节，再以标准 Base64 保存到对应文件。应用拒绝同一密钥、非法格式、公共可读或可写文件。须保留加密密钥，换掉它会导致既有 Apple grant 无法解密。
4. `secrets/` 在宿主机设为 `root:65532 0750`，三个文件设为 `root:65532 0440`，让容器 UID/GID 65532 可读。只把该目录挂给 API；worker 不接收 Apple 私钥和账户加密文件。密钥不进入 Git、App、日志或聊天。
5. 腾讯 CAM 新身份分别命名 `albums-test-upload`、`albums-test-backend`，分别绑定 `cam-upload.policy.json`、`cam-backend.policy.json`；保留独立 Secret ID/Key。2026-10-12 经用户当次确认，两份策略已分别绑定；控制台核对各身份只有这一条直接策略、无随组权限。新密钥保存在本机与测试服务器的受限目录，未进入仓库。上传身份只写暂存；后端直接读写权限限于开发桶的相册范围，管理分片并查询/提交媒体任务。两份策略没有对象永久删除、ACL/桶管理、其他桶或 CAM 管理权限。若身份另有策略，必须核对总权限。

数据万象[异步任务接口](https://cloud.tencent.com/document/product/460/84789)还要求 `cam:PassRole`。`cam-media-role.policy.json` 只允许后端传递 `CI_QCSRole`；它不限制该角色本身可访问的 COS 数据，因此不能单独绑定来解锁处理。

2026-10-13 控制台只列出相册这一个 CI 桶，但共享 `CI_QCSRole` 自 2018 年存在，调整前关联 `QcloudPartAccessForCIRole`、`QcloudAccessForCIRole` 和 `QcloudCOSDataFullControl`，没有权限边界。桶列表不能证明所有旧业务都不依赖此角色。公开提交任务说明及当前 SDK `CreateMediaJobsOptions` 未提供可确认的自定义角色参数；不要编造一个独立角色并宣称任务会使用它。

**用户明确确认后已应用**：共享角色只绑定 `AlbumsTestCIMediaService`（289600252，版本 2），原三条策略已解除；`AlbumsTestCIMediaPassRole`（289601206）只关联 `albums-test-backend`。新服务策略只允许读取相册测试桶的 `albums/originals/*` 和 `albums/video-previews/*`，写入及分片管理仅限 `albums/video-previews/*`。当前视频及实况动态派生由 `SubmitVideoOnce` 使用此输出目录；静态图片仍通过现有同步图片适配器处理。没有对象删除、原件写入、桶管理、跨桶、CAM 或其他云服务权限。此替换限制整个共享 CI 角色，旧业务若依赖它可能停止处理；不能仅增加受限策略却保留原来的宽泛策略。

执行顺序：记录原关联策略 ID，创建并绑定 `AlbumsTestCIMediaService`，移除原三条策略并核对只剩新策略，然后创建/绑定 `AlbumsTestCIMediaPassRole` 到后端身份。以合成短视频验证当前桶内读取与派生输出，并验证越出目录/跨桶/写原件的任务失败，核对精确对象版本及大小；错误按最小所需权限定位，不能扩大为 `cos:*` 或 `cam:*`。自动处理仍保持关闭直到真实媒体链路通过。若需回滚，先撤销新增 PassRole，再恢复之前的角色关联，避免后端重新获得宽泛间接访问。角色会话与权限变更可能有传播延迟，必须重新验证，不能把控制台绑定成功当作隔离已通过。

首次真实任务在写 COS 时返回 `ResourceAccessDenied`，已先撤销 PassRole、再恢复原角色三条策略。对照[腾讯持久化权限说明](https://cloud.tencent.com/document/product/460/36239)，在服务策略及后端策略中补齐仅限预览目录的 `cos:UploadPart` 后重新应用；后端策略 289454608 当前为版本 2。第二次真实任务成功，输出 H.264/AAC 可完整解码；读取 staging、写入 originals、写入 derivatives 三项任务均以 `ResourceAccessDenied` 失败，源对象最新版本和字节未变。探针视频 89,230 字节、输出 93,014 字节，本次验证权限和处理连通，不证明压缩收益。跨桶、真实实况、完整应用及并发/大文件仍未验证，自动处理保持关闭。详见 `docs/evidence/albums-ci-role-change-2026-10-13.json`。

`python3 deploy/albums/cam_policy_test.py` 的 3 项检查只验证本地简单 allow-list 范围及 PassRole 目标，不模拟腾讯 CAM。真实探针通过 `ALBUM_CI_ROLE_PROBE=1 go run deploy/albums/ci_role_probe.go <合成小MP4> <输出目录>` 手动执行；固定测试桶和队列、每次随机键、不删除数据，不纳入自动测试。它仅使用后端测试身份，结果代表该身份与当前服务角色的组合权限。

正式视频适配器另用显式付费测试验证：`ALBUM_CI_ADAPTER_PROBE=1 ALBUM_CI_ADAPTER_DIRECTORY=<合成素材目录> go test -tags albums_live ./internal/albums -run '^TestLiveCOSVideoAdapter$' -count=1 -v`。目录内必须有不超过 16 MiB 的合成 `source.mp4`；结果为固定版本下载的 `output.mp4` 和不含凭据的 `adapter-evidence.json`。测试只用固定开发桶、随机原件/输出键，读取已授权的本机两份凭据，不删除云对象，也不启用 worker。2026-10-13 已覆盖 29.97 fps 无声、60 fps 无声及 90° 旋转的 30 fps 双声道素材，正式 Inspect/Submit/Poll/Find/Verify 全部通过，详细范围与首次失败见 `docs/evidence/albums-ci-video-adapter-2026-10-13.json`。这不替代 App 登录、上传、系统写回和原件删除的端到端验收。

权限格式及操作依据：[COS 分片上传](https://cloud.tencent.com/document/product/436/65644)、[COS 复制](https://intl.cloud.tencent.com/zh/document/product/436/78078)、[CI 授权粒度](https://cloud.tencent.com/document/product/460/41741)。CAM 文件通过静态范围检查也不证明真实服务会允许/拒绝；2026-10-12 已用合成字节验证真实暂存上传、普通 COPY 的固定版本归档/读取及哈希、分片初始化/上传/列举/合并；上传读暂存/写归档、后端越出相册前缀写入/读取桶 ACL 均返回 403。跨桶与分片复制仍待单独验证；永久删除拒绝及 CI 同桶目录边界的后续实测见本文对应记录。派生回收保持关闭，所需版本列举/永久删除权限后续单独配置和验收。

## 构建与接入

### 相册订阅与容量

`ALBUM_SUBSCRIPTIONS_ENABLED` 默认关闭。打开前配置相册专属 App Store API issuer、key ID、P8 私有文件、Apple 官方信任根 PEM；生产还要求相册数字 App Apple ID。私有文件与已有登录密钥一起挂载到 API 的 `/album-secrets`，不传给派生 Worker。测试部署只认 Sandbox，生产只认 Production，不使用其他 App 的权益或环境回退。

年度 SKU 草案为 `albums.cloud.50gb.annual`、`albums.cloud.500gb.annual`，容量分别为十进制 50/500 GB；这些标识尚未代表 App Store 中已经开售的商品，价格由 StoreKit 返回。购买时 `appAccountToken` 必须为相册稳定账户 UUID。`POST /v1/albums/subscription/transactions` 只接收交易 JWS；后端验证签名、App、环境和账户，再查询 Apple 当前全部订阅状态，不信任客户端声明的 SKU、容量或到期日。原始订阅链只能属于一个账户；多个有效链取最大容量，不叠加。账户修订号和签名时间拒绝过期并发结果。

`GET /v1/albums/subscription` 返回有效容量、已用与预留字节、有效期、核验有效期及六个自然月的保留截止日。没有已验证订阅的新账户无法新增上传，即使数据库旧投影残留容量也不放行。时钟到期或降档限制新增预留及 PUT/分片/实况上传授权；已预留且已上传的数据仍能完成校验，已用容量与原件保留。新授权链接同时受套餐有效期及 15 分钟核验期限限制；已签发链接在到期前仍可能有效，不能宣称退款瞬间撤销。

启用订阅时，API 同时接收 `POST /v1/albums/subscription/notifications`，无需用户会话，只接受 Apple V2 的 `signedPayload`，且严格验证签名、相册 App、环境和账户。配置通知 URL 时分别使用对应 Sandbox/Production 服务的 HTTPS 地址，不能混用。通知触发 Apple 当前状态查询；容量和语义指纹同一事务提交后才返回 200。相同 UUID 和内容的重复通知只确认已处理；签名无效返回 422，Apple/数据库故障返回 503，供 Apple 重试。TEST 仅记录已验证诊断事件，不授予容量。通知原文、交易 JWS 和私钥不入日志或通知表。

API 内四个工作协程核验持久订阅链：有效订阅每 5 分钟，失效订阅每天。数据库一分钟租约和令牌隔离多实例及重启，账户修订号拒绝迟到查询；失败按 1/2/4/8/16/32 分钟重试，保留已有状态。超过 15 分钟仍未成功核验时，`verificationPending=true`，保留现有内容与容量展示，暂时停止新增上传和签发写入授权。App Store 私钥只在 API，媒体 Worker 不持有。

到期提醒已具备默认关闭的发送调度，见下节；六个月后所有历史版本的永久清理仍需实现和验收，自动清理继续关闭。真实 Sandbox 购买、升降档、退款、通知与账号恢复也需要单独验收，受控 Apple 响应及测试证书的本地测试不证明真实商品已经可购买或 Apple 已接入此通知地址。

### 保留截止推送

迁移必须包含 0033。`ALBUM_PUSH_ENVIRONMENT` 控制设备注册，`ALBUM_RETENTION_PUSH_ENABLED=false` 独立关闭发送；打开前要求订阅核验启用、推送环境与 App 的实际 aps-environment 一致，以及独立 `ALBUM_APNS_KEY_ID` / `ALBUM_APNS_KEY_FILE`。P8 文件只放 API 的私有 `/album-secrets` 挂载，不复用登录或 App Store key，不进入 App/worker。完成真机验收前保持关闭。

同一 `.dev` 测试服务同时支持 Ad Hoc 与 Xcode 直装时，设置 `ALBUM_PUSH_ENVIRONMENT=production` 和 `ALBUM_PUSH_ALLOW_DEVELOPMENT=true`。客户端通过 `X-Album-Push-Environment` 指定最终签名的通道；省略时兼容旧客户端，使用服务端默认值。只有 test 部署、`.dev` 身份和 production 默认值能启用双通道；正式服务保持单一 production。注册仍绑定已认证会话，切换通道会递增另一侧 revision 并清除令牌，旧请求不能重新激活它。提醒只有两侧待发送项均处理后才完成；已接受项不会因另一侧重试而重复发送。

双通道发送还必须显式配置 `ALBUM_APNS_DEVELOPMENT_KEY_ID` / `ALBUM_APNS_DEVELOPMENT_KEY_FILE`，不自动复用 production key。优先使用仅关联相册对应 Bundle ID 的独立环境 key；Apple 的新 topic-specific key 仅用于一个 APNs 环境，参见 [Apple token-based APNs](https://developer.apple.com/documentation/usernotifications/establishing-a-token-based-connection-to-apns)。这些代码和配置不代表已创建推送 key 或已通过真机收件验收。

每次领取都重新查询所有已知购买链，再逐设备复核账户修订和注册资格。新发现的账户所属购买链需完成权益对账后才能发送旧提醒。单次最多 16 个设备，未结束部分通过租约和逐设备回执续做。APNs 接收不代表设备显示，网络结果不明时可能重复，已经接收的通知无法撤回。

排查使用 `album_retention_deliveries.state`：accepted 表示 APNs 接收，pending 按 available_at 重试，rejected 表示当前注册代次的本阶段尝试已停止。父任务 delivered 仅表示阶段结束且至少一台设备被 APNs 接收。运行日志只记录通用延后事件，禁止记录设备令牌、密钥或完整 provider URL。没有可用设备时保留重查机会；自然登录会话到期不撤销已授权提醒，显式退出与已记录的授权撤销会阻止后续目标读取。

### 原件授权分享

`ALBUM_SHARING_ENABLED` 默认关闭。启用需要订阅环境明确为 Sandbox/Production、已核验的完整原件、`ALBUM_SHARE_SITE_ORIGIN` 的精确 HTTPS 网页源，以及独立 `ALBUM_SHARE_KEY_FILE`。该文件包含随机 32 字节的标准 Base64，与账户加密和限流密钥分离，权限同其他私有文件；只挂载到 API。轮换时把旧钥留在 `ALBUM_SHARE_PREVIOUS_KEY_FILE`，直至旧钥产生的有效链接及重试窗口结束（最长 30 天，领取授权最长一小时）。已派发的凭据使用数据库摘要验证，但缺少旧钥时不能重现旧链接或重试响应，不应提前移除。

已登录用户可为单个不可变版本创建、列举与撤销链接，有效期 1 小时至 30 天、领取上限 1–100，每份版本最多 32 个有效分享。提取码可选，4–64 个 Unicode 字符；仅保存 Argon2id 加盐证明。网页片段携带链接凭据，三个精确 POST 路径接收 JSON，不以查询参数传凭据。CORS 只允许该网页源，不使用账户 cookies 或浏览器 Authorization。

一次“领取”获取一小时下载授权，包含实况照片、配对视频及这份版本的其他原件；同一请求重试不额外计数。下载地址最长五分钟，固定 COS 对象版本，并受领取、链接及当前六个自然月保留截止日共同约束。刷新地址不再次领取；撤销停止新领取和地址刷新，已发出地址到期前可能仍可用。暂停或删除中的账户拒绝分享，不改变原件、系统副本和已用容量。原件可能包含位置等原始元数据。

图片与视频下载由 COS 直连，领取次数不等于实际下载次数。静态网页仅显示、领取和按需获取地址，没有上传或自动下载。真实 HTTPS/COS 下载、提取码、计数及撤销需独立联调后启用；本地受控服务测试不证明公网服务已经开放。

使用已评审提交的干净源码 checkout，将完整 Git SHA 写入 `ALBUM_TEST_IMAGE_TAG`。PR 容器构建只验证、不发布镜像；在独立测试目录按这个提交构建三份镜像，不能把移动的 `main` 标签当成相册 PR 的产物。

```sh
docker compose --env-file /opt/tellyouwhat/albums-test/.env.compose-albums-test \
  -f compose.albums-test.yaml config --quiet
docker compose --env-file /opt/tellyouwhat/albums-test/.env.compose-albums-test \
  -f compose.albums-test.yaml build albumgateway albumworker migrate
docker compose --env-file /opt/tellyouwhat/albums-test/.env.compose-albums-test \
  -f compose.albums-test.yaml up -d
curl --fail --silent --show-error -H 'Host: api.albums.tellyouwhat.cn' \
  http://127.0.0.1:18090/readyz
```

仅渲染 `Caddyfile.external` 的公开域名和端口并导入现有 Caddyfile；完整配置验证后 reload。核对相册公网 HTTPS、未知路径 404、其他既有域名健康。凭据环境文件不得交给 Caddy。测试失败可单独 `docker compose … stop albumgateway albumworker`；保留测试数据库和对象用于恢复，普通停止不用 `down -v`。

## 接入通过条件

- Apple App ID/Sign in Key 与真实授权匹配，退出、重启及另一进程的会话撤销正确；伪造转发头不能绕过限流。
- 以程序生成媒体完成真实原件上传、精确版本归档校验、图片/视频处理、完整实况对上传/读取/系统保存；记录源码 SHA、对象版本、大小/哈希、任务和计费证据。处理开关按实测结果逐项启用。
- 验证上传身份无法读取或写归档、操作其他桶；后端直接 COS 请求无法操作其他桶、修改权限或永久删除。另行核实 CI 服务角色的间接读写边界，不能用直接 COS 的拒绝结果替代它。不得用扩大到 `*` 权限解决 403。
- 为真实测试账户装配受审计的测试权益，或完成订阅权益验证后才授权容量。当前没有开放临时容量接口，也没有客户端指定账户/额度入口。
- 原件安全释放、实况/视频画质、真机发热/后台/微信/短信、费用和清理均独立验收。当前仅有受控服务装配验证，尚未实际部署此栈或启动付费处理。


回收站需要迁移 0034。`ALBUM_TRASH_ENABLED` 默认 false，只有明确值 true 开放 trash/restore；变更流和状态读取可提前接入更新后的客户端。启用前需验收原生删除标记、恢复及旧缓存升级；旧版本发表游标不具备跨设备删除同步能力。当前没有物理过期清理 worker，不得宣传已具备到期自动删除。

原件写入日志使用迁移 0038。升级前须停止并排空全部旧版相册验证 worker，再迁移并启动新版；不能在新旧归档 worker 混跑时执行，也不能回退到不检查写入日志的旧二进制继续处理队列。迁移把旧 `verifying` 与 `originals_verified` 资源标记为已消耗许可、旧协议记录：前者只核对可能已完成的 COPY，后者仍可读取已有备份。旧记录不能作为“只发过一次写入”的证据，必须独立核对遗留写入后才能放开永久清理。新进程启动会检查此表，未迁移时拒绝启动。

迁移 0039 为分片初始化补充持久核对次数、租约和退避时间，现有核对 worker 同时处理初始化与合并结果未知的任务。两类分别最多自动核对 3 次，共用批次数量上限；至少等待 2 分钟再读取，每次领取先消耗次数，崩溃后等待租约与退避。旧未决初始化保留原意图 ID 并进入核对，不重新初始化。日志 `initialized` 表示找回供应商会话，`assembled` 表示合并文件经过字节核验，均不代表备份发布或清理完成。过期任务只记录观察，不延长上传期限；次数耗尽仍保留未知状态与预留额度，不能通过重置次数或数据库超时自动宣称不存在对象。API/worker 在旧表结构上拒绝启动。

2026-10-12 实测修正：普通 COPY 的目标版本号位于响应 XML `CopyObjectResult.VersionId`，不能从 `x-cos-version-id` 响应头读取。共享复制方法已修复原件和实况路径，缺失或 null 版本仍拒绝确认。合成文件跑通现有 `AuthorizePut → PrepareSeal → Seal → OpenVersion`，但不包含完整账户 API、媒体处理、实际照片格式或 iOS 安全释放。见 `docs/evidence/albums-cos-cam-2026-10-12.json`。


Apple 账户通知需要迁移 0040。升级前停止并排空全部旧版相册 API，再迁移并启动新版；旧 API 不检查身份撤销截止，不能混跑或回退后继续提供登录。新 API 启动检查撤销表和授权签发时间列。既有授权的 NULL 签发时间按旧授权保守处理。

待相册 HTTPS API 可用并验证请求边界后，在相册主 App ID 配置服务器通知地址 `https://api.albums.tellyouwhat.cn/v1/albums/auth/apple/notifications`。此公开入口使用 Apple 签名验证，不接受 App bearer 作为真实性证据。只有提交撤销状态后返回 200，依赖不可用返回 503 供重试；重复事件安全。通知撤销账户会话与后续推送查询，不撤回已经签发的下载地址或在途推送；`account-deleted` 当前停用访问，完整物理删除仍须独立实现。当前尚未登记通知地址或收到真实事件。

2026-10-13 删除权限实测：`ALBUM_COS_PERMISSION_PROBE=1 go run deploy/albums/cos_delete_denial_probe.go` 只在固定测试桶的原件前缀创建一个随机名称的 48 字节合成对象。后端删除指定版本、上传身份删除同一版本、后端无版本删除三项均返回 403 AccessDenied；随后精确版本读取与字节校验通过。对象保留，不接触既有媒体。此结果覆盖这两个身份对本次对象的直接 COS 删除请求，不覆盖其他前缀、跨桶或 CI 角色间接权限。证据：`docs/evidence/albums-cos-delete-denial-2026-10-13.json`。

照片适配器的真实付费探针独立于普通测试：显式设置 `ALBUM_CI_PHOTO_PROBE=1` 和 `ALBUM_CI_PHOTO_DIRECTORY=<新建证据目录>`，运行 `go test -tags albums_live ./internal/albums -run '^TestLiveCOSPhotoAdapter$' -count=1 -v`。仅使用批准的本机测试凭据与固定开发桶，生成三类合成图并保存六个预览，不读取用户图库、不删除对象；写入结果未知时不自动重复 PUT。重复运行会增加对象和处理费用。处理响应可缺版本头，但固定版本请求及前后原件 HEAD 核对不可省略；最终验收记录见 `docs/evidence/albums-ci-photo-adapter-2026-10-13.json`。

### 照片预览分片写入（2026-11-03，未部署）

正常 worker 的照片预览、实况静态预览和视频封面改用同一分片流程。迁移 `0080` 保存写入方式和供应商会话 ID：先提交候选描述，首次初始化后提交会话 ID，才允许上传一个分片；合并前读取供应商分片清单，合并后按固定对象版本完整回读，核对 SHA-256、大小及尺寸，再原子结算额度。

初始化回执丢失时只查找精确对象键的唯一会话，不再次初始化；上传或合并回执丢失时优先核对成品，再恢复原会话。缺失分片只接受与已记录候选完全一致的重新生成结果，沿用现有最多八次 worker 尝试。取消后可短暂保留已取得的会话观察，不能据此继续发送字节。未完成会话由持久任务持有，失败和重启不丢弃其记录或释放预留额度。旧普通 PUT 记录保持只读恢复，生产代码不再创建新的普通 PUT 预览。

共享测试部署的专库迁移清单和迁移摘要已更新。升级先停止旧相册 worker，迁移后使用匹配的新版网关与 worker，禁止混跑旧预览写入程序；回退须另行验证协议，保留数据和会话记录。CAM 源码模板仅为 `albums/derivatives/*` 补充 `cos:UploadPart`，保留现有视频前缀；尚未绑定或验证实际云权限，部署前必须完成。此流程增加初始化、分片清单和合并请求；本地协议测试不能证明真实 COS、计费或性能。已完成真实本地 MySQL 的中断恢复、迁移重放、加密 SQL 备份恢复及受控 COS 协议检查；没有部署或实际云端写入。会话终止的真实云端行为、合并与终止竞态和最终备份擦除仍待验收，永久清理继续关闭。

迁移 `0081` 补充合并/终止互斥证据。新任务从 `ready` 开始；SDK 在校验供应商分片后，必须先通过数据库进入 `completing` 才能发送合并请求。派生清理持有有效租约，并在相同账户锁下建立退休标记后，才可终止仍为 `ready` 的精确会话；确认 `NoSuchUpload` 后保存 `aborted`，完整版本清单没有意外对象才结算预留额度。终止回执丢失、租约过期或进程重开重试原会话；不能直接凭会话消失、对象 404 或超时结算。注销的写入停止检查可以消费这份已确认的终止证据；实际媒体清除仍走既有清单流程。

旧分片记录迁为 `unknown`，保留字节、会话和对象版本，不伪造“从未合并”的证据。`unknown`、`completing` 只在取得已提交成品的正向证据后推进原有恢复/退休流程，空清单继续等待。普通 PUT 记录的恢复规则不变。本地真实 MySQL 并发、故障重试、注销和加密备份恢复已有定向覆盖；没有验证真实 COS 的终止/合并竞态，没有启用任何永久清理开关，也没有部署。升级需排空旧写入进程，不能混跑不记录合并阶段的 worker。

真实分片门禁 `TestLiveCOSPhotoMultipartLifecycle` 仅使用现有开发桶及两份很小的合成 JPEG，不调用 CI、Apple 或业务订阅接口。需要同时显式设置 `ALBUM_CI_LIVE_PROBE=1`、`ALBUM_COS_COMPLETION_CLEANUP_PROBE=1`，并将 `ALBUM_CI_LIVE_DIRECTORY` 指向新的私有目录；使用 `go test -tags albums_live ./internal/albums -run '^TestLiveCOSPhotoMultipartLifecycle$' -count=1`。目录独占锁及持久意图防止同目录重跑，首个失败后停止后续场景。恢复已有意图改用 `ALBUM_COS_COMPLETION_RECOVER=1` 和 `^TestLiveCOSPhotoMultipartProbeRecovery$`，不再初始化或上传；它仅核对、终止本轮精确会话和清理已验证的合成版本。可能发出过合并请求时必须取得正向成品凭据，不能凭空清单删除状态记录。

2026-11-03 实测：现有后端身份初始化返回 200，向 `albums/derivatives/` 上传分片返回 **403 AccessDenied**，因此新 worker 尚不具备部署条件。初轮探针清理复查混用了身份，已改用后端身份做终止及读取，清理身份仍仅负责版本清单与精确删除；定向测试覆盖身份分工。独立进程恢复取得真实 `404 NoSuchUpload`，随后核对本轮精确键的会话、对象版本均为空，无成品版本删除。原失败日志保留，不将正常上传门禁记为通过。CAM 模板中的 `UploadPart` 派生前缀尚待控制台核对、绑定与验收；在此之前不重跑正常写入探针、不部署新 worker，不扩大清理身份权限。

实况真实探针位于 `internal/albums/cos_live_roundtrip_test.go`，同样仅在 `albums_live` 与 `ALBUM_CI_LIVE_PROBE=1` 下执行。`ALBUM_CI_LIVE_DIRECTORY` 指向 Xcode 管理运行目录内的合成素材目录：先用 App 的 `testPrepareRealCILiveSource` 生成配对原件，再单独运行 `TestLiveCOSLiveComponents`，随后由 `testAssembleRealCIComponents` 重建配对，最后单独运行 `TestLiveCOSLivePair` 并由 `testRealCanonicalCIPairSystemSaveAndRecovery` 验证系统保存。每次 Go 测试使用精确 `^名称$`，不要一次运行所有阶段；原生阶段显式设置 `ALBUMS_PHOTOKIT_FIXTURES=1` 和 `ALBUMS_CI_LIVE_PATH`。

结果未知时不重跑写入阶段。已记录任务可通过 `TestLiveCOSLiveResume` 只读核验，成品下载签名过期可通过 `TestLiveCOSLiveRefreshReadGrants` 重新读回并签名；两者不新建媒体任务或对象。目录中的 `read-grants.json` 含短期授权 URL，保持私有且不复制到仓库证据。独立 `version.json` 是 App 测试所需的受控目录夹具，绑定本次资源 hash、timing 与 versionID，不代表服务器已发布完整备份。测试不删除云端对象，也不授权原件释放。


2026-10-13 App Store Connect 已创建相册 App `6822133304`，环境示例已填写该数字 ID。订阅群组 `22470252`，`albums.cloud.500gb.annual`（Apple ID `6822133711`，等级 1）和 `albums.cloud.50gb.annual`（`6822134191`，等级 2）均为未提交草案。尚无真实 StoreKit 购买、通知或权益核验验收，App Store Server API 凭据与商品可用性仍待配置。此次仅更新示例，不修改运行环境或开启订阅。


### 原件低频存储（2026-10-13）

开发桶已通过控制台保存 `originals-lifecycle.xml` 所描述的唯一规则：`albums/originals/` 当前版本 30 天、非当前版本 30 天后转 `MAZ_STANDARD_IA`，无删除动作。预览和暂存不匹配此规则。该 XML 是可审查的规则记录；不要直接覆盖将来新增的其他规则，COS PUT lifecycle 会替换完整规则集。现有业务身份没有桶管理权限，无需为了该规则扩权。

生产写入仍走标准存储；生命周期异步转换。小于 64 KB 的对象不会经生命周期转低频，低频最低存储计费 30 天。读取没有解冻步骤，但取回另收费。停用规则只阻止未来转换，已转换原件不会自动回标准；回转须另外评估费用及版本。此规则与订阅保留/永久清理完全分开，不允许加按对象年龄过期删除。

真实兼容性探针在已有照片/视频命令上加 `ALBUM_COS_PROBE_STORAGE_CLASS=MAZ_STANDARD_IA`。只改变新建合成原件的初始类型，并核验精确版本 HEAD、原件流读取、签名下载字节，以及输出 `MAZ_STANDARD`；未设置变量保持原探针行为。仅允许此值，不接受任意归档类型。每次新建对象并发生存储/处理费用，不删除素材，不以重跑处理未知结果。

2026-10-13 三类图片和有声视频通过，视频完整解码通过。证据：`docs/evidence/albums-low-frequency-2026-10-13.json`。这不证明真实生命周期已执行、iOS 全链路实况恢复或用户账单收益；后续按真实对象 HEAD 和账单核对。本次仅增加验证与桶配置，不要求重启/部署服务。


2026-10-13 订阅定价更新：中国大陆年付 50 GB 228 元、500 GB 1,998 元，均配置两周免费试用，未开放销售。现有服务端以 Apple 当前签名交易 expiresDate 和订阅状态发放权益，不要求正数价格，也不把年度 SKU 固定授权一年；新增零元两周有效/已过期交易回归，两项父测试（含子用例）通过。试用结束未付费仍适用六个自然月保留。真实 Sandbox 免费领取、取消、转付费与通知尚待验证；本次无服务端运行逻辑或数据库变更。

2026-10-13 Sandbox 实测更新：相册内购密钥 `Albums Test Backend` 已配置至隔离测试 API，启用订阅核验；现有 c8760dc 镜像及数据库结构未变。ASC 仅设置 Sandbox 通知 URL。Apple TEST 通知送达状态为 SUCCESS，服务端验签并入库；重复投递两次仍只有一条记录，账户和订阅数均为零，无效签名返回 422。此结果不证明真实购买、续订、退款或账户联调已通过；正式销售、照片/视频处理及永久回收继续关闭。证据见 `docs/evidence/albums-sandbox-notifications-2026-10-13.json`。

配置更新使用 `configure_sandbox.py prepare` 保存私有 before/after 配置和镜像/密钥引用，再通过 `deploy/tencent/ops_artifacts.py --apply --register --owner albums-test ... --run python3 .../configure_sandbox.py apply ...` 激活。该流程只重建相册 API，失败时恢复旧配置。共享运维检查为相册增加正确 Host 和 `{code:ok}` 检查，生日服务仍使用原协议。不要直接运行 apply 绕过注册和锁。

数据库跨版本升级先使用 `stage_test_upgrade.py --source <完整提交> --run albums-upgrade-<唯一名称>`，通过同一 `ops_artifacts.py --run` 包装运行。这个首次升级工具仅接受尚无账户和上传的独立测试栈；不用于已有用户的迁移。它短暂停止旧 API/worker，保存加密快照后恢复旧服务；在 `tellyouwhat-albums-test-next` 的独立 MySQL 卷、Redis、网络和 18091 本机端口恢复并逐字节核对数据库，再执行迁移和新版服务启动检查。原数据库卷、旧镜像、配置及密钥引用保留。失败停止候选 API/worker，保留数据和私有诊断，不删除卷或切换公网路由。成功只代表升级演练，不能宣称已部署公网；切换前必须重新冻结写入、同步最新快照并验证候选。备份密钥需单独保管，候选卷不替代离机灾备。包装器登记新旧镜像和 `.operations/<run>` 选择记录，健康检查仍指向旧栈 18090。验证：`python3 -m unittest discover -s deploy/albums -p 'stage_test_upgrade_test.py' -v`。

演练通过并在本机另存验证过的加密快照后，`promote_test_upgrade.py --source <演练镜像的完整提交> --run <同一演练>` 在包装器内执行切换，包装器检查地址改为 `http://127.0.0.1:18091/readyz`。它核对配置、密钥和候选镜像，停止旧写入后重新导出旧库；若与演练快照不一致则恢复旧服务并拒绝切换。数据未变时只修改 `/etc/caddy/albums-test.caddy` 的上游，验证配置、reload 后读取 Caddy 实际载入配置并检查公网。reload 开始前失败可恢复旧服务；reload 结果未知或之后失败时保留候选服务供向前修复，不自动回退数据库而丢失新写入。`promotion-started` 防止未知结果被重复执行。旧数据库卷和二进制仅作为旧快照恢复材料，不能在新服务已接受写入后直接切回。此工具仍不开放销售、媒体处理或物理删除。

通知探针须显式选择身份和新运行名：`go run deploy/albums/appstore_probe.go request development sandbox-notification-<label>`（只允许一次 POST），随后以同样身份和名称执行 `status`。`development` 固定为 `.dev` / ASC `6824089160`，记录保存在 `~/.config/tellyouwhat/albums-development/<运行名>`；`formal` 固定为正式 App / ASC `6822133304`，记录保存在 `albums-test` 下。两者都只访问 Apple Sandbox，不能指定 Production 或其他 App；原历史目录保留，不搬移或重写。重复查询状态不会再请求通知；遇到未知 POST 结果应保留记录排查，不能删除标记重试。Apple token 是不透明字符串。私钥、请求 token 与通知 JWS 只留在本机受限目录，仓库仅保存验签结果及摘要。探针边界检查：`go test deploy/albums/appstore_probe.go deploy/albums/appstore_probe_test.go`。

### 账户注销清单权限（2026-10-13，待确认保存）

`cam-backend.policy.json` 已准备新增 `cos:GetBucketObjectVersions`，用 `string_like` / `cos:prefix` 限制到相册五类媒体前缀（暂存前缀包含实况暂存）。当前在线策略仍缺少此权限，真实探针返回 403；浏览器编辑表单未保存。批准保存后须验证固定合成账户的版本清单及范围外前缀被拒绝。不得把此草案当作已部署权限或永久删除授权。


### 注销媒体核对 worker（2026-10-13，未部署）

新版 `albumworker` 默认调度已受理注销账户的原件、照片、视频和实况观察任务；只读取对象 HEAD / CI 状态，不提交转码、上传或媒体删除。它不依赖照片/视频生成开关，也不需要 Apple 私钥。每类每轮使用现有 batch size 上限（最多 100），观察失败按各自记录退避；日志 acknowledged 指写入结果或任务终态核对，不是账户擦除完成。

升级须停止并排空旧相册 API/worker，迁移至 **0050** 后同时启动新版，不能与旧版处理进程混跑；旧版不维护实况复制回执、照片注销版本约束或普通 PUT 授权记录。启动检查迁移缺失即失败。保留数据库、对象及可恢复部署材料，回退需重新验证写入协议兼容性，不能仅切回旧镜像继续处理。此处为部署要求，线上仍以最近部署证据为准。


普通 PUT 清理保护需要迁移 0049。旧记录默认视为可能发出过普通 PUT；不能批量改成 FALSE 来解除清理限制。新 API 在返回地址前原子保存 TRUE；只使用受控分片的新原件记录保持 FALSE。旧 API 不得在迁移后继续签发地址，否则会漏记授权。实况普通 PUT 仍需迁移到可终止会话，相关永久清理继续关闭。

真实跨到期探针：显式设置 `ALBUM_CI_LIVE_PROBE=1`、`ALBUM_CI_LIVE_DIRECTORY=<新建私有目录>` 后运行 `go test -tags albums_live ./internal/albums -run '^TestLiveCOSPresignedUploadExpiryInFlight$' -count=1 -v`。每次新增一个约 29 KB 的合成暂存对象，探针不删除它；返回值仅表示观察过程成功，具体行为以 JSON 中 `completed_after_expiry` 为准。2026-10-13 的一次实测为 true，不能依赖签名到期停止在途 PUT。证据见 `docs/evidence/albums-direct-upload-expiry-2026-10-13.json`。


### 实况分片协议（2026-10-13，未部署）

迁移 0050 与新版 gateway 必须一起使用。已有 Multipart 配置启用时，新增 `/v1/albums/live-pair-uploads/{pairUploadID}/resources/{resourceID}/multipart` 初始化/查询、`/parts/{partNumber}/grant` 签名和 `/complete` 合并接口；只接受 photo/motion。普通 PUT 路径与分片路径互斥，不能把旧记录的 direct_upload_issued 改成 FALSE。缺失会话表时启动检查失败。

内部服务提供只读核对及注销后终止会话，但后台调度和 iOS 接入尚未完成，不能据此打开永久清理。真实终止探针 `TestLiveCOSLivePairMultipartAbortInFlight` 使用既有 `ALBUM_CI_LIVE_PROBE=1` 和全新私有 `ALBUM_CI_LIVE_DIRECTORY`，创建一份合成分片并 Abort 本次会话；不执行 Complete 或删除对象版本。同目录存在 intent 标记时拒绝再次初始化，未知结果须保留已写入的意图和会话记录。证据见 `docs/evidence/albums-live-pair-multipart-2026-10-13.json`。

### 账户媒体清理调度（默认关闭）

`ALBUM_ACCOUNT_MEDIA_ERASURE_ENABLED=false` 与派生临时清理独立；启用需要迁移 0057。调度只处理已受理注销且全部写入已收敛的账户，复用固定版本/分片计划，最后重新列举六个区域并结算媒体索引和额度。调度期限持久化，错误退避，崩溃可重领；已有对象操作租约仍约束每个删除动作。日志只有计数，没有账户、对象键或供应商错误内容。

当前测试环境没有对象永久删除权限，不应打开此开关。开放前仍须完成受限删除身份及实际权限验收、最终身份与订阅恢复规则、备份删除、HTTP/UI 和完整流程；媒体结算不表示账户删除完成。本轮隔离验证见 `docs/evidence/albums-account-media-erasure-worker-2026-10-13.json`，没有部署或真实删除。

### 订阅身份与媒体账户分离

迁移 0058 为 Apple 登录身份生成独立的 StoreKit UUIDv5，命名空间为 URL、名称为相册专用前缀和已验证身份的 SHA-256。数据库生成列不可由客户端赋值，并建立唯一索引。订阅响应提供 `appAccountToken`；原生新购买使用该字段，服务端交易核验、通知归属、后台刷新和到期前全部购买记录核对同时接受它。媒体账户 ID 仍为独立随机 UUID；相同 Apple 身份重新注册时能重算订阅标识，不复用媒体目录或缓存标识。

已有账户 UUID 绑定的旧交易仍仅属于其原账户，不接受客户端转移。旧式交易的 Apple 重新绑定已实现默认关闭的后台队列，真实改绑及最终身份/订阅/备份擦除尚待验收，完整账户注销不得开放。本阶段测试通过直接清除隔离数据库中的合成账户模拟“旧记录已不存在”的边界，不能替代注销执行器或真实 Sandbox 恢复购买验收。旧 App 仍可能使用旧字段；发布前必须完成客户端/服务端协同升级。

Apple 字段与绑定规则依据：[appAccountToken](https://developer.apple.com/documentation/appstoreserverapi/appaccounttoken)、[Set App Account Token](https://developer.apple.com/documentation/appstoreserverapi/set-app-account-token)。本轮未调用重新绑定接口，也没有部署或修改真实订阅。

### 注销前旧订阅改绑（默认关闭，未部署）

迁移 0059 与 `ALBUM_SUBSCRIPTION_REBINDING_ENABLED=false` 配套。只有启用订阅验证且显式打开此开关，gateway 才运行改绑队列。注销受理事务保存已知购买链；后续已验证通知补充新链，并使对应链的旧回执失效。任务校对注销请求、账户状态、服务端生成标识、环境及租约；先读取 Apple 当前签名状态，仍为旧绑定时才调用 PUT，之后再次读取签名交易确认。HTTP 200 本身不构成改绑证据。响应丢失时退避，下一轮先读取，已改绑则不重复 PUT。

Apple 的 [Set App Account Token](https://developer.apple.com/documentation/appstoreserverapi/set-app-account-token) 只更改当前交易及未来续订的标识，历史交易不会改写，家庭共享交易不支持。最终身份擦除还须核对所有相关购买链及灾备；这里的回执不能单独授权最终擦除。真实 Sandbox 的历史交易恢复行为仍需设备验收。相册 API 已使用文档中的 `api.storekit-sandbox.apple.com` / `api.storekit.apple.com` 域名，Health 配置不变；仅对现有 TEST 通知做了真实只读查询，没有发送真实改绑请求。

隔离测试覆盖租约、重启、撤销账户、签名与归属、后续通知、失败退避和事务回滚；证据见 `docs/evidence/albums-subscription-rebinding-2026-10-13.json`。升级前排空旧相册进程并迁移至 0059，不能混跑忽略队列维护的版本。没有部署或打开销售、永久清理及改绑开关。


改绑查询也会检查响应中同一相册账户的其他购买链：逐条验签并完整核对该链的状态与续订信息后，未知链及其待改绑任务在同一事务落库。存在他人归属、同链冲突、过期执行租约或写入失败时整批回滚，且不发起本次 Apple PUT；超过 128 条关联链时拒绝截断。已知链不因重复出现在响应中被反复入队，其后续变更仍由通知处理及最终全链核验负责。此发现机制只覆盖 Apple 当前查询实际返回的记录，不能宣称已经枚举从未同步的全部历史购买；最终账户擦除仍未开放。验证见 `docs/evidence/albums-subscription-discovery-2026-10-13.json`。


最后一条待改绑回执提交前，新版会重新查询该账户的每一条已知购买链，核对当前签名交易全部使用稳定标识。查询遗漏、仍有旧标识、异常签名或新发现购买链都会保留待处理状态；新链先原子入队。最终事务重新核对账户订阅 revision、购买链集合、交易锚点、签名时间及任务回执；一分钟内的核验结果才可提交。两个执行者同时完成不同任务时，后完成者也必须满足完整核验条件，不能凭此前的局部快照结束最后一项。此检查复用现有默认关闭的改绑队列，不增加迁移、权限或进程。

该检查证明改绑队列本次收尾所见的已知购买链一致，不构成最终身份/灾备擦除许可；之后收到通知仍会重新打开对应任务。完整账户注销仍须完成最终事务与备份策略，不能把旧回执长期作为删除依据。证据：`docs/evidence/albums-subscription-completion-2026-10-13.json`。

迁移 0062 在存储账户上保存全链核验的 `subscription_checked_revision` 与 `subscription_checked_at`。只有最后一个任务在有效租约内通过同一版本的完整复查，才与该任务回执一起提交。订阅版本更新时在同一行同时清除核验标记；数据库约束也拒绝保留与当前版本不符的标记。迁移不推断旧结果，会重新排队已确认的改绑任务以重新读取 Apple；已绑定的交易不因此重复发送改绑请求。升级前排空旧相册 API/worker，完成迁移后同时启用新版；不可混跑或回退至不认识这些字段的版本。启动检查拒绝缺失字段的数据库。

标记只是核验时刻的全部已知购买链证据，不能代替最终事务中的当前请求、版本、时效和其他清理条件，也没有证明发现全部从未同步的购买记录。它不表示身份或备份已经擦除，不启用任何删除入口。隔离事务、迁移与恢复验证见 `docs/evidence/albums-subscription-completion-receipt-2026-10-14.json`。


### 相册加密快照与隔离恢复演练（未部署）

通用 `deploy/tencent/ops_backup.py` 保持原控制数据白名单，不保存相册数据。新增 `deploy/albums/backup.py` 只导出经审核的 38 张 `album_*` 表，涵盖媒体索引、固定对象版本、账户关系、订阅、删除意图及未决写入。登录授权的加密字段、会话哈希等恢复所需状态也在加密快照内；明文运行配置、加密密钥和其他 App 表不进入快照。发现缺表、新增相册表或非 InnoDB 表时停止，不能静默丢失新业务数据。

使用单次 `mysqldump --single-transaction` 导出，复用现有 AES-256-CBC/PBKDF2 加密与 HMAC 清单认证，在解密前核对密文摘要、数据库、相册专用范围及生成时间。采用独立 `ALBUM_BACKUP_ENCRYPTION_KEY` 和 0700 目录，真实配置参照 `backup.env.example`，文件权限 0600；独立密钥和原有凭据加密密钥仍需另行异地托管。不会因共享服务切换部署版本而替换显式指定的相册数据库配置。共享控制备份拒绝导入相册范围快照。

命令接口：`backup.py backup|drill|prune --backend-dir <operations-root> --environment-file <private-albums-backup.env> --backup-dir <private-albums-vault> --mysql-bin-dir <MySQL-8.4-bin>`。`drill` 另需 `--backup <filename>`；只接受本工具的文件名，不接受线上恢复目标。共享主机执行须遵守仓库 `AGENTS.md` 的 ubuntu 所有者、受登记 producer 和操作锁要求，本文不表示已登记、部署或启用定时任务。

演练在新建私有临时目录启动仅有 Unix socket 的 MySQL，恢复后比较各表行数及按主键顺序重新导出的行内容 SHA-256，包括 JSON 和二进制字段；然后写入持久的数据库恢复隔离标记，并停用恢复出的活动账户、会话、分享和推送。删除中的账户保持 deleting。全过程不启动 API/worker、不更改源库，结束后停止临时 MySQL 并删除临时数据。演练解压上限 32 GiB，超过时失败，不截断。

本地快照按经过认证的生成时间保留 14 天，`backup` 前或显式 `prune` 清理到期快照，以及 `fetch` 生成的恢复目录（包含目录内的快照、清单和注销日志副本）。恢复目录沿用快照签名中的原生成时间，重新下载不能延长保留期。根目录 `albums-deletions-<32位随机值>.json` 独立检查点也进入同一 `prune`：签名、范围、数据库、结构和所有条目有效，且导出时间及所含请求时间均早于 14 天边界时才删除。文件时间戳不参与判断，较新的独立检查点保留；删除前再次核对文件身份、所有者、权限、大小与修改状态。读取不跟随符号链接，拒绝硬链接、目录、管道和超限文件；异常保留并报错。每个检查点只有一次原子解除文件链接，进程退出后通过既有操作锁重新扫描剩余文件，无需新增删除回执。恢复调用仍要求显式固定的摘要和不早于快照的检查点。在线数据库删除日志、云端加密包与发布回执不在这一文件清理范围，不构成完整账户擦除证明。清理前核验完整文件清单与认证信息，签名清理回执支持中断后的剩余文件重试；未知文件、链接或内容变化会停止并保留现场。根目录快照最后删除原签名清单；密文删除后中断，下次仍扫描遗留清单，核对身份、数据库、摘要格式与到期时间后继续清理。缺密文的未到期清单保留并报错，不能用于恢复；密文重新出现时必须重新核验完整内容。密文与清单均须为同一所有者的私有普通文件且无硬链接。损坏或签名异常的文件保留并报错，mtime 不能延长保留期。此期限是工具的本地快照策略，不能替代账户注销或媒体到期删除传播。加密恢复包的异地传输已实现但未部署，删除日志的独立异地发布与最新性证明、删除账户的快照消除、恢复后的线上接管和凭据恢复验收；隔离演练成功不等于灾备就绪，更不能用来开启永久清理或账户注销。

验证见 `docs/evidence/albums-recovery-backup-2026-10-13.json`。


### 删除意图与恢复清单（迁移 0060，未部署）

`album_deletion_ledger` 与注销受理在同一事务写入，保存账户 ID、请求 ID、原受理凭据的哈希和 UTC 时间；不保存原始凭据、媒体或 Apple 身份。没有指向活动账户的外键，最终账户移除不能连带抹掉恢复所需的意图。迁移回填已有受理记录，启动缺表检查拒绝旧结构。所有旧相册 API 必须排空并协同升级，否则旧进程可能受理请求却不写日志。当前尚未执行最终账户移除。

`backup.py ledger` 使用相同私有配置导出单独的、HMAC 认证的 v3 清单，同时包含账户注销意图、单项永久删除凭证和已删除相册的标记，返回文件名、SHA-256 和三类数量；这是本机文件，明确记录 `offsite=false`。导出检查现存受理记录、已完成单项清理与独立日志一致，遗漏或冲突就失败。采用全量读取，避免把事务提交先后误当成自增序号的连续进度；三类合计上限 100,000 条，单项所含版本合计也最多 100,000 条，超过时拒绝截断。文件包含不可公开的关联标识及凭据哈希，0600 保存，不能作为公开分享文件。在线日志不自动清理；本地检查点按上述认证后的 14 天规则处理，单项清理时间也必须到期。

恢复演练可显式提供 `--deletion-ledger <private-file> --deletion-ledger-sha256 <expected-sha256>`。核对同一批文件字节的摘要、签名、数据库、范围、记录格式及快照时间顺序后，逐项比较快照内已有日志和受理记录；缺项、改写或冲突会中止。匹配记录在隔离恢复库中重建注销受理、账户状态和存储禁写时间，补齐 Apple/媒体任务及订阅改绑队列，并使旧改绑回执失效。之后再检查意图数量和禁写状态，全部恢复账户仍处于隔离停用状态。不会启动 API/worker 或执行真实删除。

指定摘要只能锁定这次演练的输入，不能证明它是云端最新清单。异地发布确认、故障切换时的最新检查点选择、快照生成后未知写入的核对及物理快照消除仍待实现；不提供清单的普通 `drill` 会明确输出 `deletion_ledger_applied=false`，不能据此进行线上接管。即便提供清单并演练成功，也不授权开放服务或永久清理。验证：`docs/evidence/albums-deletion-ledger-2026-10-13.json`。


### 恢复库启动隔离（迁移 0061，未部署）

仅停用账户不足以阻止旧媒体后台任务。恢复演练现在把 `album_recovery_state` 标记为隔离，API 和 worker 在 Redis、COS、Apple 客户端及后台调度启动前检查它；表或唯一状态行缺失也拒绝启动。媒体事务共用的存储账户锁及媒体权限检查使用当前共享锁读取，旧事务快照不能绕过隔离，不同账户不因该检查被全局串行化。新建数据库默认允许正常启动。

这是离线恢复保护，不能用作运行中服务的紧急停止开关，也不能撤回已经发出的云请求。尚无解除隔离或线上接管入口；完整切换必须另外核对最新删除清单和快照之后的在途写入。升级须先排空旧相册 API/worker，运行迁移，再协同启用新版；旧二进制不识别该标记，不能混跑或用于恢复库。验证记录：`docs/evidence/albums-recovery-quarantine-2026-10-13.json`。

### 加密恢复包的 COS 传输（未部署）

`backup.py publish` 把已认证快照、快照清单和显式指定的删除清单复制核验后打包，再整体加密。删除清单不会以明文上传。`cmd/albumbackup` 复用现有 COS SDK，只处理 `albums/recovery/<随机ID>.enc`：先检查版本控制已启用，上传后按返回版本完整读回并比较字节数与 SHA-256，成功才写本机 HMAC 签名发布回执，再上传到同一桶、同一随机 ID 的 `.receipt.json` 对象并固定版本回读核验。两个对象均确认后才返回发布成功。ETag、上传成功响应或 HEAD 均不能代替回读。拒绝 HTTP 重定向，未知写入结果不自动重试；新上传使用先持久化的分片会话；失败可能留下未确认对象，不能记为可用备份。

构建 `go build -o <受管理输出目录>/albumbackup ./cmd/albumbackup`。使用单独的私有版本化备份桶和受限身份；配置格式见 `backup-cos.example.json`，真实文件 0600，密钥不得进入仓库。`cam-backup.policy.template.json` 仅为待填写模板，要求查询版本控制和备份前缀的读写，不含媒体读取、删除或桶管理权限；尚未创建或绑定这份策略。备份与媒体身份分开，不能把备份文件放进用户原件目录来绕过权限。

在已有 `backup.py` 私有配置参数后使用：

```text
publish --backup <snapshot.enc> --deletion-ledger <private-ledger.json> --deletion-ledger-sha256 <sha256> --transfer-bin <albumbackup> --cos-config <private-backup-cos.json>
fetch --receipt <private-publication-receipt.json> --receipt-sha256 <sha256> --transfer-bin <albumbackup> --cos-config <private-backup-cos.json>
```

`fetch` 先认证固定摘要的回执，核对配置中的桶与地域，仅下载回执中的固定对象版本；再次验字节摘要后解密，只接受指定的三个普通文件，拒绝重复项、路径穿越和链接。不覆盖现有备份，输出到新的 0700 目录，各文件 0600。输出的快照、删除清单及摘要可用于现有 `drill`，恢复仍被隔离；不会启动服务。源快照超过 14 天时拒绝发布/下载。当前每个加密包最多 1 GiB，超限直接失败，扩大前须复核传输预算和完整恢复验证；不压缩或截断数据。

发布回执保存在本机及备份桶的 `albums/recovery/<同一随机ID>.receipt.json`，其中不含解密密钥或原始凭据。若回执上传失败，本机签名文件保留；使用 `publish-receipt --receipt <file> --receipt-sha256 <sha256>` 及同样的传输参数只重发回执，不重传备份包。失败或未知响应不宣称发布成功。灾后可从 COS 控制台取回该回执，计算文件摘要后交给 `fetch`；仍须通过独立密钥的 HMAC 认证。密钥须独立托管。回执锁定一次确认过的上传，不能证明故障发生时它仍存在，或内含最新注销清单。自动故障切换、最新检查点发现和按账户擦除仍未完成，也未验证真实 COS 权限与恢复往返。远端到期清理的实现与限制见下节。受控 COS HTTP 测试、真实 OpenSSL 加解密和隔离 MySQL 恢复证据见 `docs/evidence/albums-offsite-bundle-2026-10-13.json`。

### 云端恢复包到期清理（未部署）

上传前先持久化带 HMAC 的本地发布意图（同一 `albums-offsite-<ID>.json` 文件，`publication_confirmed=false`、版本号为空），记录目的桶/地域、精确键及加密包摘要和长度，不保存 COS 密钥。必须先保存意图再初始化分片，并把 UploadID 持久化后才允许发送分片；传输请求锁定该目的地。只有固定版本读回校验成功才原子更新为已确认回执；未确认的文件不能用于 `fetch` 或 `publish-receipt`，也不是备份发布成功的证据。旧的已确认回执保留下载和到期清理能力，不改写或重新发布；需要新副本时发布新恢复包。

上传/完成响应丢失或随后确认记录写入失败时，本地意图保留。源快照到期后，可将该文件及其当前摘要交给 `expire-offsite`；工具检查实际版本，没有上传成功也必须列举确认为空。这个保护依赖本地签名文件尚存，不能覆盖本机及意图文件同时丢失的灾难；真实异地意图保护及全量核对尚未验收；只读核对工具见下节。

`expire-offsite --receipt <private-publication-receipt.json> --receipt-sha256 <sha256> --transfer-bin <albumbackup> --cos-config <private-expiry-cos.json>` 复用 `backup.py` 的私有配置及操作锁，必须指定已认证且源快照到期 14 天的发布回执。未到期、错误数据库或被修改的回执不能进入传输工具。操作只处理回执对应的一个恢复包及同名云端回执，不扫描媒体，不自动清除本地回执或独立注销日志。

新分片记录先关闭并核对会话，随后完整分页列举这两个精确键的当前/历史版本和删除标记（最多 10 页、10000 个版本）；逐个固定版本下载，核对长度与 SHA-256 后才开始删除。陌生键、分页异常或内容差异会在删除前停止。删除始终携带小写 `versionId` 参数。末尾再次列举，只有完整结果为空才记录成功；未知删除响应、权限错误或清理期间出现新版本均报错，可使用同一签名回执重试。不同内容的历史版本保留并要求排查。验证下载会产生备份读取流量；当前 1 GiB 单包上限保持不变，单次所有版本核验总量超过 4 GiB 时在读取对象前停止，需另行评估处理成本。

权限草案为 `cam-test-backup-expiry.policy.json`：仅指定备份桶恢复前缀的列版本/分片、核对及终止会话、读取和指定非 null 版本删除；无上传、媒体访问或桶管理权限。应使用独立清理身份，不能给现有上传身份追加该策略。该备份策略仍为未启用草案；永久清理已于 2026-10-16 获用户授权，但当前备份实际封装于共享恢复包，须先完成独立清理范围和恢复保护验证。媒体清理身份已另行创建，未获共享备份访问权，未部署定时清理。新命令需要显式调用，普通 `backup`、`prune` 和 `fetch` 不会触发云端删除。

依据：[COS 版本删除](https://intl.cloud.tencent.com/document/product/436/7743)、[列举版本](https://www.tencentcloud.com/document/product/436/31551)、[前缀及版本条件](https://cloud.tencent.com/document/product/436/71306)。清理回执只证明本次查询时该包的版本为空，不证明整个账户的所有历史数据已消除；孤立上传清单见下节，其他包的清理、独立删除日志和按账户擦除仍需处理。

### 批量清理到期恢复包（未部署）

`backup.py prune-offsite --backend-dir <operations-root> --environment-file <private-albums-backup.env> --backup-dir <private-albums-vault> --transfer-bin <albumbackup> --cos-config <private-cleanup.json>` 在现有共享操作锁内，先认证本地全部发布意图，再逐个清理超过 14 天的恢复包。最多扫描 10,000 份；文件名必须与远端随机键一致，签名、数据库和目标桶/地域均需匹配。任一损坏、未知文件、目标不符或到期的旧普通 PUT 记录都在发出清理请求前停止整批操作。未到期记录仍需通过认证，但不会被清理。每批固定开始时的保留期边界，不把处理中刚到期的包加入本批。

只处理 `cos-multipart-v1`，包括初始化或上传结果未知的意图；每项复用 `expire-offsite` 的会话关闭、固定版本字节核验及最终空版本/空分片检查。认证和摘要来自同一次有界读取，执行前再按摘要认证，文件变化即停止。中途失败或进程退出后重跑仍需重新核对前面已处理的包，不能只凭旧成功计数跳过。保留原签名回执、快照和删除检查点；它们各按原生命周期处理。传入单个包/回执选择参数（包括空值）会被拒绝，避免误把单项操作扩大为批量。

该命令显式调用，不由普通 `backup`、本地 `prune` 或现有定时任务隐式启用。输出仅表示本次选中包的清理结果；未登记云对象、旧普通 PUT、在线删除日志和最终账户擦除仍需独立核对，`writers_quiescent` 与 `account_erasure_complete` 保持 false。真实 COS 权限、在途完成竞态及部署尚未验收，不能由本地受控测试替代。[实现与验证](../../docs/evidence/albums-offsite-prune-2026-11-01.json)。

### 到期清理确认与后续核对（未部署）

`expire-offsite` 与 `prune-offsite` 仅在 `cos-multipart-v1` 的版本和分片均核对为空后，写入 `albums-expired-<随机ID>.json`。确认文件由 `offsite.expire` 所有，0600 保存并以现有备份密钥做 HMAC，绑定原发布回执的准确摘要、数据库、桶、地域、对象键和清理时间。原发布回执、快照及删除检查点不改写。写入失败或取消不报成功，重试仍重新核对远端；确认已落盘但进程未返回报告时，下一进程可继续读取。旧普通 PUT 不产生这种分片清理确认。

`audit-offsite` 认证全部确认后，仍重新列举完整版本和分片清单；只有两份键均不再出现才计入 `confirmed_expired_keys`，避免把已清理备份误报为丢失。对象、删除标记或分片重新出现时列入 `reappeared_expired_keys` 并保持未决。损坏、权限不符、链接、超限或找不到对应发布记录的确认，在远端请求前停止；批量清理也执行这项预检。确认存在时拒绝恢复或重新发布该包，即使本机时钟回退。确认不能代替新一轮云端查询，也不证明其他包或全部写入已收敛。

确认是核验与重试所需的持久记录，不属于暂存缓存；与原发布回执成对保留，不由普通 `prune` 单独删除，最终账户擦除的元数据收尾仍未实现。读入口最多接受 10,000 份，异常保留供审核；本轮未接入备份调度或真实 COS，`writers_quiescent` 与 `account_erasure_complete` 仍为 false。[95 项受控检查与进程退出验证](../../docs/evidence/albums-expiry-confirmation-2026-11-01.json)。

### 受控分片上传与暂存回收（未部署）

新上传使用 `cos-multipart-v1`：包和回执各有独立会话，初始化响应不会携带媒体；只有会话写入 HMAC 发布记录后才上传 8 MiB 分片并完成。首次回执会话保存后文件摘要改变，失败重试须提供当前本机文件的摘要；后续回执重试复用同一 UploadID 和字节，不新建会话。Go 工具先查询并校验已存在的固定版本，能恢复完成响应丢失但对象已可见的结果；对象仍不可见或部分分片缺失时报错，不宣称保存成功。包上传失败后本地加密暂存仍会回收，意图保留供核对和到期清理；需要重发包时创建新的完整备份，不猜测旧密文字节。

到期清理先读取这两个精确键的分片清单，包含初始化响应未知时遗留的会话。已知和发现的会话都必须终止，随后查询得到明确 `NoSuchUpload`，且分页分片清单为空，才进入原来的固定版本校验/删除。结束时再查版本及分片均为空才记录成功。权限不足、普通 404、仍存在的会话或未知响应都保留签名记录供重试；这仍不是全账户擦除或所有在途完成请求已经结束的证明。旧普通 PUT 的未决写入不被改标为已停止。

相册暂存目录保存单独签名的创建者记录，仅列出复制的输入、归档和加密包。正常、异常及取消均回收；下次发布或现有 `prune` 核对并回收进程退出后留下的目录。创建者把共享文件锁显式传给 OpenSSL/上传子进程，子进程未退出就拒绝回收；Go 同时锁住实际读取的文件。回收先取得全部锁，按目录句柄检查文件身份后删除，所有权标记最后删除以支持中断续跑。未知、链接、非私有或被替换的文件保留报错；原快照、独立日志和发布意图不属于暂存。两个备份权限草案已改用分片权限，上传身份不包含普通 PUT、删除或终止分片，清理身份单独授权；2026-11-01 的准备阶段尚未绑定云权限或部署，实际云验证见下节。[协议、进程退出及隔离 MySQL 验证](../../docs/evidence/albums-backup-multipart-2026-11-01.json)。COS 协议依据：[完成分片](https://cloud.tencent.com/document/product/436/7742)、[终止分片](https://cloud.tencent.com/document/product/436/7740)。

### 真实 COS 与隔离 MySQL 的联合验证入口

`backup_integration_test.py` 默认只使用它创建的独立 Unix socket MySQL。显式设置 `ALBUM_BACKUP_COS_PROBE_DIR=<0700 专用目录>` 才会增加真实网络阶段：选取该夹具按当前 schema 新生成的快照和删除清单，实际发布、固定版本取回、逐表恢复核验并隔离，最后清理本次生成的合成对象对。拒绝其他数据库来源、TCP 命令和其他 App 的备份桶；写入和清理凭据必须指向同一相册测试备份桶。源数据库不会指向共享服务。

目录中的 `probe.json` 必须为 0600，格式如下；凭据文件沿用 `backup-cos.example.json`，必须分别使用受限上传和清理身份。先在专用目录构建当前源码的 `albumbackup`，再提供其绝对路径。

```json
{"scope":"albums-synthetic-offsite-probe-v1","writer":"/absolute/private/writer.json","cleanup":"/absolute/private/cleanup.json","transfer":"/absolute/private/albumbackup"}
```

执行 `ALBUM_BACKUP_MYSQL_BIN=<mysql8.4-bin> ALBUM_BACKUP_COS_PROBE_DIR=<专用目录> PYTHONPATH=deploy/albums:deploy/tencent python3 -m unittest -v deploy.albums.backup_integration_test`。只有本次专用测试将时间推进到合成快照到期，立即验证其清理；这不代表观察过真实 14 天，也不适用于用户备份。清理基于本机签名记录，只处理本次随机对象键；仍不宣称账户已完全擦除或所有在途写入已停止。

`report.json` 分开记录发布、下载、隔离恢复和对象清理。结果未知时保留本机备份、随机测试密钥、签名意图及受限诊断；同一目录拒绝再次发布，可通过 `offsite_probe.recover(<专用目录>)` 只重试原意图的清理。回收先检查活动暂存锁，不绕过仍在运行的上传进程。探针执行者负责在取证且确认测试资源清理后删除本轮生成的本地合成恢复输入和测试密钥，保留报告；不得顺带删除由外部路径提供的云凭据。普通备份命令、调度和默认测试不会启用该探针。入口与边界测试通过不代表真实 COS 已验收。

2026-11-05 已完成一次真实 COS + 本机隔离 SQL 联合检查，42 表快照的发布、固定版本取回、恢复隔离及本次对象清理通过。恢复 scratch 复用夹具的短目录，云端恢复输入仍从持久探针目录读取，避免 macOS Unix socket 路径过长。首次失败、修复及边界见[实测记录](../../docs/albums-real-offsite-verification.md)；不代替在线恢复、最新异地删除检查点、完整注销或 App 订阅验收。

同日另用新合成对象完成两身份的 16 项真实权限拒绝检查，全部为 403 / AccessDenied；同时验证活动分片、取消和进程中断后的按意图恢复、重复清理、租约及无关文件保护。入口仅在 `albums_live` 构建标签和显式私有目录下执行，不更改正常传输或云权限。配置、恢复语义及范围见[权限边界记录](../../docs/albums-backup-permission-boundaries.md)。

### 云端历史备份核对命令

`audit-offsite --transfer-bin <albumbackup> --cos-config <private-audit-cos.json>` 复用上述必填目录、私有相册环境文件及操作锁。先认证本机全部发布意图/回执，包括到期或未确认记录，再只读列举目标桶 `albums/recovery/` 的全部版本、删除标记及未完成分片会话。每种清单最多 10 页、10000 条；权限错误、异常键或分页不完整均停止，不输出部分成功。现有按单包删除仍限定原先两个精确键。

结果保存在受限状态目录 `albums-offsite-audit.json`，列出未登记键、未确认发布、缺失的已确认版本/远端回执、额外包版本和包体积差异，以及完整原始清单。它只核对元数据，不下载正文、不终止上传、不删除任何本地或云端文件。`has_unresolved_items=false` 也不表示已擦除：两个清单不是原子快照，早先直接 PUT 可能稍后完成，始终返回 `writers_quiescent=false`、`account_erasure_complete=false`。已丢失的本机意图不会被重建或猜测认证；对应云对象列为未登记。恢复和到期清理仍分别要求原来的摘要固定、认证及时间条件。

独立只读权限草案为 `cam-backup-audit.policy.template.json`，仅允许指定桶、URI 编码备份前缀下的 `cos:GetBucketObjectVersions` 和 `cos:ListMultipartUploads`；没有正文读取、上传、删除、分片终止或桶管理权限。模板未绑定到云身份，真实 CAM 权限及 COS 全量核对尚未验证。[COS 分片查询协议](https://cloud.tencent.com/document/product/436/7736)。本地协议、恢复与操作锁验证见 `docs/evidence/albums-offsite-inventory-2026-11-01.json`。完整注销仍需写入停止证明、最终数据库记录清理及真实端到端验收。


备份资源核对（2026-10-13）：控制台显示现有 `tellyouwhat-backups-1251995834` 为广州、多 AZ，版本控制未开启，已有 `backups/` 目录。未修改该桶。已填写独立 `tellyouwhat-albums-backups-1251995834` 的私有、多 AZ、版本控制配置，但尚未提交；专用 `albums-test-backup` 身份及 `cam-test-backup.policy.json` 权限待用户确认后创建。此策略只含新桶的版本状态查询和 `albums/recovery/*` 的读写，不含删除、其他 App/媒体目录或桶管理。截图仅证明待提交配置，不能作为资源创建证据。签名回执的受控验证见 `docs/evidence/albums-offsite-receipt-2026-10-13.json`。

2026-11-03 更新：已创建明确隔离测试环境的 `tellyouwhat-albums-backups-test-1251995834`，广州、多 AZ、私有、多版本及桶加密均在保存后核对。共享备份桶保持原有用途；未向新桶上传现有备份，也未配置自动桶到期删除。两份尚未绑定的测试备份策略已改为这个实际桶，仍只覆盖 `albums/recovery/*`：`albums-test-backup` 拟使用 `AlbumsTestBackup` 做受控分片上传和固定版本读回；`albums-test-backup-expiry` 拟使用 `AlbumsTestBackupExpiry` 做内容核验、分片关闭和指定非 null 版本清除。身份、策略保存/绑定及每身份一对长期密钥尚待操作时确认；不沿用共享备份身份。初次实测仅保存合成快照，密钥拟只保存到本机 `~/.config/tellyouwhat/albums-development/` 的 0600 配置。15 项策略/探针检查及 83 项含子用例的传输检查通过，真实新桶传输和权限边界尚未验收，不能开启自动清理。见[资源与权限准备回执](../../docs/evidence/albums-backup-access-preparation-2026-11-03.json)。


### 注销受理 HTTP 合约（保持关闭）

`POST /v1/albums/account/deletion` 只接受 `requestID` 和会话 Bearer；归属由数据库内的凭据决定。首次受理与撤销会话、关闭分享/推送及写入删除队列、独立删除日志同事务提交。`202` 只表示 accepted，不能显示“已删除完成”，也不取消 Apple 订阅或删除系统图库。客户端必须在发送前持久保存请求编号和原凭据；响应丢失后仅用完全相同的组合重试。普通认证中间件会拒绝已撤销会话，因此只有此 POST 交给事务内的首次/精确重放认证，其他路径照常认证。

Gateway 保持未注入处理器，没有新增环境开关；当前请求返回 503。最终身份、订阅记录与灾备擦除及原生确认/重试状态尚未完成，不能据此启用用户入口。无数据库迁移或部署。验证包含真实隔离 MySQL/Redis 的 42 个顶层测试、104 个通过事件及 Swift 合约 18 项，零失败/跳过；见 `docs/evidence/albums-account-deletion-http-2026-10-13.json`。


### 未受理注销的撤回（2026-10-14，保持关闭）

`POST /v1/albums/account/deletion/withdrawal` 使用原会话 Bearer 和同一 `requestID`。200 的 `state=withdrawn` 表示尚未受理且原凭据不能再受理迟到请求，客户端需重新登录；`state=accepted` 带原始 `requestedAt`，表示已经受理、不能撤回。不得只看 HTTP 200 判断撤回成功。客户端必须先持久保存撤回意图，未知响应后只重试撤回，不能再发送原注销 POST。

受理与撤回共享身份/账户锁；撤回仅吊销原会话和该会话推送，不关闭其他设备。原会话消失时核对独立删除日志，匹配已受理记录则仍返回受理回执，不把访问记录擦除误认为尚未受理。Gateway 两个入口继续关闭，无新增迁移、权限或部署。隔离数据库竞态/回滚和 19 项 Swift 合约通过，见 `docs/evidence/albums-deletion-withdrawal-backend-2026-10-14.json`。

原生两进程联调：相册仓库 `scripts/test-native-roundtrip.py` 启动隔离 MySQL/Redis，并显式运行 `TestMySQLAccountDeletionNativeBridge`。该测试专用 loopback HTTP 服务复用真实路由与账户事务，合成凭据只写私有目录；在提交前后注入 503，让原生 App 用真实钥匙串跨进程恢复。iOS 26.5、18.6 分别通过两个独立进程及后端 race 状态核对，确认受理重放、撤回重放、迟到请求拒绝及其他设备访问不变。仅路由适配在测试端，不修改生产 TLS 或 Gateway 开关；没有部署、真实 Apple 登录或最终身份/媒体/备份擦除。结果见 `docs/evidence/albums-deletion-native-roundtrip-2026-10-14.json`。


照片原生往返：同一脚本显式选择 `--scenario cloud-photo`，以 `albums_live` 构建标签运行 `TestLiveCOSNativePhotoPipeline`。它只对新生成的合成 JPEG 使用真实 COS/CI，控制服务、账户与权益在隔离 MySQL 中；不调用媒体删除或改变部署开关。固定版本原件全量回读、两个预览任务与额度结算均须通过，同时验证原生写入系统副本、原件恢复和重开不重复创建。失败先检查运行目录 intent 与进度，避免盲目重复上传。测试对象保留。

照片发布早于预览完成：原件存在但尚无预览记录时返回 `409 photo_preview_not_ready`，不再误报 `404 asset_version_not_found`；原件缺失、跨账户读取仍拒绝。原生生成客户端需接受 RFC 3339 的可选小数秒。验证及范围见 `docs/evidence/albums-native-cloud-photo-2026-10-14.json`；不代表真实 Apple 登录/购买、远端控制 API 或原件删除验收。


视频原生往返使用同一脚本 `--scenario cloud-video` 与 `TestLiveCOSNativeVideoPipeline`。共享测试桥按类型运行正式原件核验、预览 worker 和额度结算；视频由本机 ffmpeg 合成四秒 2304×1296 H.264/AAC，原生从系统图库读取，经三个 COS 分片上传，等待真实 CI 转码完成后写入系统日常版并恢复原件。两个独立 App 进程核对副本复用和账户隔离；原生额外解码系统视频帧与 PCM 音频。新测试不会删除媒体或改变线上开关。结果见 `docs/evidence/albums-native-cloud-video-2026-10-14.json`。


实况原生往返使用 `--scenario cloud-live` 与 `TestLiveCOSNativeLivePhotoPipeline`。从原生合成的两秒实况导入系统图库开始，完整上传原始双文件，运行照片/视频 worker，原生重建日常配对后走正式分片与配对核验 worker；第二进程优先读取云端固定配对，核对本机已保存副本。原始双文件分别全量回读验哈希，系统日常版与恢复原件均等待 PHLivePhotoView 播放开始/结束。账户及控制服务仍隔离，所有合成媒体保留，无线上变更。见 `docs/evidence/albums-native-cloud-live-2026-10-14.json`。


恢复删除日志时，整体订阅核验记录与各购买链回执在同一事务清除；旧备份中的完成记录不能用于注销收尾。演练会检查清除结果；回滚、重放、其他账户隔离及重新核验均经隔离 MySQL 验证。见 `docs/evidence/albums-recovery-subscription-receipt-2026-10-14.json`。尚未部署，不代表最终身份或灾备擦除完成。


### 在线账户记录清理（默认关闭）

迁移 0063 在独立删除日志增加 `records_erased_at`。媒体结算、访问凭据擦除、完整订阅核验及剩余数据检查通过后，同一事务移除在线账户和订阅记录并写入回执；核验超过一分钟会重新排队。独立删除日志和 Apple 撤销状态保留，故不能将此回执显示为全部数据已删除。重新授权后可创建新媒体账户并恢复同一稳定归属的订阅；旧登录及旧账户重试不能影响新账户。

迁移 0083 为在线账户记录清理增加可空的重试时间。后台先为所选账户与请求保存一分钟后的下次尝试时间，再执行原有事务检查。等待证据或遇到错误的账户让出队列，其他符合条件的账户继续处理。时间随数据库保留，进程重启后继续生效。DDL 完成但未登记时可重跑，并保留已有调度。该字段只控制何时尝试，实际删除仍由原事务中的凭证、订阅和数据范围检查决定。[验收记录](../../docs/evidence/albums-record-erasure-retry-2026-11-05.json)。

合成账户已通过正常注销 HTTP 入口、真实 COS 媒体清理和隔离 MySQL 在线记录回读。测试先持久保存新建资源的精确版本及分片 ID，删除响应丢失后重试同一版本，最终六个账户前缀为空。受控 Apple 撤销回执完成后，在线账户、访问记录与媒体索引均通过回读，其他账户会话保持有效。真实 Apple 撤销、订阅购买和历史备份最终擦除仍须独立验收。[联测记录](../../docs/evidence/albums-live-account-erasure-2026-11-05.json)。

`ALBUM_ACCOUNT_RECORD_ERASURE_ENABLED=false` 是独立开关，启用还要求订阅核验与改绑开启。Gateway 启动检查新字段，注销 HTTP 入口仍关闭。历史备份清理、撤销状态最终清理、真实 Sandbox 与完整注销验收尚未完成；本次未部署。验证见 `docs/evidence/albums-account-record-erasure-2026-10-14.json`。


身份撤销状态的清理与在线记录开关一致：仅无关联账户、距撤销边界严格超过 10 分 30 秒的记录可移除；仍在使用的身份、近期通知和恢复隔离库保留。注册账户在取得同一身份锁后重新验证断言签发时间，防止此前已验证但迟到的请求在记录清理后生效。迁移 0064 增加到期扫描索引。独立删除日志仍保留，历史备份和日志的最终清理尚未完成；未部署。验证见 `docs/evidence/albums-identity-retirement-2026-10-14.json`。


2026-10-14 混合原生往返：iOS 18.6、26.5 各五个 App 进程完成合成照片、视频和实况上传、提交响应丢失恢复，以及日常版和原件批量系统恢复。第二份系统副本核验后、队列推进前中断，下一进程复用已有副本；整批重放不新增资产。每组四份原始资源按固定 COS 版本全量校验，四份照片预览、两份视频预览和实况配对核验完成，预留容量结清。十个原生阶段、两次 Go race 核对和 vet 全部通过，无失败/跳过。系统视频画面/声音与实况播放通过，合成媒体保留。API、身份与订阅仍为隔离测试，未部署；真实身份购买、原件删除、真机、iCloud 和第三方分享仍待验收。见 `docs/evidence/albums-native-cloud-mixed-restore-2026-10-14.json`。此前上传协调回归见 `docs/evidence/albums-native-cloud-mixed-upload-2026-10-14.json`。


### 云端原件即时存在性检查

`POST /v1/albums/library/versions/{versionID}/original-availability` 使用账户认证、空请求体、禁止查询参数。先校验完整发布清单与已全量验过的固定 COS 版本，再逐个 HEAD 核对版本、大小及在线存储类型；网络访问前后均检查账户、媒体生命周期和六个月保留边界，整个检查最长 30 秒。HEAD 在数据库锁外执行，不重新下载原件，不使用 ETag 或客户端 hash 元数据充当全量校验。返回清单绑定和检查时间，不返回对象路径或下载链接。

此结果只有即时存在性含义，不是防永久清理的预留，也不证明当前 GET 权限；不能单独启用系统原件删除。仍须接入系统副本重读、源版本复核、云端删除并发保护和用户确认。已通过真实 MySQL 并发状态变更验证及既有合成低频对象的 4 次固定版本 HEAD，未部署。证据：`docs/evidence/albums-original-availability-2026-10-14.json`。


## 统一开发身份与实际测试环境

2026-10-16：源码 `b6bb8ba` 已在腾讯云以 `tellyouwhat-albums-development` 运行，回环端口 18092，专用 MySQL/Redis/网络和密钥；66 项迁移完成。公网 TLS、未登录 401、五分钟 Apple 登录挑战 201 通过，旧正式样式测试栈保留。完整 SQL、删除账本和配置备份已实际加密并经 COS 三对象读回，独立 SQL 密钥未进入恢复包。COS 文件已实际取回，在另一台 Mac 的临时 MySQL 8.4 中恢复并比较 36 张表的行数及内容摘要，删除账本与恢复隔离通过；错误密钥被拒绝，临时数据库与进程已清理。见 `docs/evidence/albums-development-cos-restore-2026-10-16.json`。定时验收、真实 Apple 登录和账户测试容量仍待完成。见 `docs/evidence/albums-development-public-api-2026-10-16.json` 与 `docs/evidence/albums-development-backup-2026-10-16.json`。

新版测试 gateway 绑定 `cn.tellyouwhat.albums.dev` 与 `api-test.albums.tellyouwhat.cn`，正式 gateway 绑定原正式身份。登录令牌、兑换和撤销的 client_id、账号通知 audience、账号哈希、推送 topic、订阅 verifier/client 使用同一个服务端身份，客户端不能选择。`ALBUM_APPLE_BUNDLE_ID` 可显式填写但必须与部署环境匹配；生产/测试 API 域名混用会被拒绝。

`runtime.env.example` 已改为开发身份，正式部署须明确配置正式域名/身份及其独立资源。已有测试服务使用正式身份及正式商品，其数据库和 Apple 刷新凭据不能直接套用新版开发配置。应保留旧栈恢复能力，为 `.dev` 建新库、登录密钥和独立凭据。历史 SQL、正式账号哈希以及 StoreKit account token 命名空间未更改。

首次创建 `.dev` 栈使用 `deploy/albums/development.py --source <完整提交>`。操作员将该提交的原始 Git tar、Compose、私有运行配置和 Compose 插值配置放入后端 `.albums-development/releases/<提交>/`，四份文件的 SHA-256 保存为 `selection.json`；目录 0700、文件 0600。入口校验固定开发身份、18092 端口、172.29.92.0/24 网络及独立数据库/Redis 密码，经现有 owner wrapper 取得双锁后构建三个镜像、创建全新数据卷并迁移。已有开发容器或卷会拒绝重复初始化，失败只停止新 API/worker，保留数据库与旧栈；含数据升级需另行验证迁移及回滚。

同结构代码升级使用 `deploy/albums/development.py --source <新完整提交> --update-from <当前完整提交>`，仍经 `albums-test` 的双锁和产物登记入口。必须与登记状态、实际运行镜像、完整迁移清单相符，Compose 拓扑、运行配置和数据库/Redis 凭据不变。先创建并校验含相册完整 SQL 与恢复配置的异地备份，再仅替换 API/worker；就绪失败恢复旧镜像与配置，不还原数据库、不启动迁移、不重建数据服务。该入口不负责启用新功能、修改 schema 或改变权限，这些操作需各自验收。

数据库/Redis 的独立原始密码保留于 `/opt/tellyouwhat/albums-development/database.env`；Apple 登录、凭据加密和限流三份密钥放在该目录下 `secrets/`。密钥文件为 root:65532、0440，目录由部署操作员所有、组 65532、0750，应用只挂载这个目录。不得复制旧栈的 Apple、StoreKit、会话加密或数据库凭据。初始无云容量授权，媒体处理、订阅、分享和删除开关关闭；真实登录后再按明确账户配置开发容量。

`albums-test` 所有者负责回收此源码目录下超过 48 小时且未被当前/上一版登记或容器引用的旧产物。新栈使用单进程 Go 编译及共享构建阶段，三个镜像复用一次编译；不改变其他服务的 Dockerfile。

统一日常备份另用 `albums_development_backup_test` 只读账户读取新库，固定客户端包装器只能进入开发 MySQL 容器。沿用本提交的 `backup.py` 与 `deletion_ledger.py` 生成完整相册 SQL、认证清单及删除账本；使用独立密钥加密，密钥留在单独受限配置及本机留存位置，不进入异地包。快照、账本、当前源码/配置、数据库配置和三份服务密钥一起随统一运维备份进入 COS，逐文件摘要由外层认证清单核验。统一任务、私有传输身份与存储生命周期复用已有运维设施，数据库账号、备份目录和内层加密密钥独立。实际运行、异地读回及隔离恢复演练仍须分别取证，代码存在不代表这些项目完成。

旧 `configure_sandbox.py` 针对正式相册 App 的历史 Sandbox 配置，要求显式正式 `ALBUM_APPLE_BUNDLE_ID` 并拒绝测试域名，防止把固定正式 ASC ID 写入开发配置。通知探针现按上文显式区分两套身份，但不配置商品。开发身份不继承正式 ASC 商品；本次未注册新商品、未开启销售。production 订阅服务现已分别接收正式身份的 Production/Sandbox 交易与通知，仍需真实 TestFlight 购买、后台运行和跨环境注销验收，完整环境统一尚未完成。


### 生产后端的 TestFlight 购买（本地实现，未部署）

生产订阅配置同时创建两个固定 Apple API/验签器；只有验签成功的交易或通知才会选择对应处理路径。正式接口的网络失败和账号绑定失败不会转入沙箱。数据库既有的 `(environment, original_transaction_id)` 主键分别保存购买链，无需改写历史迁移。

同一账号有正式购买历史时，以正式容量、验证有效期和六个月保留期为准；沙箱的购买、退款或加速到期不会覆盖它们。仅沙箱购买的账号受 `ALBUM_SANDBOX_QUOTA_BYTES` 限制，默认 1 GB，可配置 1～50,000,000,000 字节；实际套餐 SKU 容量不直接变成免费云容量。沙箱到期不生成清理期限，停止新增上传，但已上传原件仍可获取短时下载授权。

共享账号的订阅 revision 继续协调两侧更新，失效的删除证明须重新验证。生产后台为两个购买环境各运行有租约的刷新任务，保留期提醒/删除只通过正式侧处理；沙箱侧更新不写清理提醒。跨环境订阅改绑与在线账号记录擦除已接入 Both 配置：最终确认分别调用两个固定 Apple 环境，交易编号按环境区分；必须覆盖完整购买集合且共享 revision 未变。跨环境发现的新购买链在同一事务中入队，缺失或过期证明不允许擦除。改绑和记录擦除仍需显式开启，现有部署开关保持关闭。开发 `.dev` 免费测试权益、客户端测试容量说明、真实 Apple 购买及双环境定期刷新验收仍待完成。双队列改绑、在线账号记录擦除及并发确认保护已在隔离 MySQL 上通过竞态检测；Apple 状态、改绑和媒体清理仍使用测试替身，不代表真实服务端完整注销验收。

本轮在已有相册测试 MySQL 容器中仅创建随机运行标识限定的独立测试库/用户，Redis 在本机临时运行。验证了购买链隔离、容量投影、正式有效期不受沙箱刷新、沙箱过期后原件读授权及既有订阅通知回归；两个测试运行的库/用户已全部清理。未变更部署、路由或业务数据库。

## 正式存储隔离准备（2026-10-16）

正式桶 `tellyouwhat-albums-production-1251995834` 已存在，广州；控制台文件列表为零，任务与工作流尚未开通。当前 `.dev` 与旧正式域名测试栈仍使用测试桶，处理开关关闭。API 和 worker 共用启动校验：测试只能使用既有测试桶，生产只能使用正式桶，地域均为广州；开启视频处理时测试必须使用已核验测试队列，生产拒绝该测试队列。此校验不能证明其他队列实际归属，正式队列仍须云端读回及真实任务验证。

正式权限草案为 `cam-production-upload.policy.json` 与 `cam-production-backend.policy.json`，只针对正式桶，未授权永久删除、桶/权限管理或 PassRole。两个仅编程访问身份已填写到控制台表单，等待用户确认和安全验证，尚未创建/绑定。共享 `CI_QCSRole` 仍只服务测试资源；不得通过一键授权扩大为跨测试/生产的全桶权限。正式 CI 的角色隔离和跨桶输出拒绝仍须验证。

三个相关 Go 包、定向竞态和六项 CAM 静态范围检查通过，未部署、未切换域名或启用处理。证据：`../../docs/evidence/albums-production-resource-boundary-2026-10-16.json`。

`../../compose.albums-production.yaml` 仅承载独立 `albums_production` 数据库、Redis、迁移与媒体 worker；不发布端口、不创建 API。共享网关使用 `../../compose.shared-albums-production.yaml` 加入该资源网络，专用 `albums.env` 及只读 `/album-secrets` 仅进入 gateway。共享数据库使用明确 IP，相册使用完整容器名，避免双网络的同名解析。

`release.py deploy` 在备份和变更前核对已登记的相册资源、凭据和运行状态；CI 的 `ops_albums.py --backend-dir … --bundle …` 从服务器已有登记生成 0600 的 `albums.env`，不向 GitHub 再复制一套相册秘密。公共环境只保留以下标识，不能放相册数据服务密码或云密钥：

```dotenv
PLATFORM_APPS=health,journal,birthday,albums
ALBUM_API_HOST=api.albums.tellyouwhat.cn
ALBUM_APPLE_BUNDLE_ID=cn.tellyouwhat.albums
ALBUM_APPLE_TEAM_ID=T6DD96HY2B
ALBUM_DEPLOYMENT_ENVIRONMENT=production
ALBUM_RESOURCE_SOURCE=<已登记的相册资源完整提交 SHA>
```

必须先有已核验的蓝绿网络及相册生产数据/worker；两条网络的实际宿主网关地址用于限制代理信任。候选启动后复核真实网络、只读挂载与凭据，其他共享服务不得获得相册专用凭据。配置随候选、回滚快照和加密恢复包保留；恢复必须同时具备匹配的完整相册数据检查点。媒体资源更新必须与这一固定资源选择协调，不能先换 worker 再让旧快照指向另一套资源。

首次资源创建入口已实现，尚未远端执行。先准备 `.albums-production/releases/<完整 SHA>` 的私有源码、匹配 Compose/runtime 配置和 `selection.json`，以及独立生产密钥、`backup.env` 和单独留存的备份解密密钥。确认该 SHA 的可信 Backend CI 已通过并发布镜像、服务器已具备受限 GHCR 拉取凭据后，由后端目录所有者执行：

```sh
python3 deploy/tencent/release.py deploy --backend-dir /opt/tellyouwhat/backend \
  --albums-resources "$SOURCE_SHA" --source-run "$SOURCE_RUN"
```

该入口持有运维与部署锁，复用 CI 的 worker/migrate 镜像并核对提交、源码 tar 摘要、运行 ID 和镜像 digest。先验证当前共享服务的备份，再创建独立数据库/Redis、运行迁移、配置仅 SELECT/SHOW VIEW 的备份账号；完整相册恢复包验证通过后才启动媒体 worker。已有生产容器、数据卷或登记时拒绝重复初始化；失败保留数据和配置，停止新 worker，`prepared` 状态不能被共享网关接入。它不切换 API 或域名，不提供资源升级或故障后自动重建；已有状态需先核对并恢复。

资源为 `ready` 后，再通过 `ops_albums.py` 和正常共享 API 发布接入。产物登记/清理由相册生产 owner 负责，独立资源源版本继续固定在 `ALBUM_RESOURCE_SOURCE`。IAM/CI、真实备份恢复、公开路由和登录媒体旅程仍待实际验收；禁止直接 `docker compose up` 绕过正式发布。

### Production recovery integration status

The shared Tencent backup task now uses `deploy/tencent/albums_artifacts.py` and `albums_checkpoint.py` for both environments. Production requires a registered `albums-production` release, a private `albums-production/backup.env` selecting `albums_production` and the read-only `albums_production_backup` user, exact production-container mysql wrappers, and a separately escrowed encryption key. It includes current/previous source-bound configuration, enabled-feature signing material, encrypted SQL and deletion fences. Production artifacts have their own cleanup owner; the development deploy wrapper rejects that owner.

The resource bootstrap and backup-account provisioning are implemented in `release.py deploy --albums-resources` but have not run remotely. Real offsite restore verification and shared API activation/routing are still required. Do not run the Compose descriptor directly. See `docs/evidence/albums-production-recovery-2026-10-16.json`.

2026-11-01：独立删除检查点的本地到期清理、操作锁和真实进程退出续跑已通过；受控 MySQL 导出→旧检查点清理→新检查点重放恢复通过。代码尚未部署，不代表云端历史包或完整注销已清理。[证据](../../docs/evidence/albums-ledger-retention-2026-11-01.json)。


### Production IAM and CI role validation (2026-10-16)

Production identities and scoped COS policies are active. The initial synthetic transcode failed with `Get CAM UnauthorizedOperation`; that historical result remains in `docs/evidence/albums-production-iam-2026-10-16.json`.

After explicit user approval, production CI permissions were added with a 30-minute UTC expiry. Both environments passed original-to-preview transcoding, exact-version output download and full decoding. Staging reads, original writes and writes outside video-previews were denied. Cross-environment output submission returned `403 WriteTargetBucketDenied` in both directions; target-owner HEAD requests confirmed every denied output was absent. Direct cross-bucket reads returned 403. Source versions and bytes were unchanged.

The approved permissions were retained as version 2 without expiry and the probes repeated successfully. `AlbumsProductionCIMediaServiceValidation` (290105929) is bound to `CI_QCSRole` alongside the unchanged test policy. `AlbumsProductionCIMediaPassRoleValidation` (290105972) is bound only to `albums-production-backend`. Both console JSON documents match `cam-production-ci-service.policy.json` and `cam-media-role.policy.json`. No deletion or bucket-management permission was added. The Validation suffix is the original policy name, not a pending approval state.

Evidence: `docs/evidence/albums-ci-production-validation-2026-10-16.json`, policy readback, screenshots and dated probe sources. Synthetic fixtures are retained under the recorded unique prefixes; cleanup was not performed. This verifies the tested CI boundaries, not every indirect input route: cross-bucket `Input.Url`, full Live Photo pairing, large media and concurrency remain untested. No production API was deployed or automatic processing enabled by this validation.


### 手动分类纠正（迁移 0075，未部署）

`album_content_corrections` 仅保存用户明确包含、排除的九类标签，按账户和不可变照片版本隔离。读取及写入复用图库账户、可见性、到期保留、注销与恢复隔离检查；不生成识别结果，不授予媒体下载、容量或订阅权益。请求携带来源清单摘要与预期修订号，冲突返回 409；当前相同请求幂等重放。清空写入空集合，供其他设备收到重置。账户锁串行化新序号的生成与提交；增量接口返回每个版本最新状态，不作为完整修改历史。

新快照完整覆盖 38 表。已有 36 表、37 表快照仍按原清单认证并可离线隔离恢复，未知或缺项的集合拒绝；恢复后再按受控迁移流程升级，不能直接开放服务。版本永久清理和账户媒体清理通过外键级联移除分类纠正，最终账户擦除还检查有无遗留记录。iOS 业务同步、隐私告知和跨设备验收尚未接入。20 项 Go 顶层定向测试（含 24 项子用例）在真实隔离 MySQL/Redis 上通过竞态检查；49 项备份检查、21 项 Swift 生成客户端检查及两个服务入口编译通过。[验证记录](../../docs/evidence/albums-content-corrections-2026-11-01.json)。

### 单项永久清理凭证（尚未启用调度）

迁移 `0078` 增加独立于在线账户和媒体行的单项删除凭证，记录资产、最终修订、原因、时间及版本标识。凭证与元数据清理、配额退还同事务提交；写入失败保留原状态，完成请求重放也核对凭证。新备份包含该表，历史快照继续保留和验证。

独立检查点现导出和认证这些凭证；恢复先核对快照原始摘要，再只在 `albums_restore_test` 隔离库补建凭证表并重放删除。旧凭证缺失或改写、更新的资产修订、无法覆盖的版本或上传记录均拒绝。成功时清除对应版本、任务、分享与收藏/分组成员，保留分组本身及其他账户数据，重建最终删除事件；重复执行收敛，事务失败整体回滚。不依据历史配额行退还容量，报告 `quota_reconciliation_required=true`，恢复库继续隔离。

旧 v1 检查点缺少单项删除覆盖，保留待人工核对，不授权恢复；当前恢复须重新导出下节的 v3，不改写旧文件或把缺项当空集合。没有检查点的离线演练仍不能用于线上接管。此前 v2 的 103 项定向测试和真实 MySQL 当前、迁移前快照恢复、冲突与回滚检查通过；未部署、未调用 COS。到期结算调度继续关闭；真实写入收敛、云端历史副本、最新检查点证明、恢复配额核对及最终凭证清理仍待完成。[本轮验证](../../docs/evidence/albums-asset-checkpoint-replay-2026-11-01.json)。原子凭证验证见 `docs/evidence/albums-asset-deletion-ledger-2026-11-01.json`。

共享平台检查点入口同步加载选定源码中的围栏模块；当前开发恢复包认证四份脚本，缺少任一份即拒绝。生产使用其冻结源码的模块集合，不向旧生产归档补入开发实现。创建快照、导出及到期清理共用相册操作锁；到期判断同时覆盖导出时间和所含记录时间。测试覆盖两环境、缺失模块、摘要篡改、导出失败后的模块恢复及打包校验；不代表服务器已升级。

备份脚本保留相册目录的模块优先级，共享 Tencent 工具目录只补充依赖。新进程边界检查同时核对业务模块和测试模块路径；此前组合测试曾加载共享同名 `offsite_test`，不能将其通过记录算作相册离机备份验收。当前相册五组共 97 项及真实 MySQL 备份恢复通过，见 `docs/evidence/albums-backup-import-isolation-2026-11-01.json`。


## 相册删除标记与旧快照恢复（v3 检查点）

检查点从现有相册删除行导出账户、相册 ID、修订、请求 ID 和删除时间，不包含名称。先读取相册标记，再读取独立账户删除日志，避免账户收尾移除相册行后漏掉对应账户围栏。恢复仍只进入隔离、无网络的临时数据库；先重放账户/媒体围栏，再把对应相册恢复为名称为空的删除标记并移除成员关系。按账户和相册联合匹配，其他分组、原件、收藏及额度保持各自边界。重复执行不重建分组，较新的修订/成员、矛盾的删除标记或已知标记遗漏会停止；移除成员和写回删除标记在同一事务，失败回滚。

v1/v2 检查点不能授权当前恢复；需用当前代码重新导出 v3，不改写旧文件。v2 保留原本经过认证的 14 天独立文件及恢复目录清理规则，未到期保留；v1 继续保留人工核对边界。当前开发恢复包一起认证四份检查点脚本，缺少任何一份即拒绝；生产仍使用其选定源码的模块集合，不把当前开发实现混入冻结的旧生产归档。

本轮只补齐已删相册的恢复围栏，不启用六个月自动清理，不证明检查点实时最新、共享云写入收敛、历史备份最终擦除或完整账户注销。验证与范围见 [验收证据](../../docs/evidence/albums-collection-deletion-recovery-2026-11-02.json)。


## 到期分组清理基础

保留期限核验不再依赖媒体用量大于零；仅剩相册元数据的账户仍须重新核验所有已知 Apple 购买链。内部 `expireRetentionCollections` 在账户锁内重新检查有效期限、环境和订阅修订，每批最多 100 个分组；移除成员并清空名称，保留递增游标的删除标记供同步及 v3 恢复检查点使用。已有删除标记不改写。任一写入失败、提交前凭证过期或已续费，整批回滚；不修改原件和容量账本。

此入口尚未接入调度，不启用六个月自动清理，也不代表媒体、历史备份及账户擦除已经完成。[验证与限制](../../docs/evidence/albums-expired-collections-2026-11-03.json)。

## 恢复下载的文件交接

异地恢复下载、解密和解包复用现有的签名暂存目录与文件租约；失败、取消或进程异常退出后，由后续备份维护回收已认证且无活动引用的中间文件。下载前检查空间，解密及解包文件从创建时即为私有。整包、快照及删除检查点均核验成功后，原子移动为恢复副本；交接后的副本继续按原来的 14 天规则保留，不因返回结果丢失而删除。交接确认未完成时，维护入口先认证目录、清单及活动锁再续跑；未知、被替换或仍在使用的文件保留并报错，不覆盖已有恢复目录。

2026-11-03 本地验证：暂存及恢复 91 项通过；共享入口 38 项通过、1 项因缺少 Docker Compose 跳过；真实 Unix socket MySQL 的加密快照、受控对象传输及隔离恢复演练通过。四个阶段的 SIGKILL、取消、目录冲突、伪造确认和活动锁均有覆盖。原始日志及源码摘要保留于 `~/.config/tellyouwhat/albums-development/recovery-fetch-20261103-4z_2h7it/verification.json`。

未部署、未访问真实 COS，不证明最新删除检查点、云写入收敛、完整账户擦除或线上接管；`recovery_ready` 和 `latest_checkpoint_proven` 仍为 false。

## 2026-11-03 照片分片真实 COS 门禁

用户批准后，实际 `AlbumsTestBackend`（289454608）由版本 2 更新为版本 3，只为现有后端身份增加开发桶 `albums/derivatives/*` 的 `cos:UploadPart`，保留版本 2。没有同步赋予模板中的其他权限，没有修改清理身份、角色或正式资源。

源码 `9d46a8fd2f790d7fa0573b0300eea1ad30640906` 的 `TestLiveCOSPhotoMultipartLifecycle` 和独立进程 `TestLiveCOSPhotoMultipartProbeRecovery` 均以 race 检查通过：两份小型合成 JPEG 分别完成正常合并回读和合并前终止；首次清理精确移除一个本轮成品版本，恢复后会话和版本清单为空。恢复不重新初始化、上传或合并。原始 HTTP、两次清理及命令证据位于 `~/.config/tellyouwhat/albums-development/photo-multipart-authorized-20261103-mzypk0zo/verification.json`，原先 403 记录独立保留。

这是实际对象存储协议和权限验证，不代表迁移 0080/0081、当前恢复脚本已部署，或 SQL 与真实 COS 的合并/终止竞态已验收；App 的真实购买及完整云端往返仍待验证，自动永久清理保持关闭。

### 照片迁移前的 worker 排空

共享测试发布器在跨越 0080/0081 时，先保存绑定旧版本和候选摘要的中断记录，再停止旧媒体 worker 并确认正常退出，随后才迁移任一数据库。必须选择与候选同源码的媒体 worker。失败恢复旧服务组合并保留前向 DDL；强杀后的重入先核对登记和实际进程，拒绝其他源码或无关容器，恢复成功后再继续。该路径不还原旧数据库或启用清理。

2026-11-03：部署及直接备份/运维回归在 macOS、Linux 各 213 项通过，零失败、零跳过；含真实发布进程 SIGKILL 后的持久重入检查。Linux 的 257 个测试输入逐项匹配修复提交 `13b47b0`；登记旧归档和已安装摘要从服务器重新读回。Docker 为受控夹具，未执行服务切换或真实迁移。私有证据：`~/.config/tellyouwhat/albums-development/photo-writer-deploy-20261103-m1kllwa7/verification.json`。

### 照片 SQL / COS 合并与终止交错

`albums_live` 标签下的 `TestLiveCOSPhotoSQLCompletionRetirement` 使用本轮专属 Unix socket MySQL、两份 611 字节合成 JPEG 和真实 COS。终止先行时，实际 worker 完成 Abort 与完整清单核对，SQL 保留终止证据，预留归零，上传方没有发出 Complete。合并先获准时，worker 等待且保留预留；实际合并后刻意不保存写入方回执，新连接上的 worker 通过真实固定版本回读恢复记录，只结算一次，并保留成品版本。独立进程再恢复不发出上传或合并，最终会话及版本清单为空。

协议和 SQL 定向检查含子测试 58 项通过；上述两种交错及独立恢复入口通过，race 开启，零失败、零跳过。worker 测试适配器将清单读取限定到本轮对象，拒绝版本删除和视频/CI 操作；最终精确成品清理由已有探针清理身份执行，没有改权限。原件元数据仅为隔离 SQL 夹具，不是完整备份或真实用户权益验收；没有访问私人媒体。首次专属库名称检查失败发生在上传前，运行器与 TestMain 的隔离冲突已修正并保留原日志。

证据：`~/.config/tellyouwhat/albums-development/photo-sql-cos-20261103-amxn0hrm/verification.json`。测试临时数据库、缓存及进程均已清理；业务服务和迁移尚未升级，自动永久清理继续关闭。

### 共享测试环境实际升级

2026-11-03，受管发布已激活 `6ba3f5825eb847993d4230c2de1df68905950ba8` 的共享测试服务与相册 worker。共享库 84 条、相册库 74 条迁移，最新均为 0081；正式服务状态及 14 个受保护容器未变化。保留 `d64eefb` 的镜像和配置作为登记的前一组合，未执行实际回滚或整库恢复。

第一候选准备期间，手记发布已推进测试基线；原候选被校验拒绝，没有执行相册迁移。重新核对其认证源码归档后，保留手记构建 36 的完整配置及 `ops_common.py` 对相册恢复脚本的归属保护，再以新基线冻结候选。1,321 个源文件逐项匹配提交，整合后的部署/备份检查在 macOS、Linux 各 213 项通过，零失败、零跳过。

升级前备份已认证；升级后的新备份完成三个云端对象读回、清单认证及恢复包内容核验。四个测试域名就绪均为 200，相册四个未认证控制接口均为 401；网关和 worker 的实际镜像、配置及启动检查通过。发布器强制排空检查通过，但独立 Docker 事件查询未返回记录，没有单独取得退出与迁移时间戳证据。自动派生清理、账户媒体擦除仍关闭。

证据：`~/.config/tellyouwhat/albums-development/photo-shared-upgrade-20261103-exggcst6/verification.json`。此记录证明服务升级和上述门禁，不替代真实手机 App Attest、登录、Sandbox 购买及完整媒体往返。

2026-11-05 更新：`AlbumsTestBackup`（292686588）和 `AlbumsTestBackupExpiry`（292686755）已保存。`albums-test-backup`（用户 28011964）已完成创建，详情页显示仅编程访问、无用户组、仅直接关联写入策略；一对密钥已保存至本机约定的 0600 `backup-writer-cos.json`，未复制到服务器。该身份对独立测试备份桶的真实 `GetBucketVersioning` 返回 200 / Enabled，只证明本次版本状态读取。`albums-test-backup-expiry` 仍停在第二次图形验证码，清理密钥未保存；保存、取回、恢复及清理联合探针尚未运行，不启用自动清理或部署。详见[写入身份与只读验证回执](../../docs/evidence/albums-backup-writer-2026-11-05.json)。
