# QMediaSync 性能测试调度器

`scripts/perf/run_perf.py` 用于统一调度 QMediaSync 仓库内的 27 个重型 `//go:build perf` 性能场景与 `microbench` 仓内微基准套件，支持仅编译防腐烂检查、隔离轮次执行、`PERF_RESULT:{...}` 指标提取与中位数汇总（`summary.json` / `summary.md`）。

工程验证总表与 CI 门禁对照见 [验证说明](../../docs/engineering/verification.md)。

## 快速开始

在仓库根目录执行（纯 Python 3 标准库，兼容 Windows 与 Linux）：

```bash
# 1. 查看全部已注册场景与内置套件
python3 scripts/perf/run_perf.py --list

# 2. 轻量仅编译防腐烂检查（等价于 CI backend job 的 perf 编译门禁，不运行压测）
python3 scripts/perf/run_perf.py --check-compile

# 3. 预览将执行的命令（不启动数据库或运行 Go 用例）
python3 scripts/perf/run_perf.py --suite quick --dry-run

# 4. 运行快速套件（config-runtime, v115-rate-limit, microbench），结果默认输出到系统临时目录
python3 scripts/perf/run_perf.py --suite quick

# 5. 双库对照运行核心套件（SQLite + PostgreSQL 18）
python3 scripts/perf/run_perf.py \
  --suite core \
  --engines sqlite,pg18 \
  --pg-admin-dsn 'postgres://user:pass@127.0.0.1:5432/postgres?sslmode=disable' \
  --warmup 1 \
  --rounds 3

# 6. 指定单个或多个场景并调优场景环境变量
QMS_BENCH_EMBY_ID_MODE=guid python3 scripts/perf/run_perf.py --scenarios emby-sync,emby-webhook --engines sqlite,pg18
```

> Windows PowerShell 下若无 `python3` 别名，请改用 `python scripts/perf/run_perf.py ...`。

## CLI 参数说明

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `--list` | - | 列出全部 27 个 `perf` 场景、`microbench` 微基准及内置套件并退出 |
| `--check-compile` | - | 在 `backend/` 依次执行 `go vet -tags=perf ./...` 与 `go test -tags=perf -run='^$' ./...` |
| `--suite <name>` | - | 运行内置套件（`quick`、`core`、`non-db`、`db`、`microbench`、`all`），与 `--scenarios` 互斥 |
| `--scenarios <list>` | - | 逗号分隔的场景名（大小写不敏感，如 `db-pool,position-cache,config-runtime,microbench`），与 `--suite` 互斥 |
| `--engines <list>` | `sqlite` | 仅作用于 `db` 类场景，支持 `sqlite`、`pg18`（逗号分隔） |
| `--pg-admin-dsn <dsn>` | - | 仅通过子进程环境变量 `QMS_BENCH_PG_ADMIN_DSN` 透传给 Go 压测进程 |
| `--warmup <N>` | `1` | 每个 `(scenario, variant)` 在正式轮次前执行的预热子进程次数（`>= 0`） |
| `--rounds <N>` | `3` | 每个 `(scenario, variant)` 独立子进程正式测量轮次（`>= 1`） |
| `--timeout <dur>` | `20m` | 传递给 `go test -timeout` 的超时配置 |
| `--bench-count <N>` | `5` | 传递给 `microbench` 微基准 `go test -count` 的样本次数（`>= 1`） |
| `--bench-cpu <list>` | `1,8` | 传递给 `microbench` 微基准 `go test -cpu` 的并发核数列表 |
| `--output-dir <path>` | 系统临时目录 | 指定日志、`summary.json` 与 `summary.md` 输出目录；默认不写入仓库目录 |
| `--dry-run` | `false` | 仅打印将执行的完整命令与脱敏环境覆盖，不实际执行也不写出文件 |

## 内置套件

| 套件 | 包含场景 | 用途 |
| --- | --- | --- |
| `quick` | `config-runtime, v115-rate-limit, microbench` | 无外部数据库依赖的快速健康检查 |
| `core` | `db-pool, position-cache, emby-webhook, backup-restore, config-runtime, v115-rate-limit, microbench` | 核心数据库与子系统代表性基准 |
| `non-db` | `memory-cache, cloud-browser, config-runtime, v115-rate-limit, log-stream, directory-upload, emby302-cache, tls-reloader, runtime-gate, dir-upload-stability` | 全部 10 个无 DB / 子系统重型场景 |
| `db` | `db-pool, strm-sync, position-cache, emby-sync, emby-webhook, transfer-queue, auth-middleware, request-stat-writer, backup-restore, scrape, strm-pipeline, database-cleanup, scrape-rollback, dir-upload-cleanup, strm-resync-local-openlist, webhook-dedup, upload-backoff` | 全部 17 个支持 `sqlite`/`pg18` 双库对照的场景 |
| `microbench` | `microbench` | 全部 10 个既有 `Benchmark*` 微基准 |
| `all` | 全部 27 个 `perf` 场景 + `microbench` | 全量性能回归 |

