# 数据库 schema 与迁移

> 职责：说明数据库表、字段、索引、稳定存储值、时间策略和版本迁移语义。
>
> 权威范围：本文档维护 schema 和迁移兼容性；数据库引擎、修复、清库、备份和恢复操作见 [数据库运维](../operations/database.md)。
>
> 修改时机：修改模型、表、字段、索引、存储枚举、时间字段、迁移版本或备份依赖的 schema 时必须更新本文档。
>
> 相关代码：`backend/internal/models/`、`backend/internal/models/migrator.go`、`backend/internal/models/migrator_v75.go`、`backend/internal/models/migrator_restore.go`、`backend/internal/db/`、`backend/internal/db/sqlite/`、`backend/internal/notification/notification.go`、`frontend/src/utils/timeUtils.ts`。

## Schema 来源

数据库结构、默认数据和版本迁移由 `backend/internal/models/migrator.go`、`backend/internal/models/migrator_v75.go` 和 `backend/internal/models/migrator_restore.go` 统一处理：

- `AllTables` 注册了 schema 75 全量 53 张持久化表模型，建表、修复、备份和恢复共用该清单。
- `InitDB()` 负责首次启动时的全量初始化，并与 `74 → 75` 升级拥有等价的最终表结构、默认数据与索引。
- `Migrate()` 负责已有数据库的版本升级与启动索引补齐。
- `BatchCreateTable()` 负责按 `AllTables` 补齐缺失的表、字段和索引。
- `BatchRepairTableSeq()` / `RepairSequencesTx()` 负责 PostgreSQL 的主键序列修复。
- `RepairDatabase()` 在修复前校验版本元数据（要求 `migrator.schema_version == 75`）；逻辑恢复另用 `CreateRestoreSchema()` 与 `EnsureRestoreIndexes()` 只建结构和索引，不执行业务去重改写。

说明：

- 项目全部持久化业务表与 7 张 `notification_*` 通知表均使用 Unix 秒 `int64` 作为创建时间 / 更新时间（自 schema 75 起已消除 `internal/notification` 的 `time.Time` 例外）。
- 带 `gorm:"-"` 的字段不入库，只用于运行时组装、前端回传或关联对象。
- 备份使用同一注册模型的持久化列，不受 `json:"-"` 影响；新增表仍须加入 `AllTables`，普通新增持久字段完成迁移后自动参与新格式备份和恢复。新增特殊类型需有明确编解码支持，否则报错，不能默默遗漏。
- PostgreSQL 数据库名在首次配置和数据库自动创建时统一校验并作为 identifier 引用；名称不能为空、不能超过 63 字节、不能包含空白或控制字符。

## 时间字段策略

业务时间字段统一遵循以下规则：

- 数据库所有持久化业务表及通知表统一使用 Unix 秒 `int64`（例如 `created_at`、`updated_at`、`started_at`、`ended_at`、`expires_at`、`last_synced_at`）；仅跨版本导入 `v67–v74` 或无清单旧逻辑备份时，才在读取阶段把旧通知表 `time.Time` 按 UTC 微秒四舍五入转换为 `int64` Unix 秒。
- API 业务时间字段返回 Unix 秒，例如 `created_at`、`updated_at`、`started_at`、`ended_at`、`expired_at`、`last_sync_time`。
- 前端展示统一通过 `frontend/src/utils/timeUtils.ts` 格式化，并按浏览器本地时区显示。
- 日志时间保持日志原始格式，不纳入业务时间字段改造。日志可以继续保留毫秒或微秒精度，例如 `2026/06/29 10:44:49.138474 INFO ...`。
- 新增毫秒时间或耗时字段必须使用 `_ms` 后缀，例如 `event_time_ms`、`duration_ms`。
- 115 远端文件的业务“修改时间”统一使用列表 `upt` 或详情 `utime`；上传时间 `uppt` / `ptime` 仅在官方修改时间缺失或为零时作为兼容回退。

兼容规则：

- 版本信息接口保留旧 `date` 字符串一段时间。
- 新代码优先读取 Unix 秒字段，例如 `build_time`、`published_at`。
- 旧无时区字符串只作为兼容回退，不作为新接口标准。

## 迁移与初始化

### 首次启动

当 `migrator` 和其他注册业务表（含遗留 v74 旧表名）都不存在时，`InitDB()` 在同一个事务中依次执行：

1. 对 `AllTables` 全部 53 张表执行 `AutoMigrate`，并补齐运行时索引（`EnsureSyncFileLookupIndexes`、`EnsureEmbySyncFileLookupIndexes`、`EnsureEmbyMediaLookupIndexes`、`EnsureStrmGenerationQueueIndex`、`idx_accounts_*`、`idx_download_tasks_active_target`、`idx_upload_tasks_active_target`）。
2. 创建默认 v75 `settings` 记录（含全局线程、STRM 默认值、日志等级与轮转策略、`trusted_origins_json`、`trusted_proxies_json`、`auth_server`、`new_auth_server`、`baidupan_app_id`、`baidupan_api_qps`、`cache_size_bytes` 等）。
3. 创建默认刮削配置和默认分类。
4. 在 `media_server_configs` 创建默认 `emby` 和 `jellyfin` 记录，两端总开关 `enabled` 默认 `false`。
5. 最后写入当前版本号 `MaxVersionCode = 75`（`migrator.schema_version = 75`），并提交事务（SQLite 另执行尽力而为的 `PRAGMA optimize`）。

建表、索引、默认数据或版本写入任一步失败，都会回滚本次初始化，并将错误传到启动入口；提交成功后才记录初始化完成。SQLite 和 PostgreSQL 使用相同边界，排除故障后可重新启动并重试。事务内的辅助函数必须使用传入的事务连接，不能再次通过全局连接查询或写入。

这意味着空库首次启动时，不会逐个版本回放历史迁移，而是直接初始化到当前结构版本 `75`。首次启动不会创建默认管理员；管理员由启动日志中的初始化码在 Web 登录页显式创建。

### 已有数据库

当 `migrator` 表已存在时，`Migrate()` 会读取版本号（兼容从旧列 `version_code` 读取，v75 统一为 `schema_version`），并按以下在线升级基线处理：

- `schema_version > 75`：拒绝启动，提示升级程序版本。
- `schema_version < MinSupportedOnlineUpgradeVersion`（`74`）：拒绝直接在线升级至 v75，提示先升级至最后一个 v74 版本完成过渡，或使用 `v67–v74` 逻辑备份在全新 v75 数据库中恢复。
- `schema_version == 74`：执行单事务原子升级 `74 → 75`（`migrateV74ToV75`）；提交后尽力将旧 `config.yaml` 原子重写为 `0600` 最小引导格式并执行 SQLite `PRAGMA optimize`。
- `schema_version == 75`：执行 `ensureV75RuntimeIndexes` 检查并补齐缺失的运行时索引。

版本表必须恰有一条受支持的版本记录。已有业务表但缺少版本表，或版本记录为空、重复、非法时，启动和修复均返回错误；不能把这种状态当作空库，也不能填入猜测的版本号。

首次初始化与 `74 → 75` 升级均受单事务保护（PostgreSQL 与 SQLite 任一步失败全部回滚，不留半升级状态）；旧代码已留下 `migrator` 表的半初始化库不会自动重新执行空库初始化。

### 重点迁移历史（35+）

下表的“起始版本”对应迁移执行前的版本号（`74` 及之前为历史 `migrator.version_code`，`75` 起统一为 `migrator.schema_version`）。版本 `1` 到 `73` 为历史演进记录（支持在线升级前的最低起始版本现为 `74`；历史版本演进参考主线历史实现，早期备份恢复兼容另见下节）。

| 起始版本 | 目标版本 | 变更 |
| --- | --- | --- |
| 35 | 36 | `emby_config` 补齐媒体库选择字段，并清理重复或缺失的 `scrape_settings` 记录。 |
| 36 | 37 | `settings` 新增 `file_list_page_size`。 |
| 37 | 38 | `emby_config` 新增播放剧情简介和播放进度开关。 |
| 38 | 39 | 为已有通知渠道补齐 `playback_*` 和 `scrape_error` 规则。 |
| 39 | 40 | `account` 新增 `app_id_name`。 |
| 40 | 41 | `account` 新增 `auth_source_type` 和 `auth_provider`。 |
| 41 | 42 | `users` 补齐两步验证字段，`db_download_tasks` 和 `db_upload_tasks` 补齐队列重试字段。 |
| 42 | 43 | 新增 `emby_library_refresh_tasks` 表。 |
| 43 | 44 | 下载 / 上传任务的 `source` 从展示文案迁移为稳定存储值。 |
| 44 | 45 | 新增 `user_sessions` 表，用于浏览器登录会话撤销、CSRF 校验和登录设备管理。 |
| 45 | 46 | 通知渠道类型索引从唯一索引改为普通索引，并为已有渠道补齐缺失通知规则。 |
| 46 | 47 | `users` 新增 `singleton_key`，用唯一约束保证系统只存在一个登录用户。 |
| 47 | 48 | `settings` 和 `sync_paths` 的 `add_path` 旧值 `2` 迁移为新值 `3`，为“只添加文件名”路径模式让出枚举值。 |
| 48 | 49 | `db_download_tasks` 新增 `sync_path_id`，用于 Emby 刷新任务直接判断对应同步目录是否还有未完成下载。 |
| 49 | 50 | `emby_config` 新增 Emby 条目同步状态字段，`emby_media_items` 新增全量同步批次标记字段。 |
| 50 | 51 | `emby_config` 新增每日首次全量同步开关和最近成功同步模式字段。 |
| 51 | 52 | 新增 `upload_sessions`、`directory_upload_rules`、`strm_generation_tasks` 表，并为上传任务和设置补齐上传增强字段。 |
| 52 | 53 | `emby_library_refresh_tasks` 新增 item 级定向刷新目标和媒体库回退字段。 |
| 53 | 54 | `db_upload_tasks` 新增 `local_mtime`，用于记录目录监控源文件秒级 mtime。 |
| 54 | 55 | `directory_upload_rules` 新增 `upload_metadata`，用于控制目录监控是否上传元数据扩展名文件。 |
| 55 | 56 | `strm_generation_tasks` 新增 Webhook 元数据下载、Emby 刷新开关和父任务刷新目标统计字段。 |
| 56 | 57 | 新增 `directory_upload_processed_files` 表，`db_upload_tasks` 新增目录监控源文件 fingerprint 关联字段。 |
| 57 | 58 | `sync_paths` 新增 `directory_upload_enabled`，作为目录监控上传同步目录总开关，并按已有启用规则回填。 |
| 58 | 59 | `settings` 新增 115 直链缓存有效性检查开关和总超时。 |
| 59 | 60 | 新增 `sync_path_idempotency_records`，用于同步目录创建的幂等重试；`emby_library_refresh_tasks` 新增 `task_key` 用于任务去重，item 定向刷新任务的 `library_id` 回填为真实媒体库 ID 或为空。 |
| 60 | 61 | 分离上传、下载队列的远端完整路径、文件 ID、PickCode 与哈希；迁移隐藏下载执行定位字段，并删除上传任务旧的 `completed_remote_file_id`、`completed_pick_code` 列。为活跃上传任务及可可靠定位的活跃下载任务补齐部分唯一索引；下载键以范围和定位值的 SHA-256 摘要存储，避免将签名直链写入索引。旧 115 下载任务的 `remote_file_id` 先回填为 `remote_pick_code`；关联 `SyncFile` 只有提供非空 PickCode 时才能覆盖该值，部分迁移重试优先保留已写入的 `remote_pick_code`。 |
| 61 | 62 | 为 `account.name` 和 `account.user_id` 创建非空条件唯一索引；迁移前检查已有重复值，发现重复时保留数据、停留在旧版本并记录诊断信息，不静默改写账号关联。 |
| 62 | 63 | `settings` 和 `sync_paths` 新增 `exclude_name_regex`，以 JSON 字符串保存正则排除列表；旧记录初始化为空列表，原有 `exclude_name` 保持不变。 |
| 63 | 64 | `settings` 新增 `upload_threads`，默认 `1`，以及全局 `multi_playback_enabled`，默认 `0`；迁移重试保留已有值，仅补齐缺列和默认值。 |
| 64 | 65 | `syncs` 新增可空 `scan_result` 文本 JSON、可空 `ledger_status`、可空 `ledger_finished_at` 和 `ledger_error`，保存扫描结果与后台账本结果；`db_download_tasks` 新增 `replace_baseline` 和 `published_sha256`，保存元数据替换与重试所需信息；`strm_generation_tasks` 新增 `skip_reason` 和默认 `0` 的 `skipped_items`；`sync_files` 新增同目录查询索引，SQLite 另增同步目录与文件 ID 的查询索引；`strm_generation_tasks` 的等待与收尾任务新增匹配领取顺序的部分表达式索引。迁移失败后可重试，保留已有字段值，历史结果和终点不推算。 |
| 65 | 66 | Emby 媒体项新增分段／版本成员、快照 ID 和代际，关联新增来源 ID 与快照 ID；新增单实例索引版本、条目状态、含 `sidecars_json` 的不可变证据、`emby_webhook_records` 持久收件、`emby_webhook_targets` 逐文件结果和 `emby_observed_evidence_indices` 观察范围索引表。全部表／字段变更和版本推进在同一事务内完成，任一步失败均回滚并保留版本 65，可修复原因后重试。保留原媒体和关联数据，不从旧索引或当前同名文件推断历史删除身份。 |
| 66 | 67 | 将没有业务长度上限的第三方文本改为 `text`：`account` 的 `token`、`refresh_token`、`username`、`password`、`base_url`、`token_failed_reason`，`emby_config` 的 `emby_url`、`emby_api_key`、`sync_cron`，`request_stats.url`，以及 `emby_library_refresh_tasks` 的 `library_name`、`fallback_library_name`。保留值、空值和默认值，类型调整与版本推进一并提交；失败保留版本 66。 |
| 67 | 68 | 新增每同步根一份的 `sync_root_evidences`，以及 `emby_config.path_mappings_json`，默认 `[]`；为 `sync_files.file_name` 补齐非唯一查询索引，SQLite 另增三个旁车／目录查询索引和两个 Emby 分段／版本成员索引。建表、加列、建索引及版本推进在一个事务内完成；失败保留版本 67，重试保留既有值。不从当前文件或旧通知伪造根链、账号线索、历史映射或网盘读取时间。 |
| 68 | 69 | 新增独立单实例配置表 `fnos_proxy_config`，仅保存启用开关、飞牛上游和 STRM 根映射；固定 HTTP／HTTPS 端口不入库。建表和版本推进在同一事务中完成，失败保留版本 68；不插入默认启用记录，不改写原 Emby、账号、同步目录或 STRM。 |
| 69 | 70 | `settings` 新增全局 `strm_preload_enabled`，默认 `0`，旧 NULL 补 `0`；加列、回填和版本推进同事务，失败保留版本 69。重试保留已有非 NULL 值，不新增预加载表、目录覆盖或逐心跳记录。 |
| 70 | 71 | `emby_media_sync_files.emby_item_id` 转为真实远端字符串 ID；补两端总开关、独立 `jellyfin_config`、业务共表 `media_server_type` 及复合索引，刷新／提取保存原服务器身份。旧行归属 Emby，已有 Emby 配置总开关和媒体通知开启，其他值保留；Jellyfin 默认关闭且不继承连接。按旧 `item_id_int` 转换关联，孤儿保留精确十进制值，身份冲突回滚。已有表只补本版必要字段并重建必要索引，缺表才建表；DDL、转换、索引和版本同事务，保留旧列 NULL／默认／约束、主键、序列及冻结 JSON，不调用媒体服务器。 |
| 71 | 72 | `syncs` 新增可空的网盘阶段、本地阶段、生成和总耗时毫秒字段。缺表时创建同步记录表，已有表仅补这四列；结构变更与版本推进在同一事务提交，失败可重试，保留已有值；历史记录不补算毫秒精度。 |
| 72 | 73 | `strm_generation_tasks.remote_paths_str` 与 `sync_paths.root_paths_str` 默认空字符串，分别保存特殊 115 任务的父链与特殊同步根的原始组件；活跃上传索引改用真实目标身份，Windows 补本地路径大小写等价查询索引。加列、索引重建和版本推进一并提交，历史任务不补查、不批量回填。 |
| 73 | 74 | 新增 `directory_operations`，持久保存目录操作的待办、幂等键摘要、提交检查点及最终结果；建表与版本推进在同一事务完成。 |
| 74 | 75 | 单事务原子升级：重命名 18 张表（`account`→`accounts`、`backup_config`→`backup_configs`、`backup_record`→`backup_records`、`fnos_proxy_config`→`fnos_proxy_configs`、`db_download_tasks`→`download_tasks`、`db_upload_tasks`→`upload_tasks` 及 12 张 `emby_*`→`media_server_*`）；合并 `emby_config` 与 `jellyfin_config` 为 `media_server_configs`；事务外扫描旧 `config.yaml` Class A 字段及磁盘 `custom-js/`、`custom-css/`，事务内迁入 `settings` 与 `media_server_configs`（`proxy_options_json`、`custom_assets_json`），提交后再尽力原子重写 `0600` 最小引导 YAML；`migrator.version_code`→`schema_version`、`users.password`→`password_hash`、`api_keys.is_active`→`enabled`；物理删除各表历史废弃列（`settings` 废弃通知/Emby/百度旧列、`sync_paths.baidu_sync_method`/`directory_upload_enabled`、`sync_files` 冗余 provider 列、`backup_configs` 旧列、`fnos_proxy_configs` 端口列、`media_server_items.emby_data` 等）并重整 `sync_files` 4-provider 独立列；`directory_upload_rules.sync_path_id` 改为可空并补齐独立字段，回填 `upload_tasks.directory_upload_rule_id` 及 `strm_generation_tasks.directory_upload_rule_id` / `request_id`；`scrape_settings`、`scrape_paths`、`media_server_libraries` 与 `media_server_*` 规范化列名，并重写 6 张媒体服务器表含 `webhook_records.input_json` / `plan_json` 的键摘要；7 张 `notification_*` 表时间统一转为 `int64` Unix 秒并建唯一索引 `idx_notification_rules_channel_event`；补齐 53 表与 v75 索引（含 2 列 `idx_sync_files_directory_name`、SQLite 外键检查与序列重置）。 |

当前数据库版本是 `75`。

### 逻辑备份的数据契约

