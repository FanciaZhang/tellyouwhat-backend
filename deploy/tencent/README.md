# Tencent Cloud production deployment

## 1. Topology

首发只需一台腾讯云 CVM 或轻量服务器运行 Caddy、gateway、worker 与 admin。MySQL 和 Redis 使用已连通的同地域托管实例，应用不在服务器自建持久数据库。所有 MySQL 行和 Redis key 均按 `app_id` 隔离，两个 App 共用实例不会共用权益或业务数据。

应用服务器、MySQL 与 Redis 应放在同一地域并走私网；广州地域完全可以使用，只要三个资源实际互通。TOS 与方舟继续使用火山引擎北京地域：客户端直传临时媒体到 TOS，方舟通过短期签名 URL 读取对象，应用服务器只签发授权和保存元数据。

安全组只开放：

- TCP 22：仅管理员固定公网 IP；
- TCP 80、443：互联网；
- UDP 443：可选，用于 HTTP/3；
- 不对公网开放 3306、6379、8080、8081、8082。

MySQL 应创建专用应用账号，只授予目标数据库读写与迁移所需权限，不使用 `root`。Redis 必须设置密码。两者均只允许应用服务器私网地址或安全组访问。

## 2. DNS, TLS and filing

域名和 DNS 使用现有服务商，不需要迁移。备案/接入备案通过后，在当前权威 DNS 服务商把下列 A 记录指向应用服务器固定公网 IP：

| 主机记录 | 完整域名 | 用途 |
| --- | --- | --- |
| `api.health` | `api.health.tellyouwhat.cn` | 告你健康 API |
| `api.journal` | `api.journal.tellyouwhat.cn` | 告你手记 API |
| `admin` | `admin.tellyouwhat.cn` | 共用管理后台 |

切换期 TTL 可设为 300 秒。Caddy 在 DNS 生效且 80/443 可访问后自动申请和续期 TLS 证书。App Store Server Notifications V2 分别配置：

```text
https://api.health.tellyouwhat.cn/v1/app-store/notifications
https://api.journal.tellyouwhat.cn/v1/app-store/notifications
```

## 3. GitHub production environment

`.github/workflows/backend.yml` 是唯一生产发布入口。GitHub `production` Environment 需要：

Health 与 Journal 共用供应商计价和并发配置。服务启动时校验单价、并发数和租约时长。每次调用按预估费用登记，收到用量后结算，未知结果单列为待核对。项目和 App 不设月金额上限。旧配置里的月金额不会参与准入。

Repository variable:

- `PRODUCTION_DEPLOY_ENABLED`：设为 `true` 后，`main` push 自动发布，定时运维检查同时启用。
自动发布默认验证测试和生产公网，无需设置验收阶段变量。

Environment variables:

- `PRODUCTION_HOST`
- `PRODUCTION_USER`

Secrets:

- `PRODUCTION_SSH_PRIVATE_KEY`：Actions 专用部署私钥
- `PRODUCTION_SSH_KNOWN_HOSTS`：固定服务器 host key
- `PRODUCTION_ENV_FILE`：按 [`../single-server/production.env.example`](../single-server/production.env.example) 填写的完整生产环境文件
- `HEALTH_APP_STORE_PRIVATE_KEY`
- `JOURNAL_APP_STORE_PRIVATE_KEY`
- `HEALTH_APP_STORE_CONNECT_PRIVATE_KEY`
- `JOURNAL_APP_STORE_CONNECT_PRIVATE_KEY`
- `JOURNAL_TTS_API_KEY`：正式语音服务的 API Key，仅供 Journal 朗读凭据文件使用，不复用开发环境凭据。
- `JOURNAL_AUDIO_STORY_API_KEY` 只授权正式手记项目的 Seed Audio 1.5，配套设置 production 变量 `JOURNAL_AUDIO_STORY_NANOS_PER_SECOND`。详见有声手记生产配置（本地 `../../docs/journal-audio-stories.md#生产环境`）。

四个 Apple Secret 必须保存完整 PEM/P8 内容。工作流在临时 Runner 生成权限为 600 的文件，经 SSH 上传到 `/opt/tellyouwhat/backend`。服务器的密钥目录权限为 750、密钥文件权限为 640，所属组为容器的非 root GID `65532`；部署用户需要执行 `sudo -n chgrp 65532` 的权限。环境文件保持 600。任何真实密钥都不能提交到 Git、写入镜像或输出到日志。

