# 任务来源枚举

> 职责：定义下载、上传、同步队列与 STRM 生成任务的稳定机器值、前端展示映射及迁移边界。
>
> 权威范围：本文档是任务 `source`、`task_type` 机器值与 API/SSE 暴露的权威；持久化字段见 [数据库 schema 与迁移](database-schema.md)，业务流程见对应架构文档。
>
> 修改时机：新增或修改下载/上传/同步/STRM 任务 `source`、`task_type` 机器值、上传去重键、API/SSE 暴露字段或前端展示映射时必须更新本文档。
>
> 相关代码：`backend/internal/models/{dbdownload,dbupload,media_library_download,strm_generation_task,emby_library_refresh_task}.go`、`backend/internal/scheduler/cron/`、`backend/internal/strm/sync/`、`backend/internal/medialibrary/emby/`、`backend/internal/realtime/`、`backend/internal/web/controllers/file.go`、`frontend/src/utils/{taskSourceUtils,sourceTypeUtils,syncTaskStatusUtils}.ts`。

## 核心语义

- **`source` vs `source_type`**：`download_tasks` 与 `upload_tasks` 均持久化 `source`（业务流程）与 `source_type`（账号／存储后端，见 [常用枚举](database-schema.md#常用枚举)），不可互相推导；Emby／Jellyfin 提取使用 `source=source_type=emby_media|jellyfin_media`（非账号可选类型）。
- **去重与文案隔离**：上传活跃去重键为 `source+source_type+account_id+真实目标键`（115 优先按 `id:<remote_path_id>/<file_name>`，其余按 `path:<remote_full_path>`；队列列语义见 [`download_tasks`](database-schema.md#download_tasks) / [`upload_tasks`](database-schema.md#upload_tasks)）；后端与 DB 只存机器值，前端队列页（`taskSourceUtils.ts`）将 `local` 译为「本地文件」，同步目录／账号（`sourceTypeUtils.ts`）译为「本地目录」，禁止混用（`MQ的媒体库` 为 115 应用名，非来源）。

## 下载任务

|字段|机器值|展示文案|用途|
|---|---|---|---|
|`download_tasks.source`|`strm_sync`|`STRM 同步`|STRM 同步下载|
|`download_tasks.source`|`local_file`|`本地文件`|本地文件复制|
|`download_tasks.source`|`emby_media`|`Emby 媒体信息提取`|Emby 媒体信息提取（复用下载队列与同端同 `media_server_id` 当前连接）|
|`download_tasks.source`|`jellyfin_media`|`Jellyfin 媒体信息提取`|Jellyfin 媒体信息提取（复用下载队列与同端同 `media_server_id` 当前连接）|

> 内部事件 `DownloadTaskStatusChangedPayload.source` 使用上述机器值；刷新阻塞与提取规则见 [媒体库同步](../architecture/emby-library-sync.md)。

## 上传任务

|字段|机器值|展示文案|用途|
|---|---|---|---|
|`upload_tasks.source`|`strm_sync`|`STRM 同步`|STRM 同步上传|
|`upload_tasks.source`|`scrape_organize`|`刮削整理`|刮削整理上传|
|`upload_tasks.source`|`directory_monitor`|`目录监控上传`|目录监控本地发现后上传|

## 同步队列任务类型

|常量|机器值|展示文案|用途|
|---|---|---|---|
|`SyncTaskTypeStrm`|`strm_sync`|`STRM 同步`|STRM 同步队列（不落库，仅内存路由/去重/取消）|
|`SyncTaskTypeScrape`|`scrape_organize`|`刮削整理`|刮削整理队列（不落库，仅内存路由/去重/取消）|

> `syncs` 状态由 `syncTaskStatusUtils.ts` 展示（部分完成、扫描不完整、已取消仍归 `strm_sync`，见 [`syncs`](database-schema.md#syncs)）。

## STRM 生成任务

`strm_generation_tasks.source` 与 `task_type` 落库（无队列展示映射，流转见 [上传与 STRM 处理](../architecture/upload-and-strm-processing.md) 与 [`strm_generation_tasks`](database-schema.md#strm_generation_tasks)）：

|字段 / 常量|机器值|用途|
|---|---|---|
|`StrmGenerationSourceUploadCompleted`|`upload_completed`|上传完成创建的文件级 STRM 任务|
|`StrmGenerationSourceWebhook`|`webhook`|[STRM Webhook](strm-webhook.md) 创建的任务|
|`StrmGenerationSourceRemoteExists`|`remote_exists`|远端同哈希跳过上传后创建的任务|
|`StrmGenerationSourceScrape`|`scrape`|刮削整理直交 `StrmGenerationPipeline` 的文件级任务|
|`StrmGenerationSourceManual`|`manual`|手动单文件同步直交 `StrmGenerationPipeline` 的文件级任务|
|`StrmGenerationTaskTypeFile`|`file`|单文件生成／更新（`upsert`）|
|`StrmGenerationTaskTypeFileDelete`|`file_delete`|单文件 STRM 与绑定删除（`delete`）|
|`StrmGenerationTaskTypeDirectoryScan`|`directory_scan`|目录扫描父任务|
|`StrmGenerationTaskTypeBatchFiles`|`batch_files`|批量请求父任务|

## API、SSE 与迁移约束

- **队列 API 与 SSE**：`GET /api/download/queue`、`GET /api/upload/queue`（仅支持 `status`/`page`/`page_size`）与全局 SSE `download_queue_changed`、`upload_queue_changed`（`QueueChangedPayload.source`）均传递原始机器值；SSE 仅作提示或局部 patch，展示以 HTTP 快照与上表为准。
- **迁移与不变量**：`v43 → v44` 将旧中文 `source`/`source_type`（`strm同步`、`刮削整理`、`本地文件`、`emby媒体信息提取`）迁为机器值；队列身份与 `v60 → v61` 规则见 [迁移与初始化](database-schema.md#迁移与初始化)。变更持久化值须同步更新后端常量、前端映射与迁移；验证见 [验证说明](../engineering/verification.md)。