## 场景注册清单

### A. 17 个双库场景（`db`，支持 `QMS_BENCH_ENGINE=sqlite|pg18`）

| 场景名 | 历史报告编号 | Go 包目录 | `-run` 过滤正则 | 可选环境变量 | 说明 |
| --- | --- | --- | --- | --- | --- |
| `db-pool` | `A1` | `./internal/database/migration` | `^TestPerfDBPool$` | - | 数据库连接池混合读写、批量写入与热点行写争用 |
| `strm-sync` | `A2` | `./internal/strm/sync` | `^TestPerfSTRMSync$` | - | STRM 同步管线与台账持久化 |
| `position-cache` | `A3` | `./internal/models` | `^TestPerfPositionCache$` | - | Position 缓存与模型查询 |
| `emby-sync` | `A4` | `./internal/medialibrary/emby` | `^TestPerfEmbySync$` | `QMS_BENCH_EMBY_ID_MODE=numeric\|guid` | Emby 媒体库同步快照管线 |
| `emby-webhook` | `A5` | `./internal/medialibrary/emby` | `^TestPerfEmbyWebhookBurst$` | `QMS_BENCH_EMBY_WEBHOOK_EVENTS=<N>`（默认 `4000`） | Emby Webhook 突发收件与后台排空 |
| `transfer-queue` | `A6` | `./internal/transfer` | `^TestPerfTransferQueue$` | - | 有界上传／下载传输队列 |
| `auth-middleware` | `A7` | `./internal/web/controllers` | `^TestPerfAuthMiddleware$` | - | HTTP 鉴权中间件与会话校验 |
| `request-stat-writer` | `A8` | `./internal/app` | `^TestPerfRequestStatWriter$` | - | 请求错误与统计异步批量写入 |
| `backup-restore` | `A9` | `./internal/backup` | `^TestPerfBackupRestore$` | `QMS_BENCH_BACKUP_NATIVE_RESTORE=1`（可选原生恢复对照） | 逻辑备份导出、维护门控与恢复 |
| `scrape` | `A10` | `./internal/scrape` | `^TestPerfScrape$` | `QMS_BENCH_SCRAPE_THREADS=4\|8` | 刮削扫描、识别与重命名 |
| `strm-pipeline` | `C1` | `./internal/strm/sync` | `^TestPerfStrmPipeline$` | `QMS_BENCH_STRM_WORKERS=1\|2\|4` | 并发 STRM 生成工作队列与在线取消 |
| `database-cleanup` | `C2` | `./internal/database/cleanup` | `^TestPerfDatabaseCleanup$` | - | 历史数据留存与分批清理 |
| `scrape-rollback` | - | `./internal/scrape` | `^TestPerfScrapeRollback$` | - | 批量刮削回滚 DB 引用检查与云端 `InspectDir` 分页 |
| `dir-upload-cleanup` | - | `./internal/models` | `^TestPerfDirectoryUploadCleanupScale$` | - | 50k 历史 `upload_tasks` 下的目录监控清理取消与待清理扫描 |
| `strm-resync-local-openlist` | - | `./internal/strm/sync` | `^TestPerfStrmResyncLocalOpenList$` | `QMS_BENCH_RESYNC_FILES=<N>`（默认 `20000`） | Local 与 OpenList 20k STRM 文件增量无变更重同步 |
| `webhook-dedup` | - | `./internal/strm/sync` | `^TestPerfWebhookDedupBurst$` | `QMS_BENCH_WEBHOOK_WORKERS=<N>`（默认 `8`）、`QMS_BENCH_WEBHOOK_OPS=<N>`（默认 `400`） | 高并发单条与批量 Webhook 跨活跃/历史任务去重 |
| `upload-backoff` | - | `./internal/transfer` | `^TestPerfUploadBackoffScale$` | - | 上传队列 status-5 退避积压与健康 status-0 上传并发 |

### B. 10 个无 DB / 子系统场景（`non-db`，仅运行一次）

