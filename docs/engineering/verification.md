# 验证说明

> 职责：定义 QMediaSync 分层最小验证原则、改动范围到命令速查表，以及前后端/CI 门禁对照。
>
> 权威范围：本文档统一维护日常验证命令、测试取舍与跨平台夹具规则；具体业务回归细节见对应契约文档的“验证方式”小节。
>
> 修改时机：调整验证脚本、`package.json` 命令、跨平台夹具约束或 `.github/workflows/ci.yaml` 门禁时必须更新本文档。
>
> 相关代码：`backend/**/*_test.go`、`frontend/package.json`、`frontend/test/`、`scripts/perf/run_perf.py`、`.github/workflows/ci.yaml`。

## 选择原则

- **分层最小验证**：按改动影响面选择最小必要命令，不为局部改动跑冗余全量构建或全仓套跑。
- **保护长期回归与反作弊红线**：自动化测试只新增并保留验证公开行为、安全护栏与数据不变量的用例；Go 优先扩展包内 table-driven 测试，前端按行为与稳定契约在 `frontend/test/` 维护。修改相关功能时可顺手清理触达范围内的过时或低收益测试，保留真实缺陷与回归覆盖；**正在暴露真实缺陷的测试应保留并修复问题，严禁以删测试规避失败**。
- **真实覆盖底线与隔离竞态**：变更应覆盖成功路径、无效输入/状态冲突与失败处理；跨平台跳过（`Skip`）或缺少 PostgreSQL DSN 导致的跳过均不计为通过。修改 `time.Local` 等进程级全局状态的用例须使用独立子进程隔离（顺序执行及 `Cleanup` 写回不能隔离并发读取）；`-race` 失败必须定位真实读写竞争，不得通过关闭符号化规避。
- **纯文档与未运行声明**：仅改动文档时运行 `git diff --check` 与相对链接核对，不强行构建代码（Windows 缺 `rg` / `lychee` CLI 时统一用 `git grep` 或 Python 替代）；无法执行某项验证时，在最终回复中明确说明未运行命令、原因与剩余风险。

## 改动范围与最小验证

| 改动范围 | 最小验证命令 | 说明 / 相关文档 |
| --- | --- | --- |
| Go 单包业务、模型、校验或请求 DTO | `(cd backend && go test -count=1 ./internal/<pkg>/...)` | 日常首选，必要时加 `-run '<Regex>'`；纯文案／日志微调复用既有覆盖，不新增锁死文案测试；[请求校验约定](request-validation.md) |
| Go 并发、锁、队列或运行态调度 | `(cd backend && go test -race -count=1 ./internal/<pkg> -run '<Regex>')` | 仅改动锁、并发状态、队列或启停协调时加 `-race`；大型包（`web/controllers`、`app`）优先 `-run` 定向，[后端开发约定](backend-development.md) |
| SQL 查询、索引、迁移或备份恢复 | `(cd backend && go test -count=1 ./internal/<pkg>/...)` + 隔离 PG `-tags=integration` | `database/migration` 等单连接 DDL 包日常**不加 `-race`**（纯 Go SQLite DDL 在 `-race` 下放大 5 倍以上且无并发收益）；设置 `QMS_TEST_POSTGRES_DSN` 指向可丢弃测试库，见 [数据库运维](../operations/database.md) |
| 媒体库、代理播放、STRM 或上传 | `(cd backend && go test -race -count=1 ./internal/<affected>/... && go vet ./internal/<affected>/...)` | 仅在触及并发管线、代理会话、队列或异步协调时加 `-race`；纯配置／错误处理改动用普通 `go test -count=1` |
| 原生 Windows 启动/重启/托盘/构建 | `(cd backend && go test -count=1 ./internal/helpers -run 'Test(SupportsAppRestart\|StopAppWaitsForShutdownWithoutTray\|RestartChildArgumentsAndDirectory\|InitialConfigWindowsRestart\|AcquireInstanceLock)$')` | 交叉编译 `GOOS=windows` 不能替代原生 Windows 运行 |
| 性能压测与 `//go:build perf` 资产 | `(cd backend && go vet -tags=perf ./... && go test -tags=perf -run='^$' ./...)` | 仅做零执行编译防腐烂门禁；按需压测见 [性能测试调度](../../scripts/perf/README.md) |
| 前端组件、Composable、Store 或 API | `(cd frontend && pnpm lint && pnpm format:check && pnpm exec vitest run <tests> && pnpm run type-check)` | 不涉及路由/分包/入口时不跑 `build`；[前端开发约定](frontend-development.md) |
| 前端路由、分包、入口或构建链路 | `(cd frontend && pnpm lint && pnpm format:check && pnpm run test && pnpm run build && pnpm run check:build)` | `build` 已含 `type-check`，无需再单独重复执行 |
| 前后端共享正则/配置夹具 | `(cd backend && go test -count=1 ./internal/validation) && (cd frontend && pnpm exec vitest run test/utils/strmRegex.test.ts)` | 共享夹具 `backend/internal/validation/testdata/strm_regex_cases.json` |
| 安装、Docker 或发布脚本 | `python3 -m unittest discover -s scripts/tests -p 'test_*.py'` + `bash -n <scripts>` | [发布流程](../operations/release.md) |
| 正式文档与 Wiki 源文件 | `git diff --check` + 相对路径/锚点核对 | 由 CI `docs` job 运行 `lychee`；[文档治理](documentation-governance.md) |

