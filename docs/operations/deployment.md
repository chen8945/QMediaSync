# 部署与持久化

> 职责：说明 QMediaSync 的容器、二进制／systemd 与飞牛 FPK 部署边界、运行端口、在线更新运行态、恢复重启交接与离线管理员恢复运维入口。
>
> 权威范围：本文档是容器运行身份、端口暴露、在线更新运行态、重启交接与离线管理员恢复命令的唯一运维权威；配置总表、`CertReloader` 与 GitHub 4 级镜像优先级见 [配置、密钥与日志](configuration.md)，CI/签名/构建交付见 [发布流程](release.md)，数据库维护与清库见 [数据库运维](database.md)，反向代理见 [反向代理与 SSE](reverse-proxy.md)。
>
> 修改时机：修改 Dockerfile 入口、挂载与运行身份、运行端口、在线更新运行态（`internal/updater/`）、首次配置／恢复重启交接、fnOS 打包运行边界或管理员恢复命令／脚本时必须更新本文档。
>
> 相关代码：`docker/{entrypoint.sh,watch-update.sh,release.Dockerfile}`、`backend/main.go`、`backend/internal/app/{admin_recovery*,proxies,setup}.go`、`backend/internal/updater/`、`backend/internal/web/controllers/update.go`、`backend/internal/platform/`、`packaging/fnos/`、`scripts/{recover-admin.sh,install/linux-init.sh}`。

## 部署选择与持久化边界

| 方式 | 适用场景 | 持久化配置目录 |
| --- | --- | --- |
| **Docker 镜像** | Linux 主机、NAS 或容器平台 | 容器 `/app/config`（必须挂载宿主机持久卷） |
| **发布二进制** | Windows 桌面或 Linux systemd 服务 | 可执行文件同级 `config/` |
| **飞牛 FPK** | 飞牛 fnOS 原生应用 | 平台共享目录下的 `config/`（路径由 `TRIM_*` 注入） |

