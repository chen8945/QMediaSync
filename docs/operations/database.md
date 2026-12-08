# 数据库运维

> 职责：说明数据库引擎、初始化、修复、清库、备份和恢复的运行维护方式。
>
> 权威范围：本文档维护运行操作；表、字段、时间策略和版本迁移见 [数据库 schema 与迁移](../reference/database-schema.md)。
>
> 修改时机：修改数据库引擎选择、初始化流程、修复 / 清库接口、备份恢复实现或操作限制时必须更新本文档。
>
> 相关代码：`backend/internal/db/`、`backend/internal/db/sqlite/`、`backend/internal/database/`、`backend/internal/models/migrator.go`、`backend/internal/models/migrator_v75.go`、`backend/internal/models/backup.go`、`backend/internal/backup/`、`backend/internal/controllers/backup.go`、`backend/internal/controllers/database_cleanup.go`、`backend/internal/synccron/synccron.go`。

## 引擎与初始化

QMediaSync 支持 SQLite 和 PostgreSQL，默认使用 PostgreSQL。程序和 Docker 镜像均不提供 PostgreSQL 服务进程。数据库引导配置通过 `config/config.yaml` 保存；首次配置、端口和 PostgreSQL 要求见 [配置、密钥与日志](configuration.md)。

SQLite 统一使用纯 Go 驱动 `modernc.org/sqlite` 与内置 GORM 方言层 `backend/internal/db/sqlite`（不再依赖 `glebarez/go-sqlite`）：

- `sqlite.NormalizeDSN` 原样保留 `file:` URI 路径编码并剥离 `#fragment`，在缺失 `_time_format` 时自动补充 `_time_format=sqlite`，在缺失 `_busy_timeout` / `_timeout` / `_pragma=busy_timeout...` 时默认补充 `_pragma=busy_timeout(5000)`；业务主连接在此基础上通过 `InitSqlite3` 配置 `WAL` 日志模式、`synchronous = NORMAL` 和 `10000` 毫秒 `busy_timeout`。
- 全新创建普通文件型 SQLite 数据库时，`ensureNewSQLiteFileMode` 会预设 `0600` 文件权限（内存库和 URI DSN 跳过）。
- 业务连接池固定为单连接（`MaxOpenConns` 和 `MaxIdleConns` 均为 `1`，不设存活和空闲上限）。SQLite 同一时间只允许一个写事务；多连接读快照升级写会立即返回 `SQLITE_BUSY`，单连接将写语句串行化到进程内连接锁上排队。`MaxOpenConns` 不适用于 SQLite 引擎，只作用于 PostgreSQL。
- SQLite 与 PostgreSQL 初始化均开启 GORM `SkipDefaultTransaction: true`；SQLite 初始化时执行 `PRAGMA optimize=0x10002` 分析缺少统计信息的表，每日定时维护继续执行 `PRAGMA optimize`。

因此 SQLite 下的写事务体内不得再通过全局 `db.Db` 发起新语句，必须使用事务自身的 `tx`：单连接会让这种嵌套语句等待自己持有的连接而死锁。PostgreSQL 连接池仍按 `config/config.yaml` 的 `maxOpenConns` 和 `maxIdleConns` 配置，默认均为 `25`；连接按需打开，上限不代表同步时固定占用 25 条连接。此外，PostgreSQL 的 `sync_files` 台账批量更新使用 `FROM unnest(...)` 语句，按每批最多 `256` 行提交（SQLite 使用每批 `32` 行的 `CASE WHEN` 更新）。