## 后端命令

工作目录默认在 `backend/` 下执行，**默认不加全局 `-p 1`**，按实际工作流组合以下条目：

```bash
# 1. 定向包单元测试（日常首选）
go test -count=1 ./internal/<pkg>/...
go test -count=1 ./internal/<pkg> -run '^TestTargetCase$'

# 2. 仅改动并发、锁、队列、会话或启停协调时追加竞态检查（大型包优先加 -run 定向；不给 database/migration 等纯 DDL 包套跑 -race）
go test -race -count=1 ./internal/<pkg> -run '<Regex>'
go test -race -count=1 ./internal/<concurrent_pkg>/...

# 3. 仅改动 SQL、索引、数据库迁移或备份恢复事务时运行隔离 PostgreSQL 集成测试
QMS_TEST_POSTGRES_DSN='postgres://user:pass@127.0.0.1:5432/qms_test?sslmode=disable' \
  go test -tags=integration -count=1 ./internal/<pkg>/...

# 4. 静态检查与发布等价构建
go vet ./...
CGO_ENABLED=0 go build -trimpath -tags=nomsgpack -ldflags="-s -w" -o QMediaSync .

# 5. 导入整理（仅在改动涉及包或需要统一格式时运行）
goimports -local qmediasync -w .

# 6. //go:build perf 仅编译防腐烂检查（零压测执行、零容器依赖）
go vet -tags=perf ./...
go test -tags=perf -run='^$' ./...
```

- **跨 OS 静态检查**：修改 `internal/platform/`、`internal/helpers/` 或含操作系统差异构建标签的代码后，须补跑 `GOOS=linux CGO_ENABLED=0 go vet ./...` 与 `GOOS=windows CGO_ENABLED=0 go vet ./...`。
- **跨包依赖与 `.gitignore` 核查**：调整跨包依赖或新增 `backend/internal/**/config/`、`logs/` 子包后，须运行 `go test -count=1 ./internal/app -run 'TestBackendArchitectureBoundaries'` 核验 `backend/internal/` 维持**单向无环（0 包环 / 0 目录环）与核心分层红线**，并执行 `git check-ignore -v <新文件路径>` 防止根 `.gitignore` 静默吞没源码。
- **可选低内存提示**：在 ~2 GiB 内存等受限机器编译多个重包时，可临时加 `GOMAXPROCS=2 GOMEMLIMIT=512MiB`（必要时再限定 `-p 1`），常规开发机无需开启。
- **跨平台编译**：验收 Windows 无控制台发行构建可运行 `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -tags=nomsgpack -ldflags='-H=windowsgui' -o /tmp/QMediaSync.exe .`，但不替代原生 Windows 行为验证。
- **`//go:build perf` 按需压测与微基准**：仓内 `//go:build perf` 场景（27 个重型压测用例）与既有 `microbench` 微基准由 [`scripts/perf/run_perf.py`](../../scripts/perf/run_perf.py) 统一按需调度（支持 `--list`、`--check-compile`、`--suite quick|core|non-db|db|microbench|all`、`--engines sqlite,pg18` 与 `--dry-run`，详见 [性能测试调度说明](../../scripts/perf/README.md)），不纳入日常 `go test ./...` 或 CI 执行；`QMS_EMBY_PERFORMANCE=1`（`internal/medialibrary/emby`）与 `QMS_STRM_PERFORMANCE=1`（`internal/strm/sync`）等长耗时集成基准亦需显式启用。

