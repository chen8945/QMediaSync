# 数据库运维

> 职责：说明数据库引擎、初始化与迁移门禁、修复、清库（`delete-all-table`）、历史数据留存清理、备份与恢复维护的运行维护契约。
>
> 权威范围：本文档是数据库运维边界、历史留存清理策略与 `delete-all-table` 的唯一权威；54 张持久化表结构、时间字段规范、`v35→v75` 迁移历史与逻辑备份数据契约见 [数据库 schema 与迁移](../reference/database-schema.md)。
>
> 修改时机：修改数据库连接池、SQLite/PG 方言、启动初始化与版本门禁、修复/清库/留存清理接口或备份恢复维护门禁时必须更新本文档。
>
> 相关代码：`backend/internal/db/`、`backend/internal/db/{database,sqlite}/`、`backend/internal/database/{cleanup,migration}/`、`backend/internal/backup/`、`backend/internal/models/{backup,migrator,sync}.go`、`backend/internal/config/settings/runtime.go`、`backend/internal/cloud/browser/cache.go`、`backend/internal/web/controllers/{backup,database_cleanup,maintenance,system}.go`、`backend/internal/scheduler/cron/synccron.go`。

## 引擎与初始化

QMediaSync 支持 SQLite 与 PostgreSQL（默认 PostgreSQL；程序二进制与 Docker 镜像均不自带或启动 PostgreSQL 服务）。引导配置仅通过 `config/config.yaml` 管理；首次向导、默认端口与参数见 [配置、密钥与日志](configuration.md)。

| 引擎 | 驱动与连接池契约 | 关键运维边界 |
| --- | --- | --- |
| **SQLite** | 纯 Go `modernc.org/sqlite` + 内置方言 `internal/db/sqlite`（已移除 `glebarez/go-sqlite`） | `sqlite.NormalizeDSN` 保留 `file:` 编码并补默认 `_time_format=sqlite` 与 `_pragma=busy_timeout(5000)`；主连接 `InitSqlite3` 设 `WAL`、`synchronous=NORMAL`、`busy_timeout=10000`；新建文件库预设 `0600`。**业务连接池固定单连接（`MaxOpenConns=1`/`MaxIdleConns=1`）**，故写事务内禁止通过全局 `db.Db` 发新查询（须用 `tx` 防死锁）。`sync_files` 批量更新按 `32` 行 `CASE WHEN` 提交；初始化执行 `PRAGMA optimize=0x10002`。 |
| **PostgreSQL** | 统一 `pgx` `database/sql` 驱动（覆盖启动、建库、探测与管理员恢复） | 连接池按 `config.yaml` 的 `maxOpenConns`/`maxIdleConns`（默认 `25`）配置；`BuildPostgresDSN` 显式启用 `default_query_exec_mode=cache_statement` 与 `statement_cache_capacity=512`（每物理连接 LRU 缓存预编译语句，GORM 保持 `PrepareStmt: false` 避免全局 `PreparedStmtDB` 锁竞争与 DDL／恢复重建表后 `0A000` 计划缓存失效）；`sync_files` 批量更新使用 `FROM unnest(...)`（每批 `≤ 256` 行）。 |

双库均开启 GORM `SkipDefaultTransaction: true`。SQL 日志忽略 `ErrRecordNotFound`，查询错误链匹配 `context.Canceled` 且调用方上下文也已取消时，跳过该次 SQL 诊断。真实 SQL 错误、超时和 `>200ms` 慢查询仍按日志规则记录。`OpenMaintenanceSQL` 预建连接器并按需懒初始化维护等待通道，常态零额外通道／闭包分配并支持 `db.UnwrapDriverConn` 透传原生连接。

