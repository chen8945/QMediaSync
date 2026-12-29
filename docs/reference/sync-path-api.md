# 同步目录与目录监控 API

> 职责：定义同步目录聚合保存/删除、关联刮削目录、独立目录监控规则（`/api/directory-uploads*`）与后台目录操作的 HTTP 契约、幂等与错误边界。
>
> 权威范围：本文档维护 `/api/sync/paths*`、`/api/sync/path/*`、`/api/directory-uploads*`、`/api/directory-operations*` 与 `/api/path/*`（文件/目录浏览排序与文件写操作）的 API 契约；同步排队与上传/watcher 运行态见 [STRM 同步调度与任务记录](../architecture/sync-orchestration.md) 和 [上传与 STRM 处理](../architecture/upload-and-strm-processing.md)。
>
> 修改时机：修改同步目录聚合路由、删除处置参数、关联刮削字段、独立目录监控 10 个端点、文件浏览排序/批缓存/文件写操作安全边界、默认值、校验、幂等或错误码时同步更新本文档。
>
> 相关代码：`backend/internal/web/controllers/{sync_config,sync,scrape_path,dashboard,open115,directory_upload,directory_operations,path,scrape}.go`、`backend/internal/web/dashboard/`、`backend/internal/web/requests/{sync,directory_upload,browse_sort,file_ops}.go`、`backend/internal/cloud/{browser,openlist,baidupan,v115/openapi}/`、`backend/internal/strm/{config,upload}/`、`backend/internal/scheduler/directoryops/`、`backend/internal/models/{syncpath,scrapepath,scrapemedia,directory_upload,scrape_category,request_stat}.go`、`frontend/src/api/{syncPaths,directoryUploads,directoryOperations}.ts`。

同步目录基础配置通过 `/api/sync/paths` 与 `/api/sync/paths/:id` 维护；目录监控上传规则已升级为支持 `115`/`baidupan`/`openlist` 且可绑定或独立运行的资源，由 `/api/directory-uploads*` 9 个规范端点（及按同步目录批量触发扫描 `POST /api/directory-upload/sync-paths/:sync_path_id/scan`）管理，聚合接口中的 `directory_upload` 保持向后兼容。

## 入口与鉴权

### 同步目录与关联接口

|动作|方法与路径|说明|
|---|---|---|
|同步目录列表|`GET /api/sync/path-list`|按 `id ASC` 分页返回同步目录配置与运行态；启用定时的目录按当前时间现场计算 `next_run_at`（UTC Unix 毫秒，空自定义表达式继承全局 STRM Cron；禁用或无效表达式为 `0`）|
|刮削目录列表|`GET /api/scrape/paths`|按 `id ASC` 返回刮削目录列表与运行态；启用定时时现场计算 `next_run_at` 并同步刷新 `next_cron_run_at`（UTC Unix 毫秒；禁用或无效为 `0`），同时经单次 `GROUP BY scrape_path_id` 聚合附带 `last_scrape_at`（UTC Unix 毫秒，从未刮削为 `0`）、`scrape_success_count` 与 `scrape_failed_count`|
|首页聚合总览|`GET /api/dashboard/summary`|只读聚合 `accounts`、`sync`、`queues`、`scrape`、`media_library`（含 `emby_sync_enabled`/`jellyfin_sync_enabled` 与总开关过滤）、`backup`（仅开启自动备份时计算 `is_overdue`）、`recent_activities`、`upcoming_tasks`（调度器已启用业务定时与每日 0 点/4 点维护下次运行时间升序快照）、`onboarding` 9 个子块；支持可选逗号分隔查询参数 `?sections=` 按需仅查询指定子块（省略或空值返回全部 9 块，未请求子块不查库并保持 `available: false`；仅当请求 `onboarding` 且未同时请求 `accounts`/`sync`/`media_library` 时，仅补充对应的 `LIMIT 1` 存在性查询而不执行完整聚合；含非法子域名或无有效子域返回 `400 / INVALID_REQUEST`）；全走索引/`COUNT`/`LIMIT` 且零凭据/宿主机路径泄露，单子域查询异常仅标记该块 `available: false`；所有时间字段均为 UTC Unix 毫秒|
|创建同步目录|`POST /api/sync/paths`|创建同步目录（可选携带兼容 `directory_upload` 规则集合）|
|更新同步目录|`PUT /api/sync/paths/:id`|更新既有同步目录（路径 `id` 须正整数）|
|删除同步目录|`DELETE /api/sync/path/:id?directory_upload_action=detach\|delete`|删除同步目录并按 `directory_upload_action` 处置已绑定规则（默认 `detach`）|
|查询关联刮削目录|`GET /api/sync/path/:id/scrape-paths`|读取同步目录关联的刮削目录 ID 列表|
|更新关联刮削目录|`POST /api/sync/path/scrape-paths`|请求体规范字段 `{"sync_path_id": 1, "scrape_path_ids": [10, 20]}`（显式空数组清空；旧 `id`/`scrape_path_id` 已下线）|
|刮削目录反向关联|`GET/POST /api/scrape/sync-paths`|从刮削目录侧读取／保存关联的同步目录|