新备份清单携带独立的格式版本和数据库 schema 版本，列定义从注册模型推导。恢复显式写入全部持久化列，保留 SQL `NULL`、空字符串、零值、布尔值和整数精度；模型的 API 隐藏标签、创建钩子、自动时间和默认值不参与还原。新格式要求完整的同版表／列集合，版本不匹配必须有明确适配，不能靠反序列化忽略未知字段。

当前备份格式版本为 2：ZIP 根目录保存 `manifest.json`，表数据保存为 `tables/<模型名>.json`，清单中的 `tables[].file` 使用相同的相对路径。恢复严格核对预期文件路径与完整文件集合，不接受平铺表文件、重复条目或额外文件。无清单旧包走单独的兼容路径；备份格式版本与数据库 schema 75 独立。

格式 2 额外接受 schema `67`、`68`、`69`、`70`、`71`、`72`、`73`、`74` 的精确升级，仍先按来源版本的完整表／列集合校验（历史 v74 归档中允许保留的退役列排除项由 `internal/backup/schema_v74_compat.go` 定义；当前 schema 75 的 `retiredLogicalColumns` 返回空集，不再允许未定义额外列）。受支持旧包通过与 `74 → 75` 等价的适配路径（合并 `emby_config` / `jellyfin_config` 为 `media_server_configs`、重命名 18 张表、规范化列名与 `sync_files` 4-provider 列、补默认 v75 `settings` 缺失列、通知表旧 `time.Time` 转 Unix 秒等）安全升入当前 v75 结构。67→68 补空根资料表及默认 `[]` 的 Emby 路径映射；68→69 补空飞牛配置表，不沿用目标机原来的飞牛启用配置；69→70 为设置补 `strm_preload_enabled=0`；最后转换旧整数关联并统一写入当前版本。固定端口、来源缓存和证书文件不在数据库归档中。