Journal 云端朗读由 `JOURNAL_TTS_ENABLED=true` 启用，并明确配置每订阅周期的
`JOURNAL_TTS_MONTHLY_CHARACTERS` 和每日试听的 `JOURNAL_TTS_PREVIEW_DAILY_CHARACTERS`。
production Environment 可用同名变量 `JOURNAL_TTS_MONTHLY_CHARACTERS` 覆盖受保护环境文件中的每周期额度；留空时沿用环境文件。配置变更在下次正式发布后生效，已用额度不重置。
音色管理另需 `JOURNAL_TTS_WRITES_ENABLED=true`，真实验证受
`JOURNAL_TTS_PROBE_DAILY_CHARACTERS` 和共享并发限制。
部署器将受保护 Secret 写为 `.journal-read-aloud/<版本>.txt`，所有者为 UID 65532、权限 0600，
只读挂载给 gateway 和 admin；配置自动记录主机与容器路径，不把密钥值写进运行环境。
版本文件保留给活动槽和失败恢复，不作为缓存删除；失败、取消和重试清理本次暂存副本。
未启用时挂载 `/dev/null`，原有服务无需新增凭据。缺失凭据、混用开发路径或额度无效会拒绝发布。

正式目录须在正式后台独立发布，测试目录和验证证据不会写入正式数据库。管理员可确认标准公共音色后直接开放，也可付费验证后发布。直接开放不生成合成验证记录。
检查 `/readyz` 和公开音色目录后，按手记全文朗读（本地 `../../docs/journal-read-aloud.md`）分别核对项目密钥、实际试听、连续朗读和订阅额度。音色验证和发布复用管理员登录会话，保留费用确认和发布预览。

## 4. CI/CD flow

Pull Request 验证准确 head。需要执行的 Go/MySQL/Redis、运维和 Swift 契约检查并行运行。
由 `main` 的工作流为选定提交构建 gateway、worker、admin、adminctl、migrate 和 maintenance 六个镜像。
相同输入已通过时复用验证证据，相同提交已有经过验证的镜像时复用构建结果。

Actions 上传一份源码归档、部署工具和受保护配置。主机核对镜像来源后，先用独立测试配置和相同镜像更新测试服务。测试 HTTPS 验证通过后，生产重新核对运行容器、源码、工具包和镜像摘要，再执行兼容迁移及蓝绿切换。
每套环境都验证 Health 和管理后台匿名访问被拒绝、手记音色目录及默认值有效。公网检查同时验证证书及三个域名的就绪结果。重复发布相同源码、镜像和有效配置时只核验活动版本，跳过服务重建和切流。
生产切换过程中内部检查失败会自动切回旧服务。独立公网验收失败会标记流水线失败，须核实代理、证书和实际活动版本。

初始化后默认使用蓝绿发布。容量不足时由当前版本继续服务，人工中断入口仍需确认。
未初始化的单机容器替换可能中断连接。候选发布失败时恢复原运行选择，已完成的发布通过新版本修复。
单机双实例运行手册（本地 `../../docs/single-host-blue-green-runbook.md`）说明了切流与失败恢复。自动切回保留已执行的兼容迁移。

手动运行从 `main` 发起。按发布范围选择 `deployment`。

| 值 | 行为 | 验收结果 |
| --- | --- | --- |
| `none` | 测试、构建和发布镜像 | 镜像可交付 |
| `test` | 指定任务提交，更新测试环境并检查公网 | 测试通过后停止，生产不变 |
| `internal` | 测试公网验证后部署生产，验证生产内部服务 | 生产公网验收待完成 |
| `public` | 先测试、再生产，两套环境均验证 HTTPS 和业务路由 | 两套公网入口通过 |

### Ad Hoc 构建号放行

