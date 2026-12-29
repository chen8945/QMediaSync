# 数据库 schema 与迁移

> 职责：定义 QMediaSync 全量 54 张持久化表结构、字段约束、索引、存储枚举、时间策略与迁移契约。
>
> 权威范围：本文档是持久化 schema 与版本演进的唯一参考；引擎、修复、清库与备份恢复操作见 [数据库运维](../operations/database.md)。
>
> 修改时机：修改模型持久化列、表名、索引、存储枚举、时间字段、迁移版本或备份依赖的 schema 时必须更新本文档。
>
> 相关代码：`backend/internal/models/`、`backend/internal/database/migration/`、`backend/internal/database/cleanup/`、`backend/internal/db/`、`backend/internal/db/sqlite/`、`backend/internal/notification/notification.go`、`frontend/src/utils/timeUtils.ts`。

## Schema 来源

建表、默认数据与迁移由 `backend/internal/database/migration/{migrator.go,migrator_v75.go,migrator_restore.go,database_repair.go}` 实现，清单与常量在 `backend/internal/models/migrator.go`：

- `models.AllTables` 注册 schema 75 全量 **54 张**持久化表，建表、修复、备份与恢复共用。
- `InitDB()` 空库单事务初始化，与 `74 → 75` 升级等价；`Migrate()` 校验版本、升级与补齐运行索引；`BatchCreateTable()` 补缺失结构并重建派生索引；`RepairDatabase()` 校验 `schema_version == 75` 并调用 `RepairSequencesTx()` 修 PG 序列。
- 逻辑恢复经 `CreateRestoreSchema()` 与 `EnsureRestoreIndexes()` 仅建结构与索引；`gorm:"-"` 内存字段不入库；备份按持久化列读写，不受 `json:"-"` 影响；PG 库名非空、`<= 63` 字节且无空白/控制字符。

## 时间字段策略

- 全量 **54 张表**（含 47 张业务表及 7 张 `notification_*` 表，合计 **168 个绝对时间戳列**）统一以 **UTC Unix 毫秒 `int64`** 存储业务与审计时间（`0` 表示未设置；GORM `autoCreateTime:milli` / `autoUpdateTime:milli`）；仅 `74 → 75` 在线升级及 `v66–v74` 备份恢复时将既有表的旧 Unix 秒（`* 1000`）与旧通知 `time.Time` 转为 UTC Unix 毫秒 `int64`（均执行安全范围溢出前校验）。
- API 业务时间返回 **UTC Unix 毫秒 `int64`**，前端由 `frontend/src/utils/timeUtils.ts` 直接 `new Date(ms)` 按本地时区格式化（禁止二次 `* 1000`）；耗时字段使用 `duration_ms` / `*_duration_ms`（`int64` 毫秒）；`local_mtime_ns` 为后端内部防篡改纳秒基准（`json:"-"`，v75 绝不放大）。
- **外部协议与边界单位**：JWT `exp`（RFC 7519 `NumericDate`）与 HTTP Cookie `MaxAge` 为秒、OAuth `expires_in` 为秒、Emby/Jellyfin `MinDateLastSaved` 为 UTC RFC3339、百度增量与 115 `upt`/`utime`（缺失／零回退 `uppt`/`ptime`）入库为秒转毫秒；跨网盘与本地 `mtime` 相等核对统一通过 `helpers.SameSecondUnixMilli` 做整秒对齐。版本接口优先 `build_time`（UTC Unix 毫秒）/`published_at`（保留 `date` 兼容）；日志文本保持原始格式。

## 迁移与初始化

### 首次启动

`migrator` 与业务表（含 v74 旧表名）均不存在时，`InitDB()` 单事务执行：

1. 按 `AllTables` 建齐 54 表并补运行索引（`EnsureSyncFileLookupIndexes`、`EnsureEmbySyncFileLookupIndexes`、`EnsureEmbyMediaLookupIndexes`、`EnsureStrmGenerationQueueIndex`、`idx_accounts_*`、`idx_download_tasks_active_target`、`idx_upload_tasks_active_target`）。
2. 插入默认 v75 `settings`、默认 `scrape_settings`/电影剧集分类、默认关闭的 `emby`/`jellyfin` `media_server_configs`。
3. 写入 `migrator.schema_version = 75`（`MaxVersionCode = 75`），提交后 SQLite 尽力执行 `PRAGMA optimize=0x10002`。不创建默认管理员（通过启动初始化码在登录页创建）；任一步失败全部回滚。

### 已有数据库

`migrator` 存在时，`Migrate()` 读取版本（兼容 `version_code`，v75 统一 `schema_version`）：`> 75` 拒绝启动；`< 74`（`MinSupportedOnlineUpgradeVersion = 74`）拒绝直升 v75，提示先升末版 v74 或用备份在新库恢复；`== 74` 执行单事务 `migrateV74ToV75` 并重写 `0600` 最小引导 `config.yaml` 及 `PRAGMA optimize=0x10002`；`== 75` 执行 `ensureV75RuntimeIndexes`。`migrator` 须恰有一行，有业务表缺 `migrator` 时报错。

## 逻辑备份的数据契约