无清单旧包接受版本 `66`、`67`、`68`、`69`、`70`、`71`、`72`、`73`、`74`、`75` 到 `75` 的显式适配；其他旧表、字段和关联校验不放宽。66、67 不沿用目标库的新根资料或替旧通知建立目录权限；66–68 补空飞牛配置，69 及以上保留归档中的飞牛配置。69 及以前的旧包包含 `Settings` 时补预加载为 `0`，部分恢复未包含该表时保留原有目标设置；70 及以上保留归档中的预加载值。当前 schema 的无关部分恢复仍保留目标根资料，依赖检查见 [恢复与风险边界](../operations/database.md#恢复与风险边界)。更高或未知 schema 仍拒绝，不一般化接受缺失字段或不受支持的旧版本。

旧 schema（低于 71）的完整或部分归档只有实际包含 `emby_config` 时，才为本次恢复的 Emby 合并行补 `enabled=true`、`media_notification_enabled=true`，保留其他字段，并同时恢复新增 Jellyfin 配置行（`media_server_type='jellyfin'`）的默认关闭记录：空连接、同步和通知关闭、idle 状态及空列表。旧部分归档未包含 Emby 配置表时，不附加 Jellyfin 配置恢复表；只恢复媒体表或无关表不改变目标 Jellyfin 设置。旧媒体业务行仅补 Emby 归属，刷新原 ServerID 留空，不改冻结 JSON 或摘要。schema 71 及以上的两端配置原值、显式 false／0／NULL 与原恢复范围均保留。

schema 72+ 的同步耗时毫秒值（包括零值及 NULL）原样备份恢复；受支持的更旧归档恢复时，四个耗时字段保持 NULL，不从秒级时间补算。版本记录推进到 `75`（`migrator.schema_version = 75`），其他数据与恢复范围保持原语义。

旧身份列按来源版本的整数元数据验证和解码，再从同一归档的媒体表取得真实 ID，不借用目标库记录，不经过浮点数。旧部分归档包含关联表时必须同时包含媒体表；完整来源表中的真实孤儿保留十进制字符串，冲突在改库前拒绝。新 schema 的字符串关联保持原义，历史证据 JSON 不重写。

清单的可选字符串字段 `application_version` 记录生成备份时的应用版本，仅作诊断信息，不与目标应用版本比较。升级后的读取端兼容未包含该字段的旧清单；恢复资格仍由 `format_version`、`schema_version` 和数据校验决定。这不承诺旧读取端能够接受新格式或新增清单字段。

浏览器会话和可重建的媒体派生索引是明确排除项；API Key 哈希、TOTP 密文和上传续传记录必须保留。TOTP 密文在恢复预检时必须能被当前已加载的实例密钥（`config/encryption.key`）解密，不匹配时在改库前返回 `RESTORE_KEY_MISMATCH` 拒绝，验证不生成密钥、不重新加密，也不把密钥写入归档。归档资源边界见[数据库运维](../operations/database.md#恢复与风险边界)。恢复在一个事务中创建结构、导入数据（按引擎最大参数预算自动分批 `CreateInBatches`，SQLite 上限 999 参数、PostgreSQL 上限 60000 参数、单批最多 500 行）、清空浏览器会话并重建全部必要索引／外键／序列。活跃任务唯一索引的冲突导致回滚，不通过取消任务让恢复成功。PostgreSQL 序列使用事务内 `ALTER SEQUENCE ... RESTART`，不能依赖不可回滚的 `setval` 提供原子恢复保证。

`backup_records`（旧称 `backup_record`）表示目标实例的本地备份历史。它仍按原格式写入归档，恢复时也完整校验其内容，但不参与目标表的删除、重建和行导入；新格式与无清单旧包都保留目标现有历史。归档中的 `running` 快照和已清理的来源记录不会覆盖或补入目标历史。`backup_configs` 仍正常恢复，因此重启后使用归档中的备份策略。此边界不增加格式版本、归档标识字段或新的备份表。

v75 起全部通知表与业务表均使用 Unix 秒 `int64`；仅当读取 `v67–v74` 或无清单旧归档中的通知表 `time.Time` 字段时，跨引擎统一按 UTC 微秒精度四舍五入后转为 Unix 秒；其他 Unix 秒不转换。文本须为有效 UTF-8 且不含 PostgreSQL 不支持的零字节，真正有限长的列须符合长度约束。完整操作、旧包兼容和配置目录要求见[数据库运维](../operations/database.md#恢复与风险边界)。

## 不变量

- 新增持久化表必须加入 `AllTables`，并在需要时补充初始化、迁移、备份恢复和对应模型测试。
- 业务时间字段默认使用 Unix 秒 `int64`；新增毫秒字段使用 `_ms` 后缀，旧字符串时间只作为兼容回退。
- 写入数据库的枚举、来源和状态必须使用稳定机器值，展示文案由前端映射；变更历史值必须提供迁移兼容方案。
- 迁移版本只能顺序推进。空库直接初始化到当前结构版本，已有库才按历史补丁升级。

## 验证方式

- 修改模型或迁移后运行 `(cd backend && go test ./internal/models/)`；涉及配置或数据库连接时同时运行相应 `helpers`、`db` 或控制器包测试。
- 运行 `(cd backend && go vet ./...)` 检查后端改动。
- 修改时间字段时检查 `frontend/src/utils/timeUtils.ts` 的展示调用与相关 API 响应；涉及旧数据时补充迁移场景测试。

## 常用枚举

以下字段存的是稳定值，不是展示文案：

| 字段 | 存储值 |
| --- | --- |
| `source_type` | 账号／同步目录：`115`、`local`、`openlist`、`baidupan`；下载提取专用：`emby_media`、`jellyfin_media` |
| `media_type` | `movie`、`tvshow`、`other` |
| `scrape_type` | `only_scrape`、`scrape_and_rename`、`only_rename` |
| `rename_type` | `hard_symlink`、`soft_symlink`、`move`、`copy`、`same` |
| `ai_mode`（`scrape_settings.ai_mode` / `scrape_paths.ai_mode`） | `off`、`assist`、`enforce` |
| `syncs.status` | `0` 待处理、`1` 进行中、`2` 已完成、`3` 失败、`4` 部分完成、`5` 扫描不完整、`6` 已取消 |
| `syncs.sub_status` | `0` 无、`1` 正在处理网盘文件、`2` 正在处理本地文件列表 |
| `scrape_media_files.status` | `unscanned`、`scanned`、`scraping`、`scraped`、`renaming`、`renamed`、`rename_failed`、`ignore`、`scrape_failed`、`rollbacking` |
| `download_tasks.status` | `0` 待下载、`1` 下载中、`2` 已完成、`3` 失败、`4` 已取消 |
| `download_tasks.source` | `strm_sync`、`local_file`、`emby_media`、`jellyfin_media` |
| `upload_tasks.status` | `0` 等待上传、`1` 正在上传、`2` 上传完成、`3` 上传失败、`4` 已取消、`5` 等待完成处理（远端已完成待本地收尾）、`6` 正在完成处理（正在本地收尾） |
| `upload_tasks.source` | `strm_sync`、`scrape_organize`、`directory_monitor` |
| `upload_tasks.upload_result` | `unknown`、`rapid_upload`、`multipart_uploaded`、`remote_exists`、`skipped_after_rapid_wait` |
| `upload_tasks.resume_state` | `none`、`new_session`、`resumed_session`、`session_expired_restarted` |
| `upload_tasks.source_cleanup_status` | `none`、`pending`、`completed`、`failed` |
| `directory_upload_processed_files.result` | `queued`、`pending_replace`、`uploaded_pending_strm`、`remote_exists_pending_strm`、`strm_enqueue_failed`、`uploaded`、`remote_exists`、`skipped_existing`、`failed` |
| `strm_generation_tasks.source` | `upload_completed`、`webhook`、`remote_exists`、`scrape` |
| `strm_generation_tasks.task_type` | `file`、`file_delete`、`directory_scan`、`batch_files` |
| `strm_generation_tasks.status` | `pending`、`running`、`finalizing`、`waiting_children`、`completed`、`failed`、`cancelled`、`skipped` |
| `media_server_webhook_records.status` | `pending`、`running`、`retry`、`unresolved`、`done` |
| `media_server_webhook_targets.outcome` | 空值待处理、`deleted`、`already_absent`、`unresolved`、`failed` |
| `media_server_refresh_tasks.target_type` | `library`、`item` |
| `backup_records.status` | `pending`、`running`、`completed`、`failed`、`cancelled`、`timeout`、`unconfirmed` |
| `backup_records.backup_type` | `manual`、`auto` |
| `notification.type` | `sync_finish`、`sync_error`、`scrape_finish`、`scrape_error`、`system_alert`、`media_added`、`media_removed`、`playback_start`、`playback_pause`、`playback_stop` |
| `notification.priority` | `high`、`normal`、`low` |

### 关键约束与索引

下表只列跨模块依赖的唯一约束和查询索引；完整字段标签以模型定义为准。

| 表 / 字段 | 约束或索引 | 语义 |
| --- | --- | --- |
| `accounts.name`、`accounts.provider_user_id` | 部分唯一索引 `idx_accounts_name`、`idx_accounts_provider_user_id` | 过滤空字符串，多个未授权临时账号不冲突；非空账号备注和远端用户 ID 分别唯一。 |
| `media_server_configs(media_server_type)` | 唯一索引 `idx_media_server_configs_type` | 每种媒体服务器类型（`emby`、`jellyfin`）至多存在一条配置行。 |
| `sync_paths.remote_root_id` | 唯一 | 同一同步源目录 ID 只能创建一个同步目录。 |
| `sync_path_scrape_paths(sync_path_id, scrape_path_id)` | 联合唯一 | 同一同步目录与刮削目录的关联不能重复。 |
| `scrape_strm_paths(scrape_path_id, sync_path_id)` | 联合唯一 `idx_scrape_strm_paths_pair` | 同一刮削目录与同步目录的关联不能重复。 |
| `api_keys.key_hash` | 唯一；`user_id` 索引 | API Key 只保存哈希，且归属用户可查询。 |
| `user_sessions.session_id`、`token_id` | 分别唯一；`user_id`、`expires_at`、`last_seen_at`、`revoked_at` 索引 | 浏览器会话票据和 JWT `jti` 不可重复，并支持有效会话查询。 |
| `upload_sessions.upload_task_id` | 唯一；`account_id`、`status` 索引 | 每个上传任务最多保留一个恢复会话。 |
| `download_tasks(source, source_type, account_id, dedup_scope_hash, dedup_locator_hash)` | 部分唯一索引 `idx_download_tasks_active_target` | 两个摘要非空且状态为等待下载或下载中时，同一下载来源和定位范围只能有一个任务；终态记录不参与约束。 |
| `upload_tasks(source, source_type, account_id, 目标身份表达式)` | 部分唯一索引 `idx_upload_tasks_active_target` | `remote_full_path` 非空且状态为等待上传、上传中、等待完成处理或正在完成处理时，同一上传来源和真实目标只能有一个任务；115 使用已有 `remote_parent_id` 与 `file_name`，缺少可靠 ID 或其他来源使用 `remote_full_path`；终态记录不参与约束。 |
| `sync_path_idempotency_records.key_hash` | 唯一；`sync_path_id`、`status` 索引 | 同步目录创建请求的幂等键不能重复。 |
| `media_server_library_sync_paths(media_server_type, library_id, sync_path_id)` | 联合唯一 `idx_lib_sync_path` | 本端媒体库与同步目录的关联不能重复。 |
| `media_server_webhook_targets(webhook_record_id, target_key)` | 联合唯一 `idx_emby_webhook_target` | 同一记录中每个冻结物理代际只保存一份目标结果。 |
| `media_server_webhook_records(status, next_attempt_at)` | 普通索引 `idx_emby_webhook_queue` | 领取到期工作，未观察的新事件优先。 |
| `media_server_webhook_targets(server_id, server_config_key, target_key)` | 普通索引 `idx_emby_webhook_success` | 跨事件复用成功时还通过父收件限定媒体类型；不靠相同服务器／目标键推断跨端资格。 |
| 各 `*_channel_configs.channel_id` | 唯一 | 一条通知渠道基础记录至多关联一份同类型配置。 |
| `notification_rules(channel_id, event_type)` | 联合唯一 `idx_notification_rules_channel_event` | 同一通知渠道对同一事件类型只保留一条规则（74→75 升级前先去重）。 |

目录监控规则的重复范围仍由应用层校验，并没有对应的数据库联合唯一键。

## 表结构

### `migrator`

数据库版本表，记录当前结构版本。

- `id`：固定为 `1`。
- `created_at` / `updated_at`：创建和更新时间。
- `schema_version`：当前数据库版本号（v75 由 `version_code` 重命名），当前值为 `75`。

### `users`

登录用户表。系统按单用户模式运行，通过固定的 `singleton_key` 唯一约束保证只能存在一个登录用户。

- `singleton_key`：固定为 `1` 的单用户约束键，唯一。
- `username`：登录名，唯一。
- `password_hash`：bcrypt 哈希后的密码（v75 由 `password` 重命名）。
- `two_factor_enabled`：是否启用两步验证。
- `two_factor_secret`：加密后的 TOTP 密钥。
- `two_factor_pending_secret`：启用确认前的临时 TOTP 密钥。

### `accounts`

网盘 / OpenList / 115 授权账号表（v75 由 `account` 重命名）。

- `id`：本地账号稳定主键；同步目录、刮削目录、任务历史和同步文件通过该 ID 关联。
- `name`：账号备注，便于人工识别；非空值唯一，未完成授权的临时账号允许为空。
- `source_type`：账号来源类型，`115`、`local`、`openlist`、`baidupan`；媒体提取来源不用于账号／同步目录配置。
- `app_id`：115 开放平台 APP ID。
- `custom_app_name`：自定义应用显示名（v75 由 `app_id_name` 重命名）。
- `auth_source_type`：115 授权来源类型。
- `auth_provider`：115 授权 Provider。
- `access_token` / `refresh_token`：访问凭据（`access_token` 在 v75 由 `token` 重命名）。
- `token_expires_at`：凭据过期时间戳（v75 由 `token_expiries_time` 重命名）。
- `provider_user_id`：账号对应的远端用户 ID（v75 由 `user_id` 重命名）。
- `username`：网盘用户名或 OpenList 登录用户名。
- `password`：OpenList 登录密码。
- `base_url`：OpenList 访问地址。
- `token_error`：刷新 Token 失败原因（v75 由 `token_failed_reason` 重命名）。

补充：

- `custom_app_name` 用于区分自定义 115 应用。
- `auth_source_type`、`auth_provider` 用于稳定描述授权来源。
- `provider_user_id` 的非空值唯一；空值仅表示尚未完成授权的临时账号。`name` 和非空 `provider_user_id` 由 `idx_accounts_name`、`idx_accounts_provider_user_id` 部分唯一索引约束，避免多个临时账号因空值冲突。
- 115 更换授权会在同一条 `accounts` 记录内原子更新授权来源、应用信息、令牌、过期时间和用户信息，不修改 `id` 或其他关联表。迁移前会检查已有重复非空值；发现重复时保留数据并报错，要求管理员先处理后再升级，避免静默改写账号关联。
- 百度网盘 OAuth 确认会在验证新凭据对应的用户信息后，把新凭据和账号用户身份放入同一事务提交；唯一性冲突时不留下凭据与身份不一致的部分更新。
- 删除前的关联读取必须成功，查询故障时保留账号和目录；完整删除保护见 [账号关联语义](account-authorization.md#账号关联语义)。

### `api_keys`

API Key 认证表。

- `user_id`：所属用户 ID。
- `name`：Key 名称或用途说明。
- `key_hash`：API Key 的 SHA256 哈希，只存哈希，不存明文。
- `key_prefix`：前 8 位明文前缀，用于列表展示。
- `last_used_at`：最后使用时间戳。
- `enabled`：是否启用（v75 由 `is_active` 重命名）。

### `user_sessions`

浏览器登录会话表。JWT 只作为客户端 Cookie 中的会话票据，实际有效性以本表为准。

- `session_id`：会话 ID，写入 JWT claims，用于查表。
- `token_id`：JWT `jti`，用于审计和排查。
- `user_id` / `username`：关联用户和登录用户名快照。
- `csrf_token_hash`：CSRF Token 的 SHA256 哈希，原始值只保存在前端可读 `csrf_token` Cookie 和内存状态中。
- `user_agent`：登录设备标识。
- `ip_address`：登录 IP。
- `expires_at`：会话过期时间戳。
- `last_seen_at`：最后活跃时间戳。
- `revoked_at` / `revoke_reason`：撤销时间和原因。

### `settings`

全局配置表，包含线程、STRM、上传等待及从原 `config.yaml` 迁入的运行与安全设置。

- `download_qps`：下载 QPS（v75 由 `download_threads` 重命名；API 字段仍兼容 `download_threads`）。
- `upload_threads`：同时处理的上传任务数，默认 `1`；范围和保存生效方式见 [上传队列并发与网盘速率](../operations/configuration.md#上传队列并发与网盘速率)。
- `v115_api_qps`：115 接口 QPS（v75 由 `file_detail_threads` 重命名；API 字段仍兼容 `file_detail_threads`）。
- `baidupan_api_qps`：百度网盘接口 QPS，默认 `3`。
- `openlist_qps`：OpenList QPS。
- `openlist_retry`：OpenList 重试次数。
- `openlist_retry_delay`：OpenList 重试间隔，单位秒。
- `file_list_page_size`：115 文件列表分页大小。
- `url_validity_check_enabled`：是否启用 115 直链缓存有效性检查，默认 `1`。关闭后 115 缓存命中不会发起 HEAD 检查。
- `url_validity_check_timeout_seconds`：115 直链缓存有效性检查总超时，单位秒，默认 `3`，可配置范围为 `1` 到 `9`；旧配置中超过 `9` 的值会在运行时裁剪为 `9`。

STRM 相关字段：

- `local_proxy_enabled`：全局本地代理开关（v75 由 `local_proxy` 重命名），只接受 `0`（关闭）或 `1`（开启）。同步目录自定义 STRM 配置才额外使用 `local_proxy_mode = -1` 表示继承这里的全局值。
- `strm_preload_enabled`：全局 STRM 播放链接预加载开关，只接受 `0`／`1`，默认 `0`。直接属于 `Settings`，不进入 `SettingStrm` 或 `sync_paths`；保存接口省略或 `null` 保留原值，显式 `0` 关闭。生效与使用范围见 [STRM 预加载](../operations/configuration.md#strm-预加载)。
- `multi_playback_enabled`：全局 115 多端直链播放开关，只接受 `0` 或 `1`，默认 `0`。字段直接属于 `Settings`，不进入共享 `SettingStrm` 或 `sync_paths`；编辑和智能跳过规则见 [115 多端播放](../operations/configuration.md#115-多端播放)。
- `strm_base_url`：生成 STRM 的基础地址。
- `cron_expression`：定时任务表达式（v75 由 `cron` 重命名）。
- `min_video_size_mb`：最小视频大小，单位 MB（v75 由 `min_video_size` 重命名；若旧值为历史遗留的 `104857600` 字节则自动归并为 `100`）。
- `video_exts_json`：视频扩展名 JSON 字符串（v75 由 `video_ext` 重命名）。
- `meta_exts_json`：元数据扩展名 JSON 字符串（v75 由 `meta_ext` 重命名）。
- `exclude_names_json`：完整匹配的排除名称 JSON 字符串（v75 由 `exclude_name` 重命名），沿用保存时转小写的行为。
- `exclude_name_regexes_json`：正则排除名称 JSON 字符串（v75 由 `exclude_name_regex` 重命名），默认 `[]`；对应 API 字段 `exclude_name_regex_arr`，表达式原文保存，不转小写、不切分或移除首尾空格。匹配规则见 [STRM 名称排除](../operations/configuration.md#strm-名称排除)。
- `missing_meta_upload_mode`：缺失元数据处理模式（v75 由 `upload_meta` 重命名），`0` 保留、`1` 上传、`2` 删除。
- `download_meta_enabled`：是否下载元数据（v75 由 `download_meta` 重命名）。
- `prune_empty_dirs_enabled`：是否删除空目录（v75 由 `delete_dir` 重命名）。
- `strm_url_path_mode`：STRM 链接路径模式（v75 由 `add_path` 重命名）。全局配置使用 `1` 添加完整路径、`2` 只添加文件名、`3` 不添加；同步目录自定义配置额外使用 `-1` 表示继承全局 STRM 设置。
- `check_meta_mtime`：是否检查元数据修改时间。

115 上传秒传等待字段：

- `upload_rapid_wait_enabled`：是否启用秒传等待，默认 `0`。
- `upload_rapid_wait_timeout_seconds`：秒传等待最大时长，单位秒，默认 `0`；最后一次等待会按剩余超时时间裁剪。
- `upload_rapid_wait_interval_seconds`：秒传等待重试间隔，单位秒，默认 `60`，只控制重复 init 的频率。
- `upload_rapid_wait_min_size`：启用秒传等待的最小文件大小，单位字节，默认 `0`。
- `upload_rapid_wait_force_size`：强制等待到超时的文件大小阈值，单位字节，默认 `0`。
- `upload_rapid_wait_skip_upload`：等待超时后是否跳过真实上传，默认 `0`。

运行、网络与日志字段（自 schema 75 迁入／新增，不再由 `config.yaml` 持久化）：

- `outbound_proxy_url`：出站代理地址（v75 由 `http_proxy` 重命名；API 字段仍兼容 `http_proxy`），支持 `http`、`https`、`socks5` 和 `socks5h`。
- `github_mirror_url`：用户自定义 GitHub 更新加速镜像地址。
- `log_level`、`log_max_size_mb`、`log_max_backups`、`log_max_age_days`：日志等级（默认 `info`）与轮转策略（默认 `10 MB`、`15` 份、`7` 天），由 `GET/POST /api/setting/log` 读写并热发布。
- `trusted_origins_json`：允许携带登录凭证的跨源前端来源列表 JSON，默认 `[]`。
- `trusted_proxies_json`：受信任代理网段（CIDR）列表 JSON（默认内嵌环回与私网地址：`127.0.0.1/8`、`::1/128`、`10.0.0.0/8`、`172.16.0.0/12`、`192.168.0.0/16`、`fc00::/7`，不包含 `100.64.0.0/10` 等 CGNAT 网段；全量 5 套 Gin 路由（含内嵌 Emby 302 `emby302/web/web.go`）均禁用 Gin 内置代理信任 `SetTrustedProxies(nil)`，由 `httpapi.ClientIP` / `RequestScheme` / `IsHTTPS` 实时读取 `configruntime` 预解析网段，显式保存 `[]` 则完全禁用代理头信任）。
- `auth_server` / `new_auth_server` / `baidupan_app_id`：OAuth 中转服务地址与百度网盘应用 ID。
- `cache_size_bytes`：进程内内存缓存大小（字节），默认 `20971520`（20 MiB），允许范围 `8 MiB–512 MiB`。

注：`74 → 75` 迁移已从旧库物理删除原历史废弃列 `use_telegram`、`telegram_bot_token`、`telegram_chat_id`、`meo_w_name`、`meow_name`、`emby_url`、`emby_api_key`、`bai_du_pan_qps`/`qpm`/`qph`/`qpt`（迁移兜底脚本在删列前如检测到未迁出的 Telegram/MeoW/Emby 遗留值，仍先转存至 `notification_channels` / `media_server_configs`）。

### `sync_paths`

同步目录表，保存一个同步源和它对应的 STRM / 元数据生成规则。

`sync_paths` 复用了 `SyncPathStrm` 的字段（结构与 `SettingStrm` 一致，支持 `-1` 表示继承全局值，三项继承列命名为 `*_mode`）：

- `local_proxy_mode`（默认 `-1`）
- `strm_base_url`
- `cron_expression`
- `min_video_size_mb`（默认 `-1`）
- `video_exts_json`
- `meta_exts_json`
- `exclude_names_json`
- `exclude_name_regexes_json`（默认 `[]`）
- `missing_meta_upload_mode`（默认 `-1`）
- `download_meta_mode`（默认 `-1`）
- `prune_empty_dirs_mode`（默认 `-1`）
- `strm_url_path_mode`（默认 `-1`）
- `check_meta_mtime`（默认 `-1`）

额外字段：

- `custom_config`：是否使用自定义配置。
- `remote_root_id`：同步源目录 ID，唯一（v75 由 `base_cid` 重命名）。
- `local_path`：本地 STRM / 元数据输出目录。
- `remote_path`：同步源路径。
- `root_paths_json`：含字面 `/` 或 `\` 的 115 同步根原始父链组件 JSON，普通根默认空（v75 由 `root_paths_str` 重命名；同时 `baidu_sync_method` 与旧开关列 `directory_upload_enabled` 在 `74 → 75` 中已物理删除）。
- `source_type`：来源类型，`115`、`local`、`openlist`、`baidupan`；媒体提取来源不用于账号／同步目录配置。
- `account_id`：对应账号 ID。
- `cron_enabled`：是否启用定时同步（v75 由 `enable_cron` 重命名）。
- `last_sync_at`：上次同步时间戳。
- `is_full_sync`：是否全量同步。

运行时字段：

- `directory_upload_enabled`：自 v75 起改为 `gorm:"-"` 运行时计算字段，由 `directory_upload_rules` 中对应 `sync_path_id` 的启用状态派生，不再持久化于 `sync_paths`。
- `root_path_parts`、`root_local_path`、`account_name`、`is_running`：运行时展示字段，不入库。

### `sync_path_scrape_paths`

同步目录与刮削目录的关联表。

- `sync_path_id`：同步目录 ID。
- `scrape_path_id`：刮削目录 ID。

### `sync_path_idempotency_records`

同步目录创建请求的幂等记录表。

- `key_hash`：`Idempotency-Key` 的 SHA-256 摘要，唯一；原始 key 不入库。
- `sync_path_id`：成功创建后的同步目录 ID。
- `status`：`pending` 表示创建事务正在处理，`completed` 表示可回放已创建聚合。

同一 key 已完成时会回放已创建聚合；尚未完成时返回 `IDEMPOTENCY_CONFLICT`。完整 HTTP 契约见 [同步目录聚合 API](sync-path-api.md)。

### `syncs`

同步任务记录表。

- `sync_path_id`：对应同步目录。
- `status`：任务主状态。
- `sub_status`：任务子状态。
- `file_offset`：文件偏移量，用于断点续跑。
- `total_files`：总文件数（v75 由 `total` 重命名）。
- `finished_at`：生成结束时间戳（v75 由 `finish_at` 重命名）；确定后不被后台账本更新覆盖。
- `new_strm_count`：新增 STRM 数量（v75 由 `new_strm` 重命名）。
- `new_meta_count`：新增元数据数量（v75 由 `new_meta` 重命名）。
- `new_upload_count`：新增上传数量（v75 由 `new_upload` 重命名）。
- `remote_scan_started_at` / `remote_scan_finished_at`：处理网盘文件开始 / 结束时间（v75 由 `net_file_start_at` / `net_file_finish_at` 重命名）。
- `local_diff_started_at` / `local_diff_finished_at`：处理本地文件列表开始 / 结束时间（v75 由 `local_file_start_at` / `local_file_finish_at` 重命名）。
- `net_file_duration_ms` / `local_file_duration_ms`：可空整数，两个阶段实际经过的毫秒数；未进入阶段或历史未记录为 NULL，实际不足 1 毫秒为 0。
- `generation_duration_ms`：可空整数，从本轮任务创建到生成结束的实际毫秒数，生成终结后固定。
- `total_duration_ms`：可空整数，从本轮任务创建到生成及后台文件记录更新都结束的实际毫秒数；无需后台时等于生成耗时。在途或实际终点未知时为 NULL。
- `local_path`：本地同步路径。
- `remote_path`：远程同步路径。
- `remote_root_id`：根目录 ID（v75 由 `base_cid` 重命名）。
- `failure_reason`：失败原因（v75 由 `fail_reason` 重命名）。
- `scan_result`：可空文本 JSON；存储结构保持完整结果，展示查询和 SSE 使用不含 failures 的摘要，失败明细通过独立分页请求取得，见 [实时事件](../architecture/realtime-events.md)。包含 `succeeded_files`、`failed_files`、`skipped_files`、`failures`（`kind=file/directory`、`path`、可选 `file_id`、`reason`），以及 `cleanup_status=completed/partial/skipped` 和 `cleanup_reason`。数量只记录实际已知文件，不推算失败目录中的未知文件；旧记录为 NULL。
- `ledger_status`：可空字符串，`not_required` 无需后台、`pending` 待执行、`running` 执行中、`completed` 成功、`failed` 失败、`interrupted` 中断；历史 NULL 表示未记录。
- `ledger_finished_at`：可空 Unix 秒，实际观察到的后台退出终点；服务重启识别遗留后台时保持 NULL，不使用重启时间补值。
- `ledger_error`：后台错误摘要，保存前脱敏；不覆盖生成的 `failure_reason`。
- `is_full_sync`：是否全量同步。

生成结果与成功水位在同一短事务提交，并初始化后台状态。后台使用条件更新，只修改上述后台字段、`total_duration_ms` 和 `updated_at`，不修改生成计数、结果、`finished_at`、生成及阶段耗时或成功水位；晚到更新不能复活已删记录或将后台终态改回运行中。

新任务保留 `time.Now()` 的运行时起点，在阶段边界使用同一次采样保存秒级时间与毫秒耗时，通过单调时钟计算实际经过时间，并随原有状态写入保存，不增加逐文件采样或独立 SQL。原开始／结束时间仍为 Unix 秒。历史缺少毫秒值时，生成和阶段耗时回退为原秒时间差；总耗时在无需后台时取 `finished_at - created_at`，其他已知终点取 `max(finished_at, ledger_finished_at) - created_at`。后台在途时尚未最终确定；历史未记录或中断终点缺失时不能推算完整总耗时。

删除规则：

- 同步记录作为历史审计数据保留；删除同步目录不会级联删除 `syncs` 历史记录。
- 删除同步目录时，同时清理绑定于该目录的 `directory_upload_rules`（未绑定的独立规则保留），并由接口层重载目录监控上传服务，停止对应 watcher。
- 用户手动删除同步记录时，仅允许删除已终结（状态 2–6）的记录，同时删除对应同步日志文件。
- 每天 `00:00` 定时清理及每日 `04:00` 数据库维护清理（`database.CleanupService.RunScheduled` / `POST /api/database/cleanup` 的 `clean_sync_and_transfer` 分类）均统一按 **7 天**保留窗口（`created_at < cutoff`）清理同步记录，且**仅删除已终结（状态 2–6：`completed`/`failed`/`partial`/`incomplete`/`cancelled`）且后台台账状态非在途（`ledger_status IS NULL OR ledger_status NOT IN ('pending','running')`）的记录**，同时删除对应同步日志并兜底扫描清理孤儿 `sync_*.log` 文件。

运行时字段：

- `sync_path`：关联的同步路径对象。
- `logger`：日志句柄。
- 本轮创建和阶段计时起点：只保留在内存中，携带单调时钟，不作为时间戳写入 API 或数据库。

### `sync_files`

同步文件表，记录单个文件在同步链路中的状态。v75 将旧版跨网盘混用列重组为 4 套来源的独立物理列，并物理删除旧列 `pick_code`、`sha1`、`openlist_object_id`、`openlist_sha1`、`openlist_md5`。

- `source_type`：来源类型（`115`、`local`、`openlist`、`baidupan`）。
- `account_id`：所属账号。
- `sync_path_id`：所属同步目录。
- `file_id`：主同步身份标识（115 为文件 ID；百度与 OpenList 为完整远端路径）。
- `parent_id`：父目录 ID。
- `file_name`：文件名。
- `file_size`：文件大小。
- `file_type`：115 文件类型。
- `v115_pick_code`：仅 115 使用的 PickCode（JSON 仍映射为 `pick_code`）。
- `remote_object_id`：各来源独立的稳定远端对象 ID：115 存 `file_id`、百度存 `fs_id`、OpenList 存 API 返回的对象 ID、`local` 留空。
- `content_sha1`：115 或 OpenList 明确提供的内容 SHA1（`local` 与百度留空；JSON 仍兼容 `sha1`）。
- `content_md5`：百度 `md5` 或 OpenList 明确提供的内容 MD5（`local` 与 115 留空）。
- `modified_at`：来源文件修改时间（v75 由 `m_time` 重命名，单位为 Unix 秒；JSON 仍兼容 `mtime`）。115 优先使用官方修改时间，缺失时回退上传时间；同目标 STRM 也用它选择最新文件。
- `local_file_path`：本地完整文件路径，正常业务保存格式见下文；未重存的历史值允许保留原拼写。
- `remote_dir_path`：远端父目录绝对路径，不含文件名（v75 由 `path` 重命名；JSON 仍兼容 `path`）。
- `is_video`：是否视频文件。
- `is_meta`：是否元数据文件。
- `openlist_sign`：OpenList 文件签名。
- `uploaded`：是否已上传完成。
- `thumb_url`：缩略图地址。
- `processed`：是否已处理。

运行时字段：

- `sync_path`、`sync`、`account`：关联对象，不入库。

`local_file_path` 的正常业务保存规则只用于单文件／元数据保存与后台批量账本，不改变运行时路径计算：

- Windows 普通路径在正常新增和更新时将反斜杠转换为 `/`，并合并组件间实际连续的分隔符，包括混合方向的重复序列。盘符后的重复分隔符合为一个；无盘符路径保留原前导分隔符数量，因此普通 UNC 保留开头 `//`，三个或更多前导分隔符也不擅自改成另一种根。末尾重复分隔符合为一个，已有末尾分隔符不删除。
- 已有记录正常保存时也使用统一后的新值，包括仅分隔符方向或内部重复数量不同的更新。未参与保存、被排除或失败保护的历史行不改写。其他字段沿用原有保存语义，不重复建行。
- Windows 特殊命名空间 `\\?\`、`\\.\`、`\??\` 及其分隔符变体保留整个新值，包括内部重复分隔符。Linux、macOS 保留整个新值，包括文件名中的反斜杠及路径中的重复 `/`。
- 不调用 `Clean`，不折叠 `.`／`..`，不补全相对路径，不改大小写、Unicode、空格、末尾点或名称。空字符串仍为空；不新增路径校验、文件系统探测、网盘请求或数据库查询。原有实际文件操作的校验与错误处理继续生效。
- 不迁移历史账本，不改写冻结证据、旧通知或备份恢复的原值；读取端继续兼容原生和正斜杠表示。配置根、媒体服务器路径及临时刷新对象不适用这个保存规则。表结构、索引和 schema 版本不变。

以下示例按实际字符显示，`\\` 表示实际连续两个反斜杠，不是 JSON 文本中的转义：

| 本次保存值 | 旧账本值 | Windows 最终账本值 |
| --- | --- | --- |
| `F:\STRM\Show\E01.strm` | 无 | `F:/STRM/Show/E01.strm` |
| `F:\\STRM/\Show\\E01.strm` | 无 | `F:/STRM/Show/E01.strm` |
| `\\NAS\\Media\\Show\E01.strm` | 无 | `//NAS/Media/Show/E01.strm` |
| `F:/STRM/Show/E01.strm` | `F:\\STRM\\Show\\E01.strm` | `F:/STRM/Show/E01.strm` |
| `F:\STRM\Show\E02.strm` | `F:\STRM\Show\E01.strm` | `F:/STRM/Show/E02.strm` |
| `\\?\F:\\STRM\Show\E01.strm` | 无 | 整个原值 |

JSON 文本 `"F:\\STRM\\Show\\E01.strm"` 经已有 JSON 解码得到实际值 `F:\STRM\Show\E01.strm`；保存时不再做一次 JSON 反转义。

位置缓存比较与当前媒体快照的目录资料复用，允许普通 Windows 本地路径仅分隔符方向或内部重复数量不同：双方使用同一保存规则比较副本，逐字相等时直接复用。大小写、`.`／`..`、末尾分隔符的有无和前导分隔符数量不折叠，特殊命名空间及 POSIX 仍精确比较。位置缓存继续精确比较同步根、来源、账号和远端路径；目录资料继续核对行 ID、创建时间、同步根、账号、来源、云端对象、父 ID、名称、远端路径、PickCode、摘要、大小和 mtime。这个比较不证明物理身份，也不替代实际删除授权。

纯格式更新写入新字符串，但不因此清空位置缓存。暖缓存可以保留旧原生字符串，每次申请操作范围仍重新解析路径和链接、读取配置及核验版本；不原地修改共享缓存。新增、删除、真实移动或归属变化仍按原机制失效，包括依赖位置版本的 Emby 本次网盘清单／详情缓存。后台旧行首次统一时在原更新语句中写回路径；之后没有字段变化仍只更新时间，不新增查询轮次、文件系统探测或网盘请求。

115 同一目录下的不同扩展名视频可能映射到相同的 `local_file_path`。`sync_files` 保留各远端文件记录，按 `mtime` 选择唯一负责写入的文件（STRM owner）；时间相同时使用 FileID 固定排序。其他候选不参与 STRM 比较、写入或 Emby 刷新，owner 删除后由剩余候选中的最新文件接管。多个操作读写这些记录时遵循[同步操作排队规则](../architecture/sync-orchestration.md#相互影响的操作如何排队)。

独立文件生成的冲突预检查在 Windows 上用同一条 SQL 查询正斜杠／原生反斜杠及文件名大小写等价的目标，两库均直接使用已计算的 Go 内存键。程序启动时缓存 Windows 原生 UTF-16 大小写映射，保留 `K`／`K`、`I`／`İ` 和补充平面字符等实际不同的名称；目标比较不逐字符调用系统 API。SQLite 的 `idx_sync_files_local_path_fold` 包含 `sync_path_id` 和 `qms_windows_path_key_v2(local_file_path)` 表达式；该确定性函数在打开连接前注册，业务、维护和备份连接均可使用。PostgreSQL 使用 `qms_windows_path_key(local_file_path) COLLATE "C"` 的 HASH 索引，保留长路径支持。PostgreSQL 的同名函数从程序所在 Windows 的同一份映射生成，不依赖数据库／列的 locale、ICU 或服务端操作系统；使用默认提供的 PL/pgSQL 缓存函数计划，兼容现有 PostgreSQL 15 及以上要求，无需额外安装扩展。普通 ASCII／中文路径直接转换，非 ASCII 大写路径只为实际出现的字符取映射，避免逐条索引写入重新解析整张映射表。

该索引随新库、72→73 升级、修复及恢复建立；当前版本启动时也补齐索引。SQLite 发现旧 ASCII 表达式或旧 `qms_windows_path_key` Unicode 小写表达式时，重建为 `v2` 函数索引，后续启动直接复用；PostgreSQL 发现旧 `LOWER(REPLACE(...))` 表达式或函数定义变化时，在同一事务内更新函数并重建索引，失败回滚，原记录和 NULL 不重写。目标查询继续使用索引，避免逐文件转换整表。POSIX 保留精确单值查询，文件名中的反斜杠不等同于目录分隔符。无冲突时仍不读取网盘目录，命中后仍按当前目录内容确定 owner，不增加查询轮次或文件系统探测；不涵盖任意历史重复分隔符。

Emby／Jellyfin 查找同目录记录时，使用非唯一索引 `idx_sync_files_sibling_path` 缩小查询范围：SQLite 索引包含 `(sync_path_id, remote_dir_path)`，PostgreSQL 使用 `remote_dir_path` 的 HASH 索引。HASH 索引支持长路径，查询仍核对完整路径和同步目录，并按 ID 倒序最多读取 50 条。

SQLite 另有 `idx_sync_files_identity (sync_path_id, file_id)` 非唯一索引，查找单个文件时可直接按两个条件定位，避免先遍查整个同步目录。目录身份校验还使用完整 `file_name` 的非唯一索引 `idx_sync_files_file_name`（SQLite 使用 B-tree，PostgreSQL 使用支持长名称的 HASH），避免反复读取同一父目录下的全部记录；查询仍同时核对来源、账号、同步根、完整父路径和名称，并按稳定对象 ID 查找已移动的目录。

SQLite 驱动统一通过叶子包 `internal/db/sqlite` 封装 `modernc.org/sqlite v1.64.0`（默认自动规范化 `_time_format=sqlite` 与 `_pragma=busy_timeout(5000)`，主库单连接覆写 `busy_timeout(10000)` 并配合启动 `PRAGMA optimize=0x10002` 与每日 `PRAGMA optimize`）。SQLite 的媒体旁车和目录查询由 `EnsureEmbySyncFileLookupIndexes` 在初始化、`74 → 75` 升级、修复及恢复 `sync_files` 时建立以下 4 个非唯一索引（索引列不匹配旧定义时会自动删除重建；PostgreSQL 保留上述 HASH 索引）：

| 索引 | 列 | 查询范围 |
| --- | --- | --- |
| `idx_sync_files_sidecar_lookup` | `source_type, account_id, remote_dir_path, is_meta, is_video` | 同来源、账号与目录的旁车，保留跨同步根匹配 |
| `idx_sync_files_directory_name` | `sync_path_id, file_name` | 目录名称两列精准定位（75 版移除旧冗余 `path` 列避免选路退化） |
| `idx_sync_files_directory_pick_code` | `sync_path_id, v115_pick_code` | 115 目录的稳定 PickCode 身份 |
| `idx_sync_files_directory_remote_object_id` | `sync_path_id, remote_object_id` | 四来源统一稳定对象 ID（如 115 `file_id`、百度 `fs_id`、OpenList `object_id`） |

此外模型标签同时在 `sync_path_id`、`file_id`、`v115_pick_code`（`idx_sync_files_v115_pick_code`）、`remote_object_id`（`idx_sync_files_remote_object_id`）、`local_file_path`、`remote_dir_path`（`idx_sync_files_remote_dir_path`）建立索引。查询仍合并、去重并按 ID 排序，再核对来源、账号及当前目录身份；优化器可选择其他适用索引，索引存在不代替移动、改名和同名替换校验。

完整同步在后台按 ID 读取旧记录，每页最多 `256` 条，并在一个短事务内保存该页差异。变化记录的更新分批规模为：SQLite 每批最多 `32` 条；PostgreSQL 使用 `UPDATE sync_files AS s SET ... FROM unnest(...) AS u(...)` 批量提交，每批最多 `256` 条。新增记录每个事务最多 `256` 条，其中 SQLite 每条 `INSERT` 最多 `32` 条，PostgreSQL 每条 `INSERT` 最多 `256` 条。无变化的记录仍更新 `updated_at`，其他列不重写。

已有记录只更新文件名、`v115_pick_code`、`remote_object_id`、大小、修改时间、`remote_dir_path` 与本地路径、缩略图、OpenList 签名、`content_sha1`、`content_md5` 和父目录 ID；身份、归属、`uploaded`、`processed` 等其他字段保持原值。空字符串、零值及旧数据中的空列按原同步字段语义写入。新增记录继续使用来源各自的身份规则，不能用全行覆盖代替已有记录更新。

某页失败时回滚该页，此前已经提交的页保留，后续页停止。后台报错与下次扫描恢复的规则见[生成结果与后台账本](../architecture/sync-orchestration.md#生成结果与后台账本)。

### `sync_root_evidences`

每个保存型同步目录一份的物理根资料，嵌入 BaseModel，`sync_path_id` 唯一，并纳入 `AllTables` 的初始化、修复和备份恢复。根下文件和目录继续由 `sync_files` 维护。

| 字段 | 含义 |
| --- | --- |
| `sync_path_id` | 关联的真实同步目录 |
| `source_type`、`account_id`、`account_identity` | 来源及当时账号主体 |
| `root_file_id`、`root_path` | 最终确认的同步根 ID 与规范远端路径 |
| `ancestors_json` | 从网盘根到同步根自身的连续父链，节点包含 ID、父 ID 和路径；存在分隔符歧义的节点及其后代另保留 `file_name`，避免从拼平路径反推名称 |
| `observed_at` | 正常网盘响应的真实读取时间，不使用缓存命中或提交时间替代 |
| `invalidated_at` | 已确认冲突的失效时间；非零记录不可作为当前目录授权资料 |

当前完整根链保存针对 115 正常同步响应。根外祖先仅证明位置，不成为普通受管文件，不扩大生成、清理或删除范围。已确认的根或祖先变化先使旧资料失效，新链只在后台账本保存成功后发布；失败保留旧资料及失效状态。消费方仍核对当前账号、根配置和目录关系，不能仅凭持久行存在授权。

### `scrape_settings`

全局刮削设置表。

- `tmdb_url`：TMDB API 地址。
- `tmdb_image_url`：TMDB 图片地址。
- `tmdb_api_key`：TMDB API Key。
- `tmdb_access_token`：TMDB Access Token。
- `tmdb_language`：TMDB 语言。
- `tmdb_image_language`：TMDB 图片语言。
- `tmdb_enable_proxy`：是否启用 TMDB 代理。
- `ai_mode`：AI 识别模式（v75 由 `enable_ai` 重命名），`off` / `assist` / `enforce`，默认 `assist`。
- `ai_protocol`：AI 协议类型（v75 新增，默认 `openai_chat`，支持 `openai_chat`、`openai_responses`、`anthropic_messages`、`gemini`，由 `internal/ai` 多协议客户端热生效执行）。
- `ai_enable_proxy`：AI 请求是否使用系统代理（v75 新增，默认 `false`，开启时随 `settings.outbound_proxy_url` 热生效）。
- `ai_base_url`：AI 服务基础地址。
- `ai_api_key`：AI API Key。
- `ai_model_name`：AI 模型名。
- `ai_prompt`：AI 提示词。
- `ai_timeout_seconds`：AI 超时时间，单位秒（v75 由 `ai_timeout` 重命名）。
- `fanart_api_key`：fanart.tv API Key。

说明：

- `tmdb_*` 和 `fanart_api_key` 会在运行时和 `helpers` 包里的默认值合并。
- `tmdb_enable_proxy` 打开时会使用 `settings.outbound_proxy_url` 作为通用代理。

### `scrape_paths`

刮削目录表，保存扫描源、命名规则、分类规则和定时任务信息。

基础字段：

- `account_id`：账号 ID。
- `source_type`：来源类型。
- `media_type`：媒体类型，`movie` / `tvshow` / `other`。
- `source_path`：源路径。
- `source_path_id`：源路径 ID。
- `dest_path`：目标路径。
- `dest_path_id`：目标路径 ID。
- `scrape_type`：刮削类型。
- `rename_type`：重命名类型。
- `folder_name_template`：文件夹模板。
- `file_name_template`：文件名模板。

规则字段：

- `delete_keywords_json`：要删除的关键词 JSON 字符串（v75 由 `deleted_keyword` 重命名）。
- `category_enabled`：是否启用分类（v75 由 `enable_category` 重命名）。
- `video_exts_json`：视频扩展名 JSON 字符串（v75 由 `video_ext` 重命名）。
- `min_video_size_bytes`：最小视频文件大小，单位字节（v75 由 `min_video_file_size` 重命名）。
- `exclude_no_image_actor`：是否排除没有图片的演员。
- `ai_mode`：AI 识别模式（v75 由 `enable_ai` 重命名）。
- `ai_prompt`：AI 提示词。
- `force_delete_source_path`：是否强制删除源路径。
- `fanart_tv_enabled`：是否启用 fanart.tv（v75 由 `enable_fanart_tv` 重命名）。
- `max_threads`：最大刮削线程数。

定时字段：

- `cron_enabled`：是否启用定时任务，默认 `false`（v75 将旧 `enable_cron` 与 `cron_enabled` 合并为统一布尔列）。
- `cron_expression`：Cron 表达式。
- `cron_description`：Cron 描述。
- `last_cron_run_at`：上次执行时间，Unix 秒 `int64`（v75 从旧 `last_cron_run` 转换重命名）。
- `next_cron_run_at`：下次执行时间，Unix 秒 `int64`（v75 从旧 `next_cron_run` 转换重命名）。

状态字段：

- `is_scraping`：是否正在刮削。

运行时字段：

- `delete_keyword`、`video_ext_list`：数组视图，不入库。
- `v115_client`、`baidu_pan_client`、`openlist_client`：运行时客户端。
- `exists_files`、`scrape_root_path`、`category`、`category_map`、`tvshow_renamed_cache`、`episode_finish_channel`、`running`、`mutex`、`is_task_running`：运行时状态。

### `scrape_strm_paths`

刮削目录和同步目录的关联表。

- `scrape_path_id`：刮削目录 ID（与 `sync_path_id` 联合唯一 `idx_scrape_strm_paths_pair`）。
- `sync_path_id`：同步目录 ID（v75 由 `strm_path_id` 重命名，并建索引）。

### `movie_categories`

电影分类表。

- `name`：分类名称。
- `genre_ids_json`：TMDB genre ID 的 JSON 数组（v75 由 `genre_ids` 重命名）。
- `languages_json`：语言过滤的 JSON 数组（v75 由 `language` 重命名）。

### `tv_show_categories`

剧集分类表。

- `name`：分类名称。
- `genre_ids_json`：TMDB genre ID 的 JSON 数组（v75 由 `genre_ids` 重命名）。
- `countries_json`：国家过滤的 JSON 数组（v75 由 `countries` 重命名）。

电影和剧集分类的过滤数组以 JSON 字符串存储；空数组保存为空字符串，回读时恢复为空数组。创建和更新都以数据库实际写入结果判定成功，写入失败必须返回错误；接口响应约定见 [请求校验约定](../engineering/request-validation.md#响应与错误分类)。

### `scrape_path_categories`

刮削目录与分类的映射表。

- `scrape_path_id`：刮削目录 ID。
- `category_id`：分类 ID。
- `dest_dir_id`：分类对应的目标目录 ID（v75 由 `file_id` 重命名）。

说明：

- 115 场景下是文件 ID。
- 本地和 OpenList 场景下是相对路径。

### `scrape_media_files`

待刮削媒体表，也是刮削流程中最复杂的一张表。

关联与来源：

- `scrape_path_id`：所属刮削目录。
- `media_type`、`source_type`、`scrape_type`、`rename_type`：当前文件的业务类型。
- `category_enabled`：是否启用二级分类（v75 由 `enable_category` 重命名）。
- `source_path`、`source_path_id`、`dest_path`、`dest_path_id`：来源和目标路径信息。
- `media_id`、`media_season_id`、`media_episode_id`：关联的媒体、季、集记录。

识别与文件信息：

- `name`、`year`、`tmdb_id`：基础媒体匹配信息。
- `season_number`、`episode_number`：季 / 集编号。
- `path`、`path_id`：媒体文件夹路径和路径 ID。
- `tvshow_path`、`tvshow_path_id`：剧集根路径和路径 ID。
- `video_file_name`、`video_file_id`、`video_pick_code`：视频文件位置和识别码（`video_file_name` 在 v75 由 `video_filename` 重命名）。
- `nfo_path`、`nfo_file_name`、`nfo_file_id`、`nfo_pick_code`：NFO 文件信息。
- `image_files_json`、`subtitle_files_json`：图片 / 字幕文件列表 JSON（`subtitle_files_json` 在 v75 由 `subtitle_file_json` 重命名）。
- `tvshow_files_json`、`season_files_json`：剧集和季文件列表 JSON。

媒体分析结果：

- `resolution`、`resolution_level`、`is_hdr`：分辨率和 HDR 信息。
- `video_codec_json`、`audio_codec_json`、`subtitle_codec_json`：ffprobe 结果。

整理结果：

- `status`：当前处理状态。
- `failure_reason`：失败原因（v75 由 `failed_reason` 重命名）。
- `scanned_at`、`scraped_at`、`renamed_at`、`re_scraped_at`：各阶段时间戳（v75 分别由 `scan_time`、`scrape_time`、`rename_time`、`re_scrape_time` 重命名）。
- `category_name`、`scrape_path_category_id`：分类结果。
- `new_path_name`、`new_season_path_name`、`new_path_id`、`new_season_path_id`：整理后的新路径。
- `new_video_base_name`：整理后的视频文件名（不含扩展名）。
- `video_ext`：视频扩展名。
- `re_scrape_needed`：是否重新刮削（v75 由 `is_re_scrape` 重命名）。
- `batch_no`：同一次扫描的批次号。
- `tv_renamed`、`season_renamed`：剧集 / 季重命名状态（v75 分别由 `tv_is_rename`、`season_is_rename` 重命名）。

运行时字段：

- `tvshow_files`、`season_files`、`video_codec`、`audio_codec`、`subtitle_codec`、`media`、`media_season`、`media_episode`、`scrape_root_path`：运行时对象，不入库。

### `media`

刮削后的媒体主表，电影和剧集都对应一条记录。

基础识别字段：

- `scrape_path_id`：来源刮削目录。
- `tmdb_id`、`imdb_id`、`name`、`year`、`original_name`：媒体基础标识。
- `media_type`：电影、剧集或其他。
- `release_date`：上映或首播时间。
- `original_language`：原始语言。
- `origin_countries_json`、`genres_json`：国家和流派的 JSON 字符串（`origin_countries_json` 在 v75 由 `original_country_json` 重命名）。
- `runtime`：时长，单位分钟。
- `last_air_date`、`number_of_episodes`、`number_of_seasons`：剧集信息。
- `catalog_code`：番号（v75 由 `num` 重命名）。
- `mpaa_rating`：分级信息。

画面资源：

- `poster_path`：竖版海报。
- `backdrop_path`：背景图。
- `logo_path`：Logo。
- `thumb_path`、`landscape_path`、`banner_path`：其他备用封面。

正文信息：

- `overview`：简介。
- `tagline`：标语。
- `vote_average`、`vote_count`：评分和投票数。

整理结果：

- `path`、`path_id`：最终整理后的路径。
- `video_file_name`、`video_file_id`：视频文件名和文件 ID。
- `video_pick_code`：115 / 百度网盘识别码。
- `video_openlist_sign`：OpenList 签名（v75 由 `video_open_list_sign` 重命名）。
- `status`：媒体状态，存储值为 `scraped`、`scanned`、`renamed`。
- `subtitle_files_json`：字幕文件 JSON 列表（v75 由 `subtitle_file_json` 重命名）。

运行时字段：

- `actors`、`director`、`origin_country`、`genres`、`subtitle_files`：运行时对象，不入库。

### `media_seasons`

剧集季表。

- `scrape_path_id`：来源刮削目录。
- `media_id`：所属媒体 ID。
- `season_number`：季号。
- `season_name`：季名称。
- `overview`：季简介。
- `number_of_episodes`：季内集数。
- `release_date`：发布日期。
- `path`、`path_id`：季目录路径和路径 ID。
- `poster_path`：季海报。
- `vote_average`：评分。
- `year`：年份。
- `status`：状态，和 `media.status` 共用同一套值。

### `media_episodes`

剧集集表。

- `scrape_path_id`：来源刮削目录。
- `media_id`：所属媒体 ID。
- `media_season_id`：所属季 ID。
- `episode_name`：集名称。
- `overview`：集简介。
- `poster_path`：集海报。
- `season_number`、`episode_number`：季号和集号。
- `release_date`：发布日期。
- `vote_average`、`vote_count`：评分和投票数。
- `year`：年份。
- `video_file_name`、`video_file_id`、`video_pick_code`、`video_openlist_sign`：视频定位信息（`video_openlist_sign` 在 v75 由 `video_open_list_sign` 重命名）。
- `status`：状态。
- `subtitle_files_json`：字幕文件 JSON（v75 由 `subtitle_file_json` 重命名）。

运行时字段：

- `actors`：演员列表，不入库。

### `fnos_proxy_configs`

飞牛影视反代单实例配置（v75 由 `fnos_proxy_config` 重命名），固定主键 `id=1`，嵌入 `BaseModel`，创建和更新时间为 Unix 秒。新库与升级只建表，不创建默认配置行；尚未保存时读取为关闭状态。

| 持久字段 | 类型／默认 | 语义 |
| --- | --- | --- |
| `enabled` | 布尔，`false` | 保存后是否启用，正常启动同样沿用 |
| `fnos_url` | `text`，空字符串 | 飞牛影视上游根地址 |
| `path_mappings_json` | `text`，`[]` | `fnos_root`／`local_root` 映射数组 |

`PathMappings` 为 `gorm:"-"` 的 API 切片，不单独入库；持久 JSON 虽有 `json:"-"`，仍由通用备份保留。保存显式覆盖 `false` 和空数组，损坏 JSON 报错而非默认覆盖。HTTP `9005`、HTTPS `9006` 为固定运行端口，证书决定是否附加 HTTPS；端口／HTTPS 开关、运行状态、来源缓存、飞牛管理员凭据和 TLS 私钥均不入此表。早期未发布测试库遗留的 `listen_port`、`https_enabled`、`https_port` 三列已在 `74 → 75` 升级中物理删除（仅 `v67–v74` 历史备份恢复由 `internal/backup/schema_v74_compat.go` 容忍）。映射只用于读取 STRM，不关联同步或删除权限；保存后应用与状态契约见 [飞牛影视反代 API](fnos-proxy-api.md)。

### 媒体业务归属

Emby／Jellyfin 在 `media_server_configs` 中通过 `media_server_type`（`emby`／`jellyfin`）保存各自配置，共用 `media_server_*` 媒体业务表。`media_server_type` 保存固定 `emby`／`jellyfin`；字段覆盖媒体项、文件关联、媒体库及同步目录关联、索引版本、条目状态／证据、成员／观察派生索引、Webhook 收件和刷新任务。普通查询、清旧和冲突键必须限定类型；已核验的全局父记录可给子记录传递归属。`media_server_webhook_targets` 通过 `webhook_record_id` 关联父收件限定类型，不重复增加归属列。

媒体项以 `(media_server_type, item_id)` 唯一，状态以 `(media_server_type, server_id, item_id)` 唯一，索引版本每端一行，媒体库与同步目录以 `(media_server_type, library_id, sync_path_id)` 唯一，刷新以 `(media_server_type, server_id, task_key)` 唯一。同名旧索引不能靠 AutoMigrate 扩成复合索引，迁移、修复和恢复必须显式检查实际约束；不存在全局 item ID 唯一语义。

提取复用下载队列的 `source`／`source_type` 和隐藏 `media_server_id`；STRM 父任务仅在 `refresh_targets_json` 中冻结类型与 ServerID，不另建媒体队列。服务器类型不属于账号存储类型。已冻结 JSON 不因结构升级回写，历史空身份不能用当前连接补造；原身份缺失的旧刷新任务取消并要求重新提交。

### `media_server_configs`

Emby 与 Jellyfin 统一的媒体服务器配置表（`74 → 75` 由 `emby_config` 与 `jellyfin_config` 合并而来），按 `media_server_type`（`emby`／`jellyfin`）建唯一索引 `idx_media_server_configs_type`，最多每端各存一行。兼容 API `/api/setting/emby-config` 与 `/api/setting/jellyfin-config` 按本端投影对应 JSON 字段。

- `media_server_type`：媒体服务器类型，`emby` 或 `jellyfin`，唯一索引。
- `enabled`：本端总开关，新库两端默认 `false`；关闭保留配置，停止本端后续业务准入。
- `server_url`：媒体服务器地址（API 映射为 `emby_url` / `jellyfin_url`）。
- `api_key`：媒体服务器 API Key（API 映射为 `emby_api_key` / `jellyfin_api_key`）。
- `delete_netdisk_enabled`：是否联动删除网盘文件（旧名 `enable_delete_netdisk`）。
- `refresh_library_enabled`：是否刷新媒体库（旧名 `enable_refresh_library`）。
- `media_notification_enabled`：是否发送本端媒体通知，新配置默认 `false`（旧名 `enable_media_notification`）；只控制发送。
- `extract_media_info_enabled`：是否在入库后自动安排提取（旧名 `enable_extract_media_info`）；不限制手动扫描或已入队任务。
- `webhook_auth_enabled`：是否启用 Webhook 认证（旧名 `enable_auth`）。
- `sync_enabled`：是否启用同步。
- `sync_cron`：同步 Cron 表达式，默认 `'0 * * * *'`。
- `last_synced_at`：上次同步时间戳（旧名 `last_sync_time`）。
- `last_full_sync_at`：最近一次成功全量同步时间戳。
- `last_incremental_sync_at`：最近一次成功增量同步时间戳。
- `last_saved_cursor_at`：增量同步使用的 `DateLastSaved` 游标时间戳；全量或增量全部成功后按扫描开始时间单调推进，失败不推进，查询保留 600 秒重叠窗口。
- `last_processed_count`：最近一次本端条目同步处理数量。
- `last_success_sync_mode`：最近一次成功同步模式，取值包括 `full`、`incremental`、`webhook`。
- `last_error`：最近一次本端条目同步失败原因。
- `is_running`：是否有本端条目同步任务正在运行。
- `sync_mode`：当前或最近一次同步模式，取值包括 `idle`、`full`、`incremental`、`webhook`、`refresh_library`。
- `started_at`：当前同步任务开始时间戳。
- `selected_libraries`：选中的媒体库 ID 列表，JSON 数组字符串（不是逗号分隔文本）。
- `sync_all_libraries`：是否同步所有媒体库。
- `daily_first_full_sync_enabled`：是否启用每日首次定时全量同步（旧名 `enable_daily_first_full_sync`）。
- `playback_overview_enabled`：播放通知是否显示剧情简介（旧名 `enable_playback_overview`）。
- `playback_progress_enabled`：播放通知是否显示播放进度（旧名 `enable_playback_progress`）。
- `path_mappings_json`：手工指定的 STRM 根映射，默认 `[]`；运行时通过 `path_mappings` 类型化数组访问，数组本身不入库。自动对应保存在条目快照中，不写入此配置。
- `proxy_options_json`：Emby 302 代理运行参数 JSON（`74 → 75` 从原 `config.yaml` 的 `emby302.*` 迁入并补默认参数，包含 `insecure_skip_verify`、`images_original`、`images_quality`、`download_strategy`、`proxy_error_strategy`、`resort_random_items`、`cache_enable`、`cache_expired`、`local_media_root`）。Jellyfin 不使用此代理选项。
- `custom_assets_json`：Emby 302 自定义 JS/CSS 资源列表 JSON（`74 → 75` 从磁盘 `custom-js/`、`custom-css/` 扫描迁入，每项含 `name`、`kind`、`content`、`enabled`、`asset_type`）。

说明：

- 映射的字段、两种用途和保存校验见[配置说明](../operations/configuration.md#emby-外部-strm-路径映射)。配置更新只写设置字段，不能覆盖并发同步状态；普通状态写入也不能清空映射。
- `emby_config` 与 `jellyfin_config` 原先在旧 schema 中为两张独立表，v75 合并后已于升级事务内删除。

### `media_server_items`

同步下来的两端媒体项（v75 由 `emby_media_items` 重命名，同时物理删除废弃列 `emby_data`）。

- `media_server_type`：固定 `emby`／`jellyfin`，与 `item_id` 联合唯一（`idx_emby_item_id`）；旧行归属 Emby。
- `item_id`：远端 Emby 数字 ID 或规范化 Jellyfin UUID，字符串，在本端范围内唯一。
- `item_id_int`：历史数字兼容字段；Emby 保留原值，Jellyfin UUID 填 `0`，不用于 GUID 关联或授权。
- `server_id`：从 `/System/Info/Public` 核验的本端实例 ID；旧空值保留到成功同步，不能作为已核验的删除身份。
- `name`：名称。
- `type`：类型，电影 / 集 / 文件夹等。
- `parent_id`：父节点 ID。
- `series_id`、`series_name`：剧集 ID 和名称。
- `season_id`、`season_name`：季 ID 和名称。
- `library_id`：所属媒体库 ID。
- `path`：本端 `Item.Path` 的物理 STRM／视频路径。
- `pick_code`：关联的 PickCode。
- `media_source_path`：媒体源播放路径，与物理 `path` 分开。
- `index_number`、`parent_index_number`：集号 / 季号。
- `production_year`：年份。
- `premiere_date`：首播日期。
- `date_created`、`date_modified`：时间字符串。
- `item_created_at`、`item_modified_at`：对应 Unix 秒时间戳（v75 分别由 `date_created_time`、`date_modified_time` 重命名）。
- `is_folder`：是否文件夹。
- `last_seen_sync_run`：全量同步批次标记，用于按媒体库清理旧条目。
- `last_seen_at`：最近一次被全量、增量或 Webhook 同步看到的时间戳。
- `part_count`：主项已确认分段数量。
- `part_of_item_id`：AdditionalParts 确认的主项远端 ID；独立 Video 查询不清除已确认关系，主项完整响应可解除消失成员关系。
- `version_of_item_id`：已确认版本组根；数字 Emby 按最小数值 ID、Jellyfin 按规范化 GUID 取稳定根，不因查询入口改变方向，也不按标题聚合。
- `snapshot_id`、`generation`：当前不可变证据与物理代际，普通更新时间不是代际。

SQLite 的非唯一成员索引 `idx_emby_server_part_lookup (media_server_type, server_id, part_of_item_id)` 与 `idx_emby_server_version_lookup (media_server_type, server_id, version_of_item_id)` 按本端服务器读取完整成员。直接 item 查询使用 `media_server_type + item_id`。`EnsureEmbyMediaLookupIndexes` 独立于同步文件表，在初始化、`74 → 75` 升级、修复与恢复时建立复合索引，单表恢复不依赖另一张表存在。PostgreSQL 不创建这两个 SQLite 专用索引。

### `media_server_item_sync_files`

两端媒体项与同步文件的关联表（v75 由 `emby_media_sync_files` 重命名）。

- `media_server_type`：本端归属，旧行默认 Emby；不能仅凭同名远端 ID 查询关联。
- `sync_path_id`：同步目录 ID。
- `item_id`：字符串形式的真实远端 `media_server_items.item_id`（v75 由 `emby_item_id` 重命名），不是本地 `media_server_items.id`，也不是 GUID 的数字映射。
- `sync_file_id`：同步文件 ID。
- `pick_code`：PickCode。
- `snapshot_id`：本次关联所属不可变快照。
- `source_id`：本端 MediaSource.Id，独立于远端条目 ID。

### `media_server_index_states`、`media_server_item_states`、`media_server_item_evidences`

三表均沿用 BaseModel 的 Unix 秒时间，v75 分别由 `emby_index_states`、`emby_item_states`、`emby_item_evidences` 重命名。每端各连接一台服务器，三表均保存 `media_server_type`；普通读取必须传入合法类型，不能默认或猜测归属。

- `media_server_index_states`：按 `media_server_type` 唯一保存每端一行，不以 ID=1 作为公共查询条件，保存核验的 `server_id`、同步范围摘要 `config_key`、服务连接摘要 `server_config_key` 和单调递增 `revision`。条目读取前取版本；PostgreSQL 独立普通组以共享行锁核验，并用包含媒体类型的条目 ID 事务锁保护首次插入，复杂组、清旧与删除登记持排他锁；同步目录删除和文件账本批量写入在首次来源写入前取得同一排他保护，但不推进版本。SQLite 以写事务保护核验和提交。实例或有效配置范围变化使旧版本失效并清除旧成功水位；不因全库模式下无效的选库字符串变化重置。
- `media_server_item_states`：`media_server_type + server_id + item_id` 唯一，保存 `generation`、`evidence_id`（v75 由 `snapshot_id` 重命名）、`identity_key`、`deleted` 和屏障 `revision`。删除屏障只允许经独立核验的调用方释放，释放仍递增本端索引版本。
- `media_server_item_evidences`：按 `media_server_type + server_id + item_id` 索引，保存同步范围／独立服务连接摘要、代际、内容摘要及 `item_json`、`sources_json`、`files_json` 和 `sidecars_json` 文本。媒体快照保留来源 ID／ItemId，文件证据冻结 SyncFile、来源、账号主体、根目录、物理 file_id、大小／哈希／mtime 及候选不完整原因。
- `sidecars_json` 只接受版本 2 元数据封装，包含 `exclusive_files`、`scoped_files`、`directory_scopes`，三个集合都必须存在，空集合写为 `[]`。旧旁车数组、空字符串、损坏数据或未知封装版本使读取失败；构建、执行计划及复制成员证据均不得自动转换旧格式，也不能用当前账本补造历史身份。
- 版本 2 封装新增可选 `media_directories`，独立记录本端已观察的媒体角色、路径、条目和季号；没有文件绑定也保存，角色本身不提供网盘目录权限。旧有效版本 2 缺少此字段仍可读，不改变原三个必需集合的校验。
- `evidence_kind=jellyfin_managed_movie` 表示 Jellyfin 原生 Movie 已确认关联到受管文件，并以核对过的文件路径提供电影目录角色；该角色仍需有效根及稳定目录链才能形成 `directory_scopes`。沿用版本 2 结构，不新增表、列或 schema 版本，不为历史冻结收件补造此字段。
- `sources_json` 保存每个来源的 ID、ItemID、脱敏路径、PickCode，以及可确定的来源类型、账号 ID／主体和稳定对象种类／键。来源的 `reference` 保存实际媒体服务器路径、访问根和路径对应；自动对应还保存原定位根及账号依据，供提交和删除时复核。已绑定文件的 `reference` 与 QMediaSync 管理路径分开，外部自动定位的本地根不等于用于网盘目录归属的 `sync_path_id`。自动引用保存在原有 JSON 快照中，不写回 `media_server_configs.path_mappings_json`，不从历史记录事后补造；旧引用按原有语义处理。无法恢复的历史账号线索保持缺失，不从脱敏 URL 猜测；后续正常同步才能补充新观察。
- 自动引用的可选字段 `auto_sync_path_id` 标识本地定位根，`auto_root_identity` 保存该根的身份摘要，包含原账号主体及影响定位的根信息。它们与表达媒体结构归属的 `sync_path_id` 分开；缺少自动字段的历史引用保持原语义，不迁移或重新推导旧通知。
- `config_key` 只约束同步提交与水位；删除身份使用 `media_server_type + server_id + server_config_key`，同步选库变化不会使同一服务的历史删除证据失效，也不构成删除白名单。
- 新增历史证据去除播放 URL 中 userinfo、签名等查询凭据；已有播放字段继续使用原兼容语义。OpenList 可用对象 ID、SHA1、MD5 单独保存，不能将路径型 FileId 当作文件代际。
- OpenList 账本及冻结文件的 `pick_code` 可保留脱敏下载 URL，该值不参与远端删除身份比较；继续使用独立对象 ID／哈希及既有大小、时间和位置核验，不改写历史目标键。
- 完整全量只清当前媒体项／关联，不删除状态与历史证据。完整父项响应已不包含仍带删除屏障的旧成员时，仅按旧快照／代际条件清当前媒体项的成员边；不改变该成员的 `Deleted`、状态快照／代际、历史成员证据、关联或已保存删除工作，不能准入未实际读到的 part。当前成员视图因此可与待核验的历史成员证据不同。清理历史记录不得删除仍被未完成删除任务或活跃状态引用的证据。
- 旧索引不做推断回填，成功同步后建立真实证据。账号／根／物理路径或独立文件代际不完整时保留 `reason`，不能将候选直接用于网盘删除。

完整全量清旧在同一事务内按媒体库和批次固定本地主键集合，通过这些主键对应的真实 `item_id` 删除关联，再删除固定主键的媒体项。两库均按有界批次执行，后续批次失败也回滚此前删除；批量差异不改变清理范围与历史保留，验证方法见 [旧索引清理对照](../engineering/verification.md#emby-本地资料与外部-strm-验证)。

`media_server_item_memberships`（v75 由 `emby_item_memberships` 重命名）是状态所引用历史证据的派生成员索引，嵌入 BaseModel 并纳入 `AllTables`。保存 `media_server_type`、`server_id`、`server_config_key`、`item_id`、`evidence_id`（v75 由 `snapshot_id` 重命名）、`item_type`、`part_of_item_id`、`season_id` 和 `series_id`；媒体类型、服务器与条目唯一，分段父项、季和剧分别按本端服务器／连接建立复合索引。查询核对 `state.evidence_id`（Go 字段 `SnapshotID`），再由原证据验证实际归属，不以派生行提供删除授权。普通快照提交、早期观察采用及无屏障成员关系解除同事务更新投影；带屏障成员仅脱离当前展示关系时保留历史投影。当前媒体索引清空不影响历史成员查找。

批提交在当前事务内预读成员投影，完全一致时跳过 UPSERT；缺行、字段变化及历史 SQL NULL 仍需补齐，条件 UPSERT 保留原 CreatedAt。SQLite 可复用同事务内构造的 evidence 条目，PostgreSQL 从 evidence JSON 构建；持久格式、完整性验证、修复和恢复重建来源均不改变。

[目录清理策略](../architecture/emby-library-sync.md#已采纳的目录清理策略)复用上述文本列，不增加 SQL 列或数据库版本。目录证据保存真实媒体类型／条目 ID、来源账号、同步根、目录自身 ID／父 ID、实际路径及父链；目录的大小／mtime 不作为文件式代际。层级元数据保存独立文件身份和对应的季／目录范围，不能凭当前文件名补造历史归属。

收件在 `input_json.cleanup_policy` 冻结版本 2 政策，授权经过核验的 Movie／Season／Series 目录内容清理及视频／专属旁车共同批删；目录还必须有相应历史 scope。旧数组和缺失、旧版或未知政策不再提供删除权限。重新同步可以为之后的通知建立新证据，但不改写已保存的事件。媒体目录计划保存可信根、已知成员及 `covered_keys`／`covered_by` 关系，不强制枚举陌生文件或为其伪造 owner。已知成员随目录完成不代表其原文件 ID 已在所有位置独立查证缺失。

### `media_server_webhook_records`、`media_server_webhook_targets`

两表均嵌入 BaseModel，时间为 Unix 秒，v75 分别由 `emby_webhook_records`、`emby_webhook_targets` 重命名，纳入 `AllTables` 的建表、修复、JSON Lines 备份和恢复。没有独立消息平台或前端任务模型。

- `media_server_webhook_records`：每次接收独立插入，`media_server_type`、`event`、`item_id`、`item_type`、`server_id` 和 `server_config_key` 固定输入范围；不将 item ID／事件日期当作永久去重键。`authorized` 固定接收时授权，关闭期间事件不能因后来启用而补删。`74 → 75` 迁移在统一配置键算法后同步重写 `media_server_index_states`、`media_server_item_evidences`、`media_server_webhook_records`、`media_server_webhook_targets`、`media_server_observed_evidence_indices`、`media_server_item_memberships` 及 `webhook_records.input_json` / `plan_json` 内的摘要键。
- `payload_json` 只保存规范化、脱敏字段；条目名称字段（`item_name`／`series_name`／`season_name`）经 URL 脱敏、控制字符剔除与限长后仅用于诊断展示，不参与身份或删除授权。`input_json` 保存收件时冻结的成员和文件身份；`plan_json` 在任何远端删除前保存完整计划。上述身份与授权不得在重试中替换。删除计划只接受版本 2 清理政策；可执行收件中的缺失、旧版或未知政策按 `unresolved` 收尾，不再进入旧顺序执行路径。
- 升级前冻结的 `input_json` 和 `plan_json.input` 中，`owners[].links[].emby_item_id` 可为旧无符号整数 JSON；读取时精确转换为十进制字符串，兼容当前字符串格式，不经过浮点数。保存计划时按兼容解码后的输入及计划核对一致性，仍拒绝身份、授权或目标变化；不回写已有冻结 JSON，不重置重试次数或自动重开终态通知。
- 删除时按需取得的来源补充身份保存到计划，关联原来源及 owner 的快照／代际并记录真实读取时间，不回写 `input_json` 或历史 `files_json`。重试和恢复仍核验这份原对象与来源关系，不能扩大旧通知授权或使用新资料伪造历史整目录权限。
- 增强候选只在已有历史成员范围内核对，匹配结果保存为 `input_json.candidate_keys`；缺少映射记录原因，不扩大删除范围。明确路径或候选身份冲突的事件保持 `unresolved`，不对正确当前身份登记删除屏障。
- `observation_json` 引用提前查询取得的不可变证据及预期条目状态行 ID、状态版本、旧快照和代际；保存早期观察不改当前媒体项、关联或同步水位。读取前的 token 同时记录不可变证据 ID 高水位，保存观察时拒绝对应条目在读取期间才提交的新快照；不因其他条目提交而拒绝。删除收件只在该条目的预期状态仍匹配且未删除时采用，再与删除屏障和事件一起原子保存；本端其他条目删除导致的索引版本变化不丢弃这份已保存的独立观察。此前删除因 API 故障留下屏障而实际条目仍存活时，全量／增量同步在读取前版本下分页取得屏障候选，单条同步只读取目标及实际关联组，完整核验实际存活的物理项集合；`new/modified` 另核验领取且集合必须包含事件主 ID。共同 helper 先核对整个实际读取集合的服务器、版本、证据水位与当前屏障，再一次事务释放匹配屏障并使本端索引版本增加 1；任一冲突或写失败整组回滚。主项、确认分段与版本一并恢复，必须丢弃解除前的全部响应并重新取 token/GET，旧删除的状态与授权不改变。隐藏 part 无法直接枚举时，只把同服务器／连接且状态一致的历史 `PartOfItemID`／`VersionOfItemID` 补为只读父项查询入口；仍须由实际 GET／AdditionalParts 返回的完整物理身份决定是否准入，不能把历史父项关系本身当作成员存活证明。
- `deletion_revision` 是本次登记屏障的版本；`claim_token` 只属于本次领取。领取后所有状态／计划／结果写入都核验记录 ID、领取令牌与 `running`，旧执行者不能覆盖恢复后的结果。
- 删除收件采用早期观察时，同事务协调匹配原状态的已有 `media_server_items.snapshot_id/generation` 与 `media_server_item_sync_files`；关联按已采用证据的 `files_json` 重建，不能把旧文件关联改标为新快照或用当前账本补造身份。没有当前索引时不新增；索引展示字段、全量批次和同步水位保持原值。写入失败时连同状态、屏障和收件一起回滚。
- `status` 为 `pending`、`running`、`retry`、`unresolved` 或 `done`；`attempts`、`next_attempt_at`、`reason` 保存有界重试与未解决原因。`observed_at` 区分尚未取得早期观察机会的新通知。启动将遗留 `running` 恢复为 `retry`，保留计划、逐目标结果和重试次数；忙时／取消不消耗网络失败次数。
- `media_server_webhook_targets`：从已核验父收件 `webhook_record_id`（v75 由 `record_id` 重命名）继承媒体类型，`webhook_record_id + target_key` 唯一，`target_json` 固定执行文件、成员和目录证据；`outcome` 区分确认删除、原身份已不存在、证据不足和失败。成功不回退为失败。发送前登记 `execution_attempts` 并增加 `attempts`，同次写入共用 attempt ID，结果保存不重复计数。共同批次的目标集合只在操作首行保存一次，其他成员引用同一 attempt，避免目录成员数增长造成重复存储。跨事件成功按服务／连接和物理代际复用，其中百度 `PickCode` 承载的 `fs_id` 也参与目标键，不能把同路径、大小和 mtime 的替换文件当成旧成功；仍需核验当前授权与身份，已完成原对象重新出现时不得再次删除。
- `sidecars_json` 的读取规则见上节；专属及层级元数据都需要删除前的账号、根、文件 ID 和代际证据，不在收到删除时用当前同名文件补造历史。

批次按当前 claim 保存实际逐目标结果；只有目录结果为 `deleted` 且原因为 `confirmed_directory_operation` 时，其结果与覆盖的已知成员才在同一事务完成，成员原因标明 `covered_by_directory:<key>`。目录 `already_absent` 不自动完成成员，首次或异常恢复时须独立确认已知目标。整体 false、超时或断线不代表整个批次未执行，恢复先按原身份确认；已完成目标不重发。未匹配的 attempt、失效 claim、目标冲突或超限写入失败保留原记录。未知目录内容不生成虚构的逐目标结果或数量。

版本 2 目标达到发送次数上限后，未完成目标仍可按冻结身份执行只读确认；次数上限只禁止再次发送删除。确认缺失保存 `already_absent`，原对象仍在则停止删除并保留未解决结果，查询失败沿用现有有界收件重试。确认不新增发送 attempt、不增加目标发送次数，结果仍由当前 claim 保存。`FinishedAt` 只表示保存过 attempt 结果，不能证明远端结果已经确定；有无该时间都不能替代缺失核验。目录缺失仍需分别确认未完成的已知成员。目录发送与文件回退共用各成员的发送预算，登记新 attempt 时在事务内检查所有未完成参与者，不能通过再次整删让某成员超过 4 次；已确认完成的覆盖成员不再计入后续目录登记，同次发送 guard 的重复调用仍复用原 attempt。

同条目的多份 `observation_json` 引用按不可变证据 ID 降序校验，选择预期状态仍匹配的最新证据后再判断事件成员范围；收件行 ID 和秒级 `observed_at` 不作为新旧依据。最新有效证据明确移出本次范围时，收件事务把排除集合传给候选冻结，阻止 `state→evidence` 中的旧成员关系再次选入；排除者不进入冻结 owner、目标或删除屏障，当前状态及历史证据保持原样。归属不明或状态不匹配的观察不能产生排除权限。

`media_server_observed_evidence_indices`（v75 由 `emby_observed_evidence_indices` 重命名）是上述观察的派生查询表，嵌入 BaseModel 并纳入 `AllTables`。保存 `media_server_type`、`record_id`、原引用位置 `ref_index`、`evidence_id`、服务器与连接身份，以及 `item_id`、电影分段父项、季和剧 ID；`record_id + ref_index` 唯一，另按媒体类型、服务器／连接与条目、分段父项、季、剧建立查询索引。它只定位候选，不提供删除授权；完整预期状态仍取原 `observation_json` 并核对不可变证据。

收件先合并本次主项、历史观察中曾属于该范围的条目及成员索引定位的旧成员，再查询本端这些条目在所有历史成员范围下的观察，按每批最多 500 个 ID 读取原记录、证据和状态。不能仅查询仍在本范围的最新观察，否则会漏掉移出记录；不能先按条目去重再验证状态，否则无效新观察会遮住有效旧观察。采用、排除和冻结继续在同一索引写锁事务中执行。早期观察候选和冻结共用按范围查询的成员索引，季／剧还纳入仅通过分段父项确认的 Video；无关状态证据不再逐条加载和解析。读取随相关成员及其观察数量增长，不承诺任意删除范围都具有固定成本。

新观察与派生行在同一事务保存。65→66 升级直接创建完整观察及成员索引结构，版本 65 没有相应历史需要回填；数据库修复从原收件重建观察索引，从状态引用的原证据重建成员索引。备份恢复不信任归档中的派生行，先使旧索引失效，再在全部原表恢复成功后统一重建，原表恢复或重建失败都不能发布索引或沿用旧索引继续收件。原始事件、证据及预期状态不因重建而改写。

首次清单失败后的原 ID 缺失确认复用现有 `outcome=already_absent`：计划、目标及这些初始结果须在当前 claim 下同事务保存，失败整体回滚。重启后历史旁车候选已是完成结果，不能进入删除执行；查询暂时失败则保持计划未保存，以便重建完整清单。

本地收尾只处理明确指定且已独立确认原 ID 消失的冻结成员，复核当前服务器连接、领取令牌、删除版本、快照、代际与不可变证据；保留新 ID、`SyncFile` 和历史证据。复用成功结果进行收尾也核对证据与删除状态，不能清掉已重新准入的存活条目或备份恢复后碰巧同 ID 的不同对象。

每条新增身份快照／持久收件／目标记录的 JSON 编码限制为 8 MiB，后续诊断先脱敏并截断到 4 KiB；包含诊断更新的记录仍低于[备份恢复的单条记录上限](../operations/database.md#恢复与风险边界)。超限收件整体回滚，超限计划不执行。原始 Webhook 输入另有入口大小限制。恢复旧备份可能保留缺少模型文件的新表，因此后台不能仅凭行 ID 认定一致，仍须校验连接、证据、代际、账号和文件身份。运行生命周期及备份暂停规则见 [媒体库同步](../architecture/emby-library-sync.md)。

### `media_server_libraries`

本端媒体库基础表，`media_server_type` 保存固定归属（原 `emby_libraries`，版本 `75` 重命名并新增 `locations_json`）。

- `media_server_type`：媒体服务器类型（`emby` / `jellyfin`）。
- `name`：媒体库名称。
- `library_id`：本端媒体库 ID。
- `sync_path_id`：关联的同步目录 ID，`0` 表示未关联。
- `locations_json`：媒体库根路径列表 JSON 数组字符串，默认 `'[]'`；媒体库列表拉取与同步期间自动从媒体服务器 `VirtualFolders` 同步最新 `Locations`，供无 `sync_path_id` 场景的最长前缀反向匹配与定向刷新使用。

### `media_server_library_sync_paths`

本端媒体库与同步目录的关联表（原 `emby_library_sync_paths`），`idx_lib_sync_path` 为 `media_server_type + library_id + sync_path_id` 联合唯一索引。

- `library_id`：媒体库 ID。
- `sync_path_id`：同步目录 ID。
- `library_name`：媒体库名称。

### `media_server_refresh_tasks`

两端刷新任务共用本表（原 `emby_library_refresh_tasks`），保存 `media_server_type` 与原 `server_id`；同端同实例才合并目标。旧媒体库刷新和 STRM 更新后的 item 定向刷新共用本表；去抖、等待和执行协调见 [媒体库同步](../architecture/emby-library-sync.md)。

- `task_key`：与 `media_server_type + server_id` 联合唯一的刷新目标 key。媒体库刷新使用 `library:<library_id>`；item 定向刷新使用 `item:<item_id>`。
- `library_id`：真实本端媒体库 ID。item 定向刷新在无法可靠解析媒体库时为空，不再混入 item 标识。
- `target_name`：媒体库名称或 item 名称（原 `library_name`）。
- `sync_path_ids_json`：关联的同步目录 ID 列表，JSON 字符串（原 `sync_path_ids_str`）。
- `target_type`：刷新目标类型，`library` 表示媒体库刷新，`item` 表示 Emby item 定向刷新；旧数据为空时按 `library` 兼容。
- `item_ids_json`：item 定向刷新目标 ID 列表，JSON 字符串（原 `item_ids_str`）。
- `item_recursive`：item 定向刷新是否递归。Movie、Video、Episode 默认为非递归；Season、Series、Folder 默认为递归。
- `fallback_library_id`：item 定向刷新失败时可使用的已解析媒体库 ID；旧值仅作为 hint，本地 item、sibling Episode 和 Ancestors 证据优先。
- `fallback_library_name`：回退媒体库名称。
- `status`：任务状态，`pending`、`refreshing`、`completed`、`failed`、`cancelled`。
- `last_event_at`：最近一次事件时间戳。
- `refresh_after_at`：去抖后的刷新执行时间。
- `deadline_at`：最长等待时间。
- `last_checked_at`：最后检查时间。
- `last_refresh_at`：最后刷新时间。
- `error`：错误信息。

刷新目标解析、任务合并、等待和取消属于运行时协调行为，见 [媒体库同步](../architecture/emby-library-sync.md)；本表只保存其持久化状态。

### `request_stats`

请求统计表。

- `requested_at`：请求时间戳（Unix 秒，原 `request_time`）。
- `url`：请求 URL。
- `method`：请求方法。
- `duration_ms`：响应时长，单位毫秒（原 `duration`）。
- `is_throttled`：是否被限流。
- `account_id`：关联账号 ID，默认 `0`。

### `download_tasks`

数据库下载队列表（原 `db_download_tasks`）。

- `account_id`：账号 ID。
- `sync_file_id`：对应同步文件 ID。
- `sync_path_id`：STRM 同步下载任务所属同步目录 ID，用于 Emby 刷新任务判断对应目录是否仍有未完成下载；旧数据可能为 `0` 或 `NULL`，系统会回退到 `sync_file_id` 关联 `sync_files` 判断。
- `source_type`：任务来源账号类型，`115`、`local`、`openlist`、`baidupan` 或媒体提取专用 `emby_media`／`jellyfin_media`。
- `remote_file_id`：远端服务实际返回的稳定文件 ID。115 为文件 ID，OpenList 仅在 API 返回非空对象 ID 时填写，百度为 `fs_id`；不支持或不可得时为空。
- `file_name`：文件名。
- `remote_path`：远端目录路径，不含文件名。
- `remote_full_path`：创建任务时确定的远端完整文件路径，包含文件名；后续远端改名或移动不会回写历史任务。
- `remote_pick_code`：115 PickCode；仅 115 使用。
- `remote_sha1` / `remote_md5`：115 与 OpenList 保存远端明确提供的内容 SHA1 / MD5，不使用本地计算值或 OpenList 私有哈希兜底。百度下载沿用 `remote_md5` 保存列表 `md5` 字段的云端哈希，它不保证等于文件内容 MD5，即使形式为 32 位十六进制也不能用于内容校验。已有任务、重试和备份恢复保留该值；下载校验规则见[同步调度](../architecture/sync-orchestration.md#sync-记录与执行状态)。
- `remote_download_url`：OpenList 签名直链或旧 Emby 媒体提取地址，仅下载 worker 使用，序列化时排除，HTTP / SSE 和前端均不可见。
- `media_server_item_id`：两端提取的真实条目 ID（原 `emby_item_id`），仅 worker 使用，序列化时排除。
- `media_server_id`：新提取任务的原媒体服务器身份，仅 worker 使用，序列化时排除；新任务不保存 URL／密钥，旧 URL 任务保持空值，不追填历史身份。
- `local_source_path`：本地复制任务的源路径，仅 worker 使用，序列化时排除。
- `dedup_scope_hash`、`dedup_locator_hash`：活跃下载任务去重范围和来源定位值的 SHA-256 摘要，仅数据库约束、创建竞争处理和失败重试使用，序列化时排除；不重复索引 OpenList 或 Emby 的签名直链。
- `local_full_path`：本地落盘路径。
- `replace_baseline`：允许替换的旧文件大小、纳秒修改时间及完整 SHA256；为空时只补缺失文件。
- `published_sha256`：临时文件校验通过后保存的内容 SHA256，用于发布成功但完成状态未保存时恢复。两个字段仅供任务执行和备份恢复使用，不在队列 API 中展示。
- `source`：下载来源，`strm_sync`、`local_file`、`emby_media` 或 `jellyfin_media`。
- `status`：下载状态。
- `file_size`：文件大小（原 `size`）。
- `started_at`、`ended_at`：开始和结束时间戳（原 `start_time`、`end_time`）。
- `error_message`：错误信息（原 `error`）。
- `mtime`：下载完成后要回写的文件修改时间。
- `retry_count`：重试次数。
- `last_retried_at`：最近重试时间（原 `last_retry_time`）。

说明：

- `source` 的存储值在版本 `43` 迁移中从展示文案统一成稳定枚举值。
- `source_type` 仍然表示账号来源，不等于 `source`。
- 活跃下载任务的去重范围为 `source + source_type + account_id + sync_path_id +` 来源对应的远端定位值；`sync_path_id=0` 的临时任务改以本地目标路径隔离。不同账号、存储类型或同步目录的相同远端 ID 不能互相阻止入队。范围与定位值以摘要写入部分唯一索引 `idx_download_tasks_active_target`，`pending`、`downloading` 两种活跃状态由数据库最终保证；应用层预检查仅用于返回明确状态。
- 定位值为 115 / 百度 / 一般来源的 `remote_file_id`，OpenList 优先对象 ID、缺失时使用隐藏直链，local 使用隐藏源路径，新媒体提取使用原 ServerID 与条目 ID，旧 Emby 使用隐藏提取地址。定位为空的历史任务不参与约束；失败任务可保留为历史并创建替代任务，手动或自动重试时若已有活跃替代任务则保持失败状态和原重试信息。
- local 和媒体提取任务不伪造远端路径、文件 ID、PickCode 或哈希；OpenList 缺少对象 ID 时文件 ID 保持空，下载直链只存入隐藏字段。
- 下载候选在队列锁外批量读取，随后以 `pending → downloading` 条件更新领取；同一任务 ID 只入队一次，过期候选不能重复领取。这不扩展共享下载队列原有的启停／排空保证。
- 用户清空下载队列等待任务时，系统会取消受影响同步目录对应的待刷新媒体库任务；暂停队列和重试失败任务不会取消媒体库刷新任务。

### `upload_tasks`

数据库上传队列表（原 `db_upload_tasks`）。

- `source`：上传来源，`strm_sync`、`scrape_organize` 或 `directory_monitor`。
- `account_id`：账号 ID。
- `sync_file_id`：同步文件 ID。
- `scrape_media_file_id`：刮削文件 ID。
- `sync_path_id`：同步目录 ID，目录监控上传和后续 STRM 生成使用。
- `directory_upload_rule_id`：关联 `directory_upload_rules.id`（可空 `*uint`，独立或绑定规则均记录）。
- `source_type`：任务来源账号类型，`115`、`local`、`openlist`、`baidupan`；媒体提取来源不用于账号／同步目录配置。
- `local_full_path`：本地完整路径。
- `relative_path`：目录监控源文件相对监控根目录的路径。
- `source_fingerprint`：目录监控源文件 fingerprint，格式为 `v1:size:mtime_ns`，不包含 ctime、inode 或文件内容 hash。
- `remote_file_id`：本次上传完成后远端返回的稳定文件 ID；创建和传输阶段为空，不再复用为目标路径或被覆盖的旧文件 ID。
- `remote_full_path`：创建任务时确定的远端完整目标路径，包含文件名；上传去重和后续 STRM 路径推导使用该字段。
- `remote_parent_id`：远端父目录 ID（原 `remote_path_id`），仅来源实际提供时填写；115 为父目录 ID，其他不提供稳定 ID 的来源为空。
- `remote_pick_code`：115 上传完成后远端返回的 PickCode。
- `remote_sha1` / `remote_md5`：远端响应明确返回的 SHA1 / MD5。115 仅接受回调或文件详情中的 SHA1；百度上传成功时把 `xpan/file/create` 的 MD5 写入 `remote_md5`。
- `replaced_remote_file_id`：覆盖上传且旧远端文件删除成功后记录的旧文件 ID；115 使用文件 ID，百度使用 `fs_id`，OpenList 使用非空对象 ID；非覆盖、删除失败或来源未提供稳定 ID 时为空。
- `file_name`：上传文件名。
- `status`：上传状态。115 上传在远端已确认完成、但本地结果落库和 STRM 入队等收尾尚未完成时，会先处于 `5`，队列阶段字段为 `remote_completed_pending_finalize`，前端显示为“等待完成处理”；执行收尾的 worker 会原子抢占为 `6`，队列阶段字段为 `remote_completed_finalizing`，前端显示为“正在完成处理”。
- `file_size`：文件大小。
- `local_mtime`：上传前本地源文件秒级 mtime，保留用于历史兼容和排查；目录监控源文件执行前和删除前校验使用 `source_fingerprint`。
- `local_mtime_ns`：上传前本地源文件纳秒级 mtime，用于目录监控源文件 fingerprint 和后续幂等关联。
- `uploaded_bytes`：已上传字节数，用于上传队列展示和恢复进度快照。
- `upload_result`：上传结果，`unknown`、`rapid_upload`、`multipart_uploaded`、`remote_exists` 或 `skipped_after_rapid_wait`。
- `resume_state`：断点续传状态，`none`、`new_session`、`resumed_session` 或 `session_expired_restarted`。
- `rapid_wait_attempts` / `rapid_wait_until`：秒传等待尝试次数和截止时间。
- `error_message`：错误信息（原 `error`）。
- `started_at`、`ended_at`：开始和结束时间戳（原 `start_time`、`end_time`）。
- `retry_count`：重试次数。
- `last_retried_at`：最近重试时间（原 `last_retry_time`）。
- `source_cleanup_status`：目录监控上传后的源文件清理状态，`none`、`pending`、`completed` 或 `failed`。
- `source_cleanup_error`：源文件清理失败原因。
- `source_deleted_at`：源文件删除时间戳。
- `is_season_or_tvshow_file`：是否为剧集或电视剧文件。

运行时字段：

- `upload_phase`：上传阶段，仅用于队列列表和 SSE 展示，不入库。
- `upload_speed_bytes`：最近一次进度事件计算出的上传速度，不入库。
- `progress_percent`：根据 `uploaded_bytes / file_size` 计算的进度百分比，不入库。
- `total_parts` / `uploaded_parts`：从 `upload_sessions` 补齐的分片进度展示字段，不入库。

说明：

- 115 上传任务完成后会保存 `upload_result`、`resume_state`、`uploaded_bytes`、远端文件 ID、PickCode 和远端确认的 SHA1。`upload_result=remote_exists` 表示远端同路径文件 SHA1 和大小均匹配，因此跳过真实上传；`upload_result=rapid_upload` 会在秒传成功后按 `file_id` 查询详情补齐远端 mtime 和可得 SHA1。115 官方秒传返回不包含 mtime；`strm_sync` 上传依赖详情查询同步本地元数据 mtime，目录监控上传在详情查询失败时可先用 `file_id` 兜底，但不得把本地 session SHA1 写入公开任务字段。目录监控上传任务还会保存上传前本地文件 mtime、纳秒级 mtime 和源文件 fingerprint，上传执行前和源文件清理前都会校验当前文件 fingerprint，防止同路径文件被替换后误传或误删。目录监控上传远端结果确认后，会先把上传任务置为 `remote_completed_pending_finalize`，收尾 worker 通过条件更新抢占到 `remote_completed_finalizing` 后会清除上一次收尾错误，再保存任务最终结果、创建 STRM 任务和推进 processed 账本；如果收尾失败，会退回 `remote_completed_pending_finalize` 供上传队列重试，进程重启时遗留的 `remote_completed_finalizing` 也会恢复为等待完成处理。目录监控上传完成并保存任务最终结果后，会按 `upload_result` 把对应 `directory_upload_processed_files.result` 标记为 `uploaded_pending_strm` 或 `remote_exists_pending_strm`；STRM 入队成功后才更新为 `uploaded` 或 `remote_exists` 终态；STRM 入队失败时更新为 `strm_enqueue_failed`，后续扫描会重试 STRM 入队而不是重新上传；`skipped_after_rapid_wait` 不会写入终态。
- 所有上传入口保留应用层预检查以返回明确状态，但部分唯一索引才是并发创建的最终保证。失败任务可以保留为历史记录并创建替代任务；手动或自动重试失败任务时，若同一范围已有活跃替代任务，旧任务保持失败且不递增重试次数。
- 115 上传任务成功后，`strm_sync` 和 `directory_monitor` 来源会按远端文件 ID / PickCode 创建 `strm_generation_tasks` 记录；刮削整理来源仍只执行原有后处理。历史 `strm_sync` 上传缺少完整路径时，只能在实际入队后处理时按其新完成文件 ID 查询一次详情，结果只用于该 STRM 任务，不能回写上传任务；查询失败必须显式失败，不能把文件 ID 当路径。

### `upload_sessions`

115 上传会话表，保存上传初始化、断点续传和 OSS multipart checkpoint。STS 临时凭证不写入本表。

- `upload_task_id`：关联 `upload_tasks.id`，唯一。
- `account_id`：115 账号 ID。
- `local_full_path`、`file_name`、`file_size`、`local_mtime`、`local_signature`：本地文件恢复校验信息。
- `file_sha1`、`preid`：115 秒传、续传和本地 session 复用校验所需文件签名；`file_sha1` 不写入 OSS callback，`CompleteMultipartUpload` 中的 `${sha1}` 由 OSS 基于最终对象回填。
- `parent_file_id`、`target`、`file_id`、`pick_code`：115 调度和远端定位字段。
- `sign_key`、`sign_range_start`、`sign_range_end`、`sign_val_sha1`：二次认证相关字段。
- `last_init_at`、`last_resume_at`：最近一次 init / resume 调度时间。
- `callback`、`callback_var`：OSS complete 时需要带回 115 的回调参数。
- `bucket`、`object`、`endpoint`、`region`、`upload_id`：OSS multipart 调度信息。
- `part_size`、`total_parts`、`uploaded_bytes`、`uploaded_parts`、`last_part_number`、`last_part_etag`：分片进度快照。
- `status`：上传会话状态，`init`、`rapid_waiting`、`multipart`、`completing`、`completed`、`aborted`、`failed`。
- `resume_state`：恢复状态。
- `rapid_wait_until`、`rapid_wait_attempts`：秒传等待状态。
- `retry_count`、`last_error`、`last_progress_at`：重试和排错信息。
- `upload_started_at`、`completed_at`：上传开始和完成时间。
- `complete_callback_state`、`complete_callback_error`：OSS complete 后 115 callback 业务状态。
- `completed_file_id`、`completed_pick_code`、`completed_parent_id`、`completed_sha1`、`completed_size`、`completed_mtime`：最终远端文件信息。

说明：

- `upload_task_id` 仍保持单任务一个当前 session。进程重启只恢复上传任务状态，不删除本表记录。
- 有效 session 重试时会先走 115 `/open/upload/resume`，再用 OSS `upload_id` 查询已上传 part 并跳过已完成分片。
- 本地文件大小、mtime、SHA1 或快速签名发生变化时，不复用旧 checkpoint；复用当前 session 记录写入新本地签名，清空 115 调度、OSS multipart、分片进度和完成态字段，将状态设为 `init`、恢复状态设为 `session_expired_restarted`，并在 `last_error` 留下废弃原因。上传执行会立即重新 init，不新增 session 历史记录，也不先标记上传任务失败。
- 本地签名仍匹配但 OSS 返回 `NoSuchUpload`、`InvalidUploadId` 等 checkpoint 已失效错误时，会将当前 session 标记为 `session_expired_restarted`，清空 `upload_id`、part size、已上传字节数和分片进度，并在同一次任务中复用当前 115 调度结果创建新的 OSS multipart。

### 版本 61、62 迁移与回退

版本 `60 → 61` 先增加新列，再仅使用已有任务和关联 `sync_files` 回填可靠数据：115 下载可回填文件 ID、PickCode、SHA1 和完整路径；百度的 `sync_files.v115_pick_code`（旧 `pick_code`）为可证明的 `fs_id`，回填到 `remote_file_id`，其历史 `sync_files.content_sha1`（旧 `sha1`）保存百度列表的云端哈希，只回填到 `remote_md5`，不作为内容摘要；OpenList、Emby 和 local 的旧执行定位分别迁入隐藏的直链、媒体条目 ID 和本地源路径。无法证明的路径、对象 ID、PickCode 或 SHA1 保持空，不发起远端补查。

上传任务由旧完成字段回填新完成身份；旧 `remote_file_id` 只有可证明为完整目标路径时才迁入 `remote_full_path`，只有可证明为 STRM 覆盖且新旧完成 ID 不同时才迁入 `replaced_remote_file_id`。迁移会删除 `completed_remote_file_id` 和 `completed_pick_code`，但不删除 `upload_sessions` 内部 checkpoint。若迁移在任一字段回填或两列删除之间中断，重试会跳过已清空 / 删除的旧列，并保留已经迁入的 PickCode、隐藏执行定位及完成身份字段。

迁移会为 `remote_full_path` 非空的活跃上传任务创建部分唯一索引（原 `idx_db_upload_tasks_active_target`，版本 `75` 重建为 `idx_upload_tasks_active_target`）。当前目标表达式对 115 使用 `id:<remote_parent_id>/<file_name>`，仅复用已有非空父目录 ID 和原名；其他来源或缺少这些字段的旧任务使用 `path:<remote_full_path>`。预检查、失败重试和索引使用同一表达式，拼平路径相同而父目录身份不同的 115 任务可以分别入队。同来源、账号和目标已有多个活跃任务时，先保留进度最高的一个（正在完成处理、等待完成处理、上传中、等待上传依次优先；相同状态保留 ID 最小者），其余任务标记为已取消并写入迁移原因，再创建索引。72→73 在事务中替换旧完整路径索引；74→75 在重命名表和列后重建为 `idx_download_tasks_active_target` 与 `idx_upload_tasks_active_target`。失败回滚任务调整、索引与版本，重启可重试。其他当前结构但缺索引的数据库在启动时补齐，不查询网盘或修改展示路径。

升级前必须备份数据库。版本 61 删除了旧列，回退到依赖它们的旧二进制不安全；升级期间不得让新旧二进制混合连接同一个数据库。

版本 `61 → 62` 不修改账号数据，只在创建唯一索引前检查 `name` 和 `user_id` 的重复非空值。发现重复时迁移保持在版本 `61`，管理员处理重复记录后可重新启动重试；已创建的唯一索引不应在存在重复数据时强制删除或改写账号。升级后回退到不识别这些唯一索引的旧二进制前，必须先确认旧版本不会写入重复身份值。

### `directory_upload_processed_files`

目录监控源文件处理账本，用于在服务重启、内存 TTL 过期或保留源文件不删除时保持幂等。

- `rule_id`、`sync_path_id`、`account_id`：目录监控规则、同步目录和账号 ID。
- `scope_hash`：规则处理范围哈希（v2 格式为 `v2\nrule=<id>\naccount=<id>\nmonitor=<path>\nremote_root=<path>\nremote_root_id=<id>` 的 SHA-256，刻意不含 `sync_path_id`，保证规则在绑定与解绑之间切换时零重复上传；查询时自动兼容历史含 `sync_path_id` 的 v1 账本并平滑迁移回填）。
- `source_key`：`scope_hash + relative_path` 的稳定哈希，唯一。
- `relative_path`、`local_full_path`：源文件相对监控根目录路径和本地完整路径。
- `source_fingerprint`：源文件 fingerprint，格式为 `v1:size:mtime_ns`。
- `file_size`、`local_mtime_ns`：生成 fingerprint 时使用的文件大小和纳秒级 mtime。
- `result`：处理结果，`queued`、`pending_replace`、`uploaded_pending_strm`、`remote_exists_pending_strm`、`strm_enqueue_failed`、`uploaded`、`remote_exists`、`skipped_existing` 或 `failed`。
- `upload_task_id`：关联 `upload_tasks.id`；`skipped_existing` 和 `failed` 可为空。
- `processed_at`、`last_seen_at`：处理时间和最近一次扫描看到同一源文件的时间。

说明：

- `uploaded`、`remote_exists` 和 `skipped_existing` 是终态幂等结果；同一 `source_key` 和 `source_fingerprint` 再次出现时会更新 `last_seen_at` 并跳过入队。
- `uploaded_pending_strm`、`remote_exists_pending_strm` 和 `strm_enqueue_failed` 表示远端上传结果已确认但 STRM 尚未成功入队；同一文件只重试 STRM 入队，不重新上传。`failed` 不是终态，后续扫描允许重试。
- 删除目录监控规则或同步目录时会清理关联记录。运行时的活跃任务判断、收尾、重扫和清理策略见 [上传与 STRM 处理](../architecture/upload-and-strm-processing.md)。

### `directory_upload_rules`

目录监控上传规则表。同时支持“绑定到同步目录”（`sync_path_id` 非空）和“独立目录监控”（`sync_path_id IS NULL`，可纯上传或独立生成 STRM）两种模式，支持 `115`、`baidupan`、`openlist` 三类网盘账号；通过 `/api/directory-uploads*` 独立管理接口或同步目录聚合接口管理。

- `sync_path_id`：关联同步目录 ID（`*uint`，可空；绑定模式下关联目标同步目录，独立模式下为 `NULL`）。
- `account_id`：上传账号 ID。
- `name`：规则名称。
- `source_type`：规则来源账号类型（`115`、`baidupan`、`openlist`）。
- `enabled`：规则自身是否启用；自 schema `75` 起 `sync_paths.directory_upload_enabled` 物理列已移除（改为非持久化派生字段），运行时直接加载 `directory_upload_rules.enabled = true` 的规则；通过同步目录聚合接口将 `directory_upload.enabled` 设为 `false` 保存时，会将该同步目录下全部绑定规则的 `enabled` 置为 `false`。
- `monitor_path`：本地监控目录。
- `remote_root_path` / `remote_root_id`：目标目录路径和目录 ID，二者都不能为空，且绑定模式下必须位于同步目录远端路径下。
- `recursive`：是否递归监控子目录，默认 `true`。
- `upload_metadata`：是否上传当前规则识别为元数据扩展名的文件，默认 `false`。
- `watch_mode`：监控模式，`auto`、`fsnotify` 或 `polling`。
- `stability_seconds`、`stability_check_interval_seconds`、`stability_required_count`：历史稳定性字段，新建规则写入内置默认值，运行时不读取 DB 值。
- `rescan_interval_seconds`：历史补偿扫描间隔字段，新建规则写入内置默认值 `30`，运行时不读取 DB 值。
- `startup_scan_enabled`、`processed_cache_ttl_seconds`：启动查漏和目录上传内存 TTL 去重参数。
- `delete_source_after_success`：上传成功且 STRM 生成成功后是否删除源文件，默认 `false`。
- `ignore_patterns_json`：忽略规则 JSON 字符串（原 `ignore_patterns_str`）。
- `overwrite_mode`：同名文件处理方式，`skip_same`、`fail_conflict` 或 `replace_conflict`，默认 `skip_same`。
- `strm_enabled`、`local_strm_path`、`custom_strm_config`、`strm_base_url`、`strm_url_path_mode`、`video_exts_json`、`meta_exts_json`、`exclude_names_json`、`exclude_name_regexes_json`、`min_video_size_mb`、`refresh_media_servers`：版本 `75` 新增的独立规则 STRM、过滤扩展名与媒体刷新字段（默认 `strm_enabled=true`、`custom_strm_config=false`、`strm_url_path_mode=-1`、`exclude_name_regexes_json='[]'`、`refresh_media_servers=true`）。

说明：

- 同一同步目录下允许多条规则，但完全相同的 `monitor_path + remote_root_path + remote_root_id` 组合会被拒绝。同步目录与规则通过聚合写接口在同一事务保存；完整请求、幂等和错误返回见 [同步目录聚合 API](sync-path-api.md)。
- 目录监控的文件发现、稳定性检查、内存去重、watch mode 自动降级、补偿扫描、同名文件处理和源文件清理属于运行时流程，见 [上传与 STRM 处理](../architecture/upload-and-strm-processing.md)。本表只保存该流程需要跨重启保持的规则配置。
- 规则运行配置在绑定模式下优先使用规则自身的 `directory_upload_rules.video_exts_json` 和 `directory_upload_rules.meta_exts_json`，为空时再回退读取所属同步目录的 `sync_paths.video_exts_json` 和 `sync_paths.meta_exts_json`；继承值不写回规则表。

### `strm_generation_tasks`

STRM 生成任务表，上传完成、远端已存在跳过和 [STRM Webhook](strm-webhook.md) 会共用该任务模型。

- `source`：任务来源，`upload_completed`、`webhook`、`remote_exists` 或 `scrape`。
- `task_type`：任务类型，`file`、`file_delete`、`directory_scan` 或 `batch_files`。
- `parent_task_id`：目录扫描或批量父任务 ID。
- `upload_task_id`：关联上传任务 ID。
- `sync_path_id`、`account_id`：同步目录和账号 ID。
- `directory_upload_rule_id`：关联 `directory_upload_rules.id`（可空 `*uint`）。
- `request_id`：外部/调用方请求标识（`size:128;index`）。
- `download_meta`、`refresh_media_servers`（原 `refresh_emby`）：Webhook STRM 生成选项，默认关闭；`download_meta` 只对 `source=webhook` 且 `task_type=file` 的任务生效。
- `file_id`、`parent_id`、`pick_code`、`path`、`file_name`、`file_size`、`sha1`、`mtime`：文件级 STRM 生成所需远端信息。
- `remote_paths_json`：115 文件任务的特殊父链，或目录任务入口校验已取得的完整组件 JSON（原 `remote_paths_str`），默认空，仅内部使用，不接收外部目标路径；组件恢复后仍按当前同步范围校验。新备份原样保留，schema 72 及以前的受支持备份恢复为空，不从拼平路径补造组件。
- `directory_id`、`directory_path`：目录级扫描或批量父任务信息。
- `total_items`、`accepted_items`、`failed_items`、`skipped_items`：总项、已完成、失败和跳过数量。`accepted_items` 是处理完成数量，不是 Webhook 的入队数量。
- `skip_reason`：规则导致跳过的原因；历史记录不推算跳过结果。
- `changed_items`、`new_meta_items`：父任务统计中发生 STRM 变更和新增元数据下载任务的子任务数量。
- `refresh_targets_json`、`refresh_submitted`：父任务收集的媒体刷新目标（原 `refresh_targets_str`）和是否已提交；独立 Webhook 或普通上传文件写入后的刷新提交失败也复用这两个字段及 `finalizing` 状态保存恢复依据，不新增列。新目标冻结媒体类型与原服务器身份，目标去重不跨端或实例；提交部分成功后，JSON 仅保留失败端的待提交目标，全部成功时清空并置 `refresh_submitted=true`，恢复不再重提健康端。进度更新核对原状态与原 JSON，保存失败不视为完成；读取历史目标时仅将缺失的媒体类型解释为 Emby，显式类型不改写，原实例校验仍适用。收尾恢复不重新生成文件，完整状态规则见[后处理配置何时生效](../architecture/upload-and-strm-processing.md#后处理配置何时生效)。
- `status`：`pending`、`running`、`finalizing`、`waiting_children`、`completed`、`failed`、`cancelled` 或 `skipped`。
- `request_hash`：幂等请求哈希，非空时唯一；Webhook 和目录扫描子任务使用 `*:v2:<sha256>` 短摘要格式，不保存明文长路径。并发创建相同哈希时，入队逻辑会使用数据库唯一键冲突忽略并复查已有任务，调用方应看到复用已有活跃任务而不是唯一键错误。
- `retry_count`、`last_retried_at`（原 `last_retry_time`）、`last_error`：重试和失败信息。

说明：

- 独立文件的普通收尾失败只按任务 ID、无父任务、文件类型及数据库中的 `running` 状态条件更新为 `failed`，不覆盖其他状态或重建已删除记录；成功路径不增加中间状态写入。失败保存与取消的行为见[后处理规则](../architecture/upload-and-strm-processing.md#后处理配置何时生效)。
- 程序启动时会把上次异常退出遗留的 `running` 任务恢复为 `pending`。后台由事件驱动的多 worker `StrmGenerationPipeline`（默认 2 路有界并发，支持 `2–4` 路，任务入队时通过 `models.NotifyStrmGenerationEnqueued()` 即时唤醒，辅以兜底周期扫描）调度；每批按首次创建时间或收尾最近重试时间、再按 ID 排序领取，并支持通过 `POST /api/strm/tasks/:id/cancel` 实时中止正在运行的任务上下文及子任务。
- `idx_strm_generation_tasks_queue` 是 `pending` / `finalizing` 状态的部分表达式索引，顺序为 `CASE WHEN status = 'finalizing' AND last_retried_at > 0 THEN last_retried_at ELSE created_at END`、`id`。SQLite 和 PostgreSQL 共用该查询契约；新库初始化、64→65（74→75 按新列名重建）、修复及该表恢复均补齐索引，失败不推进迁移版本。
- `batch_files` 父任务不由 worker 执行；创建后处于 `waiting_children`，表示子任务尚未全部进入终态。子任务累计达到 `total_items` 后，父任务全跳过时转为 `skipped`，成功与跳过混合时转为 `completed`，存在失败时转为 `failed`。
- 同一个 `batch_files` 请求通过去重排序后的规范化条目键计算顺序无关内容哈希，或使用请求头 `Idempotency-Key` 匹配已有活跃父任务：参数与条目集合一致时直接复用父任务及其子任务（批次内重复项也会复用到同一子任务 ID 并标记 `reused: true`），若 `Idempotency-Key` 命中活跃任务但参数或条目集合不同，则拒绝并返回 `409 IDEMPOTENCY_KEY_CONFLICT`。首次创建父任务与合法子任务在同一事务内完成，任一子任务创建失败会回滚父任务。
- `directory_scan` 父任务由 worker 异步展开远端目录，只为视频文件创建 `file` 子任务；115 目录枚举会按 `file_list_page_size` 分页累加所有文件列表结果，不会只处理最后一页。展开完成后 `total_items` 表示子任务总数，子任务后续完成、失败或跳过时分别累计 `accepted_items` / `failed_items` / `skipped_items`，不会把 `total_items` 降为当前已处理数。
- `request_hash` 只对 `pending` / `running` / `finalizing` / `waiting_children` 任务做幂等去重；如果历史任务已经 `failed`、`completed`、`skipped` 或 `cancelled`，再次提交同一请求会归档旧哈希并创建新任务。并发归档或创建时会在小范围内重试；批量 Webhook 还会在 SQLite 锁冲突时回滚并重试整个父子任务事务，避免锁错误泄漏给调用方。升级后新请求会写入短格式哈希；旧格式活跃任务仍可被相同请求复用。
- worker 自动领取 `pending` 和 `finalizing` 任务；执行失败会把任务标记为 `failed`，递增 `retry_count` 并写入 `last_error`，不会删除已成功写出的新 STRM。成功或跳过的批量 / 目录扫描子任务会先累计相应父任务进度并进入 `finalizing`，待父任务刷新提交成功或确认无需提交后才转为 `completed` 或 `skipped`，避免父刷新失败后子任务不可重试或重复累计父进度。收尾错误使用现有 `retry_count`、`last_retried_at` 和 `last_error` 保存重试信息；按 Unix 秒记录，并以 5 秒间隔退避后重新领取，进程重启不清空等待时间。重试成功不重复生成或累计父进度。
- 同步目录删除后，遗留活动任务及相关父任务以事务保存失败结果。已经累计到父任务的 `finalizing` 子项不会再次增加成功或失败数量；父任务状态也可表达收尾失败，不能仅凭生成成功数推算父任务成功。失效引用处理与上传历史清理边界见[后处理配置何时生效](../architecture/upload-and-strm-processing.md#后处理配置何时生效)。
- 文件级任务会通过 `sync_path_id` 加载同步目录和账号。任务只提供 `file_id` 且缺少路径、文件名或 PickCode 时，会先补查远端详情再生成 STRM。
- 115 文件级任务生成前会检查同一 `sync_path_id + local_file_path` 是否已有其他视频记录；没有冲突时不新增远端请求，存在候选时列出一次父目录并按 `MTime`、FileID 顺序确认 owner。目录扫描已经持有父目录列表，会在创建子任务前直接过滤 non-owner。
- Webhook 文件任务只有 `refresh_media_servers=true` 且 STRM 变更或新增元数据下载任务时才分别解析启用且允许刷新的 Emby／Jellyfin 目标；批量和目录扫描子任务会把目标累计到父任务，只有父任务所有子任务均已完成或跳过且存在 STRM / 元数据变化时才统一提交一次，任一子任务失败则父任务失败且不提交父累计集合；单项双端解析仅部分失败时，已核验的另一端可独立投递，规则见 [媒体库同步](../architecture/emby-library-sync.md#当前有效入口)。
- 上传完成、远端已存在等非 Webhook 文件任务保持原有行为：STRM 新增或更新后，按各启用端优先提交 item 级定向刷新，定位不到可靠 item 时回退同步目录关联媒体库刷新。
- 同一远端文件移动目录或重命名后，系统会以 `file_id` / `pick_code` 查找旧 `SyncFile`，新 STRM 写入成功后只删除旧记录里的 `local_file_path`，不做文件名模糊匹配。
- 目录监控上传任务关联的 STRM 生成任务完成后，会按 `strm_generation_tasks.upload_task_id` 反查对应上传任务并尝试清理本地源文件。同一上传 ID 的最新依赖必须是已完成文件任务，且无活跃依赖；旧成功记录不能越过新的跳过结果。清理结果回写到 `upload_tasks.source_cleanup_status`、`source_cleanup_error` 和 `source_deleted_at`。

### `backup_configs`

自动备份配置表（原 `backup_config`）。版本 `75` 物理移除了历史冗余列 `backup_path`、`backup_compress`、`maintenance_mode`、`maintenance_mode_time`（备份目录固定为 `ConfigDir/backups`，固定采用 Deflate 压缩；模型层 `BackupConfig` 保留不入库兼容字段）。

- `enabled`：是否启用自动备份（原 `backup_enabled`）。
- `cron_expression`：备份 Cron 表达式（原 `backup_cron`）。
- `retention_days`：保留天数（原 `backup_retention`）。
- `max_count`：最多保留数量（原 `backup_max_count`）。

### `backup_records`

当前实例的本地备份历史记录表（原 `backup_record`）。数据库恢复保留该表，来源实例的备份执行历史不随恢复迁入；操作与保留策略见 [数据库运维](../operations/database.md#备份)。

- `task_id`：关联的任务 ID。
- `status`：状态，`pending`、`running`、`completed`、`failed`、`cancelled`、`timeout` 或 `unconfirmed`。`unconfirmed` 展示为“结果未记录”，表示无法确认上次进程中的任务结果，不等同于成功或已确认失败。
- `file_path`：生成备份时记录的文件路径；配置目录迁移后可能仍保留旧值，不按同名文件自动重定位。记录清理规则见 [数据库运维](../operations/database.md#备份)。
- `file_size`：备份文件大小，单位字节。
- `database_size`：数据库大小，单位字节。
- `table_count`：备份表数量。
- `duration_seconds`：备份耗时，单位秒（原 `backup_duration`）。
- `backup_type`：新建记录使用 `manual` 或 `auto`；历史 `定时` 值保持原样，前端兼容展示为自动备份。
- `created_reason`：创建原因。
- `failure_reason`：失败原因。
- `compression_ratio`：压缩比。
- `compressed`：是否已压缩（原 `is_compressed`）。
- `completed_at`：完成时间戳。

启动时在后台任务和 Cron 启动前，将遗留的 `pending`、`running` 标记为 `unconfirmed`，不补造完成时间。普通列表读取不修订任务状态。历史执行结果与文件是否可用分别判断；文件存在也不表示归档已通过完整校验。手动复制或上传保存的 ZIP 不伪造本地备份执行记录。

### `notification_channels`

通知渠道基础表。

- `channel_type`：渠道类型，当前内置实现包括 `telegram`、`meow`、`bark`、`serverchan`、`webhook`；允许创建多个相同类型渠道。
- `channel_name`：渠道名称。
- `description`：渠道说明。
- `is_enabled`：是否启用。
- `created_at` / `updated_at`：创建和更新时间，版本 `75` 起统一为 `int64` Unix 秒（`autoCreateTime` / `autoUpdateTime`）。

### `telegram_channel_configs`

Telegram 渠道配置表。

- `channel_id`：关联的通知渠道 ID。
- `bot_token`：Bot Token。
- `chat_id`：Chat ID。
- `proxy_url`：代理地址。
- `created_at` / `updated_at`：`int64` Unix 秒时间戳。

### `meo_w_channel_configs`

MeoW 渠道配置表。

- `channel_id`：关联的通知渠道 ID。
- `nickname`：昵称。
- `endpoint`：请求地址，默认 `http://api.chuckfang.com`。
- `created_at` / `updated_at`：`int64` Unix 秒时间戳。

### `bark_channel_configs`

Bark 渠道配置表。

- `channel_id`：关联的通知渠道 ID。
- `device_key`：设备 Key。
- `server_url`：服务地址，默认 `https://api.day.app`。
- `sound`：提示音，默认 `alert`。
- `icon`：图标。
- `created_at` / `updated_at`：`int64` Unix 秒时间戳。

### `server_chan_channel_configs`

Server酱 渠道配置表。

- `channel_id`：关联的通知渠道 ID。
- `sc_key`：Server酱 Key（原 `sckey`）。
- `endpoint`：服务地址，默认 `https://sc.ftqq.com`。
- `created_at` / `updated_at`：`int64` Unix 秒时间戳。

### `custom_webhook_channel_configs`

自定义 Webhook 渠道配置表。

- `channel_id`：关联的通知渠道 ID。
- `endpoint`：请求地址。
- `method`：请求方法，`GET` 或 `POST`。
- `template`：模板字符串，支持 `{{title}}`、`{{content}}`、`{{timestamp}}`、`{{image}}`。
- `format`：POST 格式，`json`、`form` 或 `text`。
- `auth_type`：鉴权方式，`none`、`bearer`、`basic`、`header`、`query`。
- `auth_token`：鉴权令牌。
- `auth_user` / `auth_pass`：Basic Auth 用户名和密码。
- `auth_header_key`：Header 模式下的头名。
- `auth_query_key`：Query 模式下的参数名。
- `headers`：额外请求头，JSON 对象字符串，可保存多个自定义请求头。
- `query_param`：GET 模式下承载模板的参数名，默认 `q`。
- `created_at` / `updated_at`：`int64` Unix 秒时间戳。

### `notification_rules`

通知规则表。`channel_id + event_type` 具有联合唯一索引 `idx_notification_rules_channel_event`。

- `channel_id`：关联的通知渠道 ID。
- `event_type`：事件类型，`sync_finish`、`sync_error`、`scrape_finish`、`scrape_error`、`system_alert`、`media_added`、`media_removed`、`playback_start`、`playback_pause` 或 `playback_stop`。
- `is_enabled`：是否启用。
- `created_at` / `updated_at`：`int64` Unix 秒时间戳。

配置写入只允许引用仍存在的渠道。渠道编辑、规则保存与渠道删除都在模型事务中先锁定所属渠道，再操作类型配置或规则，避免编辑先锁配置、删除先锁渠道造成反向等待；PostgreSQL 使用同一渠道行的行锁，SQLite 沿用事务写入串行化。编辑或规则保存先提交时，后续删除会连同配置和规则一起删除；渠道先删除时，后续编辑或规则保存拒绝写入。读取或写入失败回滚本次事务，提交后才应用渠道或规则路由。

`channel_id` 继续使用逻辑关联，不新增外键或自动删除历史孤儿行；运行态仍通过渠道 JOIN 排除没有所属渠道的历史规则。

### `directory_operations`

目录保存、删除、扫描与相关定时开关的持久操作记录，遵循 `BaseModel` 的 Unix 秒时间。`kind/resource_key/target_id` 标识操作及顺序范围，`key_hash` 为种类与请求幂等键的 SHA-256 摘要并有唯一索引，`status` 有待办查询索引。`payload` 保存内部命令 JSON，`committed` 与 `result_json` 保存业务提交检查点及公开结果；业务写入与检查点必须使用同一事务。

状态为 `pending/running/completed/failed`；同一目录未提交写入按记录 ID 保持顺序，不同目录可以并行。`apply_sync_cron`、`apply_scrape_cron` 和 `apply_directory_upload` 是内部运行应用 kind，复用现表，不新增字段或迁移版本。它们与配置事务一起登记，按服务合并覆盖集合；失败回到 pending 重试，不记为业务 failed，也不公开到操作查询。业务 completed 表示写入完成，内部应用可能仍未结束。启动恢复中断的 running 记录，已提交业务不重复执行，未完成操作不按时间清理，终态保留七天。该表不参与逻辑备份，恢复时清空，不能把旧实例待办应用到恢复后的数据。HTTP 与执行语义见 [后台目录操作](sync-path-api.md#后台目录操作)。
