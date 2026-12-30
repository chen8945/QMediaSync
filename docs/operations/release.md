# 发布流程

> 职责：说明持续集成、预发布镜像与安装包、版本发布、changelog 生成、GitHub Actions 签名与 FPK 打包流程。
>
> 权威范围：本文档是 CI/CD、镜像构建、Ed25519 发布签名与产物的唯一权威说明；运行时挂载、端口与在线更新运行态见 [部署与持久化](deployment.md)，日常开发验证命令见 [验证说明](../engineering/verification.md)。
>
> 修改时机：修改发布脚本、tag 规则、CI/Beta/Feature/Release 工作流、Dockerfile、`cliff.toml`、签名工具或 FPK 打包时必须更新本文档。
>
> 相关代码：`.github/workflows/{ci,beta,feature,release,wiki}.yaml`、`docker/{release,source,source.local}.Dockerfile`、`scripts/release/`、`backend/tools/release-sign/`、`cliff.toml`、`packaging/fnos/`。

更新日志由 [git-cliff](https://git-cliff.org/) 按 [Conventional Commits](https://www.conventionalcommits.org/) 生成。`cliff.toml` 将 `feat:`、`fix:`、`perf:`、`refactor:`、`style:`、`revert:` 写入 changelog；`docs:`、`chore:`、`ci:`、`test:` 与不规范提交自动忽略。

## 持续集成与预发布交付

### 工具链与容器镜像基线

| 组件 | 版本／镜像基线 | 维护边界 |
| --- | --- | --- |
| 后端 Go | `backend/go.mod`（最低 Go 1.27.3）；源码 Dockerfile 用 `golang:1.27-alpine` | 构建参数固定 `CGO_ENABLED=0`、`GOSUMDB=off`、`-trimpath -tags=nomsgpack -ldflags="-s -w"` |
| 前端 Node / pnpm | Node 26 + pnpm 12；源码 Dockerfile 用 `node:26-alpine` + `pnpm@12` | CI 与发布流水线通过 `pnpm/action-setup@v6` 安装 |
| 运行时基础镜像 | `alpine:3.24`（仅安装 `ca-certificates tzdata inotify-tools su-exec`） | 暴露端口 `EXPOSE 12333 12332 8095 8094`；不安装 PostgreSQL，不预置旧 `DB_*` 变量 |

修改运行依赖时须同步更新 `docker/release.Dockerfile`、`docker/source.Dockerfile` 与 `docker/source.local.Dockerfile`（`source.local.Dockerfile` 仅替换国内源供本地测试，不用于发布）。Dockerfile 中 `TARGETOS`、`TARGETARCH` 由 Buildx 自动注入，声明时不得设平台默认值，防止 ARM64 镜像混入 AMD64 二进制。

### CI 与预发布工作流

- **`ci.yaml`（PR 及推送 `dev`、`feature/**`）**：启用同 PR／分支 `concurrency` 取消（`main`/`dev` 不取消），各 job 均配置 `timeout-minutes` 兜底，Go 模块缓存统一锁定 `backend/go.sum`。前置 `changes` job 以 `fetch-depth: 2`（缺失基线提交时按需 `git fetch`）按改动路径分流决定下游执行范围（`workflow_dispatch`、回退场景或修改 `.github/workflows/ci.yaml` 时全跑）：
  - `docs`（`*.md`/`*.markdown`/`docs/**`/`wiki/**`）：`git -c core.quotepath=false ls-files` + `lycheeverse/lychee-action@v2`（`--offline --include-fragments`）离线核验本地链接与锚点。
  - `frontend`（`frontend/**`、`backend/assets/db_config.html`、`backend/internal/validation/testdata/**`）：顺序执行 `pnpm install --frozen-lockfile`、`pnpm lint`、`pnpm format:check`、`pnpm run test`、`pnpm run build`、`pnpm run check:build`。
  - `backend`（`backend/**`）：执行 `go mod download`、`go vet ./...`、`go test ./...`（含 `TestBackendArchitectureBoundaries` 后端分层 DAG 门禁）、`go build -trimpath -tags=nomsgpack`，以及 `go vet -tags=perf ./...` 与 `go test -tags=perf -run='^$' ./...`（仅编译检查，不执行压测）。
  - `backend-race`（`backend/**`）：与 `backend` 并行，按 3 分片矩阵（`emby-1`、`emby-2` 按 `go test -race -list '^Test'` 奇偶切分 `internal/medialibrary/emby`，`other` 跑除 `internal/database/migration`、`internal/perftest`、`internal/medialibrary/emby` 外的其余后端包）并在各分片独立缓存 `-race` 的 `GOCACHE`（`~/.cache/go-build`）下执行 `CGO_ENABLED=1 go test -race -count=1`。
  - `backend-postgres`（`backend/**`）：与 `backend` 并行，挂载临时 `postgres:18-alpine` 服务并启用 `synchronous_commit=off`，执行 `go vet -tags=integration ./...` 并自动发现所有 `//go:build integration` 与 `QMS_TEST_POSTGRES_DSN` 测试包运行 `go test -tags=integration -count=1 -p 4`。
  - `release-scripts`（`scripts/**`、`packaging/**`）：执行 `scripts/tests/test_*.py` 隔离单元测试与发布／fnOS 脚本 `bash -n` 语法检查。
  - `windows-restart`（`backend/**`）：在 `windows-latest` 原生运行 `internal/helpers` 首次配置重启、参数/工作目录与实例锁回归。
- **`beta.yaml`（推送 `dev` 或手动运行，纯文档路径 `docs/**`、`wiki/**`、`*.md`、`.changes/**` 变更跳过自动触发）**：
  - `metadata` 调用 `scripts/release/beta-metadata.py` 校验两份源码 manifest 一致并生成 `<基础版本>-beta.<UTC年月日时分秒>.g<7位提交号>`，同时按 `输入 retention_days > 仓库变量 BETA_ARTIFACT_RETENTION_DAYS > 90 天` 解析保留天数（输入与变量均**仅在被选中时校验**，须为 `1–90` 整数，非法值立即停止构建、不静默回退）；随后与 `release.yaml` 一致**强制校验 `secrets.RELEASE_SIGNING_PRIVATE_KEY` 非空**，调用 `backend/tools/release-sign derive-pubkey` 派生 64 位小写 Hex 公钥（配置了 `vars.RELEASE_SIGNING_PUBLIC_KEY` 时比对一致性）输出 `release_pub_hex`。
  - `frontend` 仅构建一次并上传 `web-statics`；`packages` 复用 `web-statics` 按矩阵编译 `windows/linux × amd64/arm64` 安装包及 `linux-binary-{amd64,arm64}`（含 `.build.json` 哈希元数据），编译期通过 `-X qmediasync/internal/updater.ReleaseSigningPublicKeyHex=${RELEASE_PUB_HEX}` 注入发布公钥（自动覆盖 Windows、Linux、Docker `:beta` 与 fnOS FPK 全部二进制）；`fpk` 复用前述二进制构建双架构 FPK；**`docker` 复用 `web-statics` 与 `linux-binary-*` 组装隔离的 `docker-context/` 并调用 `docker/release.Dockerfile`**（不再重复编译第二遍前后端；使用独立 Buildx 缓存 `scope=docker-release,mode=min` 并附加标准 OCI Labels）构建推送 `ghcr.io/<owner>/qmediasync:beta`。
  - `sign`（依赖 `metadata`、`packages`、`fpk`）以 `skip-decompress: true` 下载并校验全部 6 个 Beta 安装包后生成 `checksums.txt`，再次校验 `RELEASE_SIGNING_PRIVATE_KEY` 非空并调用 `backend/tools/release-sign sign` 生成与自检 `checksums.txt.sig`，最终分别以 `archive: false` 上传至本次运行 Artifacts。
- **`feature.yaml`（推送 `feature/**`）**：启用同分支 `concurrency` 取消，将分支名去掉 `feature/` 前缀转小写并替换非法字符（最长 120 字符），通过 `docker/source.Dockerfile`（独立 Buildx 缓存 `scope=docker-source,mode=max` 并附加标准 OCI Labels）构建推送 `ghcr.io/<owner>/qmediasync:<branch-tag>`。

### Beta 安装包命名

`<版本>` 为上述完整 Beta 版本，全部 6 个安装包及 `sign` 产出的 `checksums.txt`、`checksums.txt.sig` 均通过 `upload-artifact`（`archive: false`）单独上传至对应运行 Artifacts 供有权限成员下载（Beta 不创建 Git tag 或 GitHub Release）：

| 平台 | x86-64 | ARM64 |
| --- | --- | --- |
| Windows | `QMediaSync_<版本>_windows_x86_64.zip` | `QMediaSync_<版本>_windows_arm64.zip` |
| Linux | `QMediaSync_<版本>_linux_x86_64.tar.gz` | `QMediaSync_<版本>_linux_arm64.tar.gz` |
| fnOS | `QMediaSync_<版本>_fnos_x86_64.fpk` | `QMediaSync_<版本>_fnos_arm64.fpk` |

## 本地发版

发版前确认工作区干净、`dev` 为待发布内容并已按 [Wiki 用户手册维护](../engineering/wiki-maintenance.md) 同步主仓库 `wiki/`。执行（需安装 `git-cliff`）：

```bash
# 指定版本，或传 patch / minor / major 自动推导
scripts/release/release.sh v0.xx.xx
scripts/release/release.sh patch

# 只读检查并预览发布说明；或在临时沙箱克隆演练完整流程
scripts/release/release.sh --dry-run v0.xx.xx
scripts/release/release.sh --simulate patch
```

`--simulate` 结束可选择保留沙箱（`k`）检查生成的 `CHANGELOG.md`、`.changes/` 与两份 manifest。

## 发布脚本行为

`scripts/release/release.sh` 与 `gen-changelog.sh` 共用 `scripts/release/lib.sh` 校验逻辑：

- **前置检查与防重复**：校验命令依赖、工作区干净、本地／远端分支与 `dev` 包含 `origin/dev`；校验 tag 格式 `v<major>.<minor>.<patch>` 且递增；拒绝已存在的 tag、`.changes/<tag>.md` 或 `CHANGELOG.md` 段落。
- **单提交一致性**：将 `dev` 快进合入 `main`，生成 `.changes/<tag>.md` 并插入 `CHANGELOG.md` 顶部（新旧段落固定两空行），同步更新 `packaging/fnos/qmediasync-{amd64,arm64}/manifest` 的唯一 `version`（去掉 `v`）。
- **交互与中止回滚**：支持审查 diff、编辑发布说明（`e`，同步回 `CHANGELOG.md`）、重选推导版本（`v`/`b`）与 `yes` 最终确认；输入 `q` 中止时还原未提交改动并切回原分支（保留手动编辑的 `.changes/<tag>.md`），提交后失败输出各引用状态及回退命令。最后在 `main` 提交 `chore: release <tag>`、打 annotated tag、推送 `main` 与 tag 并快进同步 `dev`。

## GitHub Actions 发布

推送 `v*` 标签（或手动输入 `tag` 触发 `release.yaml`）执行正式发布流水线：

1. **`metadata` 早期校验与公钥派生**：校验 `refs/tags/${TAG}`、`.changes/${TAG}.md`、两份源码 manifest 版本与 tag 一致且无重复 GitHub Release；**强制校验必填 Secret `RELEASE_SIGNING_PRIVATE_KEY` 非空**（缺失即中止发布），调用 `backend/tools/release-sign derive-pubkey` 派生 64 位小写 Hex 公钥（并在同时配置 `RELEASE_SIGNING_PUBLIC_KEY` 时比对一致性）输出 `release_pub_hex`。
2. **`frontend` & `packages` 编译注入**：`frontend` 产出 `web-statics`；`packages` 注入 `main.Version`、`main.PublishDate`、默认业务密钥及 `-X qmediasync/internal/updater.ReleaseSigningPublicKeyHex=${RELEASE_PUB_HEX}`，使用纯 Go `CGO_ENABLED=0`（`modernc.org/sqlite`、`internal/platform` 与标准库 HTTP/SSE）编译 4 端二进制并打包。Linux `.tar.gz` 包将仓库 `docker/entrypoint.sh` 与 `docker/watch-update.sh` 打包为压缩包内路径 `scripts/docker-entrypoint.sh` 与 `scripts/watch_update.sh` 供 Docker 更新复用（systemd 仅替换 `QMediaSync` 与 `web_statics/`）；Windows `.zip` 只含 `QMediaSync.exe`、`web_statics/` 与 `icon.ico`（存在时）。
3. **`docker` & `fpk` 交付**：`docker` 准备隔离 `docker-context/` 通过 `docker/release.Dockerfile` 推送多架构 `ghcr.io/<owner>/qmediasync:<tag>` 与 `:latest`；`fpk` 打包验证双架构 FPK。
4. **`github-release` 校验与签名**：对全部附件生成 `checksums.txt`；再次校验 `RELEASE_SIGNING_PRIVATE_KEY` 非空后调用 `backend/tools/release-sign sign` 生成并自检 64 字节原始 Ed25519 签名 `checksums.txt.sig`（缺失私钥或签名产物为空即中止发布），随 `.changes/${TAG}.md` 发布说明一并创建 GitHub Release（标题直接使用 `vX.Y.Z`）。

在线更新运行期下载、解压限流（禁止符号／硬链接、`512 MiB` / `20000` 文件上限）与签名强制校验行为统一由 [部署与持久化](deployment.md#在线更新运行态唯一权威契约) 维护。

### 发布签名密钥配置

`backend/tools/release-sign` 提供 `derive-pubkey` 与 `sign <checksums-path> <sig-path>` 两个子命令：

- **`RELEASE_SIGNING_PRIVATE_KEY`（Secret，正式发布与 Beta 构建必填）**：`release.yaml`（`metadata` 与 `github-release`）与 `beta.yaml`（`metadata` 与 `sign`）均强制要求非空（缺失即中止构建／发布）；支持 5 种 Ed25519 私钥格式——OpenSSH 私钥（支持口令）、加密 PKCS#8 PEM（经环境变量 `QMS_PKCS8_PASSPHRASE` 调 `openssl pkey` 解密）、未加密 PKCS#8 PEM、原始 Hex（32/64 字节）与原始 Base64（32/64 字节）。自动规范化 `\r\n` 并去首尾空白。
- **`RELEASE_SIGNING_PRIVATE_KEY_PASSPHRASE`（Secret，可选）**：加密私钥解密口令；原样保留不裁剪空格以兼容含空格口令（**填写 Secret 时末尾切勿附带多余换行符**；未加密私钥配了口令时输出告警继续，加密私钥缺口令或错口令直接失败）。口令与私钥绝不经命令行参数或日志输出。
- **`RELEASE_SIGNING_PUBLIC_KEY`（Variable，可选）**：64 位 Hex 公钥，用于派生／签名前防配错校验（须与 `RELEASE_SIGNING_PRIVATE_KEY` 派生结果一致）。

本地生成带口令密钥及核验公钥示例：

```bash
ssh-keygen -t ed25519 -C "qmediasync-release" -f qmediasync_release_ed25519
# 或 PKCS#8 PEM：openssl genpkey -algorithm ED25519 -aes-256-cbc -out qmediasync_release_ed25519.pem

IFS= read -rs -p "Passphrase: " RELEASE_SIGNING_PRIVATE_KEY_PASSPHRASE; echo
(
  cd backend
  RELEASE_SIGNING_PRIVATE_KEY="$(cat ../qmediasync_release_ed25519)" \
  RELEASE_SIGNING_PRIVATE_KEY_PASSPHRASE="$RELEASE_SIGNING_PRIVATE_KEY_PASSPHRASE" \
  go run ./tools/release-sign derive-pubkey
)
unset RELEASE_SIGNING_PRIVATE_KEY_PASSPHRASE
```

## 飞牛 FPK

`scripts/release/install-fnpack.sh` 按 `FNPACK_DOWNLOAD_URL > FNPACK_VERSION > 官网最新稳定版` 获取 `fnpack` 并记录来源与 SHA-256（自定义 `FNPACK_DOWNLOAD_URL` 在日志与 `fnpack-source.txt` 中自动脱敏并隐去异常 URL 防止暴露凭据；自算 SHA-256 仅记录下载内容摘要，不代表官方签名验证）；正式工作流强制 `REQUIRE_FNPACK=1`，解析／下载／校验任一失败即中止发布。

- **版本与模板一致性**：正式版 version 随 `chore: release` 提交写入 `packaging/fnos/qmediasync-{amd64,arm64}/manifest`，CI 与 `package-fnos.sh` 只校验不覆写源码；Beta 版仅在临时副本写入完整 Beta 版本并通过 `git diff --exit-code` 确认源码未变。内部 Go 架构对应 `amd64`/`arm64`，manifest `platform` 为 `x86`/`arm`，保留 `appname=qmediasync`（局部说明见 [原生包说明](../../packaging/fnos/README.md)）。
- **`package-fnos.sh` 核验**：在独立临时目录组装模板、Linux 二进制、`web_statics/` 与共享运行脚本，校验 `<binary>.build.json` 中同次构建的 tag 与 SHA-256，产包后逐项核验归档、版本号、架构、二进制与全部前端文件；产物写入 `checksums.txt`。fnOS 应用内不走 GitHub 在线安装更新。

| 发布平台 | x86-64 | ARM64 |
| --- | --- | --- |
| Linux | `QMediaSync_linux_x86_64.tar.gz` | `QMediaSync_linux_arm64.tar.gz` |
| Windows | `QMediaSync_windows_x86_64.zip` | `QMediaSync_windows_arm64.zip` |
| fnOS | `QMediaSync_fnos_x86_64.fpk` | `QMediaSync_fnos_arm64.fpk` |

## Wiki 发布

`.github/workflows/wiki.yaml` 仅在 `main` 分支的 `wiki/**` 或自身工作流变更（及 `main` 手动触发）时串行执行：检出最新 `main`、运行与 CI 相同的离线 Lychee 检查后镜像同步至 GitHub Wiki（提交标题取最近一次修改 `wiki/` 的提交标题并附主仓库 SHA），边界见 [Wiki 用户手册维护](../engineering/wiki-maintenance.md#同步与自动发布契约)。

## 不变量

- 正式发布（`release.yaml`）与 Beta 构建（`beta.yaml`）均强制要求 `RELEASE_SIGNING_PRIVATE_KEY` 非空、编译期通过 `-X` 注入派生的 64 位 Hex 公钥并产出经自检的 `checksums.txt.sig`；签名私钥与口令绝不经命令行参数或日志输出。
- `packaging/fnos/qmediasync-{amd64,arm64}/manifest` 在正式发布由发版脚本随 tag 同步提交，CI 仅校验不覆写；Beta 构建仅修改临时副本并通过 `git diff --exit-code` 保证源码树洁净；Dockerfile `TARGETOS`/`TARGETARCH` 不设平台默认值以防跨架构混包。
- `ci.yaml` 对 `docs`、`frontend`、`backend`、`backend-race`、`backend-postgres`、`release-scripts` 与 `windows-restart` 按路径分流且保持本地门禁等价；`perf` 压测代码始终通过 `//go:build perf` 隔离并执行编译防腐烂检查，`backend/internal/` 分层依赖红线由 `TestBackendArchitectureBoundaries` 自动守门。

## 验证方式

- 发布脚本与 FPK 打包流程变更按 [验证说明](../engineering/verification.md) 运行 `python3 -m unittest discover -s scripts/tests -p 'test_*.py'` 与相关脚本 `bash -n` 语法检查；签名工具变更运行 `(cd backend && go vet ./tools/release-sign/... && go test -race ./tools/release-sign/...)`；本地发版前可使用 `scripts/release/release.sh --dry-run` 或 `--simulate` 在隔离沙箱演练。