告你系列开发包由 [tellyouwhat-releases](https://github.com/FanciaZhang/tellyouwhat-releases) 分发。旧 OTA 已退役。`docs/apple-development-delivery.md` 及旧主机维护记录仅供历史查询，不再部署、清理或恢复安装服务。常规发包不再向安装服务传 IPA 或部署镜像。生日和相册使用本地数据，跳过本步骤。

健康或手记完成私有签名校验后，在测试主机上以现有操作员使用已安装的受管脚本。TEST_SOURCE 取实际运行的测试后端完整提交号，APP 为 health 或 journal，BUILD 取已核对的 IPA 构建号。

```sh
python3 -B deploy/tencent/platform_test_deploy.py --source "$TEST_SOURCE" --admit-build "$APP" "$BUILD"
```

发布器在公开附件前通过受信任的 SSH 连接执行同一命令的 `--check-build` 形式，复核回执对应的活动版本、镜像和现有名单。检查不会追加构建号或恢复中断操作。版本或镜像已更换时，先在当前 TEST 重新核验并保存新的回执。

放行命令在现有锁内核对登记版本、镜像及运行配置，仅为相应 App 追加构建号，复用现有镜像重建测试网关容器。重复放行只读核验。失败时还原原名单，若意外中断则用同一来源重试。把成功输出的 JSON 留在私有交付目录，核对测试 API 公网就绪，再由分发命令读取回执。名单变动会使此前绑定旧配置摘要的后端晋升证据失效，测试晋升过程中避免插入变更。

### 仅发布测试环境

先核对任务提交及共享测试环境现有版本。获得测试发布授权后，在任务分支执行以下命令。工作流从受信任的 `main` 运行，参数指定本仓库任务分支上的完整提交号。普通 PR 不会触发部署。

```sh
git fetch origin main
branch=$(git branch --show-current)
test -n "$branch" && test "$branch" != main && git merge-base --is-ancestor origin/main HEAD || exit 1
candidate=$(git rev-parse HEAD)
git push origin "$candidate:refs/heads/$branch" &&
gh workflow run backend.yml --repo FanciaZhang/tellyouwhat-backend --ref main \
  -f deployment=test -f candidate_sha="$candidate"
```

候选须包含当前主线。涉及工作流、主机运维代码、测试 Compose 或构建入口变更时，先分离并审查基础设施变更，不能用任务分支脚本取得主机权限。共用主机的 SSH 凭据由 GitHub 的 `production` 环境管理。仅测试时不会生成生产配置包、安装生产密钥、切换生产服务或改定时器。

核对运行摘要中的 TEST 提交号和镜像来源运行编号，再核对测试容器、测试 HTTPS 与生产活动槽位。工作流页面的触发分支指向调度代码。确认任务版本时使用 `candidate_sha`。需要继续体验时，停在此处。

### 将已验证的测试版本发布到生产

取得生产发布授权后，确认测试环境仍在运行已体验的提交。在干净的本地 `main` 工作树中将 `candidate` 设为该次 TEST 摘要里的完整提交号，执行以下命令。普通推送 `main` 仍会自动上线。

```sh
git fetch origin main
test "$(git branch --show-current)" = main && test -z "$(git status --porcelain)" || exit 1
test "$(git rev-parse HEAD)" = "$(git rev-parse origin/main)" || exit 1
test "$(git rev-parse --verify "${candidate:?缺少已验收的提交号}^{commit}")" = "$candidate" || exit 1
git merge --ff-only "$candidate" && test "$(git rev-parse HEAD)" = "$candidate" &&
git push origin "$candidate:refs/heads/main"
```

流水线复用原构建，重查测试公网、当前配置、容器和六个镜像摘要。测试版本已换、验证记录缺失或摘要不符时停止。需要重测时从测试入口重新验证。若主线已分叉，合并或变基产生的新提交应先重新发布到测试并确认。完成后分别核对生产活动版本、HTTPS 和排空状态。

### 生产验收

常规发布使用 `public`。手动选择 `internal` 仍会更新生产，只跳过生产公网验收。

蓝绿部署以 `.operations/blue-green.json` 的 `current.path` 确定活动版本。通过 `ops_common.Runtime` 读取该目录的 `.env.production` 和 Compose 配置，`adminctl` 和 `maintenance` 使用同一版本镜像。主机根目录的旧环境文件可能仍保留上一账号的凭据，不能用来判断当前部署或手动启动服务。迁移失败不会覆盖活动配置；切换后的就绪检查失败会恢复先前的镜像、环境、Compose 和密钥文件，并再次检查恢复后的服务。

首次部署前，服务器安装 Docker Engine、Compose 插件、Python 3.10 以上、curl、jq、OpenSSL，并创建固定目录。腾讯云大陆实例可使用内网 Docker Hub 镜像加速和腾讯 Go module proxy：

```sh
sudo install -d -m 755 /opt/tellyouwhat/backend/deploy/single-server
sudo install -d -m 700 /opt/tellyouwhat/backend/secrets
sudo chown -R "$USER":"$USER" /opt/tellyouwhat/backend
```

生产部署不需要在服务器保留 Git checkout，也不在服务器现场编译。

## 5. Acceptance

MySQL 必须使用符合共享后端 schema 的独立数据库。迁移会先检查核心业务表的 `app_id` 隔离列；即使迁移编号已经登记，也会拒绝旧单 App schema，且不修改其表结构或迁移记录。旧单 App 数据库不能直接作为共享后端数据库；不要通过删除旧表或迁移记录来使检查通过。

先验证私网依赖：

```sh
nc -vz 10.0.0.6 3306
nc -vz 10.0.0.4 6379
```

内部部署后验证：

```sh
curl -fsS -H 'Host: api.health.tellyouwhat.cn' http://127.0.0.1:18080/readyz
curl -fsS -H 'Host: api.journal.tellyouwhat.cn' http://127.0.0.1:18080/readyz
curl -fsS http://127.0.0.1:18081/healthz
curl -fsS -H 'Host: admin.tellyouwhat.cn' http://127.0.0.1:18082/readyz
```

`PUBLIC_PROXY_MODE=docker` 由 Compose 中的 Caddy 管理公网 80/443。服务器已有原生 Caddy 或其他代理时，设置 `PUBLIC_PROXY_MODE=external`，发布流程保留现有代理，只更新和验证内部服务；选择 `public` 时，部署作业还会验证所有启用的 App 和管理后台的 HTTPS 入口。

首次接入原生 Caddy 的健康/手记基础模板为 [`Caddyfile.external`](../single-server/Caddyfile.external)。蓝绿发布从候选配置生成全部启用 App 的站点，共享所选网关端口；管理后台使用对应槽位的独立端口。代理不读取完整环境文件，只渲染域名和证书联系方式。切换前验证包含其他站点的完整配置，切换后检查每个 App 域名实际只指向所选网关。测试网关使用独立路由，GitHub 安装页由分发仓库维护。

DNS、备案接入和证书签发条件满足后，执行完整公网发布：

```sh
gh workflow run backend.yml --repo FanciaZhang/tellyouwhat-backend --ref main -f deployment=public
```

公网验证也可独立执行：

```sh
targets=$(PYTHONPATH=deploy/tencent python3 -c '
import json
from pathlib import Path
from ops_common import read_environment
from release import public_targets
print(json.dumps(public_targets(read_environment(Path("/opt/tellyouwhat/backend/.env.production")))))')
bash deploy/tencent/verify-public.sh "$targets"
docker compose --env-file /opt/tellyouwhat/backend/.env.production \
  -f /opt/tellyouwhat/backend/compose.production.yaml ps
```

随后执行真实 App Attest、StoreKit Sandbox、免费记餐、订阅 AI、Journal 整理、TOS 上传与数据删除旅程。Development App Attest 使用独立开发配置，生产服务只接受 Production App Attest。镜像发布成功或 `/readyz` 成功不能替代这些业务验收。

## 6. Operations

主机保留三个 systemd 定时器。每分钟巡检，每约 15 秒检查发布状态，每日北京时间 03:25 维护业务数据和过期产物。每日任务允许两分钟随机延迟并支持补跑。清理结果单独记录在受限目录 `.operations`，不阻塞正常切流。

定时任务以后端部署目录的非 root 所有者运行。蓝绿部署的定时服务设置 `TELLYOUWHAT_REQUIRE_ACTIVE_SLOT=1`，每次读取登记的活动槽位，Python 与 Compose 使用该槽位的同一份配置。缺失活动记录或指向根目录时任务报错。仅未启用蓝绿部署的独立环境通过 systemd `LoadCredential` 复制根目录配置给定时服务。

直接 SSH 运维和发布由 `PRODUCTION_USER` 执行，需要该用户读取生产配置，并能够写入镜像版本、运行文件及 `.operations`。此模式下 `.env.production` 应归部署用户所有，保持 `0600`；部署记录、`.releases` 及发布恢复快照也须由同一用户访问。环境文件和密钥不应放宽为其他用户可读。修复历史 root 部署的归属偏差时，仅调整已核实的运行配置、记录和对应快照，保留内容、现有文件权限及容器密钥组，不对整个部署目录递归修改。

发布后 `install-operations.sh` 核对定时器并只在配置变化或缺失时安装，按需启动停用的必要定时器。旧的 backup 和 restore 定时器应为 disabled、inactive。检查最近的真实维护记录和巡检结果。

测试和生产都停用本机定时备份、COS 上传和隔离恢复演练。保留已有归档、密钥和历史记录，原有云端生命周期及托管数据库策略独立生效。不得以发布回退代替数据库恢复。

后台 AI 任务在创建后 24 小时到期。读取和取消接口在到期时返回 `job_not_found`，不等待定期物理清理；到期任务的同一请求编号不能通过重复提交重新取得结果，客户端须使用新的请求编号重新发起任务。到期前的重复提交仍返回原任务，避免重复处理。此访问期限不代表备份及底层存储已经同时完成物理删除。

清理任务先删除过期 TOS 对象，再删除数据库元数据；存储故障会保留记录以便重试。身份清理必须同时满足 30 天未活动、无有效权益、无待删除媒体，且仅操作所属 App 的身份。

`Backend Operations` 每 15 分钟从 GitHub Runner 检查两套环境的六个 HTTPS 入口，再通过固定 SSH host key 读取主机最近一次巡检结果。巡检过期或失败都会让工作流失败。手动 health 会重新巡检。

手动检查示例

```sh
gh workflow run operations.yml --repo FanciaZhang/tellyouwhat-backend --ref main -f operation=health
gh workflow run operations.yml --repo FanciaZhang/tellyouwhat-backend --ref main -f operation=providers
```

`providers` 使用少量合成文本和图片验证 TOS 私有读写及 Health/Journal 方舟模型，可能产生服务费用。

托管 MySQL 与 Redis 不属于 Compose 项目，更新或清理应用容器不会删除数据库。服务器重启后 Docker 自动启动三个应用容器，systemd 恢复定时任务。依赖故障应由就绪检查报错并保留失败任务的重试状态；不要用删除数据库或清空队列处理依赖故障。

首次管理员创建与应急恢复命令见 [`../single-server/README.md`](../single-server/README.md)。

### 火山账号迁移

健康的照片和录音需要客户端直传、异步任务重试和方舟短时读取。两个环境分别使用北京私有桶，测试桶名为生产桶名加 `-test`。仅允许服务身份在本环境 `ai-temp/health/*` 读、写、删除。切换前检查两个桶的临时对象、未删除的媒体授权以及待处理任务。存在进行中的上传或请求时，等其完成并复核，避免切换过程中签名地址失效。

首次迁移在主机以部署用户写入权限 0600 的 `.platform-test/volcengine.env`。文件只包含测试环境字段和两个完整提交号。字段集合由 [platform_test_volcengine.py](platform_test_volcengine.py) 校验。

- `PREVIOUS_SOURCE` 指向当前已注册测试版本，`TARGET_SOURCE` 指向本次 CI 候选。所选提交必须与生产原版本及候选一致。
- 提供测试 TOS 桶名与读写凭据、健康推理密钥与八个路由、手记推理、插画、语音、有声手记凭据及四个模型绑定。测试插画上限和音频费率沿用原值。有声手记密钥仅注入网关。
- 发布程序从旧版本复制新选择，仅替换已批准的云服务字段。测试管理端沿用原加密和预览签名密钥。朗读使用独立的 `api-key-v2.txt`。测试网关只读挂载授权目录，以便模拟器授权撤销即时生效，并用当前密钥的只读挂载覆盖容器内旧文件路径。测试管理端仅挂载选中的文件，工作进程不挂载朗读密钥。仅允许已保留的旧版本按原方式验证和回退。保留私有审批文件供后续发布复核，后续提交不会重复执行切换。
- 生产从 GitHub 的受保护环境单独注入。每个 `HEALTH_ARK_ENDPOINT_*` 对应一个 `HEALTH_PREVIOUS_ARK_ENDPOINT_*`，后者填写迁移前同一路由的接入点。读取历史配置与执行排队任务时将旧标识解析到本环境接入点，保留原始记录。禁止将生产凭据写入测试审批文件或仓库。

使用正常的注册发布、HTTPS 验收和蓝绿回退流程。发生失败时保留旧账号和配套镜像、配置、凭据。重新发布前复核活动槽位与测试注册记录，并确保受保护环境与要发布的账号一致。不要直接修改已选版本、重写生产数据或清理旧桶。

### 方舟 AI 管理服务凭证

在 GitHub `production` 环境中配置 `ARK_MANAGEMENT_CREDENTIALS_JSON`，格式与
方舟管理服务（本地 `../../docs/modules/ark-management.md`）一致。管理功能和模型灰度分别
由 `PRODUCTION_ENV_FILE` 中的 `AI_CONFIG_WRITES_ENABLED`、
`AI_ENDPOINT_WRITES_ENABLED` 控制，默认关闭。发布流水线自动安装 UID 65532、
0600 的独立版本凭证并加载 admin 专属 Compose 挂载；共享 `.env.production`
只记录路径。切流失败时恢复原挂载路径和写入开关。不要手工把 AK/SK 放进环境文件
或现有的共享 `secrets/` 目录。