| 场景名 | 历史报告编号 | Go 包目录 | `-run` 过滤正则 | 可选环境变量 | 说明 |
| --- | --- | --- | --- | --- | --- |
| `memory-cache` | `B1` | `./internal/db` | `^TestPerfMemoryCache$` | - | 20 MiB 内存缓存 64 并发读写删吞吐 |
| `cloud-browser` | `B2` | `./internal/cloud/browser` | `^TestPerfCloudBrowser$` | - | 网盘目录浏览器排序与 LRU 分批缓存 |
| `config-runtime` | `B3` | `./internal/config/runtime` | `^TestPerfConfigRuntime$` | - | 运行态配置原子快照读写与发布 |
| `v115-rate-limit` | `B4` | `./internal/cloud/v115/openapi` | `^TestPerfV115RateLimit$` | - | 115 OpenAPI 限流器与执行器吞吐 |
| `log-stream` | `B5` | `./internal/logging/stream` | `^TestPerfLogStream$` | - | SSE 日志 tailer 与流式回放 |
| `directory-upload` | `B6` | `./internal/strm/upload` | `^TestPerfDirectoryUpload$` | - | 目录监控上传事件处理 |
| `emby302-cache` | `B7` | `./internal/proxy/emby302/web` | `^TestPerfEmby302Cache$` | - | Emby 302 播放缓存与路由分发 |
| `tls-reloader` | `C3` | `./internal/proxy/http` | `^TestPerfTLSReloader$` | - | `CertReloader` 并发 TLS 握手热重载与损坏证书回退 |
| `runtime-gate` | `C4` | `./internal/web/controllers` | `^TestPerfRuntimeGate$` | - | 运行态门控、恢复维护中间件与优雅排空 |
| `dir-upload-stability` | - | `./internal/strm/upload` | `^TestPerfDirectoryUploadScanStability$` | `QMS_BENCH_STABILITY_FILES=<N>`（默认 `5000`） | 5k 文件目录监控全量扫描、稳定性 tick 与 `recentlyQueued` 突发 |

### C. `microbench` 仓内既有微基准（无需 `-tags=perf`）

通过 `go test -run='^$' -bench=. -benchmem` 覆盖仓内全部 10 个 `Benchmark*`（分布于 6 个包、9 个测试文件）：

| 场景名 | 历史报告编号 | Go 包目录 | 覆盖的 `Benchmark*` |
| --- | --- | --- | --- |
| `microbench` | `B8` | `./internal/config/runtime` | `BenchmarkStoreCurrent` |
| `microbench` | `B8` | `./internal/helpers` | `BenchmarkConfigYAML`、`BenchmarkWindowsPathKey`、`BenchmarkZipDir` |
| `microbench` | `B8` | `./internal/logging` | `BenchmarkLoggerFiltered`、`BenchmarkLoggerFiles`、`BenchmarkRedactSensitiveLog` |
| `microbench` | `B8` | `./internal/medialibrary/client` | `BenchmarkFetchMediaItemsPage` |
| `microbench` | `B8` | `./internal/proxy/emby302/util/jsons` | `BenchmarkFromObject` |
| `microbench` | `B8` | `./internal/strm/sync` | `BenchmarkExclusionMatching` |

## 输出结构与指标汇总

每次正式轮次均以独立子进程执行 `go test -v -count=1 -tags=perf ...`，避免进程内全局状态或缓存串扰；脚本从标准输出提取 `PERF_RESULT:{...}` 行，按 `(scenario, variant)` 计算正式轮次中位数：

- `duration_ms`
- `throughput`
- `p50`
- `p95`
- `p99`
- `error_count`

输出目录内容：

- `summary.json`：完整运行配置、各 `(scenario, variant)` 样本与中位数、`microbench` 微基准中位数、告警与失败记录。
- `summary.md`：便于阅读与对比的 Markdown 汇总表。
- `logs/`：每个预热、正式轮次及 `microbench` 子进程的原始输出日志。

## 安全与隔离说明

- 本调度脚本及文档严禁硬编码任何真实服务器地址、密码、Token 或 PostgreSQL 凭据。
- PostgreSQL 18 压测连接串应指向可丢弃测试实例，并通过环境变量 `QMS_BENCH_PG_ADMIN_DSN` 或 `--pg-admin-dsn` 临时注入；`--dry-run` 仅打印 `QMS_BENCH_PG_ADMIN_DSN=<redacted>`，不回显凭据明文。
- 默认输出路径位于系统临时目录（`qms-perf-<UTC时间戳>`），不会在仓库根目录产生未跟踪文件。