- **格式版本 2**：ZIP 根含 `manifest.json`（`format_version`、`schema_version`、`application_version`）和 `tables/<模型名>.json`；恢复严格核对文件集与列定义，显式还原 SQL `NULL`、空串、零值与整数精度。
- **兼容与排他**：格式 2 额外接受 `67–74` 经 `adaptV74ToV75RestorePlan`（`internal/backup/schema_compatibility.go`）对称升至 v75 语义（拦截秒／MiB 溢出边界，统一放大时间戳至 UTC Unix 毫秒——其中历史无偏移字符串固定按 `v74` 运行期时区 `UTC+8` 解释、带偏移字符串按原偏移解析，MiB 阈值转精确字节、`backup_records.duration_ms`、剔除 8 个死列、升级 `upload_sessions.local_signature` 毫秒基准并同步升级 Emby 冻结证据与身份摘要；对缺少 `local_mtime_ns` 的旧整秒 `upload_sessions` 断点，首次续传时在大小、全量 SHA1、前 128 KiB 摘要、同秒整千毫秒与旧签名全匹配前提下一次性原地升级为毫秒签名），无清单旧包支持 `66–75` 适配（见 [数据库运维](../operations/database.md#恢复与风险边界)）。端口、来源缓存与证书不归档；`user_sessions`、`directory_operations` 及派生索引（`media_server_observed_evidence_indices`、`media_server_item_memberships`）恢复时清空/重建；`backup_records` 仅校验不覆盖目标历史；`api_keys` 哈希、TOTP 密文与 `upload_sessions` 断点保留，预检用 `config/encryption.key` 解密 TOTP（不匹配返回 `RESTORE_KEY_MISMATCH`）。
- **事务与限额**：单事务建表、批量写入（PG 专用连接局部设 `SET LOCAL synchronous_commit = off`、重建表后 `pgxConn.DeallocateAll`，优先按 `4096` 行走 `pgx.CopyFrom`，非 `pgx` 回退受 `60000` 参数约束上限 `2000` 行 `CreateInBatches`；SQLite 受 `999` 参数约束单批 `<= 500` 行）、重建索引与 PG 单块 `DO` 可回滚 `ALTER SEQUENCE ... RESTART`；活跃任务唯一冲突回滚；文本须有效 UTF-8 无零字节，单条上限 8 MiB（诊断截断 4 KiB）。

## 常用枚举

|字段|稳定存储值|
|---|---|
|`source_type`|账号/目录：`115`、`local`、`openlist`、`baidupan`；提取专用：`emby_media`、`jellyfin_media`|
|`media_type` / `scrape_type`|`movie`、`tvshow`、`other` / `only_scrape`、`scrape_and_rename`、`only_rename`|
|`rename_type` / `ai_mode`|`hard_symlink`、`soft_symlink`、`move`、`copy`、`same` / `off`、`assist`、`enforce`|
|`syncs.status` / `sub_status`|主：`0`待处理、`1`进行中、`2`完成、`3`失败、`4`部分、`5`不完整、`6`取消；子：`0`无、`1`网盘、`2`本地|
|`scrape_media_files.status`|`unscanned`、`scanned`、`scraping`、`scraped`、`renaming`、`renamed`、`rename_failed`、`ignore`、`scrape_failed`、`rollbacking`|
|`download_tasks.status` / `source`|`0`待下载、`1`下载中、`2`完成、`3`失败、`4`取消 / `strm_sync`、`local_file`、`emby_media`、`jellyfin_media`|
|`upload_tasks.status` / `source`|`0`等待、`1`上传中、`2`完成、`3`失败、`4`取消、`5`待收尾、`6`收尾中 / `strm_sync`、`scrape_organize`、`directory_monitor`|
|`upload_tasks.upload_result` / `resume_state`|`unknown`、`rapid_upload`、`multipart_uploaded`、`remote_exists`、`skipped_after_rapid_wait` / `none`、`new_session`、`resumed_session`、`session_expired_restarted`|
|`upload_tasks.source_cleanup_status`|`none`、`pending`、`completed`、`failed`|
|`directory_upload_processed_files.result`|`queued`、`pending_replace`、`uploaded_pending_strm`、`remote_exists_pending_strm`、`strm_enqueue_failed`、`uploaded`、`remote_exists`、`skipped_existing`、`failed`|
|`strm_generation_tasks` (`source`/`task_type`/`status`)|`upload_completed`、`webhook`、`remote_exists`、`scrape`、`manual` / `file`、`file_delete`、`directory_scan`、`batch_files` / `pending`、`running`、`finalizing`、`waiting_children`、`completed`、`failed`、`cancelled`、`skipped`|
|`media_server_webhook_records.status` / `targets.outcome`|`pending`、`running`、`retry`、`unresolved`、`done` / 空、`deleted`、`already_absent`、`unresolved`、`failed`|
|`media_server_refresh_tasks.target_type`|`library`、`item`|
|`backup_records.status` / `backup_type`|`pending`、`running`、`completed`、`failed`、`cancelled`、`timeout`、`unconfirmed` / `manual`、`auto`|
|`notification.type` / `priority`|`sync_finish`、`sync_error`、`scrape_finish`、`scrape_error`、`system_alert`、`media_added`、`media_removed`、`playback_start`、`playback_pause`、`playback_stop` / `high`、`normal`、`low`|

### 关键约束与索引

|表 / 字段|约束或索引|语义|
|---|---|---|
|`accounts(name, provider_user_id)`|部分唯一 `idx_accounts_name`、`idx_accounts_provider_user_id` (`WHERE <> ''`)|允许多个空临时账号，非空值各自唯一|
|`media_server_configs(media_server_type)`|唯一 `idx_media_server_configs_type`|`emby`/`jellyfin` 至多各一行|
|`sync_paths(remote_root_id)`|唯一|同同步源 ID 仅建一个同步目录|
|`sync_path_scrape_paths` / `scrape_strm_paths`|联合唯一 `sync_path_id_scrape_path_id` / `idx_scrape_strm_paths_pair`|防同步与刮削目录重复关联|
|`api_keys(key_hash)` / `user_sessions(session_id, token_id)`|各自唯一|哈希与会话/`jti` 不可重复|
|`upload_sessions(upload_task_id)`|唯一|单上传任务至多一个续传会话|
|`download_tasks` / `upload_tasks` 活跃目标|部分唯一 `idx_download_tasks_active_target` (`0,1`) / `idx_upload_tasks_active_target` (`0,1,5,6`)|下载按范围与定位摘要去重；115 上传按 `id:<parent>/<name>`、余者按 `path:<full>` 去重|
|`upload_tasks` 待清理源文件|部分索引 `idx_upload_tasks_pending_source_cleanup` (`(source_cleanup_status, status, id) WHERE source_cleanup_status = 'pending'`)|加速待清理源文件扫描、STRM 完成依赖清理与目录监控规则取消待清理定位|
|`directory_upload_processed_files(upload_task_id, rule_id)`|联合索引 `idx_dup_upload_task_rule`|加速按上传任务与目录监控规则关联过滤与清理联动|
|`sync_path_idempotency_records(key_hash)` / `strm_generation_tasks(request_hash)`|唯一 / 部分唯一 `idx_strm_generation_tasks_request_hash` (`WHERE <> ''`)|幂等键与活跃 STRM 内容摘要去重；队列用 `idx_strm_generation_tasks_queue`|
|`strm_generation_tasks` 活跃路径查找|部分索引 `idx_strm_gen_active_path_name` (`(sync_path_id, path, file_name) WHERE status IN ('pending', 'running', 'finalizing')`)|加速活跃 STRM 任务按 `(sync_path_id, path, file_name)` 的 Webhook 去重定位|
|`strm_webhook_requests(idempotency_hash)`|部分唯一 `idx_strm_webhook_requests_idem_hash` (`WHERE idempotency_hash <> ''`)|活跃期 STRM Webhook `Idempotency-Key` 唯一绑定（关联任务全终态后置空释放）|
|`media_server_library_sync_paths`|联合唯一 `idx_lib_sync_path (media_server_type, library_id, sync_path_id)`|媒体库与同步目录关联唯一|
|`media_server_webhook_targets` / `records`|`idx_emby_webhook_target`；`idx_emby_webhook_queue`；`idx_emby_webhook_success`|每收件每目标一份结果，跨事件复用核对类型|
|`*_channel_configs(channel_id)` / `notification_rules`|唯一 / 联合唯一 `idx_notification_rules_channel_event (channel_id, event_type)`|单渠道一份配置、同事件一条规则|

## 表结构

> 公共列约定：全部 **54 张表**均含主键 `id` (`uint,PK`) 与 **UTC Unix 毫秒 `int64`** 列 `created_at`、`updated_at`（前 47 表嵌入 `models.BaseModel`，7 张 `notification_*` 表直接声明）；分表列出业务列（`migrator` 特例单列），所有业务及审计时间戳（`*_at`、`m_time`/`mtime`/`local_mtime`/`rapid_wait_until` 等，不含 `duration_ms`/`*_duration_ms` 耗时毫秒与后端内部 `local_mtime_ns` 纳秒 `json:"-"`）均存 UTC Unix 毫秒 `int64`。简记：`str`=`string`、`u`=`uint`、`i64`=`int64`、`f64`=`float64`、`enum`=枚举、`nn`=`not null`、`uniq`=唯一、`idx`=索引、`def`=默认、`←`=v75 原列名。

### `migrator`

数据库版本元数据表（固定单行 `id=1`）。

|列|类型|说明|
|---|---|---|
|`id`|u,PK|固定 `1`|
|`created_at`|i64|创建时间|
|`updated_at`|i64|更新时间|
|`schema_version`|int|结构版本(←`version_code`,当前`75`)|

### `users`

单用户登录账号与 2FA 表。

|列|类型|说明|
|---|---|---|
|`singleton_key`|u8,uniq,nn,def:1|单用户固定键 `1`|
|`username`|str,uniq,nn|登录用户名|
|`password_hash`|str,nn|bcrypt 哈希(←`password`)|
|`two_factor_enabled`|bool,def:0|启用 TOTP|
|`two_factor_secret`|text|加密 TOTP 密钥|
|`two_factor_pending_secret`|text|确认前加密临时密钥|

### `api_keys`

API Key 认证表。

|列|类型|说明|
|---|---|---|
|`user_id`|u,idx,nn|用户 ID|
|`name`|str,nn|名称/用途|
|`key_hash`|str,uniq,idx,nn|SHA-256 哈希|
|`key_prefix`|str,nn|前 8 位明文前缀|
|`last_used_at`|i64,def:0|最后使用时间|
|`enabled`|bool,idx,def:1|启用开关(←`is_active`)|

### `user_sessions`

浏览器登录会话表（JWT 仅作票据，有效性以本表为准）。

|列|类型|说明|
|---|---|---|
|`session_id`|str(64),uniq,nn|会话 ID(写入 JWT claims)|
|`token_id`|str(64),uniq,nn|JWT `jti`|
|`user_id`|u,idx,nn|用户 ID|
|`username`|str(128),nn|登录用户名快照|
|`csrf_token_hash`|str(64),nn|CSRF Token SHA-256|
|`user_agent`|text|设备 User-Agent|
|`ip_address`|str(64)|登录 IP|
|`expires_at`|i64,idx,nn|过期时间|
|`last_seen_at`|i64,idx|最后活跃时间|
|`revoked_at`|i64,idx|撤销时间|
|`revoke_reason`|str(64)|撤销原因|

### `accounts`

网盘与 OpenList 账号表(←`account`)；语义见 [账号授权与更换](account-authorization.md#账号关联语义)。

|列|类型|说明|
|---|---|---|
|`name`|str,uniq*|备注名(非空唯一)|
|`source_type`|enum|`115`/`local`/`openlist`/`baidupan`|
|`app_id`|str|115 APP ID|
|`custom_app_name`|str|自定义应用名(←`app_id_name`)|
|`auth_source_type`|enum(64)|115 授权来源分类|
|`auth_provider`|enum(64)|115 授权 Provider|
|`access_token`|text|访问令牌(←`token`)|
|`refresh_token`|text|刷新令牌|
|`token_expires_at`|i64|过期时间(←`token_expiries_time`)|
|`provider_user_id`|str,uniq*|远端用户 ID(←`user_id`,非空唯一)|
|`username`|text|网盘/OpenList 用户名|
|`password`|text|OpenList 密码|
|`base_url`|text|OpenList 地址|
|`token_error`|text|刷新失败原因(←`token_failed_reason`)|

### `settings`

全局并发、STRM 默认值、代理、日志与安全配置表（v75 合并 `config.yaml` Class A 字段）；生效规则见 [配置、密钥与日志](../operations/configuration.md#数据库热生效配置汇总)。

|列|类型|说明|
|---|---|---|
|`download_qps`|int,def:1|下载 QPS(←`download_threads`)|
|`upload_threads`|int,def:1|上传并发数|
|`v115_api_qps`|int,def:3|115 QPS(←`file_detail_threads`)|
|`openlist_qps`|int,def:3|OpenList QPS|
|`openlist_retry`|int,def:1|OpenList 重试次数|
|`openlist_retry_delay_seconds`|int,def:60|OpenList 重试间隔(s;←`openlist_retry_delay`)|
|`file_list_page_size`|int,def:1150|115 分页(100–1150)|
|`local_proxy_enabled`|int,def:0|本地代理 0/1(←`local_proxy`)|
|`strm_base_url`|str|STRM 基础 URL|
|`cron_expression`|str|全局 Cron(←`cron`)|
|`min_video_size_bytes`|i64,def:104857600|最小视频字节(默认 100 MiB;←`min_video_size`)|
|`video_exts_json`|str|视频扩展名(←`video_ext`)|
|`meta_exts_json`|str|元数据扩展名(←`meta_ext`)|
|`exclude_names_json`|str|精确排除(←`exclude_name`)|
|`exclude_name_regexes_json`|str,def:'[]'|正则排除(←`exclude_name_regex`)|
|`missing_meta_upload_mode`|int,def:0|缺失元数据 0/1/2(←`upload_meta`)|
|`download_meta_enabled`|int,def:0|下载元数据 0/1(←`download_meta`)|
|`prune_empty_dirs_enabled`|int,def:1|删空目录 0/1(←`delete_dir`)|
|`strm_url_path_mode`|int,def:3|路径模式 1/2/3(←`add_path`)|
|`check_meta_mtime`|int,def:0|检查元数据 mtime 0/1|
|`upload_rapid_wait_enabled`|int,def:0|秒传等待开关|
|`upload_rapid_wait_timeout_seconds`|int,def:1800|秒传等待时长上限(s,0 不限)|
|`upload_rapid_wait_interval_seconds`|int,def:60|秒传等待初始间隔(s)|
|`upload_rapid_wait_max_interval_seconds`|int,def:900|秒传最大退避间隔(s,0/等于初始=固定,v75)|
|`upload_rapid_wait_max_attempts`|int,def:5|秒传最大等待次数(0 不限,v75)|
|`upload_rapid_wait_min_size`|i64,def:0|秒传最小字节|
|`upload_rapid_wait_force_size`|i64,def:0|强制进入等待字节|
|`upload_rapid_wait_skip_upload`|int,def:0|等待结束后跳过真实上传|
|`url_validity_check_enabled`|int,def:1|115 直链 HEAD 检查|
|`url_validity_check_timeout_seconds`|int,def:3|检查超时(1–9s)|
|`multi_playback_enabled`|int,def:0|115 多端播放 0/1|
|`strm_preload_enabled`|int,def:0|STRM 预加载 0/1|
|`outbound_proxy_url`|text|出站代理(←`http_proxy`)|
|`baidupan_api_qps`|int,def:3|百度网盘 QPS(v75)|
|`github_mirror_url`|text|GitHub 更新镜像(v75)|
|`log_level`|str,def:'info'|日志等级(v75)|
|`log_max_size_bytes`|i64,def:10485760|单日志上限字节(默认 10 MiB,v75)|
|`log_max_backups`|int,def:15|日志保留份数(v75)|
|`log_max_age_days`|int,def:7|日志保留天数(v75)|
|`trusted_origins_json`|text|可信跨源列表(v75)|
|`trusted_proxies_json`|text|可信代理 CIDR(v75)|
|`auto_check_update`|bool,nn,def:1|自动检查更新开关(v75)|
|`auto_update`|bool,nn,def:0|自动安装更新开关(v75)|
|`update_check_cron`|str,nn,def:'0 5 * * *'|自动检查更新 Cron(v75)|

### `fnos_proxy_configs`

飞牛影视反代单实例配置(←`fnos_proxy_config`,固定 `id=1`)；见 [飞牛影视反代 API](fnos-proxy-api.md)。

|列|类型|说明|
|---|---|---|
|`enabled`|bool,nn,def:0|启用开关(未保存按关闭)|
|`fnos_url`|text,nn,def:''|飞牛上游根地址|
|`path_mappings_json`|text,nn,def:'[]'|`fnos_root`/`local_root` 映射|

### `sync_paths`

同步目录与可继承 STRM 规则表(`*_mode=-1` 继承 `settings`)。

|列|类型|说明|
|---|---|---|
|`local_proxy_mode`|int,def:-1|本地代理 -1/0/1(←`local_proxy`)|
|`strm_base_url`|str|覆盖 STRM URL|
|`cron_expression`|str|Cron(←`cron`)|
|`min_video_size_bytes`|i64,def:-1|最小视频字节(-1 继承全局,0 不限制;←`min_video_size`)|
|`video_exts_json`|str|视频扩展名(←`video_ext`)|
|`meta_exts_json`|str|元数据扩展名(←`meta_ext`)|
|`exclude_names_json`|str|精确排除(←`exclude_name`)|
|`exclude_name_regexes_json`|str,def:'[]'|正则排除(←`exclude_name_regex`)|
|`missing_meta_upload_mode`|int,def:-1|缺失元数据 -1/0/1/2|
|`download_meta_mode`|int,def:-1|下载元数据 -1/0/1|
|`prune_empty_dirs_mode`|int,def:-1|删空目录 -1/0/1|
|`strm_url_path_mode`|int,def:-1|路径模式 -1/1/2/3|
|`check_meta_mtime`|int,def:-1|元数据 mtime -1/0/1|
|`custom_config`|bool|启用自定义配置|
|`remote_root_id`|str,uniq|同步源根目录 ID(←`base_cid`)|
|`local_path`|str|本地 STRM 根目录|
|`remote_path`|str|同步源远端路径|
|`root_paths_json`|text,def:''|115 特殊根父链(←`root_paths_str`)|
|`source_type`|enum|来源类型(不可编辑)|
|`account_id`|u|账号 ID(不可编辑)|
|`cron_enabled`|bool|定时开关(←`enable_cron`)|
|`last_sync_at`|i64|上次同步时间|
|`is_full_sync`|bool|下次是否全量|

删除联动（`models.DeleteSyncPathWithDirectoryUploadActionWithDB` / `scheduler/directoryops`）：`DELETE /api/sync/path/:id?directory_upload_action=detach|delete` 默认 `detach`（将 `sync_paths` 来源/账号/STRM 快照复制至绑定 `directory_upload_rules` 并置 `sync_path_id = NULL` 转独立规则，保留 `v2 scope_hash` 账本）；`delete` 同事务删除当前绑定规则、被删除规则名下（及历史无主 `rule_id = 0 AND sync_path_id = <id>`）的 `directory_upload_processed_files` 账本并取消待清理源文件，绝不误删已解绑或已改绑到其他同步目录的规则账本。同时级联删除 `sync_files`、`media_server_library_sync_paths`、`media_server_item_sync_files`、`sync_root_evidences`、`sync_path_scrape_paths`、`scrape_strm_paths`、`sync_path_idempotency_records`，保留 `syncs` 历史，入队 `ApplySyncCron`/`ApplyDirectoryUpload` 并在提交后触发 `NotifyStrmOriginsChanged()`。

### `sync_path_scrape_paths`

同步目录与刮削目录关联表。

|列|类型|说明|
|---|---|---|
|`sync_path_id`|u,uniq*|同步目录 ID|
|`scrape_path_id`|u,uniq*|刮削目录 ID|

### `sync_path_idempotency_records`

`POST /api/sync/paths` 创建幂等表；见 [同步目录 API](sync-path-api.md)。

|列|类型|说明|
|---|---|---|
|`key_hash`|str(64),uniq|`Idempotency-Key` SHA-256|
|`sync_path_id`|u,idx|已创建同步目录 ID|
|`status`|str(32),idx|`pending`/`completed`|

### `syncs`

同步任务历史表；执行与账本见 [STRM 同步调度](../architecture/sync-orchestration.md#sync-记录与执行状态)。

|列|类型|说明|
|---|---|---|
|`sync_path_id`|u|同步目录 ID|
|`status`|enum|主状态(0–6)|
|`sub_status`|enum|子状态(0–2)|
|`file_offset`|int|断点偏移|
|`total_files`|int|总文件数(←`total`)|
|`finished_at`|i64|生成结束时间(←`finish_at`)|
|`new_strm_count`|int|新增 STRM(←`new_strm`)|
|`new_meta_count`|int|新增元数据(←`new_meta`)|
|`new_upload_count`|int,def:0|新增上传(←`new_upload`)|
|`remote_scan_started_at`|i64|网盘扫描开始(←`net_file_start_at`)|
|`remote_scan_finished_at`|i64|网盘扫描结束(←`net_file_finish_at`)|
|`local_diff_started_at`|i64|本地比对开始(←`local_file_start_at`)|
|`local_diff_finished_at`|i64|本地比对结束(←`local_file_finish_at`)|
|`local_path`|str|本地路径快照|
|`remote_path`|str|远端路径快照|
|`remote_root_id`|str|根目录 ID(←`base_cid`)|
|`failure_reason`|str|失败原因(←`fail_reason`)|
|`is_full_sync`|bool|全量同步标记|
|`scan_summary_json`|text|可空扫描摘要（处理计数与缺项清理，对外 JSON 仍为 `scan_result`）|
|`scan_failures_json`|text|可空扫描失败明细冷列（仅存在失败时落库，列表／首屏不读）|
|`ledger_status`|*enum|可空后台账本状态|
|`ledger_finished_at`|*i64|可空后台退出时间|
|`ledger_error`|str|后台脱敏错误|
|`net_file_duration_ms`|*i64|网盘扫描 ms|
|`local_file_duration_ms`|*i64|本地比对 ms|
|`generation_duration_ms`|*i64|生成耗时 ms|
|`total_duration_ms`|*i64|端到端总耗时 ms|

保留与清理：删同步目录不删 `syncs`；手动仅删状态 2–6；`cleanup.CleanupService` 按 7 天窗口删终态 2–6 且后台非 `pending`/`running` 记录及 `sync_*.log`。

### `sync_files`

受管文件同步账本表(v75 拆为 4-provider 独立列,删 `pick_code`/`sha1`/`openlist_*`)；行为见 [STRM 同步调度](../architecture/sync-orchestration.md) 与 [播放直链与预加载](../architecture/playback-and-preload.md)。

|列|类型|说明|
|---|---|---|
|`source_type`|enum|`115`/`local`/`openlist`/`baidupan`|
|`account_id`|u|账号 ID|
|`sync_path_id`|u,idx|同步目录 ID|
|`file_id`|str,idx|主同步 ID(115 ID;百度/OpenList 为完整路径)|
|`parent_id`|str|父目录 ID|
|`file_name`|str|文件名|
|`file_size`|i64|字节大小|
|`file_type`|enum|文件/目录类型|
|`v115_pick_code`|str,idx|仅 115 PickCode|
|`remote_object_id`|str,idx|稳定对象 ID(115/百度 `fs_id`/OpenList ID)|
|`content_sha1`|str|115/OpenList SHA-1|
|`content_md5`|str|百度 `md5`/OpenList MD5|
|`modified_at`|i64|修改时间(←`m_time`)|
|`local_file_path`|str,idx|本地路径(Windows 普通路径存 `/`)|
|`remote_dir_path`|str,idx|远端父目录绝对路径(←`path`)|
|`is_video`|bool|是否视频|
|`is_meta`|bool|是否元数据|
|`openlist_sign`|str|OpenList 签名|
|`uploaded`|bool|已上传完成|
|`thumb_url`|str|缩略图 URL|
|`processed`|bool|已处理标记|

驱动与索引：`internal/db/sqlite` 封装 `modernc.org/sqlite v1.64.0`；双库共建 `idx_sync_files_sibling_path`、`idx_sync_files_identity (sync_path_id, file_id)`、`idx_sync_files_file_name` 与 Windows `idx_sync_files_local_path_fold`；SQLite 另建 `idx_sync_files_sidecar_lookup`、2 列 `idx_sync_files_directory_name (sync_path_id, file_name)`、`idx_sync_files_directory_pick_code`、`idx_sync_files_directory_remote_object_id`。

### `sync_root_evidences`

每同步目录一份的物理根祖先链资料表。

|列|类型|说明|
|---|---|---|
|`sync_path_id`|u,uniq,nn|同步目录 ID|
|`source_type`|enum,text,nn|来源类型|
|`account_id`|u,nn|账号 ID|
|`account_identity`|text,nn|账号主体摘要|
|`root_file_id`|text,nn|同步根 ID|
|`root_path`|text,nn|规范远端根路径|
|`ancestors_json`|text,nn|连续祖先链|
|`observed_at`|i64,nn|真实读取时间|
|`invalidated_at`|i64,nn,def:0|冲突失效时间(非零不可删盘授权)|

### `directory_operations`

目录异步操作待办、幂等摘要与检查点表（不入备份，恢复时清空），见 [后台目录操作](sync-path-api.md#后台目录操作)。

|列|类型|说明|
|---|---|---|
|`kind`|str(40)|操作/应用类型(`apply_sync_cron`/`apply_scrape_cron`/`apply_directory_upload`)|
|`resource_key`|str(128),idx|准入作用域键|
|`target_id`|u|目标目录 ID|
|`key_hash`|str(64),uniq|操作与幂等键 SHA-256|
|`status`|str(20),idx|`pending`/`running`/`completed`/`failed`|
|`payload`|text|内部命令 JSON|
|`committed`|bool|业务提交检查点|
|`result_json`|text|公开结果 JSON|

### `directory_upload_rules`

目录监控上传规则表(绑定与 `sync_path_id IS NULL` 独立模式)；见 [同步目录与目录监控 API](sync-path-api.md)。

|列|类型|说明|
|---|---|---|
|`sync_path_id`|*u,idx|绑定同步目录 ID;独立 `NULL`(v75 可空)|
|`account_id`|u,idx|账号 ID|
|`name`|text,def:''|规则名(v75)|
|`source_type`|enum(32),def:''|`115`/`baidupan`/`openlist`(v75)|
|`enabled`|bool,idx,def:1|启用开关|
|`monitor_path`|text(1024)|本地监控目录|
|`remote_root_path`|text(1024)|远端根路径|
|`remote_root_id`|str(128)|远端根目录 ID|
|`recursive`|bool,def:1|递归监控|
|`upload_metadata`|bool,def:0|上传元数据|
|`watch_mode`|enum(32),def:auto|`auto`/`fsnotify`/`polling`|
|`startup_scan_enabled`|bool,def:1|启动查漏|
|`processed_cache_ttl_seconds`|int,def:600|内存去重 TTL(s)|
|`delete_source_after_success`|bool,def:0|成功后删源文件|
|`ignore_patterns_json`|text|忽略模式(←`ignore_patterns_str`)|
|`overwrite_mode`|enum(32),def:skip_same|`skip_same`/`fail_conflict`/`replace_conflict`|
|`strm_enabled`|bool,def:1|生成 STRM(v75)|
|`local_strm_path`|text,def:''|独立 STRM 输出根(v75)|
|`custom_strm_config`|bool,def:0|覆盖全局 STRM(v75)|
|`strm_base_url`|text,def:''|自定义 STRM URL(v75)|
|`strm_url_path_mode`|int,def:-1|路径模式,-1 继承(v75)|
|`video_exts_json`|text,def:''|视频扩展名(v75)|
|`meta_exts_json`|text,def:''|元数据扩展名(v75)|
|`exclude_names_json`|text,def:''|精确排除(v75)|
|`exclude_name_regexes_json`|text,def:'[]'|正则排除(v75)|
|`min_video_size_bytes`|*i64|最小视频字节(`NULL` 唯一继承;v75)|
|`refresh_media_servers`|bool,def:1|刷新媒体服务器(v75)|

### `directory_upload_processed_files`

目录监控源文件幂等处理账本表；流程见 [上传与 STRM 处理](../architecture/upload-and-strm-processing.md)。

|列|类型|说明|
|---|---|---|
|`rule_id`|u,idx|规则 ID|
|`sync_path_id`|u,idx|同步目录 ID(解绑可 0)|
|`account_id`|u,idx|账号 ID|
|`scope_hash`|str(64),idx|范围 SHA-256(v2 不含 `sync_path_id`)|
|`source_key`|str(64),uniq|`scope_hash + relative_path` 哈希|
|`relative_path`|text(1024)|相对路径|
|`local_full_path`|text(1024)|本地完整路径|
|`source_fingerprint`|str(128),idx|`v1:size:mtime_ns`|
|`file_size`|i64|字节大小|
|`local_mtime_ns`|i64,def:0|后端内部纳秒 mtime(`json:"-"`,v75 不放大)|
|`result`|enum(32),idx|处理状态|
|`upload_task_id`|u,idx|上传任务 ID|
|`replaced_remote_file_id`|str(128),nn,def:''|覆盖删旧前暂存的旧远端文件 ID(v75，崩溃重扫恢复至 `upload_tasks.replaced_remote_file_id` 后清空)|
|`processed_at`|i64,idx|处理时间|
|`last_seen_at`|i64,idx|最近见到时间|

索引：双库共建联合索引 `idx_dup_upload_task_rule (upload_task_id, rule_id)`，加速按上传任务与规则关联过滤。

### `scrape_settings`

全局刮削、TMDB、AI 与 fanart.tv 设置表。

|列|类型|说明|
|---|---|---|
|`tmdb_url`|str|TMDB API URL|
|`tmdb_image_url`|str|TMDB 图片 URL|
|`tmdb_api_key`|str|TMDB API Key|
|`tmdb_access_token`|str|TMDB Token|
|`tmdb_language`|str|TMDB 语言(默认 `zh-CN`)|
|`tmdb_image_language`|str|图片语言(默认 `en-US`)|
|`tmdb_enable_proxy`|bool|TMDB 走系统代理|
|`ai_mode`|enum,def:'assist'|`off`/`assist`/`enforce`(←`enable_ai`)|
|`ai_protocol`|str,def:'openai_chat'|`openai_chat`/`openai_responses`/`anthropic_messages`/`gemini`(v75)|
|`ai_enable_proxy`|bool,def:0|AI 走系统代理(v75)|
|`ai_base_url`|str|AI 基础 URL|
|`ai_api_key`|str|AI API Key|
|`ai_model_name`|str|AI 模型名|
|`ai_prompt`|str|AI 提示词|
|`ai_timeout_seconds`|int|AI 超时秒(←`ai_timeout`)|
|`fanart_api_key`|str|fanart.tv Key|

### `scrape_paths`

刮削目录与定时配置表；模板规则见 [刮削命名模板](scrape-rename-templates.md)。

|列|类型|说明|
|---|---|---|
|`account_id`|u|账号 ID|
|`source_type`|enum|来源类型|
|`media_type`|enum|`movie`/`tvshow`/`other`|
|`source_path`|str|源绝对路径|
|`source_path_id`|str|源路径 ID|
|`dest_path`|str|目标绝对路径|
|`dest_path_id`|str|目标路径 ID|
|`scrape_type`|enum|刮削类型|
|`rename_type`|enum|整理方式|
|`folder_name_template`|str|文件夹模板|
|`file_name_template`|str|文件名模板(无扩展名)|
|`delete_keywords_json`|str|删关键词(←`deleted_keyword`)|
|`category_enabled`|bool|启用分类(←`enable_category`)|
|`video_exts_json`|str|视频扩展名(←`video_ext`)|
|`min_video_size_bytes`|i64,def:0|最小视频字节(0 不限制;←`min_video_file_size`)|
|`exclude_no_image_actor`|bool|排除无图演员|
|`ai_mode`|enum|AI 模式(←`enable_ai`)|
|`ai_prompt`|str|AI 提示词|
|`force_delete_source_path`|bool|强制删源残留|
|`cron_enabled`|bool,def:0|定时开关(v75 合并)|
|`cron_expression`|str|Cron 表达式|
|`cron_description`|str|Cron 描述|
|`last_cron_run_at`|i64|上次执行(←`last_cron_run`)|
|`next_cron_run_at`|i64|下次执行(←`next_cron_run`)|
|`fanart_tv_enabled`|bool|启用 fanart.tv(←`enable_fanart_tv`)|
|`is_scraping`|bool|刮削中|
|`max_threads`|int|最大线程数(默认 5)|

### `scrape_strm_paths`

刮削目录与同步目录关联表。

|列|类型|说明|
|---|---|---|
|`scrape_path_id`|u,uniq*|刮削目录 ID|
|`sync_path_id`|u,uniq*,idx|同步目录 ID(←`strm_path_id`)|

### `movie_categories`

电影二级分类表(空数组存空串,回读恢复)。

|列|类型|说明|
|---|---|---|
|`name`|str|分类名|
|`genre_ids_json`|str|流派 ID(←`genre_ids`)|
|`languages_json`|str|语言过滤(←`language`)|

### `tv_show_categories`

剧集二级分类表。

|列|类型|说明|
|---|---|---|
|`name`|str|分类名|
|`genre_ids_json`|str|流派 ID(←`genre_ids`)|
|`countries_json`|str|国家过滤(←`countries`)|

### `scrape_path_categories`

刮削目录与二级分类目标目录映射表。

|列|类型|说明|
|---|---|---|
|`scrape_path_id`|u|刮削目录 ID|
|`category_id`|u|分类 ID|
|`dest_dir_id`|str|目标目录 ID/相对路径(←`file_id`)|

### `scrape_media_files`

待刮削／整理媒体文件状态与中间产物表。

|列|类型|说明|
|---|---|---|
|`nfo_path`|str|NFO 相对路径|
|`nfo_file_name`|str|NFO 文件名|
|`nfo_file_id`|str|NFO ID|
|`nfo_pick_code`|str|NFO PickCode|
|`image_files_json`|str|图片列表|
|`subtitle_files_json`|str|字幕列表(←`subtitle_file_json`)|
|`scrape_path_id`|u,idx|刮削目录 ID|
|`media_type`|enum,idx|媒体类型|
|`source_type`|enum,idx|来源类型|
|`scrape_type`|enum,idx|刮削类型|
|`rename_type`|enum,idx|整理方式|
|`category_enabled`|bool,idx|启用分类(←`enable_category`)|
|`source_path`|str,idx|源根路径|
|`source_path_id`|str,idx|源根 ID|
|`dest_path`|str,idx|目标根路径|
|`dest_path_id`|str,idx|目标根 ID|
|`media_id`|u,idx|`media.id`|
|`media_season_id`|u,idx|`media_seasons.id`|
|`media_episode_id`|u,idx|`media_episodes.id`|
|`name`|str|匹配名称|
|`year`|int|匹配年份|
|`tmdb_id`|i64|TMDB ID|
|`season_number`|int|季号|
|`episode_number`|int|集号|
|`path`|str|媒体目录相对路径|
|`path_id`|str|媒体目录 ID|
|`tvshow_path`|str|剧集目录相对路径|
|`tvshow_path_id`|str,idx|剧集目录 ID|
|`video_file_name`|str|原视频名(←`video_filename`)|
|`video_file_id`|str|原视频 ID|
|`video_pick_code`|str|原视频 PickCode|
|`tvshow_files_json`|str|剧集附属文件|
|`season_files_json`|str|季附属文件|
|`resolution`|str|分辨率|
|`resolution_level`|str|分辨率等级|
|`is_hdr`|bool|HDR 标记|
|`video_codec_json`|str|视频编码|
|`audio_codec_json`|str|音频编码|
|`subtitle_codec_json`|str|内封字幕|
|`status`|enum|处理状态|
|`failure_reason`|str|失败原因(←`failed_reason`)|
|`scanned_at`|i64|扫描时间(←`scan_time`)|
|`scraped_at`|i64|刮削时间(←`scrape_time`)|
|`renamed_at`|i64|整理时间(←`rename_time`)|
|`category_name`|str|命中分类名|
|`scrape_path_category_id`|u|分类映射 ID|
|`new_path_name`|str|新媒体目录名|
|`new_season_path_name`|str|新季目录名|
|`new_path_id`|str|新媒体目录 ID|
|`new_season_path_id`|str|新季目录 ID|
|`new_video_base_name`|str|新视频基名|
|`video_ext`|str|视频扩展名|
|`re_scraped_at`|i64|重刮时间(←`re_scrape_time`)|
|`re_scrape_needed`|bool|需重刮(←`is_re_scrape`)|
|`batch_no`|str,idx|扫描批次号|
|`tv_renamed`|bool|剧集重命名(←`tv_is_rename`)|
|`season_renamed`|bool|季重命名(←`season_is_rename`)|

### `media`

刮削后电影与剧集主表。

|列|类型|说明|
|---|---|---|
|`scrape_path_id`|u,idx|刮削目录 ID|
|`tmdb_id`|i64,idx|TMDB ID|
|`imdb_id`|str|IMDb ID|
|`name`|str,idx|名称|
|`year`|int,idx|年份|
|`original_name`|str|原标题|
|`media_type`|enum|`movie`/`tvshow`/`other`|
|`release_date`|str|上映/首播日|
|`actors_json`|text|演员列表|
|`director_json`|text|导演列表|
|`overview`|str|简介|
|`tagline`|str|标语|
|`poster_path`|str|海报路径|
|`backdrop_path`|str|背景图路径|
|`logo_path`|str|Logo 路径|
|`thumb_path`|str|缩略图路径|
|`landscape_path`|str|横屏海报|
|`banner_path`|str|横幅路径|
|`vote_average`|f64|评分|
|`vote_count`|i64|投票数|
|`original_language`|str|原语言|
|`origin_countries_json`|str|国家列表(←`original_country_json`)|
|`genres_json`|str|流派列表|
|`runtime_minutes`|i64|时长(分钟;←`runtime`)|
|`last_air_date`|str|末集播出日|
|`number_of_episodes`|int|总集数|
|`number_of_seasons`|int|总季数|
|`catalog_code`|str|番号(←`num`)|
|`mpaa_rating`|str|分级|
|`path`|str|整理后路径|
|`path_id`|str|整理后路径 ID|
|`video_file_name`|str|整理后视频名|
|`video_file_id`|str|整理后视频 ID|
|`video_pick_code`|str|115 PickCode/百度 `fs_id`|
|`video_openlist_sign`|str|OpenList 签名(←`video_open_list_sign`)|
|`status`|enum,idx|`scraped`/`scanned`/`renamed`|
|`subtitle_files_json`|str|字幕列表(←`subtitle_file_json`)|

### `media_seasons`

剧集季信息表。

|列|类型|说明|
|---|---|---|
|`scrape_path_id`|u|刮削目录 ID|
|`media_id`|u,idx|`media.id`|
|`season_number`|int,idx|季号|
|`season_name`|str|季名|
|`overview`|str|季简介|
|`number_of_episodes`|int|集数|
|`release_date`|str|发布日|
|`path`|str|季目录路径|
|`path_id`|str|季目录 ID|
|`poster_path`|str|季海报|
|`vote_average`|f64|评分|
|`year`|int|年份|
|`status`|enum,idx|同 `media.status`|

### `media_episodes`

剧集单集信息表。

|列|类型|说明|
|---|---|---|
|`scrape_path_id`|u|刮削目录 ID|
|`media_id`|u,idx|`media.id`|
|`media_season_id`|u,idx|`media_seasons.id`|
|`episode_name`|str|集名|
|`overview`|str|集简介|
|`poster_path`|str|集海报|
|`season_number`|int,idx|季号|
|`episode_number`|int,idx|集号|
|`release_date`|str|播出日|
|`vote_average`|f64|评分|
|`vote_count`|i64|投票数|
|`actors_json`|str|演员列表|
|`year`|int|年份|
|`video_file_name`|str|整理后视频名|
|`video_file_id`|str|整理后视频 ID|
|`video_pick_code`|str|115 PickCode/百度 `fs_id`|
|`video_openlist_sign`|str|OpenList 签名(←`video_open_list_sign`)|
|`status`|enum,idx|同 `media.status`|
|`subtitle_files_json`|str|字幕列表(←`subtitle_file_json`)|

### `request_stats`

115 接口请求与限流统计表。

|列|类型|说明|
|---|---|---|
|`requested_at`|i64,idx|请求时间(←`request_time`)|
|`url`|text|请求 URL|
|`method`|varchar(10)|HTTP 方法|
|`duration_ms`|i64|耗时 ms(←`duration`)|
|`is_throttled`|bool|限流标记|
|`account_id`|u,idx,def:0|账号 ID|

### 媒体业务归属

Emby 与 Jellyfin 在 `media_server_configs` 按 `media_server_type`(`emby`/`jellyfin`) 分存配置并共用全部 `media_server_*` 表，查询与唯一键按 `media_server_type` 隔离（`media_server_webhook_targets` 经 `webhook_record_id` 继承）。编排见 [媒体库同步](../architecture/emby-library-sync.md)。

### `media_server_configs`

Emby / Jellyfin 统一配置与同步状态表(v75 合并 `emby_config`/`jellyfin_config`)。

|列|类型|说明|
|---|---|---|
|`media_server_type`|enum(16),uniq,nn|`emby`/`jellyfin`|
|`server_url`|text|服务地址|
|`api_key`|text|API Key|
|`last_synced_at`|i64,def:0|上次同步(←`last_sync_time`)|
|`enabled`|bool,def:0|总开关|
|`sync_enabled`|bool,def:0|定时同步|
|`sync_all_libraries`|bool,def:0|同步全库|
|`delete_netdisk_enabled`|bool,def:0|联动删盘(←`enable_delete_netdisk`)|
|`refresh_library_enabled`|bool,def:0|刷新媒体库(←`enable_refresh_library`)|
|`media_notification_enabled`|bool,def:0|媒体通知(←`enable_media_notification`)|
|`extract_media_info_enabled`|bool,def:0|自动提取(←`enable_extract_media_info`)|
|`webhook_auth_enabled`|bool,def:0|Webhook 鉴权(←`enable_auth`)|
|`daily_first_full_sync_enabled`|bool,def:0|每日首次全量(←`enable_daily_first_full_sync`)|
|`playback_overview_enabled`|bool,def:0|播放附简介(←`enable_playback_overview`)|
|`playback_progress_enabled`|bool,def:0|播放附进度(←`enable_playback_progress`)|
|`sync_cron`|text,def:'0 * * * *'|同步 Cron|
|`last_full_sync_at`|i64,idx,def:0|最近全量同步|
|`last_incremental_sync_at`|i64,idx,def:0|最近增量同步|
|`last_saved_cursor_at`|i64,idx,def:0|增量游标(UTC Unix 毫秒;查询回退 `600,000ms`)|
|`last_processed_count`|i64,def:0|处理条目数|
|`last_success_sync_mode`|str(32),def:''|最近成功模式|
|`last_error`|text|最近错误|
|`is_running`|bool,def:0|运行中|
|`sync_mode`|str(32),idx,def:'idle'|同步模式|
|`started_at`|i64,idx,def:0|开始时间|
|`selected_libraries`|text,def:'[]'|选中库 ID|
|`path_mappings_json`|text,def:'[]'|STRM 根映射|
|`proxy_options_json`|text|Emby 302 参数(v75,仅 Emby)|
|`custom_assets_json`|text|Emby 302 自定义资源(v75)|

### `media_server_items`

已同步媒体条目表(←`emby_media_items`,v75 删 `emby_data`)；SQLite 另建分段/版本成员索引。

|列|类型|说明|
|---|---|---|
|`media_server_type`|enum,uniq*,nn|本端归属|
|`item_id`|str,uniq*|Emby ID / Jellyfin UUID|
|`item_id_int`|i64,idx|历史数字 ID(Jellyfin 0)|
|`server_id`|str,idx|已核验实例 ID|
|`name`|str|名称|
|`type`|str,idx|条目类型|
|`parent_id`|str,idx|父节点 ID|
|`series_id`|str,idx|剧集 ID|
|`series_name`|str|剧集名|
|`season_id`|str,idx|季 ID|
|`season_name`|str|季名|
|`library_id`|str,idx|媒体库 ID|
|`path`|str|`Item.Path` 物理路径|
|`pick_code`|str,idx|PickCode|
|`media_source_path`|str|媒体源播放路径|
|`index_number`|int|集号|
|`parent_index_number`|int|季号|
|`production_year`|int|年份|
|`premiere_date`|str|首播日|
|`date_created`|str|创建时间串|
|`item_created_at`|i64,idx|创建时间(←`date_created_time`)|
|`date_modified`|str|修改时间串|
|`item_modified_at`|i64|修改时间(←`date_modified_time`)|
|`is_folder`|bool|文件夹标记|
|`last_seen_sync_run`|str(64),idx|全量批次标记|
|`last_seen_at`|i64,idx|最近见到时间|
|`part_count`|int|分段数|
|`part_of_item_id`|str,idx|分段主项 ID|
|`version_of_item_id`|str,idx|版本组根 ID|
|`snapshot_id`|u,idx|当前证据 ID|
|`generation`|i64|物理代际|

### `media_server_item_sync_files`

媒体条目与 `sync_files` 关联表(←`emby_media_sync_files`)。

|列|类型|说明|
|---|---|---|
|`media_server_type`|enum,idx,nn|本端归属|
|`sync_path_id`|u,idx|同步目录 ID|
|`item_id`|str,idx|远端条目 ID(←`emby_item_id`)|
|`sync_file_id`|u,idx|`sync_files.id`|
|`pick_code`|str,idx|PickCode|
|`snapshot_id`|u,idx|快照 ID|
|`source_id`|str|`MediaSource.Id`|

### `media_server_libraries`

媒体库基础与根路径缓存表(←`emby_libraries`)。

|列|类型|说明|
|---|---|---|
|`media_server_type`|enum,idx,nn|本端归属|
|`name`|str|媒体库名|
|`library_id`|str|媒体库 ID|
|`sync_path_id`|u|同步目录 ID(0 未关联)|
|`locations_json`|text,def:'[]'|`VirtualFolders.Locations`(v75)|

### `media_server_library_sync_paths`

媒体库与同步目录关联表(←`emby_library_sync_paths`)。

|列|类型|说明|
|---|---|---|
|`media_server_type`|enum,uniq*,nn|本端归属|
|`library_id`|str,uniq*|媒体库 ID|
|`sync_path_id`|u,uniq*|同步目录 ID|
|`library_name`|str|媒体库名|

### `media_server_refresh_tasks`

媒体库与条目级定向刷新任务表(←`emby_library_refresh_tasks`)。

|列|类型|说明|
|---|---|---|
|`media_server_type`|enum(16),uniq*|本端类型|
|`server_id`|str(128),uniq*,nn|实例 ID|
|`task_key`|str(160),uniq*|`library:<id>`/`item:<id>`|
|`library_id`|str(128),idx|媒体库 ID|
|`target_name`|text|目标名(←`library_name`)|
|`sync_path_ids_json`|text,def:'[]'|同步目录 ID(←`sync_path_ids_str`)|
|`target_type`|str(32),idx,def:library|`library`/`item`|
|`item_ids_json`|text,def:'[]'|条目 ID(←`item_ids_str`)|
|`item_recursive`|bool,def:0|递归刷新|
|`fallback_library_id`|str(128),idx|回退库 ID|
|`fallback_library_name`|text|回退库名|
|`status`|str(32),idx|`pending`/`refreshing`/`completed`/`failed`/`cancelled`|
|`last_event_at`|i64,idx|最近事件时间|
|`refresh_after_at`|i64,idx|去抖执行时间|
|`deadline_at`|i64,idx|最长等待截止|
|`last_checked_at`|i64|最近检查|
|`last_refresh_at`|i64|最近刷新|
|`error`|text|错误信息|

### `media_server_index_states`

单媒体服务器索引水位与版本锁表(←`emby_index_states`)。

|列|类型|说明|
|---|---|---|
|`media_server_type`|enum,uniq,nn|本端类型(每端一行)|
|`server_id`|str|实例 ID|
|`config_key`|str|同步范围摘要键|
|`server_config_key`|str|服务连接摘要键|
|`revision`|i64|递增版本|

### `media_server_item_states`

条目物理代际与删除屏障状态表(←`emby_item_states`,清旧不删)。

|列|类型|说明|
|---|---|---|
|`media_server_type`|enum,uniq*,nn|本端类型|
|`server_id`|str,uniq*|实例 ID|
|`item_id`|str,uniq*|条目 ID|
|`generation`|i64|物理代际|
|`evidence_id`|u,idx|证据 ID(←`snapshot_id`)|
|`identity_key`|str|物理身份键|
|`deleted`|bool|删除屏障标记|
|`revision`|i64|屏障版本|

### `media_server_item_evidences`

条目不可变快照与物理文件/旁车证据表(←`emby_item_evidences`)。

|列|类型|说明|
|---|---|---|
|`media_server_type`|enum,idx*,nn|本端类型|
|`server_id`|str,idx*|实例 ID|
|`config_key`|str|同步范围摘要键|
|`server_config_key`|str|服务连接摘要键|
|`item_id`|str,idx*|条目 ID|
|`generation`|i64|物理代际|
|`identity_key`|str|物理身份键|
|`evidence_key`|str|证据内容摘要键(去重)|
|`item_json`|text|条目元数据|
|`sources_json`|text|媒体源与定位引用|
|`files_json`|text|冻结物理文件|
|`sidecars_json`|text|v2 旁车与目录角色|

### `media_server_item_memberships`

状态引用证据的派生成员索引表(←`emby_item_memberships`,恢复时重建)。

|列|类型|说明|
|---|---|---|
|`media_server_type`|enum,nn|本端归属|
|`server_id`|str|实例 ID|
|`item_id`|str,uniq*|条目 ID|
|`server_config_key`|str|服务连接摘要键|
|`evidence_id`|u,idx|证据 ID(←`snapshot_id`)|
|`item_type`|str|条目类型|
|`part_of_item_id`|str,idx|分段主项 ID|
|`season_id`|str,idx|季 ID|
|`series_id`|str,idx|剧集 ID|

### `media_server_webhook_records`

删除 Webhook 持久收件表(←`emby_webhook_records`)。

|列|类型|说明|
|---|---|---|
|`media_server_type`|enum,idx,nn|本端类型|
|`event`|str|Webhook 事件|
|`server_id`|str,idx|实例 ID|
|`server_config_key`|str,idx|服务连接摘要键|
|`item_id`|str|条目 ID|
|`item_type`|str|条目类型|
|`authorized`|bool|收件时删盘授权|
|`payload_json`|text|脱敏载荷|
|`input_json`|text|冻结成员/文件与 v2 策略|
|`plan_json`|text|冻结删除计划|
|`observation_json`|text|早期观察引用|
|`status`|str,idx|`pending`/`running`/`retry`/`unresolved`/`done`|
|`claim_token`|str|并发领取令牌|
|`reason`|text|脱敏原因|
|`attempts`|int|已尝试次数|
|`next_attempt_at`|i64,idx|下次重试时间|
|`deletion_revision`|i64|删除屏障版本|
|`observed_at`|i64|早期观察时间|

### `media_server_webhook_targets`

Webhook 删除逐目标结果表(←`emby_webhook_targets`)。

|列|类型|说明|
|---|---|---|
|`webhook_record_id`|u,uniq*,idx|父收件 ID(←`record_id`)|
|`target_key`|str,uniq*,idx|冻结目标唯一键|
|`server_id`|str,idx|实例 ID|
|`server_config_key`|str,idx|服务连接摘要键|
|`target_json`|text|冻结目标证据|
|`outcome`|enum|`deleted`/`already_absent`/`unresolved`/`failed` 或空|
|`reason`|text|结果说明|
|`attempts`|int|发送次数|

### `media_server_observed_evidence_indices`

Webhook 早期观察派生索引表(←`emby_observed_evidence_indices`,恢复时重建)。

|列|类型|说明|
|---|---|---|
|`media_server_type`|enum,nn|本端类型|
|`record_id`|u,uniq*|收件 ID|
|`ref_index`|int,uniq*|观察下标|
|`evidence_id`|u|不可变证据 ID|
|`server_id`|str|实例 ID|
|`server_config_key`|str|服务连接摘要键|
|`item_id`|str,idx|观察条目 ID|
|`part_of_item_id`|str,idx|分段主项 ID|
|`season_id`|str,idx|季 ID|
|`series_id`|str,idx|剧集 ID|

### `download_tasks`

下载队列与媒体提取任务表(←`db_download_tasks`)；来源见 [任务来源枚举](task-sources.md#下载任务)。

|列|类型|说明|
|---|---|---|
|`account_id`|u|账号 ID|
|`sync_file_id`|u|`sync_files.id`|
|`sync_path_id`|u,idx|同步目录 ID(旧数据可 0)|
|`source_type`|enum|来源或提取类型|
|`remote_file_id`|str,idx|远端稳定文件 ID|
|`file_name`|str|文件名|
|`remote_path`|str|远端目录路径|
|`remote_full_path`|str|入队完整远端路径|
|`remote_pick_code`|str|115 PickCode|
|`remote_sha1`|str|远端 SHA-1|
|`remote_md5`|str|远端 MD5(百度不校验)|
|`remote_download_url`|str|隐藏直链/旧提取 URL(`json:"-"`)|
|`media_server_item_id`|str,idx|隐藏提取条目 ID(`json:"-"`,←`emby_item_id`)|
|`media_server_id`|str|隐藏提取原服务器 ID(`json:"-"`)|
|`local_source_path`|str|隐藏本地复制源路径(`json:"-"`)|
|`dedup_scope_hash`|str|隐藏去重范围摘要(`json:"-"`)|
|`dedup_locator_hash`|str|隐藏去重定位摘要(`json:"-"`)|
|`replace_baseline`|str|隐藏替换基线|
|`published_sha256`|str|隐藏发布前内容摘要|
|`local_full_path`|str|本地落盘路径|
|`source`|enum,idx|下载来源|
|`status`|enum,idx|状态(0–4)|
|`file_size`|i64|文件字节数(API:`file_size`;←`size`)|
|`started_at`|i64|开始时间(←`start_time`)|
|`ended_at`|i64|结束时间(←`end_time`)|
|`error_message`|str|错误信息(←`error`)|
|`m_time`|i64|回写 mtime(UTC Unix 毫秒,API:`mtime`)|
|`retry_count`|int,def:0|重试次数|
|`last_retried_at`|i64,def:0|最近重试(←`last_retry_time`)|

### `upload_tasks`

上传任务队列表(←`db_upload_tasks`)；来源见 [任务来源枚举](task-sources.md#上传任务)，执行见 [上传与 STRM 处理](../architecture/upload-and-strm-processing.md)。

|列|类型|说明|
|---|---|---|
|`source`|enum|上传来源|
|`account_id`|u|账号 ID|
|`sync_file_id`|u|`sync_files.id`|
|`scrape_media_file_id`|u|`scrape_media_files.id`|
|`sync_path_id`|u,idx|同步目录 ID|
|`directory_upload_rule_id`|*u,idx|目录监控规则 ID(v75)|
|`source_type`|enum|来源类型|
|`local_full_path`|str,idx|本地完整路径|
|`relative_path`|text(1024)|相对监控根路径|
|`source_fingerprint`|str(128),idx|`v1:size:mtime_ns`|
|`remote_file_id`|str,idx|完成后远端文件 ID|
|`remote_task_id`|text,nn,def:''|远端异步上传任务 ID（如 OpenList `tid`，暂停/重启后直接续等，v75）|
|`remote_full_path`|str,idx|远端完整目标路径|
|`remote_parent_id`|str|远端父目录 ID(←`remote_path_id`)|
|`remote_pick_code`|str(128)|115 PickCode|
|`remote_sha1`|str|远端 SHA-1|
|`remote_md5`|str|远端 MD5|
|`replaced_remote_file_id`|str(128)|覆盖删旧成功后的旧文件 ID|
|`file_name`|str|文件名|
|`status`|enum,idx|状态(0–6)|
|`file_size`|i64|文件大小|
|`local_mtime`|i64,def:0|毫秒级源文件 mtime(UTC Unix 毫秒)|
|`local_mtime_ns`|i64,def:0|后端内部纳秒源文件 mtime(`json:"-"`,v75 不放大)|
|`uploaded_bytes`|i64,def:0|已传字节数|
|`upload_result`|enum(32),def:unknown|结果分类|
|`resume_state`|enum(32),def:none|续传状态|
|`rapid_wait_attempts`|int,def:0|秒传等待次数|
|`rapid_wait_until`|i64,def:0|秒传等待截止|
|`error_message`|str|错误信息(←`error`)|
|`started_at`|i64|开始时间(←`start_time`)|
|`ended_at`|i64|结束时间(←`end_time`)|
|`retry_count`|int,def:0|重试次数|
|`last_retried_at`|i64,def:0|最近重试(←`last_retry_time`)|
|`source_cleanup_status`|enum(32),def:none|源文件清理状态|
|`source_cleanup_error`|text|清理失败原因|
|`source_deleted_at`|i64,def:0|源文件删除时间|
|`is_season_or_tvshow_file`|bool|剧/季文件标记|

索引：除活跃目标唯一索引 `idx_upload_tasks_active_target` 外，双库共建部分索引 `idx_upload_tasks_pending_source_cleanup (source_cleanup_status, status, id) WHERE source_cleanup_status = 'pending'`，加速待清理源文件扫描、STRM 完成依赖清理与规则取消清理。

### `upload_sessions`

115 上传初始化、秒传等待与 OSS Multipart 断点续传会话表(STS 凭据不入库)。

|列|类型|说明|
|---|---|---|
|`upload_task_id`|u,uniq|`upload_tasks.id`|
|`account_id`|u,idx|115 账号 ID|
|`local_full_path`|text(1024)|本地路径|
|`file_name`|str(512)|文件名|
|`file_size`|i64|文件大小|
|`local_mtime`|i64|本地 mtime 基准(UTC Unix 毫秒)|
|`local_signature`|str(255)|本地复合签名(`<file_size>:<local_mtime_ms>:<file_sha1>:<preid>`)|
|`file_sha1`|str(64)|全文件 SHA-1(不入 callback)|
|`preid`|str(64)|前 128 KiB SHA-1|
|`parent_file_id`|str(128)|115 父目录 ID|
|`target`|str(255)|115 `U_1_<cid>`|
|`file_id`|str(128)|115 文件 ID|
|`pick_code`|str(128)|115 PickCode|
|`sign_key`|str(128)|二次校验 key|
|`sign_range_start`|i64|二次校验起始|
|`sign_range_end`|i64|二次校验结束|
|`sign_val_sha1`|str(64)|二次校验 SHA-1|
|`last_init_at`|i64|最近 init|
|`last_resume_at`|i64|最近 resume|
|`callback`|text|OSS callback|
|`callback_var`|text|OSS callback_var|
|`bucket`|str(255)|OSS Bucket|
|`object`|text(1024)|OSS Object Key|
|`endpoint`|str(255)|OSS Endpoint|
|`region`|str(128)|OSS Region|
|`upload_id`|str(255)|OSS UploadId|
|`part_size`|i64|分片大小|
|`total_parts`|int|总分片数|
|`uploaded_bytes`|i64|已传字节数|
|`uploaded_parts`|int|已传分片数|
|`last_part_number`|int|最后分片号|
|`last_part_etag`|str(255)|最后分片 ETag|
|`status`|enum(32),idx|会话状态|
|`resume_state`|enum(32)|恢复状态|
|`rapid_wait_until`|i64|秒传截止|
|`rapid_wait_attempts`|int|秒传次数|
|`retry_count`|int,def:0|重试次数|
|`last_error`|text|最近错误|
|`last_progress_at`|i64|最近进度时间|
|`upload_started_at`|i64|上传开始时间|
|`completed_at`|i64|完成时间|
|`complete_callback_state`|str(32)|115 回调状态|
|`complete_callback_error`|text|回调错误|
|`completed_file_id`|str(128)|完成文件 ID|
|`completed_pick_code`|str(128)|完成 PickCode|
|`completed_parent_id`|str(128)|完成父目录 ID|
|`completed_sha1`|str(64)|完成 SHA-1|
|`completed_size`|i64|完成大小|
|`completed_mtime`|i64|完成远端 mtime|

### `strm_generation_tasks`

异步 `StrmGenerationPipeline` 任务表(上传、刮削、手动单文件与 [STRM Webhook](strm-webhook.md) 共用)；状态机见 [上传与 STRM 处理](../architecture/upload-and-strm-processing.md)。

|列|类型|说明|
|---|---|---|
|`source`|enum(32),idx|任务来源|
|`task_type`|enum(32),idx|任务类型|
|`parent_task_id`|u,idx|父任务 ID|
|`upload_task_id`|u,idx|上传任务 ID|
|`sync_path_id`|u,idx|同步目录 ID|
|`directory_upload_rule_id`|*u,idx|目录监控规则 ID(v75)|
|`request_id`|str(128),idx|请求/批次标识(v75)|
|`account_id`|u,idx|账号 ID|
|`local_target_dir`|text,def:''|手动单文件本地目标目录(v75)|
|`download_meta`|bool,def:0|下载同名元数据|
|`refresh_media_servers`|bool,def:0|刷新媒体服务器(←`refresh_emby`)|
|`file_id`|str(128),idx|远端文件 ID|
|`parent_id`|str(128)|父目录 ID|
|`pick_code`|str(128),idx|115 PickCode|
|`path`|text(1024)|远端目录路径|
|`remote_paths_json`|text,def:''|115 父链(←`remote_paths_str`)|
|`file_name`|str(512)|文件名|
|`file_size`|i64|大小|
|`sha1`|str(64)|SHA-1|
|`mtime`|i64|远端 mtime|
|`directory_id`|str(128),idx|目录 ID|
|`directory_path`|text(1024)|目录路径|
|`total_items`|int|总子任务数|
|`accepted_items`|int|完成子任务数|
|`failed_items`|int|失败子任务数|
|`skipped_items`|int,def:0|跳过子任务数|
|`skip_reason`|text,def:''|跳过原因|
|`changed_items`|int|STRM 变更数|
|`new_meta_items`|int|新增元数据数|
|`refresh_targets_json`|text,def:'[]'|冻结刷新目标(←`refresh_targets_str`)|
|`refresh_submitted`|bool,def:0|已提交刷新|
|`status`|enum(32),idx|任务状态|
|`request_hash`|str(255),uniq*|活跃内容幂等摘要|
|`retry_count`|int,def:0|重试次数|
|`last_retried_at`|i64|最近重试(←`last_retry_time`)|
|`last_error`|text|脱敏最后错误|

索引：除队列索引 `idx_strm_generation_tasks_queue` 与活跃摘要唯一索引 `idx_strm_generation_tasks_request_hash` 外，双库共建部分索引 `idx_strm_gen_active_path_name (sync_path_id, path, file_name) WHERE status IN ('pending', 'running', 'finalizing')`，加速 Webhook 活跃路径去重定位。

### `strm_webhook_requests`

STRM Webhook 活跃 `Idempotency-Key` 绑定与全复用批次可查询回执映射表(v75 新增，由 [`strm_webhook_request.go`](../../backend/internal/models/strm_webhook_request.go) 维护)；契约见 [STRM Webhook 与任务查询](strm-webhook.md)。

|列|类型|说明|
|---|---|---|
|`request_id`|str(128),idx|请求/虚拟批次标识(`strm_*` 或复用既有 `request_id`)|
|`idempotency_hash`|str(255),uniq*|活跃幂等键哈希(`idx_strm_webhook_requests_idem_hash`，`WHERE idempotency_hash <> ''`；关联任务全终态后置空释放)|
|`scope`|str(32),idx|作用域(`file`/`batch`/`directory`)|
|`sync_path_id`|u,idx|同步目录 ID(独立规则无绑定可 `0`)|
|`directory_upload_rule_id`|*u,idx|独立目录监控规则 ID|
|`account_id`|u,idx|账号 ID|
|`download_meta`|bool,def:0|下载同名元数据开关|
|`refresh_media_servers`|bool,def:0|刷新媒体服务器开关|
|`content_hash`|str(255),idx|规范内容摘要|
|`parent_task_id`|u,idx|关联父任务 ID(独立单文件或全复用既有单任务批次为 `0`)|
|`task_ids_json`|text,def:'[]'|关联任务 ID 有序去重数组 JSON(`json:"-"`)|
|`snapshot_json`|text,def:''|批量规范条目映射快照 JSON(`json:"-"`)|

### `backup_configs`

自动备份策略表(←`backup_config`;v75 删 `backup_path`/`backup_compress`/`maintenance_mode*`)。

|列|类型|说明|
|---|---|---|
|`enabled`|int,def:0|启用 0/1(←`backup_enabled`)|
|`cron_expression`|str|Cron(←`backup_cron`)|
|`retention_days`|int,def:7|保留天数(←`backup_retention`)|
|`max_count`|int,def:10|最大份数(←`backup_max_count`)|

### `backup_records`

本地备份历史表(←`backup_record`;启动时未终结行转为 `unconfirmed`)。

|列|类型|说明|
|---|---|---|
|`status`|str|状态(含 `unconfirmed`)|
|`file_path`|str|备份路径|
|`file_size`|i64|文件字节数|
|`table_count`|int|导出表数|
|`duration_ms`|i64|耗时毫秒(←`backup_duration`)|
|`backup_type`|str|`manual`/`auto`|
|`created_reason`|str|创建原因|
|`failure_reason`|str|失败原因|
|`completed_at`|i64|完成时间|

### `notification_channels`

通知渠道基础表(v75 起 7 张 `notification_*` 表时间均为 `int64` UTC Unix 毫秒)。

|列|类型|说明|
|---|---|---|
|`channel_type`|str,idx|`telegram`/`meow`/`bark`/`serverchan`/`webhook`|
|`channel_name`|str|渠道名称|
|`description`|str|描述|
|`is_enabled`|bool,def:1|启用开关|

### `telegram_channel_configs`

Telegram 渠道配置表。

|列|类型|说明|
|---|---|---|
|`channel_id`|u,uniq|渠道 ID|
|`bot_token`|str|Bot Token|
|`chat_id`|str|Chat ID|
|`proxy_url`|str|代理 URL|

### `meo_w_channel_configs`

MeoW 渠道配置表。

|列|类型|说明|
|---|---|---|
|`channel_id`|u,uniq|渠道 ID|
|`nickname`|str|昵称|
|`endpoint`|str,def:http://api.chuckfang.com|端点地址|

### `bark_channel_configs`

Bark 渠道配置表。

|列|类型|说明|
|---|---|---|
|`channel_id`|u,uniq|渠道 ID|
|`device_key`|str|设备 Key|
|`server_url`|str,def:https://api.day.app|服务地址|
|`sound`|str,def:alert|提示音|
|`icon`|str|图标 URL|

### `server_chan_channel_configs`

Server 酱渠道配置表。

|列|类型|说明|
|---|---|---|
|`channel_id`|u,uniq|渠道 ID|
|`sc_key`|str|SendKey(←`sckey`)|
|`endpoint`|str,def:https://sc.ftqq.com|服务地址|

### `custom_webhook_channel_configs`

自定义 Webhook 渠道配置表。

|列|类型|说明|
|---|---|---|
|`channel_id`|u,uniq|渠道 ID|
|`endpoint`|str|请求地址|
|`method`|str|`GET`/`POST`|
|`template`|str|模板(`{{title}}`/`{{content}}`/`{{timestamp}}`/`{{image}}`)|
|`format`|str|`json`/`form`/`text`|
|`auth_type`|str|`none`/`bearer`/`basic`/`header`/`query`|
|`auth_token`|str|鉴权令牌|
|`auth_user`|str|Basic 用户名|
|`auth_pass`|str|Basic 密码|
|`auth_header_key`|str|Header 头名|
|`auth_query_key`|str|Query 参数名|
|`headers`|text|自定义头 JSON 对象串|
|`query_param`|str|GET 模板参数名(默认 `q`)|

### `notification_rules`

通知规则表；`notification/config` 事务先锁渠道再写规则防死锁及孤儿。

|列|类型|说明|
|---|---|---|
|`channel_id`|u,idx,uniq*|逻辑渠道 ID(联合唯一 `idx_notification_rules_channel_event`)|
|`event_type`|str,idx,uniq*|事件类型|
|`is_enabled`|bool,def:1|启用开关|

## 不变量

- 新增持久化表须加入 `models.AllTables`，并同步更新初始化、修复、备份恢复与模型测试。
- 业务与审计时间统一 **UTC Unix 毫秒 `int64`**（不含 `json:"-"` 内部纳秒 `local_mtime_ns` 与外部协议边界），耗时字段用 `duration_ms` / `*_duration_ms` 后缀，容量与阈值列用 `*_bytes` / `file_size`；枚举/状态只存稳定机器值。
- 迁移版本顺序推进：空库直初始化至 v75，已有库仅支持 `74 → 75` 在线升级。

## 验证方式

- 修改模型或迁移后运行 `(cd backend && go test ./internal/models/ ./internal/database/migration/ ./internal/database/cleanup/)` 与 `(cd backend && go vet ./...)`；跨引擎或 PG 集成入口见 [验证说明](../engineering/verification.md)。

## 附录：重点迁移历史（v35–v75）

> 起始版本为迁移前版本号（`74` 及之前在 `version_code`，`75` 起在 `schema_version`）。在线升级最低起始版本为 `74`。

|起始|目标|核心变更|
|---|---|---|
|35|36|`emby_config` 补媒体库选择字段；清理重复或缺失的 `scrape_settings`。|
|36|37|`settings` 新增 `file_list_page_size`。|
|37|38|`emby_config` 新增播放简介与进度开关。|
|38|39|为已有通知渠道补齐 `playback_*` 与 `scrape_error` 规则。|
|39|40|`account` 新增 `app_id_name`。|
|40|41|`account` 新增 `auth_source_type` 与 `auth_provider`。|
|41|42|`users` 补 2FA 字段；`db_download_tasks`/`db_upload_tasks` 补队列重试字段。|
|42|43|新增 `emby_library_refresh_tasks`。|
|43|44|下载/上传任务 `source` 与 `source_type` 从展示文案迁为稳定机器值。|
|44|45|新增 `user_sessions`（会话撤销、CSRF 与设备管理）。|
|45|46|通知渠道类型索引改为普通索引；补齐渠道缺失规则。|
|46|47|`users` 新增 `singleton_key` 唯一约束保证单用户。|
|47|48|`settings` 与 `sync_paths` 的 `add_path` 旧值 `2` 迁为 `3`。|
|48|49|`db_download_tasks` 新增 `sync_path_id` 供刷新阻塞判断。|
|49|50|`emby_config` 新增同步状态字段；`emby_media_items` 增全量批次标记。|
|50|51|`emby_config` 增每日首次全量开关与最近成功同步模式。|
|51|52|新增 `upload_sessions`、`directory_upload_rules`、`strm_generation_tasks` 及上传增强列。|
|52|53|`emby_library_refresh_tasks` 增 item 定向刷新目标与回退列。|
|53|54|`db_upload_tasks` 新增 `local_mtime`。|
|54|55|`directory_upload_rules` 新增 `upload_metadata`。|
|55|56|`strm_generation_tasks` 增 Webhook 元数据、Emby 刷新开关与父统计列。|
|56|57|新增 `directory_upload_processed_files`；`db_upload_tasks` 增 `source_fingerprint`。|
|57|58|`sync_paths` 新增 `directory_upload_enabled` 并按启用规则回填。|
|58|59|`settings` 新增 115 直链缓存检查开关与总超时。|
|59|60|新增 `sync_path_idempotency_records`；`emby_library_refresh_tasks` 增 `task_key` 并回填 `library_id`。|
|60|61|分离传输队列路径/ID/PickCode/哈希与隐藏定位列，删 `completed_remote_file_id`、`completed_pick_code`；回填可靠字段并建活跃任务部分唯一索引（冲突保留进度高且 ID 小者，下载键存 SHA-256）。|
|61|62|预检查非空重复后为 `account.name`/`user_id` 建部分唯一索引；有重复则停在 v61 并报错。|
|62|63|`settings` 与 `sync_paths` 新增 `exclude_name_regex`（默认 `[]`）。|
|63|64|`settings` 新增 `upload_threads`（默认 1）与 `multi_playback_enabled`（默认 0）。|
|64|65|`syncs` 增 `scan_result`/`ledger_*`；`db_download_tasks` 增 `replace_baseline`/`published_sha256`；`strm_generation_tasks` 增 `skip_reason`/`skipped_items` 与队列索引；`sync_files` 补目录/ID 索引。|
|65|66|`emby_media_items` 增分段/版本/快照/代际；同事务建 `emby_index_states`、`emby_item_states`、`emby_item_evidences`、`emby_webhook_records`、`emby_webhook_targets`、`emby_observed_evidence_indices`。|
|66|67|`account` 凭据与地址、`emby_config` URL/Key/Cron、`request_stats.url`、`emby_library_refresh_tasks` 名称列改为 `text`。|
|67|68|新增 `sync_root_evidences` 与 `emby_config.path_mappings_json`；补 `sync_files.file_name`、SQLite 旁车/目录及分段/版本索引。|
|68|69|新增独立单实例表 `fnos_proxy_config`（固定端口不入库）。|
|69|70|`settings` 新增全局 `strm_preload_enabled`（默认 `0`）。|
|70|71|`emby_media_sync_files.emby_item_id` 转字符串 ID；增两端开关、`jellyfin_config`、`media_server_type` 列及复合索引，旧行归属 Emby。|
|71|72|`syncs` 新增可空 `net_file_duration_ms`、`local_file_duration_ms`、`generation_duration_ms`、`total_duration_ms`。|
|72|73|`strm_generation_tasks.remote_paths_str`/`sync_paths.root_paths_str` 默认空串；重建活跃上传真实目标索引与 Windows 大小写索引。|
|73|74|新增 `directory_operations` 表持久化目录操作待办与检查点。|
|74|75|单事务升级：先执行时间戳与 MiB 转字节溢出前校验；18 表重命名(`account`→`accounts`、`backup_*`、`fnos_proxy_config`、`db_*_tasks`、`emby_*`→`media_server_*`)；合并 `emby_config`/`jellyfin_config` 为 `media_server_configs`；新增 `strm_webhook_requests`（含部分唯一索引 `idx_strm_webhook_requests_idem_hash`）；迁入旧 `config.yaml` Class A 字段(不含 env/`config/.env` 覆盖的 `AUTH_SERVER`/`NEW_AUTH_SERVER`/`BAIDUPAN_APP_ID`)及 `custom-js/`/`custom-css/` 并重写 `0600` 引导 YAML；规范化列名（`openlist_retry_delay_seconds`、`media.runtime_minutes`、`download_tasks.file_size`、`backup_records.duration_ms` 与 5 个字节阈值列）、删 8 个死列（`backup_records.{task_id,compressed,database_size,compression_ratio}` 与 `directory_upload_rules.{stability_*,rescan_interval_seconds}`）并拆分 `sync_files` 4-provider 列及 `syncs.scan_result` 为热列 `scan_summary_json` 与冷列 `scan_failures_json`；解耦 `directory_upload_rules` 并回填 `upload_tasks`/`strm_generation_tasks`（含 `strm_generation_tasks.local_target_dir`）；`scrape_settings` 增 `ai_protocol`/`ai_enable_proxy`、`media_server_libraries` 增 `locations_json`、`settings` 增 `auto_check_update`/`auto_update`/`update_check_cron`/`upload_rapid_wait_max_interval_seconds`/`upload_rapid_wait_max_attempts`（并将未开启且原超时为 `0` 的旧行 `upload_rapid_wait_timeout_seconds` 补默认 `1800`、已开启且原超时为 `0` 的旧行 `max_attempts` 置 `0` 维持不等待、`interval > 900` 时 `max_interval` 回落 `0`）、`upload_tasks` 增 `remote_task_id`、`directory_upload_processed_files` 增 `replaced_remote_file_id`；既有 53 表 166 个旧时间戳列（含 45 张业务表 142 列、7 张 `notification_*` 14 列、`scrape_paths` 2 列、`media_server_configs` 7 列及 `migrator.updated_at` 1 列）升级为 UTC Unix 毫秒 `int64` 并保持 `local_mtime_ns` 不放大（新建 `strm_webhook_requests` 原生使用毫秒时间，全库共 54 表 168 个绝对时间戳列）；同步升级 `upload_sessions.local_signature` 毫秒基准与 Emby v74 冻结证据 JSON/身份摘要（重写 6 张媒体表摘要键）；建 `idx_notification_rules_channel_event` 与补齐 54 表/v75 索引(含 `idx_sync_files_directory_name`、`idx_upload_tasks_pending_source_cleanup`、`idx_dup_upload_task_rule`、`idx_strm_gen_active_path_name`、SQLite 外键检查与 PG 序列重置)。|

> **版本 61、62 升级与回退说明**：升级前须先备份；v61 删旧完成列且 v62 建部分唯一索引后，禁止回退混用不识别新约束的旧二进制。