- **启动清理与目录保护**：正常启动取得 `.qmediasync.lock` 后、后台与 HTTP 启动前自动清理备份命名临时文件（保留正式 ZIP、配置与未知目录）。`config.yaml`、SQLite、密钥、日志与备份均位于配置目录，升级或迁机必须完整保留；旧内嵌 PG 状态见 [旧内嵌数据库](database.md#旧内嵌数据库)。全平台发布包均为纯 Go `CGO_ENABLED=0` 构建（`modernc.org/sqlite`、`internal/platform` 与标准库 HTTP/SSE）。
- **运行时区**遵循进程运行环境。Linux 原生及容器进程优先使用 `TZ`，未设置时读取环境内的 `/etc/localtime`，Windows 使用系统时区。官方 Docker 镜像默认 `TZ=Asia/Shanghai`，可在部署时覆盖。Cron、按日统计及服务端生成的本地时间文本使用此时区。升级前若计划任务依赖北京时间，请确认服务的运行时区。数据库中的 Unix 毫秒时间戳仍代表绝对时刻。
- **默认端口与 TLS 证书**：默认暴露 HTTP `12333`（Web）、HTTPS `12332`（Web）、HTTP `8095`（Emby 302）、HTTPS `8094`（Emby 302）；飞牛反代按需使用固定 HTTP `9005` / HTTPS `9006`（默认关闭）。仅当 `helpers.ResolveTLSCertPair()` 找到成对 `server.crt`/`server.key` 时才开启对应 HTTPS 监听；已有 HTTPS 端口的证书热重载（`CertReloader`）与 Emby 302 热生效设置见 [配置、密钥与日志](configuration.md)。

## Docker

正式发布镜像为 `ghcr.io/chen8945/qmediasync:latest`（及固定 `<tag>`，`linux/amd64` 与 `linux/arm64`；`beta`、功能分支及源码构建见 [发布流程](release.md)）：

```bash
docker run -d \
  --name qmediasync \
  --restart unless-stopped \
  -e GUID="$(id -u)" \
  -e GPID="$(id -g)" \
  -p 12333:12333 \
  -p 8095:8095 \
  -p 8094:8094 \
  -v "$(pwd)/config:/app/config" \
  -v "/srv/media:/media" \
  ghcr.io/chen8945/qmediasync:latest
```

- **入口身份与挂载**：入口脚本以 root 检查并按 `GUID`/`GPID`（变化时递归修正 `/app/config` 所有者，不触碰 `/media`）降权运行主进程；禁止用 `--user` 代替 `GUID`/`GPID`。`--guid` 仅作旧兼容参数保留；使用内置 Web HTTPS 须额外映射 `-p 12332:12332`；缺配置首次启动访问 `12333` 完成向导（默认 PG 须连接外置数据库）。本地测试构建可使用 `docker build -f docker/source.local.Dockerfile -t qmediasync:local .`。

## 发布二进制与 systemd

解压后在包含主程序与 `web_statics/` 的目录启动（替换文件不得覆盖同级 `config/`）。Linux 上 `scripts/install/linux-init.sh -i` 可辅助初始化 PG 与创建 `qmediasync.service`（工作目录为二进制目录、依赖 root/systemd，不再依赖旧 `postgres.env` 或 `DB_*` 环境变量；仅用 SQLite 应自建 unit）。

### 在线更新运行态（唯一权威契约）

在线更新支持 **Windows 发布版**、**Docker 默认入口**（`watch-update.sh` 监视重启）与带 `Restart=always` + `Environment=QMS_SYSTEMD_UPDATE=1` 且具 systemd `INVOCATION_ID`（systemd `≥ 232`）且运行中的程序确为安装目录 `QMediaSync`（`RunsInstalledBinary` 校验，改名或位于其他路径均报不支持）的 **systemd 服务**（其余方式与 fnOS 拒绝安装）。

- **鉴权与通道查询**：全部更新路由仅限浏览器登录会话（`RequireSessionAuthMiddleware()`）；`GET /api/update/last` 仅接受 `channel=github`（省略默认 `github`）；`GET /api/update/channel` 返回当前通道状态（`custom_mirror`/`proxy`/`direct`/`builtin_mirror`，4 级优先级规则见 [配置、密钥与日志](configuration.md#出站代理与-github-更新镜像)）。`github.Manager` 重写镜像前强制验证目标属于官方 GitHub HTTPS 域名。
- **状态摘要、检查克制、Beta 语义与定时自动更新**：
  - `GET /api/update/status` 无阻塞返回轻量状态摘要（`auto_check_enabled`、`check_supported`、`has_update`、`latest_version`、`current_version`、`is_prerelease_current`、`checked_at`、`online_update_supported`、`auto_update_eligible`；其中 `check_supported` 区分是否支持版本检查，飞牛环境返回 `check_supported=false` 且 `auto_check_enabled=false`，而不可在线安装的 Linux/Docker/只读 systemd 等非飞牛环境返回 `check_supported=true`、`online_update_supported=false` 并照常触发前台与 SSE 重连角标补查），开启自动检查且距上次成功检查满 `1h`（失败后进入 `30m` 冷却并保留上次成功结果）时发起单飞异步检查；检查结果变化通过 SSE `update_status_changed` 推送。
  - `GET/POST /api/setting/update` 持久化 `auto_check_update`（默认 `true`）、`update_check_cron`（默认 `0 5 * * *`，位于 `03:00` 自动备份与 `04:00` 数据库维护之后）与 `auto_update`（默认 `false`，关闭自动检查联动关闭自动更新；仅允许后台定时回调 `RunScheduledCheckAndAutoUpdate` 在系统空闲时触发 `StartUpdate`，手动检查或前台打开不自动安装）。
  - **版本比较与 Beta 语义**：归一化可选 `v`/`V` 前缀并按数值核心段比较，`has_update` 仅在正式版核心版本**严格高于**当前核心版本时为 `true`（同一基线测试版如 `0.15.21-beta.*` 面对 `v0.15.21` 不提示新版本）；测试版跳过无人值守自动更新，仅点亮「新」角标提示手动确认；安装完成核验仍保留精确构建版本匹配。
- **预检与错误语义**：`POST /api/update/to-version` 受理返回 `202`（`GET /api/update/progress` 返回 `idle` 或状态快照）。前置或运行拒绝按精确状态码返回：运行方式不支持 `503 / UPDATE_UNSUPPORTED`、安装目录不可写 `500 / UPDATE_INSTALL_DIRECTORY_UNWRITABLE`、更新进行中 `409 / UPDATE_IN_PROGRESS`、下载通道配置非法 `503 / UPDATE_SOURCE_UNAVAILABLE`（配置合法但自定义镜像／出站代理在下载阶段不可达时，由已受理的更新进度透传脱敏原因且绝不静默回退）、目标版本／平台资产缺失 `400 / UPDATE_TARGET_UNAVAILABLE`（下载前即拒）、Release 查询故障 `500 / UPDATE_RELEASE_LOOKUP_FAILED`、缺少内置发布签名公钥 `400 / UPDATE_SIGNING_KEY_MISSING`、缺失校验文件 `400 / UPDATE_CHECKSUM_MISSING`、缺失签名文件 `400 / UPDATE_SIGNATURE_MISSING`。大体积发布包下载取消固定总超时，改以连续 `60 秒` 无字节进展的空闲超时与调用方 `ctx` 防止响应体半开停滞。
- **安全下载、Ed25519 验签与归档限流**：
  - 下载包落盘至权限收紧 `0700` 的 `config/tmp/`；
  - `updater.VerifyUpdatePackageWithClient`（及 `VerifyUpdatePackageWithDownloadClient`、直连／出站代理封装 `VerifyUpdatePackage`）在**全部下载通道（直连、出站代理、自定义镜像、内置加速节点）统一强制执行 Ed25519 验签 + SHA-256 校验，无任何降级跳过分支**：预检与运行阶段按同一顺序校验内置发布签名公钥（`updater.ReleaseSigningPublicKeyHex`）、`checksums.txt` 与 `checksums.txt.sig`，任一缺失直接返回 `400 / UPDATE_SIGNING_KEY_MISSING`、`400 / UPDATE_CHECKSUM_MISSING` 或 `400 / UPDATE_SIGNATURE_MISSING`（未内置公钥的自编译或本地开发构建一律拒绝在线更新）；下载校验与签名文件复用同一固定通道客户端，避免跨通道漂移，验签与 SHA-256 均通过后方进入安装。
  - 解压器（`helpers.ExtractZip`/`ExtractTarGz`）拒绝绝对路径、`..` 穿越、一切符号链接（`TypeSymlink`/`ModeSymlink`）与硬链接（`TypeLink`），强制上限 **512 MiB** 与 **20,000** 文件数。
- **各平台安装替换与回滚**：
  - **Windows / systemd**：共用 `updater.InstallReleaseFiles` 将旧 `QMediaSync(.exe)` 与 `web_statics/` 移入 `old/`（覆盖上次备份，不动 `config/` 与 `scripts/`），写入新文件；替换失败自动尝试回滚旧文件；systemd 成功约 3s 后优雅退出（`60s` 超时强退）由 `Restart=always` 拉起（若新版本启动失败，systemd 会持续重试而不会自动回退旧版本，须停服手动从 `old/` 移回安装目录），Windows 在 `config/update/` 备妥后由独立子进程等待原进程退出并重启。
  - **Docker**：在安装目录同文件系统写入 `.qms-update-*` 后原子重命名为 `qms.update.tar.gz` 交由入口监视器替换并在失败时恢复旧文件；仅更新容器内二进制无法让正在运行的旧入口脚本获得新重启能力。

> 旧 `linux-init.sh` 创建的服务如缺少 `QMS_SYSTEMD_UPDATE=1`，可通过 systemd drop-in 注入 `Environment=QMS_SYSTEMD_UPDATE=1` 后 `daemon-reload && restart` 启用，无需重跑初始化脚本。

## 恢复后重启应用

数据库恢复进入维护或首次配置向导保存后，各运行方式的自动交接边界如下：

| 运行方式 | 恢复后页面重启（`POST /api/backup/restart`） | 首次配置向导保存后自动启动 |
| --- | --- | --- |
| 带 `QMS_SYSTEMD_UPDATE=1` 与 `INVOCATION_ID` 的 systemd | 优雅退出，由 `Restart=always` 拉起 | 仍提示外部手动重启 |
| 新 Docker 默认入口（`QMS_DOCKER_RESTART=1`） | 向入口写入匹配本轮 PID 的重启信号（不依赖容器重启策略） | 自动切换启动正式服务 |
| Windows 发布版 | 独立子进程等旧进程释放实例锁后按原参数重启 | 同左自动启动 |
| fnOS 原生包 | 不支持程序内恢复重启，提示在应用中心重启 | 经 `QMS_INITIAL_CONFIG_RESTART_FILE` 消费单次重启请求启动正式服务 |
| 手动运行／旧入口 | 提示手动重启 | 提示手动重启 |

- **首次配置保存边界**：先校验与落盘（`400 / DATABASE_CONNECTION_FAILED`、`500 / DATABASE_PROBE_FAILED`）再准备重启（准备失败仍返 `200` 与 `data.restartPending=true` + 顶层 `warnings`，允许重复点击仅重试启动不重复清库或覆写配置；清库失败中止并保留 `data.databaseCleared=true`）。`QMS_DOCKER_RESTART=1` 仅由支持新入口脚本的镜像自动声明，**严禁手工给旧入口补配该环境变量**；Docker 入口退出后按是否存在更新包／有效重启信号决策，均无则正常退出交由外层策略。恢复后重启准备成功约 3s 优雅退出（60s 强退），失败保持维护态与回执允许重试。

## 飞牛 FPK

模板位于 `packaging/fnos/`（`appname=qmediasync`，共享同一启动与生命周期脚本，非 root 运行，主进程沿用平台 `umask`，控制锁／PID／诊断 `info.log` 使用 `umask 077`；停止先 TERM 最多等 `90s`）。

- **目录职责与旧配置迁移**：`TRIM_*` 注入路径，应用共享目录下 `config/` 为主配置、SQLite、日志与密钥持久目录（安装／升级／保留重装不覆盖；仅明确清理卸载时删除已核验的该共享 `config/`）。仅当共享 `config/` 为空时持双目录锁写入 `.fnos-config-migration-pending` 迁移旧位置文件并保留失败保护标记（标记未清理且未确认原件与 `-wal`/`-shm` 完整前严禁启动或盲删标记）。
- **权限回调与限制**：目录授权刷新回调仅在真实 HTTP `200` 且 JSON `status=200` 确认成功（全撤销须重启生效）。fnOS 网页仅展示更新说明，后端禁止在线安装。

## 管理员恢复

忘记密码或 TOTP 失效时优先使用重置密码模式；两种模式的数据保留、锁与日志安全边界见 [认证会话](../architecture/authentication-sessions.md#本地管理员恢复)（恢复前须安排业务窗口并停止全部共享同数据库的实例）。

### Docker Compose

须 Bash、Docker Compose **2.24.4+**、`tar`、`awk` 及 Docker 权限；针对标准 `/app/QMediaSync` + 可写挂载 `/app/config`（使用 `volume.subpath` 或容器内已在线更新、存在待更新包、配置与实际不一致或多容器时脚本会拒绝执行，须改用下方非 Compose 命令）：

```bash
# 在原 compose 文件所在目录执行（可传 -f / -p / --env-file / --service）
curl -fsSL https://raw.githubusercontent.com/chen8945/QMediaSync/main/scripts/recover-admin.sh | bash -s -- --action reset-password

# 删除管理员重建（非交互加 --yes）
curl -fsSL https://raw.githubusercontent.com/chen8945/QMediaSync/main/scripts/recover-admin.sh | bash -s -- --action delete-admin
```

脚本仅从执行时的当前工作目录识别默认 Compose 与覆盖文件（不猜测脚本或父目录作为部署目录；使用 `COMPOSE_FILE` 或多文件组合时必须通过 `-f` 显式指定全部文件），锁定原容器镜像 ID、配置卷、网络与 UID/GID 启动禁用日志驱动的一次性容器执行恢复，恢复原容器停启状态并在脚本退出前展示新密码（启动原容器失败亦会展示已提交密码并返非零退出码）。

### 发布二进制、飞牛及非 Compose 部署

先停服，以原运行身份一次性执行（**禁止写入长期服务启动命令，禁止在运行中容器 `docker exec`**）：

```bash
# Linux 二进制（或指定飞牛共享配置目录）
./QMediaSync --reset-admin-password
./QMediaSync --reset-admin-password --config-dir /实际共享目录/config
./QMediaSync --delete-admin --yes --config-dir /实际配置目录

# 非 Compose Docker（停原容器后按原镜像、网络、UID/GID 一次性运行）
docker run --rm --log-driver none --network 原数据库网络 \
  --user 原UID:原GID \
  --mount type=bind,src=/实际配置目录,dst=/app/config \
  --entrypoint /app/QMediaSync \
  ghcr.io/chen8945/qmediasync:实际版本 --reset-admin-password
```

Windows 退出托盘后在交互式 PowerShell 执行 `.\QMediaSync.exe --reset-admin-password`（通过系统弹窗展示新密码，不适用于无桌面会话）；终端或弹窗关闭后密码无法从应用日志找回，遗失再次重置。

## 不变量

- 全平台发布包坚持纯 Go `CGO_ENABLED=0` 构建且不内置或启动 PostgreSQL 服务；Docker 入口按 `GUID`/`GPID` 降权并仅修正 `/app/config` 所有者，不触碰媒体目录。
- 在线更新在全部下载通道（直连、代理、自定义镜像、内置加速节点）统一强制执行 Ed25519 验签与 SHA-256 校验，绝无降级跳过分支；解压严格拒绝路径穿越、符号链接与硬链接，并受 `512 MiB` / `20,000` 文件硬限保护。
- 首次配置／恢复后自动重启交接严格依赖受管运行环境标识（systemd `QMS_SYSTEMD_UPDATE=1` + `INVOCATION_ID` + `RunsInstalledBinary`、Docker 新入口 `QMS_DOCKER_RESTART=1`、fnOS 单次 `QMS_INITIAL_CONFIG_RESTART_FILE`），绝不盲目循环重启。
- 本地管理员离线恢复必须与运行实例互斥（经 `.qmediasync.lock` 与人为停服保证），新密码仅交付终端或系统弹窗、绝不写入应用日志。

## 验证方式

- 按 [验证说明](../engineering/verification.md) 运行更新器、实例锁与离线恢复测试：`(cd backend && go test -race ./internal/updater/... ./internal/platform/... ./internal/helpers ./internal/app)`；涉及容器入口、Linux 初始化、恢复脚本或 fnOS 生命周期脚本时运行 `python3 -m unittest discover -s scripts/tests -p 'test_*.py'` 与对应 `bash -n` 语法检查，真实 systemd／Docker／fnOS 升级与重启交接须在目标平台验证。