### 独立目录监控规则接口（10 个端点）

本节涵盖 9 个 `/api/directory-uploads*` 规范端点与 1 个按同步目录批量触发扫描端点（共 10 行）：

|动作|方法与路径|成功状态|说明|
|---|---|---|---|
|规则列表|`GET /api/directory-uploads`|`200`|支持 `sync_path_id`、`account_id`、`source_type`（`115`/`baidupan`/`openlist`）、`enabled`、`unbound`（与 `sync_path_id` 互斥）；返回 `{items, total}`，内嵌 `runtime_status`|
|规则详情|`GET /api/directory-uploads/:id`|`200`|返回单条规则配置与 `runtime_status`|
|创建规则|`POST /api/directory-uploads`|`201`|绑定（传正整数 `sync_path_id`）或独立（省略/`null`），设 `Location: /api/directory-uploads/:id` 并热重载 watcher|
|更新规则|`PUT /api/directory-uploads/:id`|`200`|更新并热重载；监控边界变更时自动取消待清理源文件队列|
|启停规则|`POST /api/directory-uploads/:id/enabled`|`200`|请求体 `{"enabled": true\|false}`，事务内仅定向更新 `enabled`（启用时复核监控范围重叠）并热重载，避免列表开关覆写并发修改的其他策略字段|
|删除规则|`DELETE /api/directory-uploads/:id`|`200`|删除规则、关联处理账本并停止运行实例|
|绑定同步目录|`POST /api/directory-uploads/:id/bind`|`200`|请求体 `{"sync_path_id": 1}`，校验账号/来源/路径边界后绑定并热重载|
|解绑同步目录|`POST /api/directory-uploads/:id/unbind`|`200`|复制当前 `SyncPath` 的 STRM/账号/过滤快照至规则自身，置 `sync_path_id = NULL`，保留 `v2` 处理账本零重复上传|
|手动触发扫描|`POST /api/directory-uploads/:id/scan`|`200`|补偿扫描（10 分钟超时）返回 `{rule_id, accepted}`；未启用返回 `409 / DIRECTORY_UPLOAD_DISABLED`|
|按同步目录触发扫描|`POST /api/directory-upload/sync-paths/:sync_path_id/scan`|`200` / `202`|批量触发名下已启用规则补偿扫描（10 分钟超时，支持 `Prefer: respond-async`）；无启用规则返回 `409 / DIRECTORY_UPLOAD_DISABLED`|

上述接口均挂载于受保护 `/api` 路由组（Cookie 会话需 CSRF 校验，API Key 支持 `X-API-Key` 或 `?api_key=`，见 [认证与浏览器会话](../architecture/authentication-sessions.md)）。写接口可带 `Idempotency-Key` 请求头；规则创建/更新/启停/删除/绑定/解绑落库后触发按 `ruleID` 单飞合并的热重载并最多同步等待 `2s`，若因旧任务慢网盘删除或大目录基线扫描尚未完成则立即返回成功并通过 `warnings` 提示后台继续收敛。

## 请求体规范

### 1. 聚合接口 `sync_path`（`POST /api/sync/paths` / `PUT /api/sync/paths/:id`）