- **首次初始化（`InitDB()`）**：仅当 `models.AllTables` 注册的全部 54 张表及遗留 `v74` 旧表名均不存在时，在一个事务内建表、建索引、初始化默认设置／分类／`media_server_configs`（`backup_configs` 由 `models.GetOrCreateBackupConfig()` 按需懒初始化）并写 `migrator.schema_version = 75`（失败整体回滚并停机；缺少版本表或版本异常拒绝猜测修复）。
- **启动迁移（`migration.Migrate()`）**：
  - `schema_version > 75`：拒绝启动。
  - `schema_version < 74`（低于 `MinSupportedOnlineUpgradeVersion`）：**拒绝直接在线升级**，须经最后一个 `v74` 过渡版本升级或经 `v67–v74` 逻辑备份在新 `v75` 库恢复。
  - `schema_version == 74`：单事务原子升级 `74 → 75`（18 表重命名、双端媒体合并、新增 `strm_webhook_requests`、清理 8 个死列、既有 53 表 166 个旧时间戳列含 `notification_*` 转 **UTC Unix 毫秒 `int64`** 并做溢出前校验、5 个视频/日志大小阈值列转精确字节并校验溢出、`backup_records.duration_ms` 毫秒耗时、`upload_sessions.local_signature` 与 Emby 冻结证据/身份摘要同步升级、Class A YAML 及 `custom-js/`/`custom-css/` 入库与索引重建，提交后尽力将 `config.yaml` 收敛为 `0600` 最小引导格式）。