PostgreSQL 统一使用 pgx 的 `database/sql` 驱动，包括正常启动、首次建库、安装探测和本地管理员恢复；GORM 使用相同的 `pgx` 驱动名，以保持迁移查询与参数处理一致。原连接配置保持兼容。schema `75` 起全部通知表与业务表统一使用 `int64` Unix 秒时间戳，pgx 写入 `time.Time` 微秒精度差异仅在导入 `v67–v74` 历史逻辑备份时由统一 UTC 微秒规整兼容路径处理，见[逻辑备份的数据契约](../reference/database-schema.md#逻辑备份的数据契约)。

SQLite 和 PostgreSQL 共用 GORM 日志配置：忽略 `ErrRecordNotFound` 日志，保留真实 SQL 错误和超过 200 毫秒的慢查询。忽略日志不改变查询返回值；空库初始化和后台队列无待办时仍由业务代码处理“记录不存在”，不会因此持续刷出错误日志。

首次启动时，只有 `AllTables` 注册的全部 53 张表（含 `migrator` 及全部业务表）以及遗留 `v74` 旧表名均不存在，`InitDB()` 才在一个事务中创建全部表和必要索引、初始化默认设置／刮削设置及分类／统一 `media_server_configs` 默认配置，最后写入 `migrator.schema_version = 75`（`backup_configs` 不在 `InitDB()` 预写，由 `models.GetOrCreateBackupConfig()` 按需懒初始化）。任一步失败都会回滚本次初始化并停止启动；根据错误日志排除故障后，重新启动即可重试。首次空库直接初始化到当前结构版本 `75`，不逐个回放历史迁移，其最终结构与 `74 → 75` 升级等价；首个管理员通过启动日志中的初始化码创建。已有业务表却缺少版本表，或版本记录缺失、重复、超出支持范围时，拒绝启动和修复，不能猜测当前版本。

已有数据库启动时，`Migrate()` 读取 `migrator.schema_version`：

- 版本高于 `75`：拒绝启动，提示升级程序版本。
- 版本低于 `MinSupportedOnlineUpgradeVersion`（`74`）：**拒绝直接在线升级**，提示先升级至最后一个 `v74` 版本完成过渡，或使用 `v67–v74` 逻辑备份在全新 `v75` 数据库中恢复。
- 版本等于 `74`：执行单事务原子升级（`74 → 75`），在同一数据库事务内完成 18 张表重命名、`emby_config` 与 `jellyfin_config` 合并至 `media_server_configs`、历史停用列物理删除、字段重命名与 `sync_files` 四端字段去复用、7 张通知表时间戳转 `int64` Unix 秒、Class A `config.yaml` 业务项及 `custom-js/` / `custom-css/`（优先 `ConfigDir`，回退 `RootDir/config`）入库导入以及索引重建；事务提交成功后自动将 `config.yaml` 重写收敛为 `0600` 极简引导配置（失败仅记 WARN）并执行最佳努力 `PRAGMA optimize`。任一步失败整体回滚到 `v74`，不改动原数据。

> Pre-v75 历史版本演进（`67→74`）：涵盖 `67→68`（STRM 根资料、Emby 路径映射与查询索引）、`68→69`（飞牛反代配置）、`69→70`（STRM 预加载开关）、`70→71`（多媒体服务器字符串 ID 与独立配置）、`71→72`（同步毫秒耗时字段）、`72→73`（原始路径组件、`Windows` 大小写索引与活跃上传目标去重）、`73→74`（`directory_operations` 持久化待办）。自 schema `75` 起上述步骤不再在线回放，旧库须经最后一个 `v74` 版本过渡升级，或经由 `v67–v74` 逻辑备份恢复到 `v75`。新增或修改表、字段和迁移时必须同时更新 [数据库 schema 与迁移](../reference/database-schema.md)。

这一回滚保证适用于当前程序执行的首次初始化与 `74 → 75` 升级。旧程序已经留下版本表但缺少其他结构或数据的数据库，不会自动被当作空库重新初始化；应先保留备份、核查日志和实际缺失，再按修复与恢复流程处理。

数据库及后台队列初始化后，启动流程恢复两端 Webhook 工作，再启动共享管理器的两个固定处理分支，成功后才进入 HTTP 服务和 Windows 托盘。恢复或任一处理分支启动失败时记录原因，停止已启动的队列并释放应用资源，由主流程以非零状态退出；排除故障后重新启动，避免留下只有托盘、没有服务的进程。

本地管理员恢复（`--reset-admin-password` / `--delete-admin`）使用独立的已有数据库连接：SQLite 以 `mode=rw` 打开已有普通文件，PostgreSQL 只连接指定数据库；两者均不建库、不迁移、不启动后台保活，连接池限制为一个连接。恢复前会校验 `migrator.schema_version == 75` 且 `users` 表已具备 `password_hash` 列；未升级到 `v75` 或版本高于 `v75` 的数据库会明确拒绝恢复，需先正常启动完成升级。认证变更以单个事务提交，失败回滚。它与备份恢复、数据库修复是不同操作，具体契约见 [本地管理员恢复](../architecture/authentication-sessions.md#本地管理员恢复)，使用方法见 [部署说明](deployment.md#管理员恢复)。

## 旧内嵌数据库

当前版本不再启动内嵌 PostgreSQL，也不提供旧库迁移网页、迁移导出或 `backups/migrate.zip` 自动导入。普通备份恢复和数据库 schema 升级仍按本文及 schema 文档执行。

如需从内置 PostgreSQL 迁移，可先使用原作者的 `v0.14.23` 或本项目的 `v0.15.17` 版本。两个过渡版本的迁移目标均为外部 PostgreSQL，不能在旧迁移向导中直接选择 SQLite。先保留停机后的整个配置目录、数据库数据目录、原镜像或程序版本，再由过渡版本导出迁移包、保存外部 PostgreSQL 配置，并由同一过渡版本重启完成自动导入；迁移包须另行保存副本，旧导入流程结束会删除工作副本。

旧流程部分导出或导入错误只记日志后继续，页面显示完成或 `migrate.zip` 消失都不能代替数据核对。检查日志、账号、同步目录、任务记录等内容，并验证登录及凭据；旧 JSON 导出还可能遗漏 API Key 哈希和两步验证密钥，需要准备重新创建 API Key、重新设置两步验证。行为依据见 [本项目过渡版迁移服务](https://github.com/chen8945/QMediaSync/blob/8c6edf8af4a846cf210a12c6ef4e6d5522251add/backend/internal/migrate/server.go)和[恢复实现](https://github.com/chen8945/QMediaSync/blob/8c6edf8af4a846cf210a12c6ef4e6d5522251add/backend/internal/backup/restore.go)。

核对外部 PostgreSQL 数据完整后，再用当前版本连接该数据库并执行正常 schema 升级。需要改用 SQLite 时，先在当前版本重新备份，再按本文的跨引擎恢复流程迁入 SQLite；不能把旧过渡版的迁移 ZIP 当作当前格式的备份直接上传。当前版本遇到以下状态会拒绝继续：

- PostgreSQL 配置显式指定 `postgresType: embedded`，或使用未知引擎、未知 PostgreSQL 模式。
- 配置目录下存在 `backups/migrate.zip`：正常启动和管理员恢复均拒绝操作，不导入或删除该文件。
- 主配置缺失但存在 `config/postgres`：拒绝进入首次配置向导，避免把旧实例当作空实例重新初始化。

旧 SQLite 配置中未使用的 `postgresType: embedded` 不影响 SQLite 连接。已经切换到受支持数据库的实例可以保留旧数据目录；程序不会自动删除 `config/postgres`、`config/postgres-backup` 或旧 PostgreSQL 二进制目录。确认数据完整后，由维护者自行归档或清理，不能靠删除未完成迁移包来代替数据核对。

## 修复与清库

`POST /api/database/repair` 和每日 `04:00` 维护先验证数据库版本记录（`schema_version == 75`）；旧版本必须先完成正式迁移，不能用修复跳过升级转换。当前版本再对 `AllTables` 执行结构补齐，建立同步文件、`media_server_items` / `media_server_item_sync_files` 查询、STRM 队列排序和活跃上传／下载去重索引，从原收件、状态和证据（`media_server_webhook_records` / `media_server_item_states` / `media_server_item_evidences`）重建 `media_server_observed_evidence_indices` 与 `media_server_item_memberships` 派生索引，并修复 PostgreSQL 主键序列。序列调整在持有表锁的事务中进行，保留已分配序列值的高水位，避免并发插入使序列倒退。

修复用于补齐结构、派生索引和序列，不恢复丢失记录，也不修复数据库文件的物理损坏。现有去重修复会补齐定位摘要，并取消冲突的重复活跃传输任务；它不删除业务记录，但会改变这些任务的状态。缺失或不可信的版本信息需要根据备份和实际结构核查，修复不会伪造版本或重新播种默认数据。

前端只有在 HTTP 与业务响应都成功时才提示修复成功；失败使用安全错误说明，不展示数据库内部异常。

`POST /api/database/delete-all-table`（仅允许浏览器登录会话调用，API Key 返回 `403 FORBIDDEN`）属于不可逆的高风险清库操作。执行前必须确认备份可用，并在维护窗口内操作。该接口不再裸调用删表，而是执行完整的排空与维护门禁流程：

1. 先检查 `db.IsMaintenance` 与进程内防重入开关（并发或已进入维护状态时直接返回 `503 / DATABASE_MAINTENANCE` 与 `Retry-After: 30`、`data.restart_required: true`）。
2. 基于 `context.WithoutCancel` 创建 `30s` 排空上下文，停止全部后台调度／队列／预加载（`backup.StopBackgroundTasks`）及设置写入通道（`StopSettingsRuntime` / `StopMediaLibrarySettingsRuntime`）。
3. 通过 `db.BeginMaintenance` 获取独占维护门禁并按 `models.AllTables` 顺序删表；若停止后台或等待在途 DB 操作超时，则不继续删表但保持维护门禁激活。
4. 无论删表是否中途出错，收尾阶段均立即停止保活并就地清理进程态缓存与运行时（`configruntime.Reset()`、`db.Cache.Clear()`、`models.ResetRuntimeSettingsState()`、`resetNetFileCache()`、`realtime.GlobalLifecycle.Shutdown()`），同时清理当前浏览器会话 Cookie；成功时返回 `200` 及 `data.restart_required: true`，要求重启应用并重新初始化。

### 历史数据自动留存与手动清理

系统通过统一的 `backend/internal/database.CleanupService`（经 `db.AcquireOperation` 与恢复维护门禁协同）管理过期历史记录，兼顾业务安全与存储空间回收；相关业务删除路径（如删除刮削目录 `DeleteScrapePath`、删除同步目录 `DeleteSyncPath`、上传任务结束／取消／清空队列）也会同事务级联清理关联记录（`upload_sessions`、无引用 `media` / `media_seasons` / `media_episodes`、`sync_root_evidences`、`sync_path_scrape_paths`、`scrape_strm_paths`、`sync_path_idempotency_records` 等）。

1. **每日自动留存清理（`04:00`）**：每日 `04:00`（`0 4 * * *`）Cron 在 `RepairDatabase` 完成后触发 `CleanupService.RunScheduled`（全选下列 5 类清理开关，不自动执行高开销 `VACUUM`；对 SQLite 会额外执行轻量 `PRAGMA wal_checkpoint(TRUNCATE)` 与 `PRAGMA optimize`）：

| 分类开关 | 覆盖数据表 | 保留窗口 | 安全边界（绝不删除项） |
| --- | --- | --- | --- |
| `clean_sync_and_transfer` | `syncs`、对应同步日志 | **7 天** | 与每日 `00:00` 同步清理统一按 `created_at` 保留 7 天，仅删终态（`completed`/`failed`/`partial`/`incomplete`/`cancelled`）且台账状态非 `pending`/`running`（`ledger_status IS NULL OR ledger_status NOT IN ('pending','running')`）；`00:00` 定时任务另附带孤儿 `sync_*.log` 扫描清理 |
| `clean_sync_and_transfer` | `download_tasks` | **7 天** | 按 `ended_at`（缺失时回退 `created_at`）保留 7 天，仅删终态（`completed`/`failed`/`cancelled`），保留所有 `pending`/`downloading` |
| `clean_sync_and_transfer` | `upload_tasks`、`upload_sessions` | **7 天** | 按 `ended_at`（缺失时回退 `created_at`）保留 7 天，仅删终态（`completed`/`failed`/`cancelled`）并级联删关联及孤儿 `upload_sessions`；保留待上传／上传中／待收尾任务、`source_cleanup_status = 'pending'` 任务及仍被待入队或活跃 STRM 任务引用的记录 |
| `clean_sync_and_transfer` | `strm_generation_tasks` | **14 天** | 仅删终态（`completed`/`failed`/`cancelled`/`skipped`）且无活跃父子任务、无未决目录监控依赖及 `source_cleanup_status != pending` |
| `clean_sync_and_transfer` | `directory_upload_processed_files` | **30 天** | 清理超期失败记录、`last_seen_at <= cutoff` 且无活跃上传任务引用的 `pending_replace`、源文件已消失成功终态及孤儿队列项 |
| `clean_media_server_history` | `media_server_webhook_records`、`media_server_webhook_targets`、`media_server_observed_evidence_indices` | **30 天** | 仅删终态（`done`/`unresolved`）收件及级联目标／观测索引，同时清理孤儿目标与观测索引 |
| `clean_media_server_history` | `media_server_refresh_tasks` | **7 天** | 仅删 `item:*` 条目终态任务；保留全部 `library:*` 媒体库刷新任务及活跃任务 |
| `clean_media_server_history` | `media_server_item_states`、`media_server_item_memberships` | **30 天** | 仅删已超过 30 天的 `deleted=true` 墓碑，且不被现存条目、观测索引或保留 Webhook 引用，级联清理成员投影及孤儿行 |
| `clean_media_server_history` | `media_server_item_evidences` | **7 天** | 仅删超过 7 天且不被任何状态、成员投影、当前索引、观测索引或保留 Webhook 引用的旧证据快照 |
| `clean_sessions_and_temp` | `user_sessions` | **7 天** | 清理已撤销或已过期超过 7 天的会话 |
| `clean_sessions_and_temp` | `sync_path_idempotency_records` | **7 天** | 清理超过 7 天的同步目录创建幂等记录 |
| `clean_sessions_and_temp` | `directory_operations` | **7 天** | 仅删终态（`completed`/`failed`）记录，绝不删除 `pending`/`running` |
| `clean_scrape_records` | `scrape_media_files`、`media`、`media_seasons`、`media_episodes` | **30 天** | 仅删 `renamed`/`ignore` 状态记录（保留 `scrape_failed` / `rollbacking` / 活跃记录），再仅在候选关联范围内按严格零引用条件且满足 30 天保留门禁清理孤儿 `media_episodes`/`media_seasons`/`media` |
| `clean_failed_backups` | `backup_records` | **30 天** | 仅删 `failed`/`cancelled`/`unconfirmed` 状态记录；绝不删除 `completed` 记录，也不触碰磁盘 ZIP 文件 |

2. **手动清理与空间整理（`POST /api/database/cleanup`）**：
   - 请求体接受上述 5 个分类布尔开关及第 6 个空间整理开关 `compact_database`，至少需勾选其中 1 项，否则返回 `400 / INVALID_REQUEST`。
   - 受单飞互斥锁与 `db.AcquireOperation` 保护：若数据库恢复维护窗口已激活，进入 HTTP 路由的请求会先被 `RestoreMaintenanceMiddleware` 拦截并返回 `503 / DATABASE_MAINTENANCE`；若已有自动／手动清理正在执行，或已准入的清理请求在执行期间遇到 `db.AcquireOperation` 返回恢复维护门禁，则返回 `409 / CLEANUP_IN_PROGRESS`。
   - 勾选 `compact_database: true` 时：SQLite 在任何事务之外顺序执行 `PRAGMA wal_checkpoint(TRUNCATE)`、`PRAGMA optimize` 和 `VACUUM` 回收磁盘空洞；PostgreSQL 执行 `ANALYZE` 刷新规划统计信息。响应 `data` 返回 `total_deleted`、5 项分类删除条数、`compacted` 与 `summary`。

## 备份

备份配置存储在数据库的 `backup_configs`（原 `backup_config`），不在 `config/config.yaml`。默认自动备份关闭；默认 Cron 是 `0 3 * * *`，默认保留 7 天、最多保留 10 份。服务启动时会按“已启用且 Cron 非空”创建定时任务；配置保存成功后统一重建 Cron，禁用会立即移除旧计划，无需重启。已开始执行的备份不会因关闭开关而中断。手动备份和定时备份不会并行执行。

手动和自动备份文件始终写入配置目录下的 `backups/`，命名为 `backup_<类型>_<时间>.zip`。新建手动与定时备份的类型分别使用 `manual`、`auto`；历史 `定时` 类型记录和文件不改写，前端仍按自动备份展示。手动和自动备份使用同一实现：格式版本 2 将 `manifest.json` 放在 ZIP 根目录，表数据放在 `tables/<模型名>.json`，后缀为 `.json`，内容为每行一条记录的 JSON Lines。普通文件使用 ZIP Deflate 压缩。schema `75` 已物理移除历史冗余列 `backup_path`、`backup_compress`、`maintenance_mode` 和 `maintenance_mode_time`，模型层仅为请求展示保留不入库的兼容字段（输出路径始终为 `ConfigDir/backups/`，格式固定为 Deflate 压缩 ZIP）。

逻辑备份按 `AllTables` 的 GORM 持久化列导出，包含 API 隐藏的 `json:"-"` 字段，排除不入库的 `gorm:"-"` 字段。API Key 哈希、两步验证加密密钥、账号凭据、业务 JSON 和上传续传记录均参与备份。浏览器 `user_sessions` 明确排除；两端媒体观察范围（`media_server_observed_evidence_indices`）和历史成员索引（`media_server_item_memberships`）属于可重建派生数据，`directory_operations` 属于本机运行待办，均在清单中明确排除。新增表加入 `AllTables`、新增字段完成 schema 迁移后自动纳入，无需维护第二份备份字段清单；不支持的持久化类型会报错。备份进度从启动时就按排除后的实际导出表数统计。

schema `75` 已物理清理全部历史退休列，`logical_format.go` 中的 `retiredLogicalColumns` 恒返回 `nil`；预检兼容 `v67–v74` 旧版本逻辑归档时，由 `schema_v74_compat.go`（`retiredV74LogicalColumns`）统一校验当时归档允许的历史退休列：`emby_media_items.emby_data`、`backup_config.maintenance_mode`／`maintenance_mode_time`、`settings.bai_du_pan_qps`／`bai_du_pan_qpm`／`bai_du_pan_qph`／`bai_du_pan_qpt`、`sync_paths.baidu_sync_method`、`fnos_proxy_config.listen_port`／`https_enabled`／`https_port`。其他未注册的额外列仍报错，要求核查归属，不能自动当作无用数据丢弃。

每次新备份创建运行记录后、读取数据库快照前，程序先清理状态为 `completed` 的本地历史记录。保留天数和最大数量独立生效，任一条件命中都会按下述路径规则清理文件与记录；相同创建时间按记录 ID 从新到旧保留。最大数量为 `N > 0` 时，最多保留 `N−1` 份历史完成备份，为新备份预留一份；为 `0` 时不限制数量。清理逐条执行；列出候选后，若某条记录已被并发删除，视为该条清理完成并继续处理后续候选，不因此中止新备份。其他清理查询、受管文件删除或记录删除错误仍会终止本轮备份，不继续导出；之后备份失败也不会恢复已删除的旧包。

保留策略只删除完成记录关联的、当前实际备份目录根层的普通 ZIP，不扫描并清理目录中的全部文件。手动删除记录与保留策略使用相同的路径规则：历史路径不属于当前备份目录时，仅删除历史记录，不访问或删除旧路径文件，也不按文件名匹配并删除当前目录中的同名文件。配置目录迁移后残留的旧路径因此不会阻断后续备份；记录删除本身失败仍会报错。当前目录内的嵌套路径、非 ZIP、符号链接或非普通文件仍拒绝删除并保留记录。

仅解除历史关联后，原 ZIP 不再受保留策略管理，需要自行保存或清理；迁入当前备份目录的普通 ZIP 仍可通过服务器文件列表选择恢复。上传或手动复制的 ZIP 同样不伪造完成记录，也不自动纳入保留策略。应定期把完成的 ZIP 包复制到配置目录之外的独立存储，避免把唯一备份与运行数据放在同一磁盘。

下载任务备份包含执行地址、本地源路径和内容校验记录。备份文件包含敏感数据库数据，应与账号配置和凭据采用相同的保管方式。在支持 Unix 权限的平台，备份和上传临时目录设为 `0700`，表文件、清单和 ZIP 设为 `0600`；已存在的受管目录也会收紧权限，拒绝受管路径上的符号链接。新建 ZIP 先写入同目录临时文件，完整关闭并同步文件后，使用不覆盖目标的原子发布；支持的平台同步目录变更。进程在发布前中断只留下临时文件，不会暴露最终命名的半成品。启动时在实例锁内、后台任务和 HTTP 服务启动前，清理本功能明确命名的导出、发布、恢复和上传临时文件；不跟随符号链接，不清空备份目录，也不猜测旧数字目录的归属。

备份在一个一致读事务中读取全部表，不暂停后台队列和 Cron。PostgreSQL 使用可重复读快照；SQLite 文件数据库使用独立、短生命周期的只读连接，在 WAL 下读取快照，业务连接池仍保持单连接，导出不占用业务池的唯一连接。备份连接参与同一维护门禁，结束后关闭；长读快照可能延迟 WAL 回收，仍应为大库备份预留磁盘空间。清单记录格式／schema 版本、来源应用版本、表和列、明确排除项、行数和校验和。应用版本仅用于追溯；旧清单缺少该字段或来源应用版本不同，不影响按格式和 schema 规则恢复，字段契约见[逻辑备份的数据契约](../reference/database-schema.md#逻辑备份的数据契约)。该快照只覆盖数据库，不包含网盘、媒体文件或配置文件的同一时刻状态。

迁移时必须另行保留整个 `config/`，尤其是原 `encryption.key`，并在启动目标实例前放到位。数据库 ZIP 不打包配置，也不进行密钥迁移或重新加密。恢复预检会用当前进程已加载的密钥验证生效和待确认的非空 TOTP 密文；新包和无清单旧包均适用。无法解密时在修改数据库前拒绝（`RESTORE_KEY_MISMATCH`），不记录明文或密文，不生成密钥，也不自动重新加密；没有相关密文的包不要求源实例密钥。保留原加密密钥后，原验证器可以继续使用；进程已经启动时只替换密钥文件不会刷新内存中的密钥，必须重启。

前端备份请求失败时保留配置和输入，不进入成功后的进度流程；写入已成功但列表刷新失败时单独提示加载问题。下载接口的请求错误使用公共 JSON 包络，不能作为备份文件保存。错误反馈约定见 [前端开发约定](../engineering/frontend-development.md#api-响应与请求错误)。

## 备份和恢复状态

备份启动和恢复启动受理返回 HTTP `202`，表示任务已开始，不表示归档或恢复已完成；备份繁忙、取消时状态冲突返回 `409`。明确记录或文件不存在返回 `404`，未知数据库和 I/O 故障返回 `500`。公共字段和请求错误规则见 [API 响应与请求错误](../reference/api-response.md)。

`GET /api/backup/status` 的 HTTP `200` 成功包络表示已读取任务快照，不代表备份或恢复成功。`data.status` 明确区分 `idle`（尚无任务）、`running`、`completed` 和 `failed`，原有 `is_running`、`count`、`total`、`error_msg` 等字段保留。启动接口在接受请求前占用运行状态并清除上一轮快照，避免并发启动或将上一轮终态当作新任务结果；状态读取返回独立快照。

任务快照的 `error_code` 只表达已知失败类别，`error_msg` 使用安全说明，不包含 SQL、内部路径或凭据；查询本身仍可返回 HTTP `200`。

| `error_code` | 含义 |
| --- | --- |
| `BACKUP_ARCHIVE_INVALID` | 归档损坏、内容缺失或不符合文件／数据契约 |
| `BACKUP_ARCHIVE_UNSUPPORTED` | 归档格式、压缩方式或数据库版本不兼容 |
| `BACKUP_ARCHIVE_LIMIT` | 文件大小、展开体积、记录或归档元数据超过支持范围 |
| `RESTORE_KEY_MISMATCH` | 当前已加载密钥无法解密备份中的两步验证数据 |
| `BACKUP_FAILED` / `RESTORE_FAILED` | 其余备份／恢复失败，不把未知 I/O 或数据库故障猜测为坏包 |

恢复终态另有 `restore_outcome`，与任务成功／失败及重启要求分别解释：

| 值 | 数据库结果 |
| --- | --- |
| `not_started` | 尚未执行数据库恢复修改 |
| `rolled_back` | 已确认本轮恢复事务回滚成功 |
| `committed` | 已确认数据库提交；若任务失败，失败发生在后续收尾 |
| `uncertain` | 提交或回滚结果无法确认，需要核验数据库 |

运行中不使用该字段宣称最终结果；非恢复任务为空。结果未确认时保持未知，不因 `failed` 猜测已回滚。结果只保存在本轮进程内，不新增跨重启操作历史。请求包络及错误分类见 [公共响应契约](../reference/api-response.md)。

恢复启动响应还向发起客户端交付本轮随机 `restore_receipt`。客户端只在内存中保存它，通过 `X-Restore-Receipt` 读取该轮状态，并可在恢复结束后请求重启。恢复清空登录会话后，发起页面仍可读取结果。`restart_required=true` 表示服务保持维护状态，需要重启；它与 `completed`／`failed` 独立，不能据此推断恢复成功。查询失败保留已有进度并允许重试，不自动刷新页面丢失凭据。

恢复终态页面在 `restart_supported=true` 时提供“重启服务”，由用户主动调用 `POST /api/backup/restart`。接口只接受本轮有效回执及可信来源，要求恢复已明确成功或失败且需要重启；重复请求不重复执行。`restart_requested` 仅表示重启请求已接受，原恢复结果不被改写。准备重启失败时保留维护状态和结果，允许重试。手动重启后可点击“检查服务状态”，该按钮只查询服务是否恢复，不重启或直接刷新页面；仍处于维护状态时继续保留结果。旧回执返回 `401` 与 `RESTORE_RECEIPT_INVALID` 后，还须确认会话状态接口正常响应，才引导重新登录。服务上线本身不证明数据库恢复成功。不支持的环境保留手动重启提示，支持范围见[恢复后重启应用](deployment.md#恢复后重启应用)。

备份在文件写入、ZIP 收尾和完成记录保存全部成功后才进入 `completed`；目录创建、数据库操作、清理、文件读写、压缩等已捕获失败进入 `failed`。进程中断可能来不及保存终态，启动时在后台任务和 Cron 之前将遗留的 `pending`、`running` 收敛为 `unconfirmed`（结果未记录），不补造成功、失败或完成时间。压缩或发布失败时清理本轮临时文件，已有同名 ZIP 始终保留。失败说明不包含内部路径或数据库细节，具体原因记录在服务日志中。备份和恢复的失败均不能仅靠 `is_running=false` 或 `count=total` 判为成功。

备份记录的任务状态与当前文件状态分别展示。文件已缺失或无法确认可用时，不提供恢复和下载；文件存在不等于归档有效，也不把 `unconfirmed` 改为成功。列表读取只检查文件元数据，不修订任务状态或逐个解压校验。

前端仅对明确的 `completed` 提示完成。连接旧后端时，仍在运行的任务继续查询；停止后若有 `error_msg` 则提示失败，否则提示结果尚未确认，停止查询并请用户核验记录和日志，不补猜成功。

## 恢复与风险边界

恢复只接受 ZIP，兼容 Store 和 Deflate 条目；可使用已有备份记录、当前实例备份目录内的文件或上传文件。服务器文件列表使用专用 `GET /api/backup/files`，只读取实际备份目录根层普通 ZIP 的名称、大小、修改时间，不递归临时目录，不接受符号链接，也不读取清单、解压或计算全文件校验和。列表耗时主要随文件数量和存储元数据访问延迟增长，不随 ZIP 总字节数逐个扫描；“文件存在”不承诺可恢复。接口参数见 [备份文件与恢复请求](../engineering/request-validation.md#备份文件与恢复请求)。导出、上传与恢复遵守同一资源边界：

| 对象 | 上限 |
| --- | --- |
| ZIP 文件 | 1 GiB（1,073,741,824 字节） |
| 总展开内容 | 16 GiB |
| 单条 JSON 记录 | 64 MiB，包含解码边界间的空白；支持已有 17 MiB 大记录 |
| `manifest.json` | 8 MiB |
| ZIP 条目 | 4,096 个，包含目录 |
| ZIP 目录解析读取预算 | 8 MiB；这是读取预算，不是 Go ZIP 解析器的内存上限 |

上传在 multipart 解析前限制整个请求，允许文件上限之外最多 1 MiB 封装开销，并再次限制实际文件大小；超限返回 HTTP `413` 和顶层 `error_code=BACKUP_ARCHIVE_LIMIT`，清理暂存内容。解包前检查全部条目的路径、重复和文件／目录碰撞，拒绝符号链接等特殊文件；解包时再次限制实际读取量，不只相信 ZIP 声明大小。新格式只允许根目录清单、声明的表文件和必要目录；嵌套或大小写不符的清单直接拒绝，不能降级走旧包路径。完全无清单的旧包保留原表和一层包装目录兼容规则，但同样受资源和路径限制。

上传先保存到私有临时文件，完整预检通过后，以唯一名称、不覆盖已有文件的方式发布到正式备份目录，再进入数据库恢复。发布前的失败清理暂存文件；发布成功后，即使维护或数据库恢复失败也保留正式 ZIP。再次恢复可从服务器备份列表选择，无需重新上传。首轮上传复用当前私有文件已完成的预检计划；每次重新发起恢复都完整校验本次所选归档，不能把列表读取或上次校验结果当作有效性保证。不会在启动或后台批量校验所有历史 ZIP。

解压后先验证完整清单、版本、表／列、每行类型、行数和校验和，再进入维护。新格式接受当前 schema `75`，以及明确支持的 schema `67`、`68`、`69`、`70`、`71`、`72`、`73`、`74` 升级（旧格式数据在恢复计划中通过 `schema_v74_compat.go` 转换映射到 `v75` 模型并写入 `migrator.schema_version = 75`）；旧版本仍按其完整表／列集合校验，不能借升级放宽缺失字段检查。支持 SQLite ↔ PostgreSQL 双向恢复；数据库不是任意第三方结构的通用转换工具。精确版本边界见 [逻辑备份的数据契约](../reference/database-schema.md#逻辑备份的数据契约)。

恢复先永久关闭新的 HTTP 业务准入，撤销预加载与实时事件，再关闭 Telegram 控制准入并排空已进入的命令，随后停止接收设置命令，等待已接受的刮削／代理／线程及两端媒体配置命令完成提交和本地应用。这一步在普通 SQL 准入仍开放时完成，避免已提交配置的应用被维护门禁截断。提交前取消仍可退出；已提交命令保留 HTTP 许可直到发布和应用结束。

随后数据库连接层拒绝新的普通 SQL，等待已有语句、结果集和事务退出，再排空此前已接受的普通 HTTP handler。之后等待媒体刷新、收件、通知、传输队列和其他后台真正退出，不让已结束详情请求的后台脱离维护生命周期。控制、设置、SQL、HTTP 与后台排空共用本次维护的 30 秒总预算，不按服务重置期限。控制或设置排空失败、后续停止超时都保留 HTTP／SQL 门禁并拒绝恢复，不重新开放持有旧配置的服务；恢复只使用持有维护许可的事务连接。该边界保护当前实例，不能协调另一个进程或外部 SQL 客户端，恢复前应停止所有共享数据库的其他写入方，并安排好网盘／文件操作的维护窗口。

HTTP 准入门禁在正常请求结束时只减少在途计数；进入恢复维护后才发送排空通知，避免普通请求逐次创建通知通道。恢复仍须等到最后一个持有许可的请求结束，重复释放同一许可不重复计数，也不提前放行恢复。

Emby WebSocket 在完成本地鉴权并成功升级后释放数据库请求许可，连接仍保留原会话至关闭，因此正常长连接不阻塞数据库恢复。普通 HTTP 流及可能访问数据库的辅助工作仍按实际执行寿命排空；最终停止仍关闭 WebSocket 并等待会话退出。

删除待恢复旧表（及目标库残留的 `v74` 旧表名）、重建其结构、按依赖导入显式列值、清空浏览器会话、建立外键及必要索引、重建派生索引和重置序列都在同一个事务中完成，任一步失败回滚。`backup_records`（以及未升级清理前的兼容保护规则下的 `backup_record`）保留目标实例现有表和历史，不参与删除、重建、导入或序列重置；归档中的该表仍完整校验，不能通过忽略应用来跳过损坏内容。来源备份历史不会迁入，已清理的来源记录与快照中的运行记录也不会重新出现。`backup_configs` 与其他业务数据正常恢复，重启后采用归档中的备份策略。批量导入通过 `CreateInBatches` 按目标库参数上限动态分批（上限 500 行，SQLite 按 999 绑定参数 ÷ 列数、PostgreSQL 按 60,000 绑定参数 ÷ 列数），经由 `normalizeRestoreRow` 对齐完整列集合并以 `SkipHooks: true`、`SkipDefaultTransaction: true` 写入。

恢复不通过模型创建钩子或默认值替换 `false`、`0`、空字符串或 `NULL`，也不调用会取消重复传输任务的去重修复。冲突数据会使整轮失败。清空 `user_sessions` 与恢复数据一起提交，旧包中的会话文件始终忽略；上传续传表不在此排除范围内。

两端媒体派生索引按原收件、状态和不可变证据的媒体类型重建，不导入归档中的派生行。导入或重建失败时，旧数据库和旧索引一起回滚保留；不会把新旧数据混合后发布。字段和核验规则见[观察存储约定](../reference/database-schema.md#media_server_webhook_recordsmedia_server_webhook_targets)。恢复和清库仍使进程内同步位置缓存失效。

无清单的旧包（`v1` 兼容路径）要求可识别的数据库版本，支持版本 `66`–`74` 的显式适配升级至 `v75`；更旧版本需先在适用程序中升级并重新备份。66 → 67 只放宽文本列，67 → 68 初始化空根资料，并为本次恢复的 Emby 配置行初始化空路径映射；归档未包含 Emby 配置时保留目标配置。66、67 的升级适配不补造历史来源、读取时间或目录权限，也不沿用目标库的新根资料。66–68 补空飞牛配置，清除目标原有的飞牛启用状态；69 及以上恢复归档中的飞牛配置。69 及以前的旧包包含设置表时补预加载为关闭，未包含设置表的部分恢复保留目标设置；70 及以上保留开关原值。旧身份关联按同一归档的媒体记录转换，不能借目标库解释；旧部分恢复包含关联表时须同时提供媒体表。

低于 schema 71 的受支持旧归档实际包含 Emby 配置表时，本次恢复的 Emby 行总开关与媒体通知开启，其他字段保留；同时恢复一份默认关闭、空连接的 Jellyfin 配置。旧部分包未包含 Emby 配置表时，不附加 Jellyfin 恢复范围，也不改变目标 Jellyfin；只恢复媒体表不重新解释旧连接。schema 71 及以上保存的两端显式零值仍按原值恢复，不因模型默认值改为开启，并从 `v74` 映射迁入 `media_server_configs`；精确字段与版本边界见 [备份数据契约](../reference/database-schema.md#逻辑备份的数据契约)。

当前格式的数据库归档只保存飞牛反代开关、上游地址和映射，不含固定 HTTP／HTTPS 端口、进程来源缓存、证书或 STRM 文件。`fnos_proxy_configs`（原 `fnos_proxy_config`）在早期 `v67–v74` 归档中可能残留历史 `listen_port`、`https_enabled`、`https_port`（由 `retiredV74LogicalColumns` 兼容），当前 `v75` 结构已物理清理，新备份不再包含。恢复完成仍需重启，再核对目录挂载、权限、固定端口与主站证书；目标缺任一证书文件时只提供 HTTP，HTTPS 错误不停止 HTTP。普通设置保存虽可立即应用，仍遵守恢复维护门禁，不能代替恢复后重启，也不在恢复完成后继续使用旧缓存提供接管。

旧包缺少的无依赖表可保持现状，缺少将被替换父表的关联表则拒绝，避免混用新旧身份。当前 schema 的无清单部分归档若替换账号、同步目录或文件账本，而目标已存在根资料表，则必须包含根资料，不能借用目标库的旧链。这项依赖目标结构的检查在维护后的恢复事务内再次执行，防止预检后新增关联表使判断失效。无关的部分恢复仍保留目标根资料。旧程序未导出的字段无法凭空补回；API Key 缺少哈希、已启用两步验证却缺少密钥的包会在预检时拒绝。旧包的兼容导入不等同于新格式的完整性保证。

旧包中的同步扫描结果 `scan_result` 按 JSON 对象读取，恢复为数据库中的一层 JSON 文本；空对象仍是有效结果，`null` 或省略该字段时保留为 SQL `NULL`。

文本不会静默截断或替换非法字节。仍有业务长度约束的列会在导入前校验，超长或不能跨引擎表示的文本会报告表、行、列；不记录敏感字段内容。整数直接按整数编解码，不经过浮点数。Unix 秒保持原值；`v75` 起全部 7 张通知表已统一使用 `int64` Unix 秒，导入包含 `time.Time` 的 `v67–v74` 历史通知归档时统一按 UTC、微秒四舍五入后转入（SQLite 纳秒尾数不在跨引擎精度保证内）。

一旦进入维护，无论事务成功还是失败，当前进程都保持维护状态直到重启，防止旧协程在恢复后回写。登录和会话查询同样返回 HTTP `503` 与 `DATABASE_MAINTENANCE`，前端提示等待恢复完成并重启服务，普通页面刷新不能解除维护。完整预检失败则不进入维护。正常导入失败会整体回滚；如果数据库连接在提交或回滚时异常，应根据日志核验最终结果。页面只有明确的 `completed` 才显示恢复完成，并保留成功或失败结果，由用户选择何时重启。重启会重新加载配置、缓存和持久任务。它是数据库全量逻辑恢复，不提供增量备份、时间点恢复或外部文件回滚。
