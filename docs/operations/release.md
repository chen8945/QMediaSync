# 发布流程

> 职责：说明持续集成、预发布镜像与安装包、版本发布、changelog 生成、GitHub Actions 和 FPK 打包流程。
>
> 权威范围：本文档维护 CI/CD、镜像标签、发布操作和产物；运行时镜像挂载与启动参数见 [部署与持久化](deployment.md)，日常开发构建与验证见 [验证说明](../engineering/verification.md)。
>
> 修改时机：修改发布脚本、tag 规则、CI 工作流、镜像标签、changelog 或 FPK 打包时必须更新本文档。
>
> 相关代码：`scripts/release/`、`backend/tools/release-sign/`、`.github/workflows/beta.yaml`、`.github/workflows/release.yaml`、`cliff.toml`、`packaging/fnos/`。

更新日志由 [git-cliff](https://git-cliff.org/) 从 git 提交记录自动生成，因此提交信息需遵循 [Conventional Commits](https://www.conventionalcommits.org/)。

当前 `cliff.toml` 把 `feat:`、`fix:`、`perf:`、`refactor:`、`style:` 和 `revert:` 写入 changelog；`docs:`、`chore:`、`ci:`、`test:` 等其余开发类提交不会进入发布说明，除非调整 `cliff.toml`。不规范的提交（如 `Merge`、自由文案）会被自动忽略。

## 持续集成与预发布交付

后端工具链最低版本为 Go 1.27.3。CI、Beta 安装包与正式发布通过 `backend/go.mod` 选择 Go 版本；两份源码 Dockerfile 使用 `golang:1.27-alpine`，自动跟随 1.27 系列补丁更新，升级 Go 系列时须一起更新。

前端 CI、Beta 安装包、正式发布与两份源码 Dockerfile 统一使用 Node 26 和 pnpm 12，按主版本自动跟随更新；Docker 使用 `node:26-alpine`。CI、Beta 安装包与正式发布通过 `pnpm/action-setup` 安装 pnpm，两份 Dockerfile 使用 `npm install --global pnpm@12`。升级 Node 或 pnpm 主版本时同步这些安装入口及本地开发命令。版本约束和发布时间要求见 [本地开发](../engineering/local-development.md#前端启动)。

`ci.yaml` 在 pull request，以及 `dev`、`feature/**` 分支推送时执行。前端依次运行 `pnpm run test`、`pnpm run build`（包含类型检查）和 `pnpm run check:build`；后端依次运行 `go vet ./...`、`go test ./...` 和 `go build -trimpath -tags=nomsgpack`。独立的 `docs` job 使用 Lychee 最新正式版（`lycheeVersion: latest`） 离线检查 Git 文件列表中的 Markdown 本地链接和锚点，跳过网络链接与未跟踪的忽略文件。CI 与 Wiki 发布前检查都使用 `git -c core.quotepath=false ls-files` 生成列表，避免中文文件名被 Git 转义后无法由 Lychee 找到。CI 不运行前端 ESLint 或 Prettier；完整验证范围见 [验证说明](../engineering/verification.md)。

CI 另有 `release-scripts` job，在 Linux 运行安装、发版、fnpack 获取、FPK 打包与 fnOS 生命周期的 Python 隔离测试和 shell 语法检查；`windows-restart` job 在 Windows 原生运行首次配置重启、参数/工作目录与实例锁定向回归，不靠 Linux 交叉编译推断 Windows 行为。

飞牛预加载测试在原有 `go test ./...` 中使用虚拟时间和内存 HTTP 网络执行防抖、账号间隔与重试冷却，保留真实网络的监听、HTTPS 和启停回归；不跳过慢测试或改变生产期限。夹具与重复运行要求见 [预加载验证](../engineering/verification.md#strm-预加载验证)。

前后端测试共用 STRM 正则兼容性样例，并覆盖标签输入交互、四类列表的合并导入和清空、真实表单保存回读、全局空扩展名默认值回退、原文落库、迁移重试与各同步入口的排除行为。Vitest 在测试模式下通过 Vite 环境配置内联处理 Element Plus，确保真实表单校验的 CommonJS 互操作与浏览器构建一致；配置方式见 [前端命令](../engineering/verification.md#前端命令)。这些回归沿用上述命令，不增加依赖或单独的校验服务；覆盖边界见 [稳定回归验证](../engineering/verification.md#稳定回归验证)。

局部加载遮罩的导航层级契约随 Vitest 执行；浏览器中的绘制、点击命中及模态层级按 [稳定回归验证](../engineering/verification.md#稳定回归验证) 复核。

同步耗时的格式边界、历史回退和 HTTP／SSE 收敛回归沿用现有 Vitest 与 Go 测试入口；迁移、备份和额外 PostgreSQL 验证见 [同步耗时精度验证](../engineering/verification.md#同步耗时精度验证)。Windows 扩展回归使用同一套长期测试，文件系统夹具与权限限制按 [验证选择原则](../engineering/verification.md#选择原则) 报告，跳过不计为实际通过。

同步任务状态流 version 2、日志批次及文件身份恢复、结果分页需随同一构建的前后端一起发布。该组 Vitest 合并重复的首屏与重连接线场景，保留组件与流状态的长期行为回归，不以迁移痕迹、模板或 CSS 字符串断言代替布局验收；布局与隔离压测边界见 [同步详情与日志性能回归](../engineering/verification.md#同步详情与日志性能回归)。

跨接口响应变更按 [API 响应验证](../engineering/verification.md#api-响应验证) 完成一次同构建基本成品联调，后端、前端与向导共同切换；实际结果和未验证条件单独记录，不增加发布设施。

下载、上传队列的全局剩余数、筛选分页、快照刷新、下载状态过滤选项和详情标签，以及上传并发设置的保存和校验回归也随 Vitest 执行。状态验证使用组件公开选项和详情结果，不绑定帮助文案或源码导入格式。后端同时覆盖上传并发调整、暂停恢复、任务领取和设置迁移，验证方式见 [稳定回归验证](../engineering/verification.md#稳定回归验证)。

公共 HTTP 错误分类、统一包络校验和认证安全回归沿用上述 Vitest 命令；刮削及账号授权请求迁移同时验证失败反馈、成功判定、第三方连接测试结果和授权生命周期，覆盖边界见 [稳定回归验证](../engineering/verification.md#稳定回归验证)。

设置页回归同时覆盖媒体库三个标签页、代理、通知、STRM、线程、日志和用户安全设置的失败保护、初次加载保存门槛、Cron 时序、消息／警告反馈与敏感数据处理，沿用上述 Vitest 和类型检查入口。媒体库状态查询失败及恢复不得覆盖保存后的应用警告；下载重试的调度隔离和执行授权按 [双端媒体库验证](../engineering/verification.md#双端媒体库验证) 检查。

Emby/Jellyfin 设置面板暂不挂载手工 STRM 映射组件；入口隐藏、隐藏组件不发起目录加载、普通设置保存保留既有映射及失败保护随 Vitest 执行。后端另验证 QMediaSync／外部 STRM 自动定位、冻结路径与账号校验、空库 STRM → 重启 → Emby → 联动删除、schema 67 → 68 和旧备份恢复。隔离 PostgreSQL、race 与两万条数据的受控性能对照不由普通 CI 自动覆盖，发布前按 [Emby 本地资料与外部 STRM 验证](../engineering/verification.md#emby-本地资料与外部-strm-验证) 执行。

同步目录和队列领域请求的回归沿用同一入口，保护聚合字段错误、警告、幂等键，以及写入成功后刷新失败的反馈；队列统计、请求合并和生命周期测试继续执行。目录表单的桌面／移动端禁用、整理方式联动、来源／账号切换及编辑回填保护同样纳入 Vitest，覆盖边界见 [稳定回归验证](../engineering/verification.md#稳定回归验证)。

STRM 生成结果与后台账本的独立状态、双耗时、详情 SSE／HTTP 延续、旧任务后台事件不覆盖新任务目录运行态，以及普通进度事件不增加在途 HTTP 补读、旧列表快照不覆盖较新的生成或后台终态，均随 Vitest 回归执行；后端同时验证通知、日志、退出与迁移，定向命令及真实环境边界见 [验证说明](../engineering/verification.md)。

文件管理、记录、备份更新、API Key 与分类等其余请求，以及日志和任务 HTTP 快照的统一错误契约测试，也统一纳入 Vitest。文件管理的布局切换、根目录操作、删除 / 移动 / 复制失败后的刷新与选择保护、单项操作后保留有效勾选、重命名失败保留输入、移动 / 复制提交期间的弹窗关闭保护，以及 OpenList 异步提交回归沿用同一入口；OpenList 写入不重发与认证恢复、百度逐项错误、路径身份、同名保护和缓存失效的后端验证见 [验证说明](../engineering/verification.md)。原生 SSE 连接行为与构建产物检查继续沿用原有入口。业务错误默认消息与空值回退、同步任务降级遇到明确拒绝后停查、更新重启后的版本核对及版本未生效提示均随 Vitest 执行；Go 测试覆盖 Windows / Docker 更新准备失败和文件替换回滚，Linux 测试环境同时执行 Docker 入口脚本的成功与失败路径。

目录浏览的来源排序能力、偏好持久化、目录完整读取、共享缓存及动态图标回归沿用现有 Go／Vitest 入口；批量切换同时验证普通表格节点复用与选择行为，返回上级导航验证逐级返回及与文件数据隔离。生产构建和 `check:build` 覆盖共享控件与图标集成，不新增发布步骤。真实账号及浏览器人工检查边界见 [验证说明](../engineering/verification.md#改动范围与最小验证)。

发布前还须验证失败后的分页、双向关联窗口切换、设置初始化重试、账号列表变化后的旧请求失效、突发刮削事件的请求合并与错误提示去重，以及更新请求在途时的页面可见性切换。备份与恢复须覆盖原子回滚、会话清空后的回执查询、重启授权与重复请求、手动检查服务就绪、维护错误提示、查询失败重试与页面可见性切换。须验证格式 2 的 `tables/` 布局与无清单旧包兼容路径、归档历史校验而目标历史保留、启动中断状态收敛、服务器文件列表与选择恢复、上传校验后保存及再次恢复；SQLite 导出期间的业务池读写、ZIP 权限和 Docker 纯重启入口须有回归。备份还须覆盖导出前按保留策略清理及失败边界、原子发布不覆盖、归档与上传资源边界、禁用后撤销 Cron、TOTP 密钥预检，以及回滚／提交结果在前端准确展示。Windows 重启除交叉编译外还需在实际桌面核验。SQLite ↔ PostgreSQL ZIP 互转及驱动门禁需要额外的隔离 PostgreSQL 集成验证，普通 CI 的无 DSN 测试不能替代；命令与范围见 [稳定回归验证](../engineering/verification.md#稳定回归验证)。

推送 `dev` 还会触发 `beta.yaml`，发布多架构镜像 `ghcr.io/<owner>/qmediasync:beta`，并生成 Windows / Linux 各两种架构的安装包及两种飞牛 FPK。Beta 也支持手动运行；同一分支的新构建会取消仍在运行的旧 Beta 构建。推送 `feature/**` 还会触发 `feature.yaml`，发布 `ghcr.io/<owner>/qmediasync:<branch-tag>`：分支名会去掉 `feature/` 前缀、转为小写，斜杠和非法字符替换为连字符，最长 120 个字符。

这些镜像使用 `docker/source.Dockerfile` 从源码构建，目标为 `linux/amd64` 和 `linux/arm64`。它们是预发布交付物；运行时挂载、端口和权限参数见 [部署与持久化](deployment.md)。

### Beta 安装包与保留期

Beta 的 metadata job 调用 `scripts/release/beta-metadata.py`，从两份源码 manifest 读取并校验一致的基础版本，一次生成 `<基础版本>-beta.<UTC年月日时分秒>.g<7位提交号>`，例如 `0.14.15-beta.20261025103000.g1a2b3c4`。程序、镜像、FPK、Linux 构建记录和下载文件名共用该版本，构建时间另以 UTC ISO 8601 格式注入程序。

镜像与安装包链路在 metadata 后并行；安装包链路只构建一次前端，按正式版相同参数编译 Windows / Linux 的 `amd64`、`arm64`，再复用 Linux 二进制生成 FPK。任何安装包失败使 workflow 失败，但不阻断独立的镜像 job。缺少 fnpack 或 FPK、版本、架构、哈希或成品内容不符时均失败。Beta 不创建 Git tag、GitHub Release 或发布说明，当前在线更新也不从 Actions 获取安装包。

对外安装包命名如下，`<版本>` 使用上述完整 Beta 版本：

| 平台 | x86-64 | ARM64 |
| --- | --- | --- |
| Windows | `QMediaSync_<版本>_windows_x86_64.zip` | `QMediaSync_<版本>_windows_arm64.zip` |
| Linux | `QMediaSync_<版本>_linux_x86_64.tar.gz` | `QMediaSync_<版本>_linux_arm64.tar.gz` |
| fnOS | `QMediaSync_<版本>_fnos_x86_64.fpk` | `QMediaSync_<版本>_fnos_arm64.fpk` |

安装包复用正式打包脚本及包内布局；Linux 解压后的顶层目录仍为 `QMediaSync_linux_<架构>`。每份安装包通过 `upload-artifact` 的 `archive: false` 单独上传，直接下载原始 ZIP、tar.gz 或 FPK。登录 GitHub 并拥有仓库读取权限后，在 Actions → beta → 对应运行 → Artifacts 下载。列表中还包含供 job 间传递的 `web-statics`、`linux-binary-*` 中间产物，用户下载上表中的完整安装包。

所有 Beta artifacts 的保留天数按“手动运行的 `retention_days` 输入 > 仓库变量 `BETA_ARTIFACT_RETENTION_DAYS` > 90 天”解析。手动输入框留空时继续读取变量；自动推送只读取变量及默认值。输入和变量均仅在被选中时校验，要求 1～90 的整数，非法值停止构建，不静默回退。变量在仓库 Settings → Secrets and variables → Actions → Variables 设置。保留期仍受仓库及组织策略上限约束，到期自动清理；调整变量只影响后续构建。

源码镜像、正式发布镜像和本地镜像均只携带应用运行依赖，不安装 PostgreSQL 服务端、不预置旧 `DB_*` 数据库环境变量，也不创建内嵌数据库专用账号。`su-exec` 和 `inotify-tools` 仍分别用于容器运行身份和在线更新。修改运行依赖时必须同步三份 Dockerfile。

本地构建和验证使用 `docker/source.local.Dockerfile` 的镜像源配置，具体命令见 [验证说明](../engineering/verification.md#数据库启动与部署验证)。

## 本地发版

发版步骤推荐使用脚本：

1. 按 [Wiki 用户手册维护](../engineering/wiki-maintenance.md) 核对本次用户可见变化对应的操作页、导航和适用版本；用户手册在主仓库 `wiki/` 维护；以下脚本不直接同步 Wiki，但推送 `main` 中的 Wiki 变更会触发 `wiki.yaml` 自动发布。确认当前工作区干净，并确认 `dev` 是准备发布的内容。
2. 执行发布脚本（需先安装 git-cliff，见其 [安装文档](https://git-cliff.org/docs/installation/)）：

   ```bash
   scripts/release/release.sh v0.xx.xx
   ```

也可以用 `patch`、`minor`、`major` 根据当前最新版本自动推导下一个版本：

```bash
scripts/release/release.sh patch
scripts/release/release.sh minor
scripts/release/release.sh major
```

使用 `patch`、`minor`、`major` 时，脚本会先显示推导出的发布版本并进入确认菜单：直接回车使用推导版本，也可以输入 `v<major>.<minor>.<patch>` 覆盖，覆盖输入走同一套格式和递增关系校验。

首次使用或调整脚本后，可先只读预览或在沙箱中完整演练：

```bash
# 只执行检查并预览发布说明，不修改任何文件、分支或远端；显式 tag 时无需交互
scripts/release/release.sh --dry-run v0.xx.xx

# 在临时沙箱克隆中完整走一遍发布流程（含提交、打 tag 和推送到沙箱远端），真实仓库与远端不受影响
scripts/release/release.sh --simulate patch
```

`--simulate` 会把仓库镜像克隆到临时目录并在其中原样运行同一段流程，结束时询问是否删除沙箱：回车默认删除，输入 `k` 保留，便于检查沙箱内生成的 `CHANGELOG.md`、`.changes/` 和两份 manifest。模拟基于本地引用，不校验与真实远端的竞争状态，也不会触发 GitHub workflow。

## 发布脚本行为

`scripts/release/release.sh` 和 `scripts/release/gen-changelog.sh` 共享 `scripts/release/lib.sh` 中的 tag、版本号和重复发布校验逻辑。

交互遵循统一约定：所有确认步骤回车即为安全默认；无效输入（如格式错误的覆盖版本）提示后重试，不会终止脚本；`q` 随时中止；仅在最后执行提交、打 tag、推送等外部动作前需要输入完整 `yes`。major/minor 发布不再单独输入 `minor yes` / `major yes`，改为在版本确认和最终确认中展示醒目警示。

输出使用轻量配色：阶段标题与输入提示为粗体青色，成功结果为绿色，警示与回滚提示为黄色，错误为红色。在非交互终端（管道、CI）或设置了 `NO_COLOR` 时自动禁用，输出保持纯文本。

该脚本会：

- 前置执行全部零成本检查：命令存在性、工作区干净、本地与远端分支存在、本地 `dev` 包含 `origin/dev`、远端无同名 tag。
- 校验 tag 格式必须为 `v<major>.<minor>.<patch>`，例如 `v0.15.3`，且必须大于当前最新版本。
- 同步 `main`，并把本地 `dev` 快进合入 `main`。
- 读取上一个 `v*` 标签至今的提交，按类型分组生成 `.changes/v0.xx.xx.md`，作为 GitHub Release 正文；非空发布说明文件末尾统一保留一个换行符，把本版本段落插入 `CHANGELOG.md` 顶部，保留历史内容，并固定新旧版本段落之间的两个空行。
- 拒绝重复版本：如果本地已存在同名 git tag、`.changes/<tag>.md`，或 `CHANGELOG.md` 已包含该版本段落，命令会直接失败。
- 将 `packaging/fnos/qmediasync-amd64/manifest` 和 `qmediasync-arm64/manifest` 的唯一 `version` 更新为 tag 去掉 `v`；两者与 changelog、发布说明一起进入同一个 release 提交，tag 指向此提交，并随原流程快进回 `dev`。
- 展示 `CHANGELOG.md`、`.changes/<tag>.md` 与两份 manifest 的 diff 进入审查菜单：输入 `e` 编辑发布说明（优先 `VISUAL` / `EDITOR`，缺省回退 `GIT_EDITOR` / `core.editor`，最后探测 vi / nano / vim）并自动同步回 `CHANGELOG.md`；推导模式下输入 `v` 可返回重新选择版本；最终确认输入 `b` 可返回审查。
- 在 `main` 上提交 `chore: release <tag>`，创建 annotated tag：`git tag -a <tag> -m "Release <tag>"`，推送 `main` 和 tag 触发 release workflow，最后将 release commit 快进同步回 `dev` 并推送 `dev`。
- 重选版本时还原两份 manifest 后按新 tag 生成，只编辑发布说明时保持当前版本；准备任一 manifest 失败时恢复两份，不留下半更新。
- 中止发布（`q` 或输入流关闭）会还原 `CHANGELOG.md` 与两份 manifest、删除自动生成的发布说明并切回原分支；手动编辑过的发布说明保留在 `.changes/<tag>.md`。
- 提交之后的步骤失败时，打印当前分支、`main` / tag / `dev` 的推送状态和对应的恢复或回退命令。

`--dry-run` 执行上述全部检查，并临时检出 `dev` 让 git-cliff 预览发布说明（显示后切回），只展示两份 manifest 的目标版本，不写入 `.changes/`、不修改 `CHANGELOG.md` 或 manifest、不创建或推送任何分支、提交或 tag；`main` 无法快进合并 `dev` 时会直接报错。

## GitHub Actions 发布

推送 `v*` 标签会触发 GitHub Actions 的 release 流程，生成 Windows / Linux 发布包及 fnOS FPK，并创建 GitHub Release。

后端发布二进制在全部平台均使用纯 Go `CGO_ENABLED=0` 与 `-trimpath -tags=nomsgpack -ldflags="-s -w"` 构建（SQLite 直接使用 `modernc.org/sqlite v1.64.0` 与内部薄方言 `internal/db/sqlite`，Windows 托盘／驱动器／文件锁使用纯 Go `internal/platform`，HTTP 客户端与 SSE 全部基于标准库，已彻底移除历史依赖 `resty.dev/v3`、`glebarez/*`、`lxn/walk`、`lxn/win`、`gopsutil/v4` 及直接依赖 `gin-contrib/sse`），并关闭 Gin 的 MsgPack 绑定和渲染支持以减少发布包体积。

发布 Actions 从 GitHub Secrets 读取 `FANART_API_KEY`、`OAUTH_RELAY_ENCRYPTION_KEY`、`SC_API_KEY`、`TMDB_ACCESS_TOKEN`、`TMDB_API_KEY` 与可选的 Ed25519 发布签名私钥 `RELEASE_SIGNING_PRIVATE_KEY`、可选加密口令 `RELEASE_SIGNING_PRIVATE_KEY_PASSPHRASE`（以及可选仓库变量 `RELEASE_SIGNING_PUBLIC_KEY`）。配置了 `RELEASE_SIGNING_PRIVATE_KEY` 时，构建阶段调用 `backend/tools/release-sign derive-pubkey` 派生（并在同时配置了 `RELEASE_SIGNING_PUBLIC_KEY` 时核对）公钥，注入发布二进制的 `ldflags`（`qmediasync/internal/updater.ReleaseSigningPublicKeyHex`）；其余业务密钥注入 `ldflags` 或源码 Docker 构建参数。业务 API 密钥只是编译期默认值；运行时 `config/.env` / 环境变量仍按现有规则覆盖编译期值，数据库中的 UI 配置优先级也不变。

创建 GitHub Release 前，workflow 对 `release-assets/` 下全部文件执行 `sha256sum` 生成 `checksums.txt`；配置了 `RELEASE_SIGNING_PRIVATE_KEY` 时调用 `backend/tools/release-sign sign` 生成并自检 64 字节原始 Ed25519 签名 `checksums.txt.sig`（若同时配置 `RELEASE_SIGNING_PUBLIC_KEY` 则先核对公私钥匹配）并一同上传。在线更新通过 `updater.VerifyUpdatePackage` 校验下载包：当构建嵌入 `updater.ReleaseSigningPublicKeyHex` 时，强制要求 `checksums.txt` 与 `checksums.txt.sig` 均存在且 Ed25519 验签及 SHA-256 均通过；未嵌入公钥的本地开发或测试构建记录告警后降级为仅校验 SHA-256（见 [部署与持久化](deployment.md)）。修改资产名称或签名步骤时须同步 `updater.ChecksumsAssetName`、`updater.ChecksumsSignatureAssetName` 和 `controllers/update.go`。

### 发布签名密钥配置

`backend/tools/release-sign` 提供 `derive-pubkey` 和 `sign <checksums-path> <sig-path>` 两个子命令，统一处理构建期公钥派生与发布期签名校验：

- `RELEASE_SIGNING_PRIVATE_KEY`（GitHub Secret，可选）：Ed25519 发布签名私钥，支持以下 5 种格式（向后兼容全部历史未加密格式）：
  1. OpenSSH Ed25519 私钥（`-----BEGIN OPENSSH PRIVATE KEY-----`，支持无口令或带口令加密）。
  2. 加密 PKCS#8 PEM（`-----BEGIN ENCRYPTED PRIVATE KEY-----`，通过 `openssl pkey` 从环境变量读取口令解密后解析）。
  3. 未加密 PKCS#8 PEM（`-----BEGIN PRIVATE KEY-----`）。
  4. 原始 Hex（32 字节 seed 或 64 字节 Ed25519 私钥）。
  5. 原始 Base64（`StdEncoding` 或 `RawStdEncoding`，32 字节 seed 或 64 字节私钥）。
- `RELEASE_SIGNING_PRIVATE_KEY_PASSPHRASE`（GitHub Secret，可选）：加密私钥的解密口令。私钥已加密但未设置口令或口令错误时，workflow 直接失败；私钥未加密但设置了口令时，工具会向 stderr 输出告警（`警告：已设置 RELEASE_SIGNING_PRIVATE_KEY_PASSPHRASE，但 RELEASE_SIGNING_PRIVATE_KEY 未加密`）并继续执行。
- `RELEASE_SIGNING_PUBLIC_KEY`（GitHub Variable，可选）：64 位十六进制 Ed25519 公钥。设置后，工具会不区分大小写核对其与私钥派生公钥一致，不匹配即失败；不可在未配置 `RELEASE_SIGNING_PRIVATE_KEY` 的情况下单独配置（否则 `packages` 阶段会在推送镜像与创建 Release 前立即失败）。

推荐使用带口令加密的 OpenSSH 或 PKCS#8 PEM 私钥：

```bash
# 方式一：生成带口令的 OpenSSH Ed25519 私钥
ssh-keygen -t ed25519 -C "qmediasync-release" -f qmediasync_release_ed25519

# 方式二：生成带口令的加密 PKCS#8 PEM Ed25519 私钥
openssl genpkey -algorithm ED25519 -aes-256-cbc -out qmediasync_release_ed25519.pem
```

将生成的私钥文件完整内容保存到仓库 Secret `RELEASE_SIGNING_PRIVATE_KEY`，将对应口令保存到仓库 Secret `RELEASE_SIGNING_PRIVATE_KEY_PASSPHRASE`。如需显式校验或提前获取 64 位小写十六进制公钥，可在本地通过交互式读取口令执行（避免口令进入 shell 历史记录）：

```bash
IFS= read -rs -p "Passphrase: " RELEASE_SIGNING_PRIVATE_KEY_PASSPHRASE; echo
(
  cd backend
  RELEASE_SIGNING_PRIVATE_KEY="$(cat ../qmediasync_release_ed25519)" \
  RELEASE_SIGNING_PRIVATE_KEY_PASSPHRASE="$RELEASE_SIGNING_PRIVATE_KEY_PASSPHRASE" \
  go run ./tools/release-sign derive-pubkey
)
unset RELEASE_SIGNING_PRIVATE_KEY_PASSPHRASE
```

口令与密钥卫生注意事项：

- `RELEASE_SIGNING_PRIVATE_KEY` 与 `RELEASE_SIGNING_PUBLIC_KEY` 会自动规范化 `\r\n` 并去除首尾空白；`RELEASE_SIGNING_PRIVATE_KEY_PASSPHRASE` 会原样保留（不裁剪空格，以兼容包含空格的口令），填写 GitHub Secret 时请勿在口令末尾附加多余换行符。
- 私钥内容与口令绝不通过命令行参数传递，也不会回显到 stdout、stderr 或错误日志中；解密加密 PKCS#8 PEM 时通过环境变量 `QMS_PKCS8_PASSPHRASE` 传给 `openssl`。

GitHub Release 的标题直接使用 `v<major>.<minor>.<patch>` tag，不额外添加 `Release` 前缀；正文取自上一步提交的 `.changes/v0.xx.xx.md`。release workflow 会拒绝重复 GitHub Release、缺失 `.changes/<tag>.md` 或任一源码 manifest 与 tag 版本不符的发布。

发布二进制包按平台保留不同的运行文件：Linux `.tar.gz` 包包含 `scripts/docker-entrypoint.sh` 和 `scripts/watch_update.sh`，供 Docker 在线更新复用；systemd 在线更新只从该包取 `QMediaSync` 和 `web_statics/` 替换安装目录，修改包内这两项的名称或位置时须同步更新 `updater.InstallReleaseFiles` 与 `controllers/update.go`。Windows `.zip` 包只包含 `QMediaSync.exe`、`web_statics/` 和 `icon.ico`（存在时），不包含 Docker 脚本。Windows 在线更新由 `QMediaSync.exe -update <目录>` 复用 `updater.InstallReleaseFiles` 完成，不执行这些 shell 脚本。

发布包不携带内嵌 PostgreSQL 二进制或旧库迁移页面；正常首次数据库配置向导仍嵌入应用。升级旧内嵌实例前的数据处理要求见 [数据库运维](database.md#旧内嵌数据库)。

发布流程还会使用 `GITHUB_TOKEN` 推送 GHCR 镜像 `ghcr.io/<owner>/qmediasync:<tag>` 和 `ghcr.io/<owner>/qmediasync:latest`。

GHCR 镜像同时构建 `linux/amd64` 和 `linux/arm64`。Dockerfile 中的 `TARGETOS`、`TARGETARCH` 由 Buildx 自动注入，声明时不得设置平台默认值；否则 ARM64 镜像可能错误打包 AMD64 二进制。

也可以在 GitHub Actions 中手动触发 `release` workflow，并输入要发布的 Git tag（同样要求该 tag 对应的 `.changes/<tag>.md` 已提交）。

后端更新流程解压 `.zip`、`.tar.gz` / `.tgz` 发布包时（`helpers.ExtractZip`、`helpers.ExtractTarGz`），会拒绝绝对路径、`..` 路径逃逸、**所有符号链接（`tar.TypeSymlink` / ZIP `ModeSymlink`）与硬链接（`tar.TypeLink`）**，以及经过已有符号链接组件写入文件，同时强制执行单包解压总大小上限 `512 MiB` 与最大文件数上限 `20000`。发布包内文件必须均为相对路径普通文件或目录，不得包含任何符号链接或硬链接。

## 飞牛 FPK

`scripts/release/install-fnpack.sh <安装目录>` 默认从 [官方 fnpack 下载页](https://developer.fnnas.com/docs/cli/fnpack/) 解析当前构建机平台的最新稳定版本，按数字版本排序，下载一次供两种应用架构共用。工具架构是构建机架构，与 FPK 的目标架构分开。

覆盖优先级为 `FNPACK_DOWNLOAD_URL` > `FNPACK_VERSION` > 官网最新。工作流保留同名 URL Secret，并可通过仓库变量 `FNPACK_VERSION` 指定稳定版本以复现；默认无需配置。脚本执行工具核对版本，记录实际版本、来源和下载文件 SHA-256 到日志及 `fnpack-source.txt`，自定义 URL 隐去，避免暴露凭据。自行计算哈希只是记录下载内容，不代表官方签名验证。页面解析、下载或工具运行失败均停止发布，不回退旧版或悄悄跳过。

FPK 的正式发布版本在 `scripts/release/release.sh` 的 `chore: release vX.Y.Z` 提交中写入两份源码 manifest，和 `CHANGELOG.md`、`.changes/vX.Y.Z.md` 一起审查、提交、打 tag，并同步 main/dev。正式版 CI metadata 和 `package-fnos.sh` 只校验 `version=X.Y.Z`，不覆写 staging 或源码以掩盖版本错误。实际提交/推送后失败时保留这个完整提交并报告状态，不能只回滚 manifest。

Beta 打包使用不带 `v` 的完整 Beta 版本，先校验两份源码 manifest 与该版本的基础版本一致，再仅在临时打包副本中写入 Beta manifest 版本，保留 `appname=qmediasync` 和现有数据目录。源码 manifest 始终不回写、不提交、不推送；工作流打包后另用 `git diff --exit-code` 确认两份源码 manifest 未变化。成品 manifest 必须匹配本次二进制构建记录的完整 Beta 版本，不能用基础版本代替。

`package-fnos.sh <tag或Beta版本> <amd64|arm64> <binary> <web_statics> <out_dir>` 在独立临时目录复制 `packaging/fnos/` 模板、二进制、前端和共享运行脚本，再执行 `fnpack build`。输入和输出路径支持从不同工作目录调用；正式版两架构顺序构建，Beta 使用架构矩阵。同一构建步骤为 Linux 二进制生成 `<binary>.build.json`，记录 tag、Go 平台/架构和二进制 SHA-256，随内部 artifact 传给打包阶段；它不进入 FPK 或对外附件。脚本核对这份记录与实际输入的哈希及 tag，防止混用旧程序或错误架构，并核对新归档、版本、平台、二进制架构与内容、全部前端文件、平台权限/UI/钩子/向导及公共脚本，工具返回 0 但未正确产包也失败。构建不回写源码、不携带旧业务配置样例。Go 的 `-trimpath` 构建不在 BuildInfo 保留 ldflags，因此这份记录证明同次构建来源，不声称独立读取程序变量；程序版本仍由同一构建命令的 `-X main.Version=${TAG}` 注入。手工打包也需在该构建命令成功后生成同格式记录。

| 发布平台 | x86-64 | ARM64 |
| --- | --- | --- |
| Linux | `QMediaSync_linux_x86_64.tar.gz` | `QMediaSync_linux_arm64.tar.gz` |
| Windows | `QMediaSync_windows_x86_64.zip` | `QMediaSync_windows_arm64.zip` |
| fnOS | `QMediaSync_fnos_x86_64.fpk` | `QMediaSync_fnos_arm64.fpk` |

内部 Go 架构仍为 `amd64`，模板仍为 `qmediasync-amd64`；manifest 的 `platform=x86` / `arm` 遵循 fnOS 格式。附件名变化不改变 `appname=qmediasync` 或数据目录。作者与发布者均为 `chen8945`，链接为本仓库，显示名称为 QMediaSync。

正式 workflow 设置 `REQUIRE_FNPACK=1`，要求两个 FPK 都生成；缺工具或缺产物使发布失败。手工脚本保留缺工具可选跳过模式，需要严格验证时也设置该变量。临时文件不放入源码模板，局部职责见 [原生包说明](../../packaging/fnos/README.md)。

FPK 与其余附件统一写入 `checksums.txt`，用户可手工核对 SHA-256。QMediaSync 网页不在原生 fnOS 下载或安装更新；平台更新使用自身生命周期，不读取这份 GitHub 清单。构建成功不代表应用商店已提供该版本，实际平台安装、升级与保留数据重装另行验收。脚本和平台验证入口见 [验证说明](../engineering/verification.md#数据库启动与部署验证)。
调整 changelog 的分组、过滤规则可编辑仓库根目录的 `cliff.toml`。

## Wiki 发布

`.github/workflows/wiki.yaml` 在 `main` 的 `wiki/**` 或自身工作流变更时运行，支持在 `main` 手动触发；`dev` 和其他分支不发布。任务串行执行并检出最新 `main`，先通过与 CI 相同的 Lychee 检查，再用现成 Wiki Action 转换链接并镜像同步。使用自带 `GITHUB_TOKEN` 的 `contents: write` 权限，无需新增 Secret。

提交标题取实际检出版本历史中最近一次修改 `wiki/` 的提交标题，正文记录实际发布的主仓库 SHA；无差异不提交。源文件与线上编辑边界、Action 的强制推送行为及验收方式见 [Wiki 自动发布契约](../engineering/wiki-maintenance.md#自动发布契约)。

目录后台操作的发布验证同时覆盖快速受理、最终结果反馈与重启恢复；随既有 Vitest 和 Go 包测试执行，具体命令见 [验证说明](../engineering/verification.md)。