- **启动顺序与离线恢复**：队列／数据库初始化后先恢复两端 Webhook 工作与共享管理器分支再开放 HTTP 与托盘（失败释放资源非零退出）。离线管理员恢复使用独立已有数据库连接（SQLite `mode=rw`，PG 单连接），严格校验 `schema_version == 75` 与 `users.password_hash` 后单事务提交；恢复前须停掉包含不支持 `.qmediasync.lock` 的旧版本在内的所有实例，且**严禁手动删除正在使用的 `.qmediasync.lock`**，契约见 [本地管理员恢复](../architecture/authentication-sessions.md#本地管理员恢复)。

## 旧内嵌数据库

当前版本已彻底移除内嵌 PostgreSQL 及旧版 `backups/migrate.zip` 自动迁移链路。以下遗留状态在启动与恢复阶段直接拒绝：

- 配置显式指定 `postgresType: embedded`、未知引擎或未知 PG 模式（旧 SQLite 中未使用的该字段不影响连接）；
- 配置目录下存在 `backups/migrate.zip`（不自动导入也不删除）；
- 缺少主配置但存在 `config/postgres`（拒绝进入首次向导以防覆盖旧库）。

从旧内嵌 PG 迁移须先使用过渡版本导出至外部 PostgreSQL，核验账号／API Key／TOTP／业务数据完整后再升级当前版本（或再导出当前逻辑备份切至 SQLite）。程序不自动删除遗留 `config/postgres` 目录。

## 修复与清库

- **结构与索引修复（`POST /api/database/repair` 与每日 `04:00` 维护）**：校验 `schema_version == 75` 后补齐 `AllTables` 结构与查询／去重索引，从原始 `media_server_{webhook_records,item_states,item_evidences}` 重建 `media_server_observed_evidence_indices` 与 `media_server_item_memberships` 派生索引，并在表锁事务内按高水位修复 PG 主键序列（不恢复丢失业务数据、不修物理损坏）。去重修复会补齐摘要并取消冲突的重复活跃传输任务。
- **全库清空（`POST /api/database/delete-all-table`，唯一契约）**：仅限浏览器登录会话访问（API Key 返回 `403 / FORBIDDEN`），执行不可逆排空与维护门禁流程：
  1. 检查 `db.IsMaintenance` 与进程内防重入原子开关（并发或已维护返回 `503 / DATABASE_MAINTENANCE`、`Retry-After: 30`、`data.restart_required: true`）。
  2. 基于 `context.WithoutCancel` 创建 `30s` 排空上下文，依次调用 `backup.StopBackgroundTasks`、`configsettings.StopSettingsRuntime` 与 `configsettings.StopMediaLibrarySettingsRuntime` 停止后台调度、队列、预加载与设置写入。
  3. 通过 `db.BeginMaintenance` 锁存独占维护门禁并按 `models.AllTables` 顺序删表（排空或等待 DB 超时不删表但保持维护门禁）。
  4. 收尾统一停止保活并就地重置运行态（`configruntime.Reset()`、`db.Cache.Clear()`、`configsettings.ResetRuntimeSettingsState()`、`browser.ResetCache()`、`realtime.GlobalLifecycle.Shutdown()`）及清除浏览器会话 Cookie，返回 `restart_required: true` 要求重启重新初始化。

### 历史数据自动留存与手动清理

系统通过 `backend/internal/database/cleanup`（`DefaultCleanupService`）结合 `db.AcquireOperation` 维护门禁统一管理历史记录留存（全部清理水位均按 **UTC Unix 毫秒 `int64`** 计算与比对；业务删除同步／刮削目录及队列清理另同事务级联关联记录）：

1. **每日 `04:00` 自动清理（`CleanupService.RunScheduled`）**：`RepairDatabase` 完成后全选 5 类开关清理过期终态记录（不自动高开销 `VACUUM`；SQLite 额外执行轻量 `PRAGMA wal_checkpoint(TRUNCATE)` 与 `PRAGMA optimize`）：

| 分类开关 | 覆盖表 | 保留窗口 | 安全边界（绝不删除） |
| --- | --- | --- | --- |
| `clean_sync_and_transfer` | `syncs`、同步日志 | **7 天** | 与每日 `00:00` `ClearExpiredSyncRecordsContext(cronCtx, 7)` 统一按 `created_at` 判期（透传上下文支持停机与维护排空取消），仅删终态（`2–6`）且 `ledger_status` 非 `pending`/`running`；`00:00` 任务附带扫描清理孤儿 `sync_*.log` |
| `clean_sync_and_transfer` | `download_tasks` | **7 天** | 按 `ended_at`（回退 `created_at`），仅删终态，保留 `pending`/`downloading` |
| `clean_sync_and_transfer` | `upload_tasks`、`upload_sessions` | **7 天** | 按 `ended_at`（回退 `created_at`），仅删终态并级联清理 `upload_sessions`；保留活跃／待收尾任务、已完成且非 `skipped_after_rapid_wait` 的 `source_cleanup_status='pending'` 及仍被待入队／活跃 STRM 任务引用的记录（手动清空已完成与失败队列复用同等保护） |
| `clean_sync_and_transfer` | `strm_generation_tasks` | **14 天** | 仅删终态且无活跃父子任务、无未决目录监控依赖及不关联已完成且非 `skipped_after_rapid_wait` 的 `source_cleanup_status='pending'` 上传任务 |
| `clean_sync_and_transfer` | `strm_webhook_requests` | **14 天** | 按 `updated_at`（回退 `created_at`），仅删过期且 `parent_task_id` 与 `task_ids_json` 关联任务均不在活跃态（`pending`/`running`/`finalizing`/`waiting_children`）的记录 |
| `clean_sync_and_transfer` | `directory_upload_processed_files` | **30 天** | 清理过期 `failed`、无活跃引用过期 `pending_replace`、本地源文件已消失的成功终态及孤儿项 |
| `clean_media_server_history` | `media_server_webhook_records`／`targets`／`observed_evidence_indices` | **30 天** | 仅删终态（`done`/`unresolved`）收件及级联／孤儿行 |
| `clean_media_server_history` | `media_server_refresh_tasks` | **7 天** | 仅删 `item:*` 终态，保留所有 `library:*` 媒体库刷新与活跃任务 |
| `clean_media_server_history` | `media_server_item_states`、`media_server_item_memberships` | **30 天** | 仅删超 30 天且无现存条目／索引／保留 Webhook 引用的 `deleted=true` 墓碑及级联成员行 |
| `clean_media_server_history` | `media_server_item_evidences` | **7 天** | 仅删超 7 天且无任何状态／成员／索引／保留 Webhook 引用的旧快照 |
| `clean_sessions_and_temp` | `user_sessions` / `sync_path_idempotency_records` / `directory_operations` | **7 天** | 清理已撤销或过期会话、过期幂等键及终态（`completed`/`failed`）目录操作（不删 `pending`/`running`） |
| `clean_scrape_records` | `scrape_media_files`、`media`、`media_seasons`、`media_episodes` | **30 天** | 仅删 `renamed`/`ignore` 记录，再在候选范围内严格零引用且满足 30 天清理孤儿媒体层级 |
| `clean_failed_backups` | `backup_records` | **30 天** | 仅删 `failed`/`cancelled`/`unconfirmed` 记录，不删 `completed` 及磁盘 ZIP |

2. **手动清理与空间整理（`POST /api/database/cleanup`）**：接受上述 5 开关及 `compact_database`（全空返回 `400 / INVALID_REQUEST`）。受单飞互斥与 `db.AcquireOperation` 保护（维护期返回 `503 / DATABASE_MAINTENANCE`，并发冲突返回 `409 / CLEANUP_IN_PROGRESS`）。`compact_database=true` 时 SQLite 在事务外顺序执行 `PRAGMA wal_checkpoint(TRUNCATE)`、`PRAGMA optimize` 与 `VACUUM`；PostgreSQL 执行 `ANALYZE`。
3. **每小时请求统计留存清理（`request_stats`）**：`internal/scheduler/cron/synccron.go` 每小时按 UTC Unix 毫秒水位调用 `models.CleanOldRequestStatsByHours(168)` 清理超过 **7 天**的 115 接口请求统计记录（与 `syncs`/`download_tasks`/`upload_tasks` 7 天留存对齐），为 `GET /api/115/stats/daily` 7 日统计与 `GET /api/115/queue/stats` 留存窗口内最近限流时间（`last_throttle_time`，UTC Unix 毫秒）提供底层数据边界。

## 备份

备份策略持久化在 `backup_configs`（默认关闭、Cron `0 3 * * *`、保留 `7` 天 / 最多 `10` 份），保存即重建 Cron（不中断在途备份；手动与定时不并行）。

- **存储与逻辑格式 v2**：备份文件固定写入 `ConfigDir/backups/backup_<manual|auto>_<时间>.zip`（Deflate 压缩，根目录 `manifest.json` + `tables/<模型名>.json` JSON Lines）。按 `models.AllTables` 持久化列导出（含 `json:"-"` 凭据，排除 `gorm:"-"`、`user_sessions`、`media_server_observed_evidence_indices`、`media_server_item_memberships` 与 `directory_operations`），导出在单一致读事务快照完成（PG 用 `REPEATABLE READ`；SQLite 用独立短生命周期只读 WAL 连接避免占锁业务单连接，仍受维护门禁约束）。
- **权限、原子发布与启动清扫**：受管目录及临时文件在 Unix 设 `0700`/`0600` 并拒绝符号链接；先写临时文件同步关闭后不覆盖原子重命名发布。进程启动时在实例锁内清理命名遗留临时文件（不删正式 ZIP 或猜测未知目录）。
- **保留策略与删除边界**：每次新备份导出前先按保留策略清理多余的 `completed` 本地记录与对应当前目录根层普通 ZIP（天数与 `N-1` 上限独立触发，按创建与 ID 倒序保留，但导出前强制至少保留最新 1 份 `completed` 备份以防 `max_count=1` 或全量过期时导出失败导致备份归零；新备份发布并落库为 `completed` 后再按准确 `max_count`/天数清理被取代的旧份）；手动删除 `backup_records` 与自动留存共护栏：历史路径不属于当前备份目录时仅删记录、不碰磁盘文件，也不按同名去删当前目录文件；当前目录内的嵌套路径、非 ZIP、符号链接或非普通文件拒删并保留记录；解除关联或手工复制的 ZIP 不受自动清理管理。
- **密钥与配置分离**：ZIP **绝不包含** `config/` 与 `encryption.key`；跨机迁移须在启动前先就位原 `encryption.key`（恢复预检校验非空 TOTP 密文能否被已加载密钥解密，失败即在改库前报 `RESTORE_KEY_MISMATCH`）。

## 备份和恢复状态

`POST /api/backup/create` 与 `POST /api/backup/restore`（及上传恢复）受理返回 `202`（冲突 `409`、缺失 `404`、I/O 故障 `500`）。`GET /api/backup/status`（`200`）返回 `status`（`idle`/`running`/`completed`/`failed`）、`elapsed_ms`（整数毫秒耗时）、`error_code`、`error_msg`（脱敏，不含 SQL/路径/凭据）与恢复终态 `restore_outcome`（`not_started` / `rolled_back` / `committed` / `uncertain`）。

- **启动收敛**：重启时将上次中断的 `pending`/`running` 备份记录收敛为 `unconfirmed`（不猜测完成结果）。
- **恢复回执（`X-Restore-Receipt`）**：恢复启动向发起端发放内存随机 `restore_receipt`，在会话清空后仍可查询进度并由 `restart_supported=true` 时触发 `POST /api/backup/restart`；`restart_required=true` 表示处于维护态需重启——**维护态下刷新浏览器不解除维护，且会丢失仅存内存的 `restore_receipt`**（手动重启后须确认旧回执返回 `401 / RESTORE_RECEIPT_INVALID` 且 `/api/session` 正常响应后引导重新登录，各平台重启机制见 [恢复后重启应用](deployment.md#恢复后重启应用)）。

| `error_code` | 含义 |
| --- | --- |
| `BACKUP_ARCHIVE_INVALID` | 归档损坏、缺失内容或违反文件／数据契约 |
| `BACKUP_ARCHIVE_UNSUPPORTED` | 归档格式、压缩方式或数据库版本不受支持 |
| `BACKUP_ARCHIVE_LIMIT` | ZIP 大小、展开体积、记录或目录条目超限 |
| `RESTORE_KEY_MISMATCH` | 当前 `encryption.key` 无法解密归档中的 TOTP 密文 |
| `BACKUP_FAILED` / `RESTORE_FAILED` | 其余 I/O 或数据库操作失败 |

## 恢复与风险边界

`GET /api/backup/files` 只读取当前 `backups/` 根层普通 ZIP 元数据（不递归、不跟随符号链接、不读正文）。导出、上传与恢复强制执行统一资源上限（上传在 multipart 解析前加最多 `1 MiB` 封装余量校验，超限返 `413 / BACKUP_ARCHIVE_LIMIT`）：

| 对象 | 硬性上限 |
| --- | --- |
| ZIP 文件 / 总展开体积 | `1 GiB`（1,073,741,824 字节）/ `16 GiB` |
| 单条 JSON 记录 / `manifest.json` | `64 MiB` / `8 MiB` |
| ZIP 条目数 / 目录解析读取预算 | `4,096` 项 / `8 MiB` |

- **格式兼容与双向互转**：支持格式 v2（`schema 75` 及 `v67–v74` 经 `adaptV74ToV75RestorePlan` 对称升级并校验秒/MiB 溢出边界）与无清单 v1（`schema 66–75`，由 `detectLegacyArchiveVersion` 探测），支持 SQLite ↔ PostgreSQL 双向恢复（严格按类型精确编解码，同步将旧秒级时间戳、MiB 阈值、`backup_records.duration_ms`、8 死列剔除、`upload_sessions.local_signature` 毫秒签名与 Emby 冻结证据／身份摘要对称升级至 v75 契约；拒绝越界文本与无哈希 API Key / 缺密钥 TOTP 残缺包；旧版本兼容列与字段规则统一见 [逻辑备份的数据契约](../reference/database-schema.md#逻辑备份的数据契约)）。新格式仅允许根目录 `manifest.json` 普通文件，嵌套或大小写不符清单直接拒绝、绝不降级走旧包路径。针对 `strm_webhook_requests`（第 54 张表）：恢复 `v66–v74` 旧归档时，当恢复计划替换了 `strm_generation_tasks`、`sync_paths`、`directory_upload_rules`、`accounts` 任一关联表或目标库尚未建表（空库恢复）时，按需追加空 `strm_webhook_requests` 表以清除目标库旧脏回执并建齐部分唯一索引 `idx_strm_webhook_requests_idem_hash`，其余无关局部旧备份恢复保留目标库现有合法回执；而 `v75` 无清单局部归档若替换上述 4 张关联表却缺少 `StrmWebhookRequest.json`，则在依赖检查阶段直接返回 `BACKUP_ARCHIVE_UNSUPPORTED` 拒绝。无清单旧包对目标库根资料表及 `strm_webhook_requests` 等依赖检查会在维护态恢复事务内再次执行，防止预检后并发写入改变约束；当旧版归档仅包含单侧 `emby_config` 或 `jellyfin_config`（需与目标库另一侧 `media_server_configs` 合并）时，保留维护前静态预检拦截坏包，并在 `beginRestoreMaintenance` 排空全部请求与后台任务后、`executeRestorePlan` 前基于维护期数据库重新执行一次 `prepareRestorePlan`，原子同步刷新合并配置与关联表键重写闭包，防止预检后的并发修改被旧快照覆盖。上传预检通过并原子发布后即保留该 ZIP（失败可从列表重选）。
- **30 秒维护排空序**：完整预检通过后按序执行：① 关闭新 HTTP 准入、撤销预加载与实时事件；② 停止 Telegram 控制并排空已进命令；③ 停止设置命令并等待已提交配置本地应用（此时普通 SQL 仍开放防截断应用）；④ 通过 `db.BeginMaintenance` 拒绝新普通 SQL 并等待已持语句退出、排空 HTTP handler（已升级 Emby WebSocket 在鉴权后已释放 DB 许可，不阻塞排空，停机再关闭）；⑤ 停止刷新协调器、Webhook worker、通知与传输队列等后台任务。**总预算固定 30 秒**，任一步超时均保持不可逆维护门禁并拒绝换库。
- **单事务恢复与派生重建**：恢复为**全量逻辑恢复**（不提供增量备份、PITR 时间点恢复或外部文件回滚）。在唯一维护事务内按 `AllTables` 删旧表（含残留 `v74` 旧名）、重建结构、写入规范化行、清空 `user_sessions`、按原始状态／证据重建派生索引并重置序列（`RepairSequencesTx` 将 PG 目标表合并为单条 `DO` 块加表锁并执行可回滚 `ALTER SEQUENCE ... RESTART`）；`backup_records` 保留目标实例现有历史不覆盖。PostgreSQL 恢复通过 `*sql.DB`、`gorm.GetDBConnector` 或 `Unwrap() gorm.ConnPool` 有界穿透连接池包装（最多 16 层），无法解包时保留兼容回退；恢复事务绑定专用 `*sql.Conn`，解包原生 `*pgx.Conn` 时局部设置 `SET LOCAL synchronous_commit = off`（仅作用于当前事务、失败全滚），重建表后调用 `pgxConn.DeallocateAll` 清理旧表 OID 语句描述缓存并优先按 `4096` 行走 `pgx.CopyFrom` 导入；无法解包原生 `pgx` 的 PG 回退路径与 SQLite 均使用 `CreateInBatches`（禁钩子；PG 受 `60000` 参数约束上限 `2000` 行，SQLite 受 `999` 参数约束上限 `500` 行）。进入维护后无论事务成败均保持 `503 / DATABASE_MAINTENANCE` 直到进程重启，防止旧协程回写；若提交或回滚阶段发生数据库连接异常，须结合应用日志核验最终状态。

## 不变量

- SQLite 业务连接池固定单连接（`MaxOpenConns=1`/`MaxIdleConns=1`），写事务内严禁经全局 `db.Db` 发起新查询；PostgreSQL 连接池保持 GORM `PrepareStmt: false` 并依赖驱动级 `cache_statement`。
- `schema_version` 高于 `75` 或低于 `74`、存在旧内嵌数据库状态（`postgresType: embedded`、`backups/migrate.zip`、无主配置但存在 `config/postgres`）时一律拒绝启动或自动迁移。
- 历史数据清理、全库清空与备份恢复均受独占维护门禁或 `db.AcquireOperation` 约束；所有留存水位与清理比较基于 UTC Unix 毫秒 `int64`，绝不误删活跃任务、未决源文件清理依赖或合法保留回执。
- 逻辑备份 ZIP 绝不打包 `config/` 或 `encryption.key`，预检须在改库前拦截密钥不匹配（`RESTORE_KEY_MISMATCH`）与资源超限；恢复进入维护态后无论事务成败均锁定 `503 / DATABASE_MAINTENANCE` 直至重启。

## 验证方式

- 按 [验证说明](../engineering/verification.md) 运行数据库、迁移、清理与备份恢复测试：`(cd backend && go test -race ./internal/db/... ./internal/database/... ./internal/backup ./internal/models)`；涉及 PostgreSQL 特性（`pgx.CopyFrom`、序列修复、跨引擎互转与并发单侧配置恢复）时在隔离测试实例设置 `QMS_TEST_POSTGRES_DSN` 运行 `-tags=integration` 套件。