## 前端命令

工作目录默认在 `frontend/` 下执行：

```bash
# 日常开发检查（代码门禁 + 格式 + 定向测试 + 类型检查）
pnpm lint
pnpm format:check
pnpm exec vitest run test/components/...
pnpm run type-check

# 全量 Vitest（vite.config.ts 已按可用并行度限制并发，node / dom 组复用 worker，dom-isolated 组按文件隔离）
pnpm run test

# 共享 worker 的测试需还原全局对象和定时器。调整分组后核对文件归属，并用单 worker 乱序复测相关文件
pnpm exec vitest list --filesOnly
pnpm exec vitest run test/stores --maxWorkers=1 --sequence.shuffle.files --sequence.seed=3

# 仅改动路由、vite.config.ts 分包、main.ts / App.vue / index.html 或构建链路时执行
pnpm run build && pnpm run check:build
```

- **避免重复检查**：`pnpm run build` 脚本内部已依次执行 `pnpm run type-check && pnpm run build-only`。日常改动未触及路由/分包/入口时只需运行 `pnpm run type-check`；需要运行 `pnpm run build` 时无需再前置单独执行 `type-check`，且不得将构建产物检查（`check:build`）伪装为 Vitest 测试。
- **架构门禁与产物校验**：`pnpm lint` 强制执行 `frontend/eslint.config.js` 的 6 条架构门禁（详规见 [前端开发约定](frontend-development.md#架构门禁与工程准则)）；`pnpm run check:build` 执行 `test/regression/charts-chunk-cycle.check.mjs`，校验全量 JS 分包无静态循环、`vendor-vue` 与 `vendor-element-*` 隔离、首屏 `dist/index.html` 无重型/备份模块侵入、零 `<100B` 空桩以及非备份路由隔离。

## 跨平台夹具约定

测试用例必须确保同一份断言在 Linux/POSIX 与 Windows 上均具有真实约束力，遵循以下 4 条黄金规则：

1. **工作区与夹具统一 LF**：`.gitattributes` 与 `.editorconfig` 均规定 `eol=lf`。CRLF 会破坏按字节比对的哈希断言、Prettier 检查与前端源码契约测试；排查异常前先运行 `git ls-files --eol` 确认无 `w/crlf`。
2. **本机路径、符号链接与断裂联接夹具**：本机绝对路径夹具统一使用 `testfs.LocalPath` 适配盘符与分隔符，远端/媒体库路径保留原生 `/` 格式（不得用带盘符路径充当远端路径）；真实符号链接统一使用 `testfs.Symlink`，仅在 Windows 明确返回 `ERROR_PRIVILEGE_NOT_HELD` 时跳过并报告，其他错误必须失败，**严禁以目录联接替代需要真实符号链接解析的用例**。Windows 的文件信息读取失败用例可通过无需管理员权限的断裂目录联接触发（Linux 保留断裂符号链接）；平台无法原样表示且无名称转换约定的输入须验证失败记录与零成果，**不可放宽路径保护或跳过用例**。
3. **句柄清理按 LIFO 先于 `t.TempDir()`**：夹具打开的数据库连接、文件句柄与实例锁必须注册 `t.Cleanup` 关闭，且晚于 `t.TempDir()` 注册（`Cleanup` 后进先出先释放句柄），防止 Windows 因占用报错导致 `TempDir RemoveAll` 失败。
4. **跨平台语义统一与确定性注入**：设置临时目录时同时覆盖 `TMPDIR`、`TMP`、`TEMP`；错误断言匹配 Go 标准稳定前缀（如 `dial tcp`）而非 OS 本地化错误文本；POSIX 权限位仅在支持平台断言；确定性 I/O 错误与时序控制优先使用包内测试缝或 `testing/synctest`，不得通过删除断言迁就平台差异。

## Go 测试编写与性能避坑约定

编写或重构 Go 后端测试时遵循以下约定，避免引入数分钟级的测试退化或跨平台隐蔽故障：

1. **磁盘 SQLite 测试夹具必加轻量 pragma**：纯 Go `modernc.org/sqlite` 在默认 `synchronous=FULL` + `journal_mode=DELETE` 下每次 DDL／写入都会触发真实落盘（Windows NTFS 上惩罚尤为严重，且多包并发时会争抢磁盘 I/O）。除少量明确验证真实落盘耐久回滚的专项用例保留默认设置外，文件型 SQLite 测试统一使用 `?_pragma=synchronous(OFF)&_pragma=journal_mode(MEMORY)&_pragma=temp_store(MEMORY)`（多连接或 WAL 并发测试保留 `journal_mode(WAL)`）并静默无关 SQL 日志（`logger.Silent`）；无需跨连接重开文件时优先使用 `:memory:`。
2. **多表重复建表用 `sync.Once` 缓存 DDL 单事务重放**：同一测试包内需对多张表反复建库时（如 `database/migration`、`medialibrary/emby`、`strm/sync`、`strm/upload`），先在 `:memory:` 中用 `AutoMigrate` 生成一次完整 `sqlite_master` DDL 列表并缓存，后续用例在单事务内重放，既保持与真实迁移完全一致的表与索引定义，又消除数百轮 GORM 反射与 `sqlite_master` 重复解析。
3. **高成本密码哈希与慢重试／轮询走测试缝**：
   - `bcrypt`（生产默认 `UserPasswordBcryptCost = 12`）在 `-race` 下耗时放大约 15 倍。仅在专门校验默认强度或低成本自动升级的用例中保持生产成本；其余认证、会话、2FA 与恢复测试通过 `models.OverridePasswordBcryptCostForTest(bcrypt.MinCost)` 降速并在 `t.Cleanup` 还原（同步覆盖不存在用户路径的 `CompareDummyPassword`）。
   - 涉及外部客户端真实重试退避、轮询间隔或防抖延迟的测试，优先使用既有测试缝或配置构造器缩短等待（`tmdb.OverrideRetryTimingForTest`、`openlist.OverrideRetryDelayForTest`、`openlist.OverrideDefaultUploadTaskPollIntervalsForTest`、`playback.NewMediaPreloadEngine(MediaPreloadEngineConfig{DetailDelay: ...})`）或 `testing/synctest` 虚拟时钟，禁止在常规单测中直接 `time.Sleep` 数秒等待生产默认退避。
4. **全局网盘限流器不在 `synctest` bubble 内或单测中反复重配**：`v115open.SetGlobalExecutorConfig` 内部会调整全局 worker 数量并操作 `WaitGroup`，在 `synctest.Test` bubble 内调用会触发 `WaitGroup.Add` 跨 bubble panic，且过大的 `qps` 会拉起大量多余 worker。需放宽限速的测试包应在包级 `TestMain` 一次性设置轻量上限（如 `50–100 QPS`）；百度网盘可通过 `baidupan.SetAPIRateLimit` 配合 `t.Cleanup` 还原。
5. **跨包测试缝遵守零值默认与串行边界**：新增跨包测试缝仅限 `internal/` 下且以 `ForTest` 命名，使用 `sync/atomic` 保证并发安全，零值必须严格等价于生产默认路径且生产代码永不调用；调用方必须经 `t.Cleanup` 还原，且修改进程级全局测试缝的用例不得与依赖不同覆盖值的用例同时启用 `t.Parallel()`。
6. **避免锁死文案的低收益断言与无意义 `-race`**：纯日志文案或提示语微调在既有行为／安全护栏测试已覆盖时，不新增锁死精确文案的脆弱测试；`internal/database/migration` 等启动期单连接 DDL 包日常不套跑 `-race`，避免纯 Go SQLite 虚拟机在 TSan 下产生 10–15 倍无效 CPU 耗时。
7. **临时 PostgreSQL 测试容器参数与双端去重**：拉起用完即毁的临时 PG 测试容器时，推荐附加 `-c fsync=off -c synchronous_commit=off -c full_page_writes=off -c max_connections=200`（零代码改动即可提速 30%–50%，测试结束后立即清理容器，严禁用于生产实例）。同时具备 Windows 与 Linux 环境时，**不在两端重复跑相同的全量单测或 `-race`**；优先在 Linux 上执行全量后端测试、`-race`、PostgreSQL 集成测试与 POSIX 脚本验证，Windows 本机仅补充运行 Windows 专属用例（如 `internal/helpers` 重启／托盘／实例锁及 Windows 路径／符号链接差异用例）。

## CI 与本地门禁对照

`.github/workflows/ci.yaml` 启用了同分支并发取消（`main` / `dev` 除外），并通过 `changes` job 按改动路径分流执行（修改 `ci.yaml`、`workflow_dispatch` 或无/零 `before` SHA 时回退全量触发）：

| CI Job | 触发路径 | CI 执行内容 | 本地对应门禁 |
| --- | --- | --- | --- |
| `docs` | `*.md`、`*.markdown`、`docs/**`、`wiki/**` | `lychee --offline --include-fragments` 检查仓库 Markdown 相对路径、图片与标题锚点 | `git diff --check` + 人工/脚本核对相对路径与锚点（本地无需强装 `lychee`） |
| `frontend` | `frontend/**`、`backend/assets/db_config.html`、`backend/internal/validation/testdata/**` | `pnpm install --frozen-lockfile` → `pnpm lint` → `pnpm format:check` → `pnpm run test` → `pnpm run build` → `pnpm run check:build` | 同左（日常局部开发可用定向 Vitest + `type-check` 替代 `build`） |
| `backend` | `backend/**` | `CGO_ENABLED=0` 下 `go vet ./...` → `go test ./...`（含 `TestBackendArchitectureBoundaries` 分层 DAG 门禁）→ `go build -trimpath -tags=nomsgpack -ldflags="-s -w"` → `go vet -tags=perf ./...` & `go test -tags=perf -run='^$' ./...`（仅编译防腐烂检查） | 定向 `go test` / `TestBackendArchitectureBoundaries` + `go vet` + `perf` 编译检查（合入前跑全量） |
| `backend-race` | `backend/**` | `CGO_ENABLED=1` 下对除 `internal/database/migration` 与 `internal/perftest` 外的全部后端包运行 `go test -race -count=1` | 触及并发/锁/队列时对受影响包运行 `go test -race -count=1` |
| `backend-postgres` | `backend/**` | 挂载 `postgres:18-alpine` 服务，执行 `go vet -tags=integration ./...` 并自动发现全部 `//go:build integration` 及 `QMS_TEST_POSTGRES_DSN` 测试包运行 `go test -tags=integration -count=1 -p 4` | 在隔离 PG 实例设置 `QMS_TEST_POSTGRES_DSN` 运行 `-tags=integration` 定向包 |
| `windows-restart` | `backend/**` | 原生 `windows-latest` 运行 `internal/helpers` 重启与实例锁测试 | 原生 Windows 下执行同条定向测试 |
| `release-scripts` | `scripts/**`、`packaging/**` | `python3 -m unittest discover -s scripts/tests -p 'test_*.py'` + `bash -n` 语法检查 | 同左；详见 [发布流程](../operations/release.md) |

## 文档验证

修改正式文档或 Wiki 源文件后，提交前执行基础检查（CI `docs` job 会自动使用最新 `lychee` 执行全仓离线链接与 `#fragment` 锚点校验）：

```bash
git diff --check
git -c core.quotepath=false ls-files --cached --others --exclude-standard --deduplicate '*.md' '*.markdown'
```

涉及 Wiki 时，对照 [Wiki 来源映射](wiki-maintenance.md#页面与来源) 确认页面导航覆盖与普通 Markdown 链接格式，不在真实实例上为验证文档执行破坏性操作。