```json
{
  "sync_path": {
    "source_type": "115", "account_id": 12, "base_cid": "0",
    "local_path": "/media/strm", "remote_path": "/Media",
    "enable_cron": true, "custom_config": false
  },
  "directory_upload": {
    "enabled": true,
    "rules": [{
      "client_id": "new-rule-1", "enabled": true, "monitor_path": "/media/incoming",
      "remote_root_path": "/Media/Incoming", "remote_root_id": "123456",
      "recursive": true, "watch_mode": "auto", "startup_scan_enabled": true,
      "processed_cache_ttl_seconds": 600, "overwrite_mode": "skip_same"
    }]
  }
}
```

|字段|必填|规则|
|---|---|---|
|`source_type`|是|仅允许 `115`、`local`、`openlist`、`baidupan`（更新时不可与已有记录不同）|
|`account_id`|非本地必填|须指向同 `source_type` 已有账号（更新时不可变更）；`local` 无需传入|
|`base_cid` / `local_path` / `remote_path`|是|均不可为空；应用层保留旧组件后规范化普通非本地路径（去前导 `/`），含字面组件 115 根保留其拼接值|
|`root_path_parts`|否|115 特殊根原始 `{file_id, file_name}` 列表（来自 `internal/cloud/browser/` 浏览/创建响应，末节点与拼接路径须匹配 `base_cid`/`remote_path`）|
|`enable_cron` / `custom_config`|否|布尔开关，省略为 `false`|
|`setting`|`custom_config=true`|嵌套 STRM 配置（非零嵌套字段优先于兼容顶层同名字段）；`custom_config=false` 时回写全局默认值|
|`directory_upload_enabled`|不应使用|聚合接口忽略此字段，总开关以 `directory_upload.enabled` 为准|

- **`custom_config=true` 子字段**：`local_proxy`（`-1`/`0`/`1`）、`strm_base_url`（空或合法 `http`/`https` URL）、`cron`（空或合法 5 段 Cron/描述符）、`min_video_size_bytes`（`>=-1` 字节，`-1` 继承全局，`0` 不限制）、`video_ext_arr`/`meta_ext_arr`（空数组或 `.` 开头无空白扩展名）、`exclude_name_arr`（精确匹配数组，忽略大小写）、`exclude_name_regex_arr`（Go `regexp` 合法非空原始正则，错误带字段和规则序号）、`upload_meta`（`-1`/`0`/`1`/`2`）、`download_meta`/`delete_dir`/`check_meta_mtime`（`-1`/`0`/`1`）、`add_path`（`-1`/`1`/`2`/`3`）。视频/元数据/两类排除列表各自按非空覆盖全局、空列表继承全局（规则见 [STRM 列表与继承](../operations/configuration.md#strm-列表与继承) 与 [STRM 名称排除](../operations/configuration.md#strm-名称排除)）。

### 2. 聚合兼容易用规则 `directory_upload`

- 显式传入非空 `directory_upload` 时，`enabled` 与 `rules` 均必填（`rules` 可为 `[]`）：对 `115` 来源以提交集合全量替换已绑定规则（传 `{"enabled":false,"rules":[]}` 清空）；`PUT` 更新时省略或传 `null` **原样保留**全部绑定规则；`POST` 创建省略/`null` 表示不附带规则。非 115 来源在聚合接口仅允许省略、`null` 或 `{"enabled":false,"rules":[]}`——其中 `{"enabled":false,"rules":[]}` 会被归一化为 `nil` 并**原样保留既有已绑定的百度／OpenList 目录监控规则与账本**，绝不误删（百度／OpenList 规则管理请走 `/api/directory-uploads*`）。
- 规则字段：`client_id`（仅定位暂存规则错误，不落库）、`id`（`>0` 须属当前目录）、`enabled`（默认 `true`；总开关开时至少 1 条启用）、`monitor_path`（必填）、`remote_root_path`/`remote_root_id`（必填且在同步目录远端根下）、`recursive`（默认 `true`）、`upload_metadata`（默认 `false`）、`watch_mode`（`auto`/`fsnotify`/`polling`，默认 `auto`）、`startup_scan_enabled`（默认 `true`）、`processed_cache_ttl_seconds`（非正取 `600`）、`delete_source_after_success`（默认 `false`）、`ignore_patterns`、`overwrite_mode`（`skip_same`默认/`fail_conflict`/`replace_conflict`）。规则内 `sync_path_id`/`account_id` 忽略并由服务端派生；禁止同范围（`monitor_path + remote_root_path + remote_root_id`）重复，或启用规则间监控目录重复/递归嵌套。

### 3. 独立规则体（`POST /api/directory-uploads` / `PUT /api/directory-uploads/:id`）

|字段|类型|必填|规则 / 默认值|
|---|---|---|---|
|`sync_path_id` / `account_id` / `source_type`|`*uint` / `uint` / `string`|视模式|`sync_path_id` 为正整数绑定（禁止传 `0`），省略/`null` 独立（须传 `account_id`）；`source_type` 限 `115`/`baidupan`/`openlist`|
|`name` / `enabled`|`string` / `*bool`|否|规则名；启用开关默认 `true`|
|`monitor_path` / `remote_root_path` / `remote_root_id`|`string`|路径必填|本地目录、远端根目录（判空校验空白，存值与路径拼接保留原始首尾字面空格）与 ID（115 须传有效 ID；绑定模式下须位于 `SyncPath.remote_path` 之下）|
|`recursive` / `upload_metadata` / `startup_scan_enabled`|`*bool`|否|默认 `true` / `false` / `true`|
|`watch_mode` / `processed_cache_ttl_seconds` / `overwrite_mode`|`string` / `int` / `string`|否|`auto`（默认）/`fsnotify`/`polling`；非负秒（默认 `600`）；`skip_same`（默认）/`fail_conflict`/`replace_conflict`|
|`delete_source_after_success` / `ignore_patterns`|`*bool` / `[]string`|否|默认 `false`；忽略数组|
|`strm_enabled` / `local_strm_path`|`*bool` / `string`|独立且开启时必填|`strm_enabled` 默认 `true`（设为 `false` 走纯上传，不建 STRM 任务并可直接清源文件）；独立开 STRM 须设本地输出根目录（不写 `sync_files`）|
|`custom_strm_config` / `strm_base_url` / `strm_url_path_mode`|`*bool` / `string` / `*int`|否|默认 `false`；合法 HTTP(S) URL；`-1`（继承）/`1`/`2`/`3`|
|`video_exts` / `meta_exts` / `exclude_names` / `exclude_name_regexes`|`[]string`|否|数组（或 `*_json`），留空继承同步目录或全局|
|`min_video_size_bytes` / `refresh_media_servers`|`*int64` / `*bool`|否|字节阈值（`null` 为库内唯一继承哨兵，入参 `<0` 自动归一化为 `null`，`>=0` 为精确字节且 `0` 不限制）；STRM 变更触发 Emby/Jellyfin 刷新（默认 `true`）|

### 4. 删除同步目录规则处置（`directory_upload_action`）

- **`detach`**（默认，空值自动归一化为 `detach`）：事务内先复制 `SyncPath` 的 STRM 与目录快照至全部已绑定规则，再置 `sync_path_id = NULL` 转为独立规则，保留 `v2` 处理账本避免重复上传。
- **`delete`**：同事务级联删除绑定规则与处理账本、取消待清理源文件状态，并热停止对应 watcher 实例。
- 传入除 `detach`/`delete` 以外的值返回 `400 / INVALID_REQUEST`。

## 原子性、幂等与运行应用

- **事务边界**：基础配置、总开关、最终规则集合、操作检查点及运行应用待办在同一事务提交，任一失败全回滚（不回写同步任务运行态与同步时间）；保存后不主动查网盘或解析 OS 文件范围，有 `root_path_parts` 特殊 115 根透传预览相对根并在换根/显式传普通组件时清旧组件。
- **范围等待与快慢路径**：已有同步目录仅改非位置配置且未变规则边界时走短事务；创建、路径或规则边界变更时等待重叠文件任务结束（同时锁定旧新路径及旧记录位置；旧路径失效时降级全局等待允许修正配置）。详情排队见 [同步操作排队](../architecture/sync-orchestration.md#相互影响的操作如何排队)。
- **创建幂等（`sync_path_idempotency_records`）**：`POST /api/sync/paths` 的 `Idempotency-Key` 去除首尾空白后仅存 SHA-256 摘要——已完成直接重放原创建响应（`201`），处理中返回 `409 / IDEMPOTENCY_CONFLICT`；前端超时或遇 `409` 不自动更换 key。
- **配置生效与异步应用**：需建本地目录失败仅返回 `warnings`；Cron/目录监控应用通过持久待办异步退避重试（按每组开始前待办 ID 窗口读最新配置：不变 Cron 保下次执行，健康未变监控保实例，只改 Cron 不重载 watcher，比对忽略空切片与 `nil` 差异）。新建、改 STRM URL/路径或删除提交且释放保护后发布可信来源变化通知并撤销旧预加载（见 [预加载契约](../architecture/playback-and-preload.md#strm-播放链接预加载)）。

## 后台目录操作

前端对同步/刮削目录保存、删除、目录监控扫描及列表定时开关附带 `Prefer: respond-async`：

- 入口校验并在目录准入内按顺序决策：Cron 开关、普通设置与非 115 刮削保存满足顺序条件时立即返回 `200`/`201`；新建、位置/规则边界变更、115 刮削查证、删除与扫描返回 `202` + `Preference-Applied: respond-async` + `Location` + `data.operation`（`202` 仅表已持久化受理；不带 Prefer 时保持同步等待，客户端取消只撤等待；关闭页面不取消已受理业务）。
- 查询接口：`GET /api/directory-operations`（返回全部活跃及最近 20 条终态，按更新时间/ID 倒序）与 `GET /api/directory-operations/:id`（状态 `pending`/`running`/`completed`/`failed`；失败任务的 `result` 保留安全反馈与逐规则结果，请求本身仍返回 `200`；内部应用待办不外泄）。
- 生命周期：`pending` 状态条件认领；提交同事务写业务检查点；重启仅按当前最新配置登记恢复待办；已终态保留 **7 天**，活跃永不过期；不导出进数据库备份，且备份恢复会清空目标实例待办。页面以全局 SSE `directory_operation_changed` 刷新，断连时处理中 2s / 空闲 30s 退避轮询，结果反馈见 [前端反馈约定](../engineering/frontend-development.md#http-客户端响应与设置反馈)。

## 文件浏览排序、共享缓存与写操作安全

- **文件/目录浏览排序（`internal/cloud/browser/sort.go` + `internal/web/requests/browse_sort.go` 单源委托）**：
  - `GET /api/path/sort-options?source_type=...&scope=files|directories` 不访问网盘，直接调用 `browser.SortOptionsFor` 返回 `fields`、`folders_first` 能力与 `default`（`requests.{BrowseSortOptionsFor,ValidateBrowseSort,BrowseSortParameter}` 同样单源委托 `internal/cloud/browser/sort.go`）。
  - 允许字段与方向：`115` 文件支持 `name/time/size/type/default`（映射 `o=file_name/user_utime/file_size/file_type`、`asc=1|0`）、目录支持 `name/time/default`；`baidupan` 文件支持 `name/time/size`、目录支持 `name/time`（`desc=0|1`）；`openlist` 仅支持 `default`（保留服务端顺序）；`local` 仅目录支持 `name/time`（无文件浏览入口）。`sort_order` 仅限 `asc`/`desc`。
  - `folders_first` 校验与 115 `stdir=1` 兼容：仅 `115` 文件浏览（`GET /api/path/files`）支持显式 `folders_first`（`true`→`custom_order=1`、`false`→`custom_order=2`、`default`→`custom_order=0` 不发 `o`/`asc`；`default` 拒绝 `sort_order=desc` 或 `folders_first`）。`GET /api/path/list` 拒绝显式 `folders_first`（115 显式名称/时间排序内部启用置顶，回显不覆盖用户 `default` 意图），且指定 `sort_order` 时必传 `sort_by`。不支持组合（含读取账号后确定的来源限制）返回 `400 / INVALID_REQUEST` + `field_errors`，绝不在缓存或网盘请求前静默忽略。`browser` 当前层无筛选浏览统一省略 `stdir` 并按原始条目数推进 `offset`（`count` 已含系统目录；显式置顶读到文件可提前收敛），而上游 `stdir=1` 非“仅目录”严格筛选（仍可能返回文件），相关调用方须先校验原始页再按类型过滤。
- **共享浏览批缓存（`internal/cloud/browser/cache.go`）**：
  - `/api/path/files` 与远程 `/api/path/list` 共用进程内 `BatchCache`（`DefaultCache()`）：有界 LRU 上限 **200 批**、写入后绝对 TTL **180 秒**（命中不续期、读取判期即清理；本地目录不缓存）。`CacheKey` 按 `(SourceType, AccountID, Path, SortBy, SortOrder, FoldersFirst, Filter, BatchStart, BatchSize)` 隔离（115 共用原始 `Raw115` 批次与祖先链；百度隔离 `folder=0/1`；OpenList 隔离 `/api/fs/list` 与 `/api/fs/dirs`）。
  - 未命中相同请求按 `CacheKey` + `Generation` 走 `singleflight` 合并（共享上游最长 **`60 秒`** `batchFetchTimeout`）：单等待者取消不影响其他等待者，全部取消后至多完成当批；显式 `refresh=1|true` 沿用调用方 context 不并入合并，且旧代次或慢普通读取绝不覆盖已写入的刷新缓存。
  - 按路径（`InvalidatePath`）与路径/祖先树（`InvalidatePathTree`，含 115 `Raw115.Path` 祖先链与账号级防回填）推进单调代次；全库清空 `POST /api/database/delete-all-table` 调用 `browser.ResetCache()` 整体清空条目、代次与排序队列。
- **文件写操作安全契约（`internal/web/controllers/path.go`、`internal/cloud/browser/operations.go`、`internal/web/requests/file_ops.go`）**：
  - **OpenList 移动/复制（`POST /api/path/move`、`POST /api/path/copy`）**：同步完成返回 `200`（`status="completed", task_ids=[]`）；返回后台任务时仅返 **`202`（`status="submitted", task_ids=[...]`）**，绝不宣称操作已完成。`MoveWithTasksContext` 与 `CopyWithTasksContext` 传入 `MakeRequestConfig(0, 0, 0)` **禁用普通重试**（超时或响应丢失直接失败防重放），仅明确凭据过期允许 1 次认证恢复。
  - **OpenList 重命名与同父目录约束**：`POST /api/path/rename` 调用 `RenameNoReplace` 走 `/api/fs/rename` 且固定传 `overwrite=false`（禁用普通重试），不支持时直接失败、**不回退到批量重命名**（刮削保留 `/api/fs/batch_rename`）。OpenList 删除、移动、复制与重命名均经 `SplitOpenListFileIDs` 校验全部条目同父目录（传 `parent_id` 时须一致，省略从首项推导），不一致在调用上游前整批拒绝。
  - **多网盘结果校验、根目录防护与 ID 规范化**：`DELETE /api/path`、`POST /api/path/delete-batch`、`POST /api/path/move`、`POST /api/path/copy`、`POST /api/path/rename` 在 HTTP DTO（`web/requests/file_ops.go`）对源/被删/重命名 `file_id` 与批量 `file_ids`（批量限 `1–500` 项）拒绝空串/纯空白、零等价数字 ID（可选 `+`/`-` 后全 `0`，如 `"0"`、`"00"`、`"+0"`、`"-0"`）、含 `.` 或 `..` 路径段（`/` 与 `\` 统一按分隔符切分）及归一化后为根目录 `"/"` 的路径，同时保留合法字面空格条目（如 `"/ "`）与百度网盘/OpenList 文件名中的逗号；`move`/`copy` 的目标父目录 `target_parent_id` 允许传入根目录（`"0"` 或 `"/"`）。下层按来源收紧：`115` 可变文件 ID 在 `browser` 与 `cloud/v115/openapi` 强制仅允许正整数 ASCII 数字（拦截逗号注入如 `"123,0"` 及 `"00"`/`"+0"`/`"-0"` 等非正形式）；OpenList SDK（`cloud/openlist/fs.go`）与百度网盘 SDK/`browser`（`cloud/baidupan/client.go`、`BuildBaiduTransferItems`）同样拒绝空、`.`、`..`、含路径分隔符的条目名以及根目录操作目标（保留 `"/ "` 与目标父目录 `"/"`）。`115` 写操作经 `Check115FileOperationResult` **同时检查 `err` 与 `bool` 成功标志**（`err == nil && !ok` 仍失败）；`baidupan` 文件管理必须**同时检查顶层 `errno` 与逐项 `info[].errno`**（任一条目失败按对应错误码报错）。路径型 ID（百度/OpenList）保留首尾空白并仅对原文相同条目去重，仅 `115` 数字 ID 裁剪空白（`DeleteDir`、`RenameFile` 与 `NormalizeFileIDs`）。
  - **外调后无条件失效、脱敏与分类保存**：批量删除、移动、复制与单个重命名**一旦实际外调上游，即使返回错误也必须立即失效受影响路径缓存**（删除清父目录与被删路径，移动清源与目标路径，复制清目标路径，重命名清原与新路径；115 另清数字 ID 子树）；错误返回前经 `writeCloudUpstreamError` 清理账号 `Token`/`RefreshToken`/`Password` 与 URL 凭据。`MovieCategory.Save` 与 `TvShowCategory.Save` 不得吞掉 GORM 错误返回成功，写库失败控制器须返回 `500 / INTERNAL_ERROR`。
  - **飞牛本地目录授权边界（`helpers.IsFnOS`）**：飞牛原生模式下 `GET /api/path/list` 与 `POST /api/path/create` 对 `source_type=local` 校验目标路径须位于已授权目录内（未授权或空白路径返回 `403 / FORBIDDEN`）；授权目录列表为空时 **fail-closed 拒绝访问**。`POST /api/update-fn-access-path`（`UpdateFNPath`）允许显式传入空 `path`（如 `path=` 或 `{"path":""}`）将授权目录清空为 fail-closed 且不再复活进程启动时的 `TRIM_DATA_ACCESSIBLE_PATHS`，省略 `path` 或传 `null` 返回 `400 / INVALID_REQUEST`（非飞牛环境不受此白名单限制；`UpdateFNPath` 的环回与系统目录过滤边界见 [认证与浏览器会话](../architecture/authentication-sessions.md#可信来源可信代理与下载代理)）。

## 响应、错误码与验证

统一使用 [API 响应包络](api-response.md)（创建 `201` `添加同步目录成功`；更新 `200` `保存同步目录成功`；提交后建目录失败进 `warnings`）：

|HTTP 状态|`error_code`|触发条件|
|---|---|---|
|`400`|`INVALID_REQUEST`|JSON/基础字段/来源不可变/枚举错误、无效 `directory_upload_action`、`sync_path_id` 与 `unbound` 互斥|
|`400`|`ACCOUNT_SOURCE_INVALID`|账号不存在或 `source_type` 不匹配|
|`400`|`DIRECTORY_UPLOAD_RULE_OWNERSHIP` / `BOUNDARY` / `CONFLICT`|既有规则越权、超出同步边界/缺根信息、重复/嵌套或总开关开而无启用规则|
|`403`|`FORBIDDEN`|飞牛环境（`IsFnOS`）下访问或创建未授权本地目录|
|`404`|`SYNC_PATH_NOT_FOUND` / `DIRECTORY_UPLOAD_RULE_NOT_FOUND` / `RESOURCE_NOT_FOUND`|目标同步目录、目录监控规则或关联资源不存在|
|`409`|`IDEMPOTENCY_CONFLICT` / `DIRECTORY_UPLOAD_DISABLED`|创建幂等键仍在处理，或手动扫描未启用规则|
|`500`|`DATABASE_SAVE_FAILED` / `DIRECTORY_SCAN_FAILED`|保存失败或目录扫描失败|

- **不变量**：更新不得跨 `source_type` 或跨账号修改；解绑或按 `detach` 删除同步目录必须复制配置快照并保留无 `sync_path_id` 的 `v2 scope_hash`；115 聚合传 `directory_upload` 即全量替换规则（漏传未加载规则会导致误删），非 115 聚合传 `{"enabled":false,"rules":[]}` 必须保留既有绑定规则不误删；`POST /api/sync/path/scrape-paths` 只认 `sync_path_id` + `scrape_path_ids`。
- **验证**（范围见 [验证说明](../engineering/verification.md)）：

```bash
(cd backend && go test -race ./internal/web/controllers ./internal/strm/upload ./internal/strm/config ./internal/scheduler/directoryops ./internal/cloud/browser ./internal/models)
(cd frontend && pnpm run type-check && pnpm run test --maxWorkers=4)
```

> 契约覆盖范围：覆盖同步目录聚合保存／删除与 `directory_upload_action` 处置、非 115 空 `directory_upload` 保留绑定规则、独立目录监控 10 个端点与绑定／解绑快照、创建幂等、后台目录操作异步受理及文件浏览排序／批缓存／写操作安全与飞牛本地路径授权边界。
