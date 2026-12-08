# 验证说明

> 职责：定义 QMediaSync 按改动范围选择验证的方式，以及稳定回归验证的边界。
>
> 权威范围：本文档统一维护验证原则、测试取舍和验证命令；具体业务契约的验证方式以对应契约文档为准。
>
> 修改时机：修改验证原则、测试取舍、测试命令、构建工具或新增高风险契约时必须更新本文档。
>
> 相关代码：`backend/**/*_test.go`、`frontend/package.json`。

## 选择原则

- 按改动范围运行最小必要验证，不为了无关改动运行全量构建。
- 新增行为必须有相应验证；优先扩展相应 Go 包内、可提交的 table-driven 测试。
- 自动化测试只新增和保留具有长期回归价值的用例，持续保护公开行为、安全边界和数据不变量；不为增加测试数量或覆盖率固化实现细节。
- 仅证明某次改动完成、迁移步骤或临时排查结论的短期测试不进入长期测试套件；镜像实现、重复已有覆盖，以及只绑定普通文案、偶然的 DOM 结构或样式数值而不保护稳定契约的断言，属于可清理的低收益测试。一次性验证可用临时脚本或人工检查完成。
- 修改相关功能时，可顺手删除或合并触达范围内的短期、低收益、过时或重复测试，不扩大为无关的全库清理。清理前确认原断言不再保护有效需求，必要行为仍有保留或替代覆盖；正在暴露真实缺陷的测试应保留并修复问题，不能以删测试规避失败。
- 消息透传和缺省回退使用专用测试文案，不锁定普通产品措辞；登录拒绝说明一致与不泄密仍是必要安全断言。公共格式由共享用例验证，不逐路由复制相同包络测试，不保留纯注解、文件存在性或一次性迁移完成测试。
- 会修改 `time.Local` 等进程级启动状态的用例使用独立子进程；顺序运行及 cleanup 写回不能隔离其他定时器的并发读取。race 失败须定位真实读写，不能以关闭符号化后通过代替修复。
- 文件系统夹具遵循正式入口的路径表示，Windows 同步缓存和 STRM 上传任务使用 `/`；同秒变更采用文件系统可表示的亚秒差值，删除失败使用平台上可复现的真实错误。直接调用同步内部阶段的夹具须取消任务并关闭自有日志；跨平台适配保留 Linux 的断言与失败覆盖。
- 纯数据夹具的本机绝对路径使用 `testfs.LocalPath` 适配盘符和分隔符，包括 Emby 映射的 `local_root` 与临时图片的绝对路径拒绝用例；媒体服务端与网盘路径保留原格式。真实符号链接使用 `testfs.Symlink`，仅 Windows 明确缺少创建权限时跳过并报告；其他错误仍失败，不以目录联接代替需要真实符号链接解析的用例。POSIX 权限位只在支持的平台断言，其余读写和密钥复用行为继续验证。
- Windows 的文件信息读取失败用例可通过无需管理员权限的断裂目录联接触发，Linux 保留断裂符号链接；平台无法原样表示且没有名称转换约定的输入验证失败记录与零成果，不能放宽路径保护或跳过用例。115 原始组件按名称兼容规则转换时，验证生成成功、远端原名不变及本地范围保护；不再要求末尾空格等可转换名称必然失败。普通空格路径仍须验证成功生成。
- 业务改动的验证应覆盖成功路径、与改动相关的无效输入或状态冲突、失败处理和关键边界；不要求为无关场景机械增加测试。
- 纯文档改动至少运行 `git diff --check` 和相对 Markdown 链接检查；不强行构建后端或前端。
- 无法运行验证时，在最终回复中说明未运行的命令、原因和剩余风险。

同步设置与运行态回归：`synccron` 的 `TestSyncCron*`、`TestBackupCron*` 覆盖读取／校验失败保留计划、修复后重新启用及未变化任务保留执行时间；`directoryupload` 的 `TestReloadDirectoryUpload*` 覆盖原样保存保留监控与待处理文件、读取失败保留服务、异常恢复及配置变化重载。真实 fsnotify 回归验证监控根目录删除重建后重新保存可恢复监听；扩展名回归覆盖视频／元数据、目录自定义／全局继承变化后的已有文件补扫，以及相同允许范围保留监控和待处理文件。控制器覆盖备份计划不替换其他任务、定时开关提交后的应用警告和取消 115 目录查询不保存；前端领域 API 测试覆盖后台提交保留受理结果。相关 Go 包运行普通测试、定向 race 和 vet，前端按既有检查命令验证。

目录配置保存、后台操作和运行应用的验证见 [目录配置保存与运行应用](#目录配置保存与运行应用)。前端同时保护 HTTP 202 受理语义、入口与结果隐藏时继续跟踪终态、退出最近列表的操作补读、静默刷新及卸载取消。

## 日志轮转与清理验证

运行 `go test -p 1 ./internal/logging ./internal/helpers ./internal/logstream ./internal/controllers ./internal/models ./internal/synccron ./internal/app ./internal/db`，相关并发用例加 `-race`，并运行这些包的 `go vet -p 1`。`logging` 保护格式／脱敏、实际大小轮转、重启追加、同路径引用、共享读取、关闭后不重开、自定义扩展名、旧备份识别／防误删、gzip 完整性和失败保留；门闩夹具验证慢维护、慢单文件和慢设置保存的阻塞不会扩散。同一维护批次内放宽或收紧数量／天数后，后续删除必须按新设置判断；POSIX 实际文件验证默认 `0600`、自定义权限与轮转继承。

配置和 HTTP 测试保护默认与非法回退 15、合法值保留、读取不写回、持久化失败不生效、日志设置写入数据库 `settings.log_*` 而不改写引导 `config.yaml`、部分字段串行合并，以及响应对应本次提交。`models` 的 `TestOrphanSyncLog*` 覆盖无过期记录时兜底、查库失败保留、删除前重查、维护期间保留与 Windows 占用解除后的重试。隔离 PostgreSQL 设置 `QMS_TEST_POSTGRES_DSN` 后运行 `go test -p 1 -tags=integration ./internal/models -run '^TestOrphanSyncLogCleanupPostgres$'`；跳过不算验证通过。没有数据库结构变更或新迁移。

`go test ./internal/logging -bench . -benchmem -run '^$'` 记录过滤、脱敏和实际文件写入成本；无同条件基线不宣称提速。Windows 和 Linux 需实际运行文件行为测试，Linux／ARM64 交叉构建只作为构建证据。首页跨归档查看和按日轮转不在范围内。

## 跨平台夹具约定

夹具必须让同一份断言在 POSIX 和 Windows 上都有意义；产品行为与断言强度不因平台降低。按以下顺序处理差异：

- 工作区换行符必须是 LF（`.gitattributes` 与 `.editorconfig` 均为 `eol=lf`）。用 CRLF 工作区运行会误伤按字节比对的夹具哈希、Prettier `format:check` 和读取源码文本的前端契约测试；排查前先执行 `git ls-files --eol` 确认没有 `w/crlf`。
- 本机绝对路径统一使用 `testfs.LocalPath`（非 Windows 原样返回）；媒体服务器与网盘侧路径保留原格式。夹具不要用带盘符的绝对路径充当远端路径，否则 `filepath.Join(本地根, 远端路径)` 在 Windows 上会拼出非法路径。
- 真实符号链接统一使用 `testfs.Symlink`；只有 Windows 缺少创建权限（`ERROR_PRIVILEGE_NOT_HELD`）时才 Skip，其他错误仍失败。
- 夹具打开的数据库连接、实例锁等句柄必须注册 `t.Cleanup` 关闭，且注册晚于 `t.TempDir()`（LIFO 先执行）。Windows 无法删除仍被占用的文件，会在 `TempDir RemoveAll` 阶段报 `The process cannot access the file`，而不是暴露用例本身的问题。
- 能跨平台表达的语义差异优先改为平台无关写法，不得为迁就平台删除断言：临时目录同时设置 `TMPDIR`、`TMP`、`TEMP`；错误文案断言使用 Go 自身的稳定前缀（如 `dial tcp`）而不是各平台系统文案；POSIX 权限位只在支持的平台断言。
- 只有文件系统确实无法表示时才按平台 Skip（符号链接权限、Windows 禁用字符如 `?`），并保留可在两平台执行的等价用例。`go test -v` 中的 Skip 不算通过，也不计入跨平台验收。
- 需要确定性的遍历、时序或 I/O 错误时，用包内测试缝（例如可替换的遍历入口变量）注入，不要依赖“目录被替换成文件”这类平台错误分类差异。

## 改动范围与最小验证

| 改动范围 | 最小验证 | 相关文档 |
| --- | --- | --- |
| Go helper、模型或请求 DTO | 对应包的 `go test`；需要时指定 `-run` | 请求校验、数据库 schema |
| 网页设置保存、应用与后台切换 | 按[网页设置应用验证](#网页设置应用验证)运行本次受影响模块的普通／race／事务与前端反馈验证 | 配置、同步调度、传输队列、媒体库与请求约定 |
| 刷新故障恢复与并发探测取消 | `syncstrm` 的 `TestLegacyStrmParentRefreshFinalizes`、`TestStrmRefreshIdentityFailureRemainsRecoverable` 与生成/收尾回归；`medialibrary/client` 的 `TestConnectionWaiterRecoversAfterInitiatorCancellation` 及既有取消、错配和失败恢复回归。运行相关普通/race/vet；隔离 PostgreSQL 以 `-tags=integration` 运行对应恢复用例，核对真实目标入队、原实例拒绝、文件只写一次和重载不再生成，skip 不计通过 | [媒体库同步](../architecture/emby-library-sync.md)、[后处理规则](../architecture/upload-and-strm-processing.md#后处理配置何时生效) |
| 同步准备失败与普通上传刷新恢复 | `emby`、`models`、`syncstrm` 普通/race/vet；全量、增量和单项同步分别在选库、连接、总开关变化及身份查询失败时核对本端收尾、另一端保留和后续同步。普通上传覆盖上传完成/远端已存在、双端、已知原身份离线、新连接解析失败、提交失败后重载仅刷新、无变化/关闭刷新及源文件保留；用隔离 PostgreSQL 实际执行同类恢复用例，skip 不计通过 | [媒体库同步](../architecture/emby-library-sync.md)、[后处理规则](../architecture/upload-and-strm-processing.md#后处理配置何时生效) |
| 双端刷新部分成功后的收尾 | `syncstrm` 的 `TestStrmRefreshRetryDoesNotPostponeHealthyEndpoint`、`TestStrmRefreshSubmissionProgressCancellationAndSaveFailure`；普通/race/vet 及隔离 PostgreSQL 的 `TestStrmRefreshRetryHealthyEndpointPostgres`。覆盖首次生成/独立收尾/批父、两种健康端、item/library、兄弟子项重载、健康端实际执行、故障端补交和新事件防抖；取消、保存失败和过期进度不能丢待办 | [媒体库同步](../architecture/emby-library-sync.md)、[后处理恢复](../architecture/upload-and-strm-processing.md#后处理配置何时生效) |
| 控制器、认证或 API 响应 | 按 [API 响应验证](#api-响应验证) 运行公共出口、实际路由及消费者用例 | 公共响应、请求校验、认证会话、STRM Webhook |
| 同步、队列、STRM、目录监控或 Emby | 对应 `synccron`、`syncstrm`、`directoryupload`、`emby` 或模型包测试 | 上传与 STRM、Emby 同步、实时事件 |
| STRM 播放链接预加载 | 按 [预加载验证](#strm-预加载验证) 覆盖关闭、候选选择、动态窗口、配额／重试、身份隔离、接手、生命周期及日志；设置迁移和恢复分别验证 SQLite／隔离 PostgreSQL，前端验证默认关闭和单一开关 | [预加载契约](../architecture/upload-and-strm-processing.md#strm-播放链接预加载)、[配置](../operations/configuration.md#strm-预加载)、[飞牛协议](../reference/fnos-proxy-api.md#预加载观察与限制) |
| STRM 本地缺项和空目录收尾 | `syncstrm`、`models`、`directoryupload` 普通测试及相关 race / vet；覆盖多层空目录同轮清理、排除及失败保护、取消收尾、活跃上传保留、目录读取错误和上传任务查询失败。核对已确认缺失目录的实际查询次数及存在性 SQL，不用整轮上传任务快照替代删除前检查 | [同步编排](../architecture/sync-orchestration.md)、[上传与 STRM](../architecture/upload-and-strm-processing.md) |
| Emby 物理索引、持久 Webhook 与联动删除 | `emby`、`medialibrary/client`、`models`、`controllers`、`requests`、`backup` 和应用包的普通测试／vet；相关并发加 `-race`，provider 变更另验证 `v115open`、`baidupan`、`openlist`。覆盖真实脱敏通知、失败 deep、早期观察、删除屏障、逐目标结果保存失败、停止／重启和备份停收；SQLite 与隔离 PostgreSQL 验证新库初始化、统一 65→66 迁移、建表或版本写入失败的完整回滚、重复启动和连接重开。迁移后保留旧媒体／关联，不凭空生成删除证据；旧数组、空字符串、损坏或未知版本的旁车 JSON 必须拒绝，包含纯视频冻结计划和成员证据复制路径。未设置 `QMS_TEST_POSTGRES_DSN` 导致 skip 不算 PostgreSQL 通过；`TestWebhookEpisodePart1DeletionAndRemainingPartReindex` 贯穿官方收件、后台删除 part1／专属旁车、part2 新 ID 同步及晚到旧事件保护 | [Emby 同步与删除](../architecture/emby-library-sync.md)、[数据库 schema](../reference/database-schema.md) |
| Jellyfin 原生功能、独立连接与远端字符串身份 | 按下方 [双端媒体库验证](#双端媒体库验证) 运行 `medialibrary/client`、`emby`、`models`、`controllers`、`requests`、`backup`、STRM 与应用的相关普通／race／vet，以及隔离 PostgreSQL 的 70→71、归档恢复和连接隔离用例。覆盖原生认证／子路径、GUID、全量／增量持久关联、多版本／分段、坏页保旧、按需品牌／实例核验、总开关、同实例凭据轮换和异实例拒绝。两版实机验证正常 QMediaSync 刷新／提取队列、官方插件四事件、通知与本端证据驱动的 GUID 删除最终效果；HTTP 接受或替身不能代替真实远端结果 | [媒体库同步](../architecture/emby-library-sync.md#jellyfin-适用范围)、[逻辑备份](../reference/database-schema.md#逻辑备份的数据契约) |
| Emby 目录清理与共同批删 | `models`、`emby`、`medialibrary/client`、`v115open`、`baidupan`、`openlist`、`backup` 的普通测试／vet及相关 race；新持久化用例另以 `-tags=integration` 和隔离 PostgreSQL DSN 验证。`TestWebhookCleanup*` 覆盖共同批次、部分成功、attempt／结果写入失败、重启、旧／未知政策拒绝及三类目录；`TestEmbyCleanup*Persistence` 和 `TestBackupRestoreEmbyCleanupAuthorityAndAttempts` 验证政策、结果、大小限制及真实备份恢复。按真实来源的账本字段验证根证据，包含百度路径 ID 与 fsid 区分、同路径替换和同步根移动；正常目录成功确认原 ID 后免子项回查，初次或异常目录缺失仍逐已知身份恢复。分别计数 Emby 全扫描／分页／AdditionalParts、网盘列表／详情／写请求、重试和本地 SQL；接口替身计数不能冒充实际 HTTP。验证采集超过 30 秒可成功、完成后 30 秒复用、5 分钟采集预算、排队后过期拒绝、写后列表失效，以及未知文件不逐项查归属 | [目录清理](../architecture/emby-library-sync.md#已采纳的目录清理策略)、[身份与事件存储](../reference/database-schema.md#media_server_index_statesmedia_server_item_statesmedia_server_item_evidences) |
| STRM 分页、账本批删与进度并发 | `cd backend && go test ./internal/syncstrm ./internal/models ./internal/baidupan ./internal/synccron ./internal/realtime`；相关并发回归加 `-race` | [同步调度与任务记录](../architecture/sync-orchestration.md)、[实时事件](../architecture/realtime-events.md) |
| STRM 扫描完整性与失败范围 | `cd backend && go test ./internal/syncstrm ./internal/models ./internal/baidupan ./internal/openlist ./internal/v115/openapi ./internal/synccron ./internal/realtime`；详情流另跑控制器流测试，并对相关并发运行 `-race`；模型事务与迁移同时验证 SQLite / PostgreSQL | [同步编排](../architecture/sync-orchestration.md)、[数据库 schema](../reference/database-schema.md) |
| 百度保存目录路径兼容 | `syncstrm` 的 `TestBaiduSavedPathIncrementalScope` 和 `TestMovedUnreadableDirectoryKeepsOldSubtree`，运行普通/race；经真实目录保存与构造验证前导斜杠、空根、空格、越界拒绝、旧子树保留与独立兄弟清理 | [同步编排](../architecture/sync-orchestration.md) |
| STRM 后台结果、通知与生命周期 | `syncstrm`、`models`、`realtime`、`helpers` 对应测试及 race；控制器同步流、应用编译；SQLite/PostgreSQL 迁移与条件更新，前端详情/列表与 SSE/HTTP 降级 | [生成结果与后台账本](../architecture/sync-orchestration.md#生成结果与后台账本)、[实时事件](../architecture/realtime-events.md) |
| STRM 相关操作排队 | `syncscope`、`syncstrm`、`models`、`syncconfig`、`scrape` 相关普通测试、race 和 vet；目录管理控制器测试及应用编译；SQLite/PostgreSQL 验证范围读取、修改和删除，检查多页查询不重复叠加条件且末页旧位置仍受保护。路径规范化由 `TestStrmGenerationScopeValidatesRemotePaths`、`TestStrmGenerationScopeDirectoryScanPreservesSpaces` 和 `TestStrmRemotePathWithinRoot` 保护，覆盖真实生成、空根兼容、目录展开、名称空格保留与越界拒绝 | [相互影响的操作如何排队](../architecture/sync-orchestration.md#相互影响的操作如何排队) |
| STRM 账本批量保存 | `syncstrm` 相关普通测试、race 和 vet，并在 SQLite/PostgreSQL 验证字段、SQL 子批、整页回滚和重跑；产品链路验证后台失败后增量与全量恢复、进程中断和提交结果不明 | [`sync_files`](../reference/database-schema.md#sync_files)、[生成结果与后台账本](../architecture/sync-orchestration.md#生成结果与后台账本) |
| STRM 后处理配置生效时间 | `syncstrm` 的 `TestGenerationBatchConfigBoundary`、`TestGenerationConfigInheritanceAndIsolation`、`TestGenerationConfigFinalizingAndCancellation`，以及生成、目录展开和范围等待相关普通/race/vet；核对本批后项与下一批的配置、继承规则、数组隔离、取消及完成收尾 | [后处理配置何时生效](../architecture/upload-and-strm-processing.md#后处理配置何时生效) |
| STRM 同次生成复用目录列表 | `syncstrm` 的 `TestGenerationDirectoryCopiesAndRetries`、`TestGenerateReusesOwnerDirectoryForMetadata` 及既有 owner、115 完整分页、取消和范围回归，运行相关普通/race/vet；核对真实生成请求数、STRM 内容、元数据匹配和独立操作重新读取 | [上传与 STRM 后处理](../architecture/upload-and-strm-processing.md) |
| STRM 小批元数据目录复用 | `syncstrm` 的 `TestGenerationBatchDirectoryValidity`、`TestProcessPendingReusesDirectoryWithinBatch` 及原目录复用/owner/重试/跳过回归；`v115open` 的写入版本与取消/上传回归。运行普通/race/vet，核对实际请求数、下一批重读、五秒到期、事实不符、写入期间和取消后的失效；不以请求数减少推算整轮收益 | [上传与 STRM 后处理](../architecture/upload-and-strm-processing.md) |
| 元数据安全替换与恢复 | 运行 `helpers` 的 `TestMetadataSafeWrite`、`TestMetadataHTTPFailurePreservesTarget`，`models` 的 `TestMetadataDownloadRecovery`、`TestMetadataDownloadMigrationSQLite`、`TestMetadataDownloadSourceHashes`，`backup` 的 `TestBackupMetadataDownloadRoundTrip` 及 `syncstrm` 的元数据回归；相关普通/race/vet。来源摘要测试覆盖百度新建/历史任务、首次/替换及十六进制云端哈希不作内容 MD5 校验，同时保持大小和 115/OpenList 内容摘要错误保旧。设置隔离 `QMS_TEST_POSTGRES_DSN` 后以 `-tags=integration` 运行 `TestMetadataDownloadMigrationPostgres`，核对实际迁移和下载恢复，未设置时的 skip 不计通过 | [同步调度](../architecture/sync-orchestration.md)、[数据库 schema](../reference/database-schema.md)、[数据库运维](../operations/database.md) |
| 元数据源符号链接 | `helpers` 的 `TestMetadataCopySymlinkSource`、`models` 的本地下载恢复、`directoryupload` 的 `TestResolveMetadataSource*` 和 `syncstrm` 的 `TestGenerationMetadataSourceLinks`，运行普通/race/vet；验证合法源链接、链接父目录、越界/缺规则/复制期间变化失败保旧、目标链接仍被拒绝、清理只删除原链接 | [上传与 STRM](../architecture/upload-and-strm-processing.md) |
| STRM 目标锁与 Emby 后续处理 | `syncstrm` 的 `TestProcessStrmFileReleasesTargetBeforeEmby`、`TestGenerateReleasesTargetButKeepsScopeDuringFollowup`、`TestGenerateResolvesEmbyOnlyOnce`，以及 owner、取消、旧路径清理和 finalizing 回归；普通/race/vet。用真实入口暂停慢请求，核对目标锁释放、范围等待、错误返回及解析次数 | [上传与 STRM 后处理](../architecture/upload-and-strm-processing.md)、[Emby 刷新](../architecture/emby-library-sync.md) |
| STRM 满批续取 | `syncstrm` 的 `TestStrmGenerationWorkerBatchContinuation` 运行真实 worker 循环，覆盖满批、空闲/不足批、收尾/领取/SQL错误、终态失败、取消和批间配置；保留既有父子/finalizing/源清理回归，运行普通/race/vet | [上传与 STRM 后处理](../architecture/upload-and-strm-processing.md) |
| STRM 收尾公平重试 | `syncstrm` 的 `TestGenerationRetry*`、`TestGenerationOrphan*`、`TestGenerationMissingUpload` 与模型领取/重试回归，覆盖持续错误、分页、依赖、失效引用、父子计数、状态保存故障、取消和领取后位置变化；相关普通/race/vet。隔离 `QMS_TEST_POSTGRES_DSN` 下以 `-tags=integration` 运行 `TestGenerationRetryPostgres`、`TestGenerationOrphanPostgres`，验证实际任务处理、事务回滚及重载恢复，skip 不计通过 | [上传与 STRM 后处理](../architecture/upload-and-strm-processing.md)、[数据库 schema](../reference/database-schema.md) |
| 独立文件收尾失败 | `syncstrm` 的 `TestStandaloneFinalization*` 及既有 finalizing/失效引用/跳过回归，运行普通/race/vet；核对成功路径原有状态写入次数、普通错误保存 failed、源与成果保留、显式重新提交、取消及终态/删行不覆盖。隔离 `QMS_TEST_POSTGRES_DSN` 下以 `-tags=integration` 运行 `TestStandaloneFinalizationPostgres`，验证范围查询、完成写入及失败状态写入故障，skip 不计通过 | [后处理规则](../architecture/upload-and-strm-processing.md#后处理配置何时生效)、[数据库 schema](../reference/database-schema.md) |
| STRM 扫描失败后的元数据与旧目录保护 | `syncstrm` 的上传父目录、115 目录列表、排除优先、`sync_others_directory_failure_test.go` 和 `TestLocalComparisonAuthenticationFailureStopsRemainingFiles`，以及 `v115open` 路径详情测试；运行包内普通/race/vet，核对完整列表免补查、空响应补查、移动后同名新目录、剧集层级、已有附属目录零创建、缺失附件正常补建、排除时零新增传输与正常跳过、实际文件及账本保护、独立兄弟处理、请求次数、分页失败、认证及 SQL 故障 | [同步调度与任务记录](../architecture/sync-orchestration.md#验证方式) |
| 剧集可选海报与必需 NFO | `scrape` 包的 `TestEpisodeScrape*` 及包内普通/race/vet，验证本地/网盘输出、海报缺失不阻断 NFO、必需文件与真实读写错误仍失败、兄弟文件隔离和来源保留 | [上传与 STRM 后处理](../architecture/upload-and-strm-processing.md#验证方式) |
| STRM 名称匹配优化 | `go test ./internal/syncstrm ./internal/validation`；对名称/正则、手动生成、通用扫描、百度增量与旧记录回填、115 预取/祖先目录/保留目录运行相关 race 和 vet。新增入口回归见 `TestStartOtherKeepsNameChecksForDirectoriesAndPathNames`、`TestBaiduIncrementalAndOldCacheKeepExclusionRules`；匹配短基准不代表整轮同步耗时 | [名称排除](../operations/configuration.md#strm-名称排除) |
| STRM 后处理跳过结果 | `syncstrm`、`models`、`directoryupload`、`controllers`、`requests` 相关测试/race/vet；覆盖各来源过滤、同名候选、全跳过/混合父子计数、收尾失败重载、历史成功与新跳过并存、启动/周期源清理。隔离 `QMS_TEST_POSTGRES_DSN` 下 `-tags=integration` 运行 `TestGenerationSkippedPostgres`、`TestCleanupSkippedPostgres`，skip 不计通过。前端结果弹窗与状态测试、类型和 lint 检查覆盖查询范围、原因、子项与历史未知数量 | [跳过结果](../architecture/upload-and-strm-processing.md#过滤与跳过结果)、[任务查询与取消](../reference/strm-webhook.md#任务查询与取消) |
| 115 本轮目录关系复用 | `syncstrm` 的 `Test115VerifiedRelationsReuseAndUnknown`、`Test115FullSyncOldDirectoryLocationMustBeConfirmed`、`Test115InFlightConflictPreservesUnresolvedFiles`、`Test115FailedAndCanceledDetailsDoNotTeachRelations`、`Test115PreloadedRootConflictAndRuleChange` 和 `Test115RelationRequestSamples`，以及现有 115 扫描/排除回归；运行相关普通/race/vet，核对真实文件页、请求数、冲突后不生成和清理保护 | [扫描完整性与失败保护](../architecture/sync-orchestration.md) |
| 同步文件查询索引 | `models`、`backup` 相关普通测试、race 和 vet；SQLite/PostgreSQL 验证新库、64→65、失败重试、修复与备份恢复，保留长路径和原记录；检查文件 ID 查询与同目录查询的结果、不同同步目录隔离，以及 Emby 候选的最新 50 条和排除自身。Windows 的 `TestSyncFileWindowsPathFoldIndex` 验证真实大小写等价与可共存的 Unicode 名称、旧分隔符、ASCII／旧 Unicode 函数索引修正、NULL 保留及实际表达式索引命中；`TestWindowsPathKeyMatchesFileSystem` 用真实排他创建核对 Windows 文件名关系。隔离 `QMS_TEST_POSTGRES_DSN` 下以 `-tags=integration` 运行对应 `Postgres` 用例，覆盖默认、C、土耳其 ICU 列排序规则、完整 UTF-16 字符范围和补充平面边界、旧函数修正及索引重建失败回滚。ICU 缺失及非 Windows 的跳过不计通过 | [`sync_files`](../reference/database-schema.md#sync_files)、[刷新目标解析](../architecture/emby-library-sync.md#刷新目标解析) |
| 配置、密钥或数据库迁移 | `helpers`、`models`、`db` 或相关控制器包测试 | 配置、数据库 schema 与运维 |
| 飞牛影视反代 | `cd backend && go test . ./internal/app ./internal/fnosproxy ./internal/requests ./internal/models ./internal/controllers ./internal/backup`，新模块与相关并发路径加 `-race`；前端运行相关 Vitest、类型检查和构建。验证固定端口、缺证书仅 HTTP、HTTPS 故障保留 HTTP、保存与应用结果分离、健康同配置不中断、变化重建与缓存清理、恢复门禁；应用入口独立进程保持 115／百度视频流期间完成真实临时库恢复，维护后拒绝新转发；百度真实取链控制器与 SDK 验证期限／取消、锁等待、迟到结果不缓存，以及原生播放 Stop；SQLite／隔离 PostgreSQL 验证 68→69、旧包适配与默认关闭；实机客户端与播放边界另验 | [接口与验证边界](../reference/fnos-proxy-api.md#验证方式)、[部署与排障](../operations/fnos-proxy.md) |
| 数据库启动、首次配置或部署模板 | 本文“数据库启动与部署验证”的 Go、镜像和脚本检查 | 数据库运维、部署、发布流程 |
| 本地管理员恢复与 Compose 脚本 | 本文“管理员恢复验证”的 Go、脚本和 PostgreSQL 检查；涉及 Windows 展示时交叉构建并人工确认窗口 | 认证会话、部署 |
| Vue 组件、组合式函数或 HTTP 客户端 | `pnpm run test`、`pnpm lint`、`pnpm format:check`、`pnpm run type-check` | AI 协作说明、请求校验 |
| 前端页面、组件或共享类型迁移 | 同步消费方、mock 和源码契约路径，运行上述前端检查、生产构建与 `check:build`；浏览器复核登录、路由导航、缓存页面状态、首页图表／日志和受影响控件。保留有效行为断言，不新增仅证明目录移动的测试 | [目录与类型归属](frontend-development.md#目录与类型归属) |
| 账号授权更换跨端流程 | `cd backend && go test ./internal/requests ./internal/v115/auth ./internal/v115/openapi ./internal/models ./internal/controllers ./internal/db`；`cd frontend && pnpm run test -- test/components/cloud-auth test/composables/useV115DeviceAuthorization.test.ts`、`pnpm run type-check`、`pnpm run build` | [账号授权与更换](../reference/account-authorization.md) |
| 115 共享客户端凭据 | `cd backend && go test -race ./internal/v115/openapi`；`cd backend && go test ./internal/models ./internal/controllers ./internal/synccron` | [账号授权与更换](../reference/account-authorization.md#访问凭证定时刷新与失效) |
| 下载代理 Cookie 隔离 | `cd backend && go test -race ./internal/controllers -run '^TestProxy115'`；覆盖 115/百度首跳与重定向、Range/Referer/UA 保留 | [认证与浏览器会话](../architecture/authentication-sessions.md#api-key路由权限分层可信代理与下载代理) |
| 115 STRM 直链解析与播放日志 | `cd backend && go test ./internal/emby302/service/emby ./internal/emby302/web/cache ./internal/emby302/util/https ./internal/controllers ./internal/playback ./internal/helpers`；缓存联调运行 `go test -race ./internal/emby302/service/emby ./internal/emby302/web/cache`，覆盖 UA 分离、请求保真、签名安全期限、排队过期及失败回退不缓存 | [115 STRM 直链解析](../architecture/upload-and-strm-processing.md#115-strm-直链解析)、[日志行为与脱敏](../operations/configuration.md#日志行为与脱敏) |
| Emby 302 回源、共享路径和 Web 兼容性 | `cd backend && go test -race ./internal/emby302/config ./internal/emby302/service/emby ./internal/emby302/util/https ./internal/emby302/web/cache ./internal/emby302/util/jsons ./internal/helpers`；覆盖 HTTP 取消及不完整响应不缓存、完整字幕仍可命中缓存、WebSocket 直连及消息收发、本地 / SMB 路径、原图默认裁剪与增强显式关闭、主配置读写；脚本执行验证需要 Node.js | [Emby 302 回源连接](../operations/configuration.md#emby-302-回源连接)、[图片与自定义脚本](../operations/configuration.md#emby-302-图片与自定义脚本) |
| Emby 302 OpenList API 与保留的 FFmpeg 标签解析 | `cd backend && go test -race ./internal/emby302/service/openlist ./internal/emby302/service/lib/ffmpeg`；验证单次 API 上限、较短父级超时、主动取消、重定向及响应体读取；固定文本验证歌手与专辑艺术家分离、空标签不读取下一行、日期优先级、Ogg 音频流标题及容器标题优先、封面／字幕标题排除、歌词标题兜底和轨道／碟片解析 | [Emby 302 回源连接](../operations/configuration.md#emby-302-回源连接) |
| Emby 302 随机列表缓存 | `cd backend && go test -race ./internal/emby302/service/emby ./internal/emby302/web/cache`；覆盖上游读取失败、下游写入失败、失败后重新回源、完整响应与随机重排缓存复用，以及关闭缓存的兼容性 | [Emby 302 缓存](../operations/configuration.md#emby-302-缓存) |
| 115 多端播放 | `cd backend && go test ./internal/playback ./internal/controllers ./internal/v115/openapi ./internal/synccron ./internal/models ./internal/requests ./internal/helpers ./internal/syncstrm ./internal/scrape/scan`；相关播放、目录与回收站定时清理和过滤测试加 `-race`；涉及设置页交互时再运行前端检查 | [多端播放链路](../architecture/upload-and-strm-processing.md#115-多端播放链路) |
| 多端副本失败保护与有限重试 | `cd backend && go test -race ./internal/controllers ./internal/playback ./internal/v115/openapi`；覆盖原文件零取链、旧槽位保留、当前预留释放、一次取链重试、确认缺失后一次重建、共享预算与独立清理 | [多端播放链路](../architecture/upload-and-strm-processing.md#115-多端播放链路) |
| 公共授权随机串 | `cd backend && go test -race ./internal/helpers ./internal/v115/openapi`；`cd backend && go test ./internal/v115/auth ./internal/controllers` | [账号授权与更换](../reference/account-authorization.md#授权流程传递) |
| 前端生产集成 | `pnpm run test`、`pnpm run build`、`pnpm run check:build` | 本地开发、发布流程 |
| 后端可执行文件或发布配置 | `go build` 或发布文档中的对应构建命令 | 发布流程 |
| 正式 Markdown 文档 | `git diff --check`、相对链接检查；改动 AI 入口时确认兼容入口内容一致 | 文档治理 |

文件管理回归覆盖桌面 / 移动布局切换后的选择与待提交弹窗清理、三类网盘的根目录移动 / 复制，以及 OpenList 同步完成、异步已提交和失败响应。后端控制器测试保护 115 成功标记的防御性检查和 OpenList 任务 ID 返回；移动端按钮换行后的左对齐和间距需在窄屏浏览器复核。

批量模式切换回归使用真实 Element Plus 表格，验证已有图标和操作菜单不被重新挂载、原生单选／全选和退出清空仍有效；控制定时器验证全选延迟未结束即退出时不会恢复隐藏选择。浏览器检查桌面／移动端非批量状态下的勾选框不可见、不可聚焦，展开详情和行内操作可用；性能比较使用同一环境、相同当前页条数，记录切换耗时、节点复用和列表请求数，不以固定毫秒阈值作为自动测试断言。

返回上级目录回归覆盖桌面／移动端、根目录隐藏、非根空目录可返回、三类网盘按面包屑 ID／路径只退一级、加载时禁用，以及导航行不计入全选和分页；浏览器复核原生按钮的键盘操作与窄屏显示。

文件操作安全回归运行 `(cd backend && go test ./internal/requests ./internal/controllers ./internal/openlist ./internal/baidupan)`，覆盖路径空白保真、跨目录整批拒绝且不访问上游、重命名同名保护与旧刮削接口兼容，以及写入成功或失败后的父目录 / 子树失效和旧请求不能回写。百度客户端测试覆盖文件管理顶层与逐项错误、凭据错误分类、旧响应兼容，以及其他接口的 `info` 语义隔离。前端批量操作测试覆盖删除 / 移动 / 复制失败后的强制刷新、取消不刷新、上下文切换保护、刷新再次失败及不自动重发写入；桌面 / 移动表格验证单项操作后保留有效选择、移除消失条目并在手动刷新时清空。移动 / 复制使用真实弹窗验证提交期间关闭按钮、Esc 和取消均被拦截，成功或失败后仍反馈结果、清理选择并刷新；提交前仍可正常关闭。OpenList 客户端同时验证响应丢失不重发、一次认证恢复，以及认证恢复后响应丢失不再重发。重命名使用真实输入弹窗验证名称冲突 / 网络失败后的输入保留与重试、重复确认和关闭保护，以及取消不提交；统一随 Vitest 执行。上述上游交互通过本地 HTTP 替身验证；真实 OpenList 存储驱动的并发重命名保护，以及异步任务完成后的手动刷新须在实际环境复核。

目录浏览排序运行 `(cd backend && go test . ./internal/app ./internal/requests ./internal/controllers ./internal/v115/openapi ./internal/openlist ./internal/baidupan)`，覆盖能力与参数映射、跟随网盘兼容、置顶缓存身份、115 当前层分页和原始 offset、系统目录计数、百度目录分页、OpenList 原生目录刷新及取消、本地可选修改时间。OpenList 公共取消／共享认证和缓存并发变化额外运行相应包的定向 `-race` 测试。

`Test115LiteralDirectoryExclusionsAcrossRounds` 验证真实组件排除、全量与增量复用、目录和单文件入口、旧文件清理及后台账本；`Test115DirectoryScanNameCollisionKeepsIndependentVideos` 验证目录扫描撞名保留旧目标、独立子目录继续和普通多格式视频的 owner。既有 `TestStrmWebhookDirectoryScan` 核对详情组件落库及一次详情请求，`TestFnosProxyTrustedRootsAndAccountScopedCandidates` 同时核对普通和特殊根。

115 特殊同步根的长期回归包括根／根外祖先字面分隔符的目录选择、配置保存重载、旧客户端仅改设置、更换根清理组件、范围锁交接、重启后单文件生成和新旧备份。`TestSaveSyncPathWaitsForOldAndNewLocations` 同时覆盖省略特殊根组件后更换输出目录、显式更换为普通组件、旧新实际位置等待、取消保留配置及释放后保存。`Test115RootLookupUsesOnlyNecessaryRequests` 核对普通根一次路径查询、已知特殊根一次 ID 查询、旧配置只首次消歧，以及根替换时才沿组件列表定位。`TestStartScopeWaitKeepsTransfersRunningAndCanCancel` 覆盖初次范围等待、根详情等待和特殊根范围交接，核对传输队列保持运行、根请求不重复及取消退出；`TestSyncExclusionsAtStartPersistSkippedFiles` 验证排除入口不查询根。使用现有本地夹具，不请求真实网盘；前端运行 `DirectorySelector.test.ts` 和 `AppSyncDirectoryForm.errors.test.ts`。

共享浏览缓存回归同时覆盖 180 秒绝对过期且命中不续期、115 文件／目录双向命中且原始顺序与元数据保留、百度与 OpenList 不同列表语义隔离、刷新使所有排序／视图失效、115 祖先目录改名／移动后的路径失效、失败不缓存及失效代次阻止旧结果回填。并发测试覆盖同一批次合并、取消一个等待者不影响另一位、刷新后不加入旧请求；使用本地上游替身计数，不调用真实网盘。

前端随 Vitest 验证能力控件、账号／场景／用户隔离、偏好损坏与存储失败、跟随意图、排序失败回滚、旧请求失效、新建后按序刷新以及本地未知时间；文件图标测试必须通过真实动态组件渲染出 SVG。排序展示替代旧的整体禁用契约；生产构建后运行 `check:build`。浏览器检查覆盖桌面和窄屏控件换行、长文件名下图标不收缩，以及路径选择底部按钮可达。上游替身和离线响应验证不代替真实百度／OpenList 账号联调；115 同值跨页稳定性及并发目录变更仍由上游决定。

## API 响应验证

公共契约见 [API 响应与请求错误](../reference/api-response.md)。从 `backend/` 运行：

```bash
go test -p 1 ./internal/httpapi ./internal/controllers ./internal/app ./internal/requests ./internal/validation ./internal/helpers
go test -p 1 ./internal/notification ./internal/notification/config ./internal/models ./internal/notificationmanager ./internal/strm/config ./internal/backup
```

公共用例核对真实 HTTP 与正文状态、合法空值、消息／警告、字段定位、部分执行数据、默认等级实例关联与已有等级过滤、AppLogger 未初始化时的标准日志、脱敏和编码失败回退。领域用例保护原事务、幂等、部分更新和提交后应用顺序；真实 Gin 路由核对 OPTIONS、认证、维护、404/405 及原生流／文件出口。广泛控制器类型或 app 组装变更再运行全后端 `go test -p 1 ./...`、`go vet -p 1 ./...` 和受影响包的 race，按 [后端命令](#后端命令) 控制资源占用。

响应写出后的失败与 panic 必须仍有安全 `ERROR` 关联诊断，并保留原状态、正文和响应头；panic 说明、触发函数和当前请求调用栈可在日志定位，不进入公开响应，error 链保持。HEAD／原生流同样保持输出保护，重复成功写入不误报失败。OpenList 临时验证诊断覆盖创建、编辑、密码登录及请求内自动刷新，核对开始和结束 Token 均已脱敏、普通用户名保留，失败不写库、不覆盖共享客户端，原始原因和错误链不变。

账号删除回归分别注入没有关联行和已返回关联行的查询错误，核对安全 `500`、账号及目录保留、原始错误链和有效预加载不被撤销；正常关联冲突和成功删除继续覆盖。通知规则保存核对不存在／已删除渠道拒绝写入、查询故障与缺失区分、显式 `false` 和提交后应用。提供隔离 `QMS_TEST_POSTGRES_DSN`，运行 `go test -p 1 -tags=integration ./internal/models -run '^TestNotification(Persistence|WriteDeleteSerialization)Postgres$'`，由 PostgreSQL 自身确认锁等待，覆盖规则保存及同时修改配置字段、渠道名称的编辑与删除的两种先后顺序，核对写入前先锁渠道及删除后拒绝写入；缺少 DSN 的跳过不算 PostgreSQL 验证。

SDK、OSS 和后台结论的日志验证见 [SDK 日志与完整行验证](#sdk-日志与完整行验证)。默认 DEBUG 的业务材料、响应结构和普通文件签名地址应该可查；凭据保护不能演变为所有等级均禁止任意上游内容的断言。

依赖 115 全局队列执行器的取链测试须在本用例初始化日志与数据库后显式 `Start`，通过 `t.Cleanup` 停止并等待 worker 退出，再释放夹具。`GetGlobalExecutor` 仅首次获取时自动启动；验证应包含队列统计测试清理后再执行取链的组合，不能只看独立运行结果。来源排序拒绝经真实 Gin 核对字段定位及零上游请求，保留真正的上游失败分类测试。

重复任务分类运行 `go test -p 1 ./internal/controllers ./internal/synccron`，并对两包运行 race 和 vet：用真实队列验证等待／运行时的重复拒绝，普通／全量／手动同步及刮削扫描首次受理为 `202`、重复为 `409 / TASK_ALREADY_EXISTS`，原任务状态和数量保持；错误链包装后仍可分类，未知或队列满错误不得误报重复冲突。

按来源队列的测试必须逐用例清理队列并等待处理器退出，再恢复全局数据库、日志和队列管理器，避免后台执行跨越测试夹具边界。固定延时不能代替退出确认；相关回归需组合运行暂停／恢复与全局刮削 Cron 准入用例，并重复执行 race 检查。

前端运行公共解析、认证与相应领域／组件用例，最终按 [前端命令](#前端命令) 完成全量测试和生产构建。保存用例使用专用服务端文案验证消息与顶层警告到达已有反馈，保存响应有业务数据时同时验证数据保留；缺省消息仍使用操作级回退。首次向导使用既有 app 路由与真实 HTML 脚本用例，验证独立 fetch 的成功／失败反馈、HTTP 与正文状态不一致的拒绝，以及非包络 JSON／非 JSON 错误页的安全回退。

用同一候选构建的后端、主站静态资源和向导，在临时配置下启动一次，用浏览器核对代表性 JSON 调用的数据与反馈并记录结果。复用现有构建、启动和检查方式，不新增测试设施或扩大供应商／数据库矩阵；无法运行的条件如实记录。现有事务和 manager 可选择代表性 SQLite 验证；实际涉及事务实现、恢复或数据库并发时，再按对应规范补隔离 PostgreSQL，skip 不计通过。

## 115 名称转换与上传去重验证

`TestOpen115DriverMappedUploadUsesParentIdentity` 通过真实本地核对和上传入队验证字面名称 `A/extras` 与实际 `A → extras` 的父 ID 隔离，覆盖按正确父 ID 列举、补建、已有目录零补查、歧义宿主及普通分支原请求次数。`Test115CompleteDirectoryListsKeepParentIdentity` 按两种列表顺序验证字面目录和嵌套目录分别生成 STRM，并保留同一父 ID 的真实存在／缺席冲突保护。只修改这两项判断时，运行这两个用例及受影响的上传父目录／目录关系普通、race 回归和包内 vet；数据库及跨平台名称转换实现未变时复用已有矩阵结果。

115 名称转换的长期回归运行 `go test -p 1 ./internal/models ./internal/backup ./internal/syncstrm`。`Test115DirectoryScanNameCollisionKeepsIndependentVideos` 覆盖文件及跨子目录撞名保留旧 STRM、独立分支继续，以及普通多格式视频选择；Windows 的 `Test115WindowsCaseInsensitiveNameConflicts` 和 `TestWindowsStrmTargetLockUsesCaseInsensitivePath` 覆盖等价目标与同一目标锁。对应 `Test115WindowsCaseInsensitiveNameConflictsPostgres` 复用扫描／独立生成场景，覆盖 `Ä`、`I`、`İ`、希腊上下文和补充平面字符，核对旧 STRM 保留及扫描零补查、独立生成一次列表；从 Windows 客户端分别连接默认、C、土耳其 ICU 数据库验证，并用 Linux 客户端运行同组 PostgreSQL 回归。`Test115UploadTargetIdentity` 验证父目录 ID／原名去重、唯一约束和失败重试；`Test115UploadTargetMigrationSQLite` 覆盖旧完整路径索引替换、版本写入失败回滚及重启重试。PostgreSQL 使用隔离 `QMS_TEST_POSTGRES_DSN` 运行 `go test -p 1 -tags=integration ./internal/models -run '^Test115UploadTarget(Identity|Migration)Postgres$'`，Windows 名称场景运行 `go test -p 1 -tags=integration ./internal/syncstrm -run '^Test115WindowsCaseInsensitiveNameConflictsPostgres$'`；缺少 DSN 的跳过不算验证通过。以上使用本地夹具，不请求真实网盘。

`TestUpload115RemoteExistsRequiresTargetIdentity` 使用真实上传执行器和本地 HTTP 响应，覆盖同内容但原名／父目录不同的对象继续实际上传、可靠父目录身份缺失、网盘根及旧任务兼容；正确目标仍只请求一次详情，实际上传保留原名和父目录 ID。`TestManual115FileUsesMappedScope` 覆盖普通路径、父目录或文件名字面分隔符、同目录改名、实际 STRM 内容和一次详情请求；`TestStartScopeWaitKeepsTransfersRunningAndCanCancel` 的 `manual_file_detail`／`manual_file_scope` 覆盖详情与映射范围等待期间传输继续运行、一次请求和取消退出，`manual_file_after_wait`／`manual_file_moved_after_wait` 核对成功等待后才重读详情，同目录改名使用新名称，文件已移动则零生成；既有 `TestStartFileRejectsMovedFileBeforeWriting` 保留直接生成的移动保护。上述用例在 Windows 与 Linux 上运行；数据库矩阵、前端和大规模性能验证在相关实现未变时复用已有结果。

独立生成的 PostgreSQL 共用夹具在 AutoMigrate 后调用生产 `EnsureSyncFileLookupIndexes`，建齐 Windows 路径函数及查询索引。Emby 历史成员／初始缺失回归使用 `testfs.LocalPath` 与同步根派生原生绝对路径，旁车从原视频目录派生；远端路径仍保持原值。账本锁顺序夹具按正常写入规则保存本地路径，目录证据使用原生规范路径，确保无变化目录与变化视频分别更新。继续断言实际等待的是 Emby guard、等待时没有源写入、释放后两个事务提交，视频内容、目录时间和缓存消费均正确。

## 同步耗时精度验证

`models` 的 `TestSyncDuration*` 和 `syncstrm` 的 `TestSyncDurationSurvivesExecutorSnapshots` 覆盖创建、阶段切换、生成、后台结束、失败／取消及不足 1 毫秒，验证快照交接与持久化后的耗时一致。`TestSyncDurationMigrationSQLite` 和隔离 PostgreSQL 的 `TestSyncDurationMigrationPostgres` 覆盖 71→72、缺表创建、加列及版本写入失败回滚、重试和历史 NULL；`backup` 的 `TestSyncDurationBackupCompatibility` 及其 PostgreSQL 用例验证旧备份保持 NULL、新备份保留零值和精度。相关模型、执行器及实时事件运行普通／race／vet；PostgreSQL skip 不计通过。

前端覆盖 `syncTaskDuration.test.ts`、详情、列表和 `useSyncTaskStream`，核对历史回退、0 毫秒、1 秒及 60 秒边界、后台事件与 HTTP／重连一致、绝对时间仍显示到秒，并运行类型、lint、格式与构建检查。

## SDK 日志与完整行验证

从 `backend/` 运行公共日志及 SDK 回归：

```bash
go test -p 1 ./internal/helpers ./internal/logstream ./internal/httpapi ./internal/app ./internal/openlist ./internal/v115/openapi
go vet -p 1 ./internal/helpers ./internal/logstream ./internal/httpapi ./internal/app ./internal/openlist ./internal/v115/openapi
go test -p 1 ./internal/controllers -run '^(TestLogStreamEmits.*|TestLogSnapshotAndNativeRangeDownload|TestBuildSyncTaskSnapshotMessage.*|TestSyncTaskStreamFlushesFinalLogsBeforeComplete)$'
```

扩充现有长期用例保护六类行为，不按每条日志或所有大小、供应商、数据库组合建立矩阵：

- 公共正文先脱敏再引用，保持中文、换行的单行表示、空值、业务字段及长响应尾部；实际凭据裸回显和 JSON 转义、`token`／`AccessKeySecrett` 被遮蔽，短口令不破坏普通数字或键名。反斜杠凭据不切开 JSON 转义，编码匹配不从业务字符串的反斜杠或 Unicode 转义中间开始，输出仍为合法 JSON 且非秘密部分的原表示保持。普通原因再次脱敏仍保留引用边界、调用栈和格式后缀，不放过后续凭据字段或以掩码开头的实际凭据。DEBUG 等级和 unsafe 分开验证，普通 INFO／ERROR 始终安全，原数据不变。
- 本地 HTTP／transport 替身覆盖 SDK 成功、业务／HTTP／解析失败、适用请求体表示、实际新旧凭据、原错误链及重试／取消。未知业务码显示 `unknown`，实际零码仍为 `0`；恢复成功没有最终失败。默认 DEBUG 的业务响应及普通签名直链可查，播放／预加载排除保持。
- 现有 HTTP panic 用例覆盖可读说明、触发帧和响应前后关联，保留原 error 链与已提交输出；不锁定 goroutine 编号、精确行号、绝对路径或 runtime 偏移。
- OSS 回归核对已有 ETag／CRC64／callback 参数和完整返回结果、实际上传流与 checkpoint 不变，刷新前后 STS 在摘要和 DEBUG 中被保护。模型 callback 校验与任务结论保留具体安全原因、错误链及持久化状态，不强制禁止普通业务原文。
- 历史双向分页、任务快照与实时补读覆盖跨 64 KiB／超过 1 MiB 的完整行头尾、中文、顺序和真实位置；半行补齐只投递一次，不因正常长度 resync，真实截断／轮转继续使用原回归。
- 一个小轮转上限故障用例核对原写入错误、stderr 短告警和正文未落盘；不转储正文，不把告警出现当成已保存。

任务结论实际涉及 `models`、`syncstrm`、`scrape`／`synccron` 时，加测对应包已有失败回归。请求局部日志凭据跨 goroutine、刷新数据流或 tailer 状态改变时，加测相应 `openlist`／`v115/openapi`／`logstream` 的 race；只改格式的调用方不新增压力测试。全局 logger、等级和环境开关测试保持串行隔离，队列退出后再恢复夹具。整合需要时仅最后运行一轮全后端普通回归和 vet。

验证使用虚构凭据及本地替身，不代表真实供应商、PostgreSQL、图形浏览器或大文件压测通过；不因日志变更无条件扩展这些矩阵。格式与文档检查沿用已有入口，行为边界见 [日志配置](../operations/configuration.md#日志行为与脱敏) 和 [实时事件](../architecture/realtime-events.md#日志-tailer-与事件字段)。

## 网页设置应用验证

测试必须观察同一进程保存后的后续行为，不能只核对数据库字段、页面文案或文件结构。按实际触及模块选择下面的长期回归，使用[后端命令](#后端命令)中的资源限制与普通／race／vet 入口；模块结果有效时不重复整组检查，最终整合再运行一轮全模块回归。

| 模块与对应包 | 必须观察的行为 |
| --- | --- |
| 设置、刮削客户端：`models`、`controllers`、`requests`、`scrape`、`tmdb`、`ai`、`fanart`、`configruntime` | TMDB／Fanart 一次提交；4 协议 AI 客户端与代理热生效；失败不发布，最新省略字段合并；慢 SQL 时快照读取继续；旧任务参数不混配、新操作使用新参数；草稿测试不发布；真实 HTTP 超时／提示词与私有连接池收尾。 |
| 核心基础设施：`configruntime`、`database`、`db/sqlite`、`cloudkit`、`mediautil`、`platform`、`proxyhttp`、`transfer`、`updater`、`httpapi` | 零重启热配置快照与 `db.Cache.Resize()`；历史留存自动/手动清理与 `409 CLEANUP_IN_PROGRESS`；纯 Go SQLite 驱动与跨平台系统信息；`CertReloader` 非 SNI 安全 TLS 热重载；泛型传输队列 `Queue[T]`；4 级 GitHub 更新通道与 Ed25519 签名验证；纯标准库 SSE 帧编码与 `ClientIP`/`IsHTTPS`。 |
| 通知与刮削定时：`notificationmanager`、`synccron`、`controllers` | 多表事务无部分提交，提交后应用失败保留成功响应、已保存 `data` 和顶层警告；慢发送不阻塞重载，代理刷新保留命令、旧后台不复活；Telegram 回复受阻时同机器人重载或禁用后启用不重复执行命令，换机器人不继承游标；同表达式开关影响后续定时准入，修改线程或其他目录不推迟未变化的 `@every` 期限，过期计划／回调不能重新登记，手动扫描正常。 |
| 上传／下载派发：`models`、`controllers`、`syncstrm`、`backup`、`app` | 保存任意同组设置保留用户暂停；升降并发与 QPS、旧预留不越过最新上限；条件领取只执行一次、清空和失败释放准备；临时暂停重叠不提前恢复；启动恢复先于派发；最终取消到达真正 I/O 并等待执行退出，取消 115 续传请求后保留有效断点和重试预算。 |
| Emby 302：`emby302/...`、`proxyhttp`、`fnosproxy`、`app`、`controllers` | 真实 HTTP／WebSocket 监听下启用、关闭、重开、换 URL／Key；旧流和授权／响应缓存隔离，单模块缓存预算；离线上游、本地绑定失败重试、同配置幂等；M3U8 锁外刷新与辅助后台收尾，最终停止不被晚到应用复活；飞牛既有切换中断行为保持。 |
| 恢复许可与组合：`backup`、`controllers`、`app` | 提交前取消不发布，提交后浏览器取消仍完成发布与本地应用并保留许可；关闭 HTTP 准入后先等已接受设置命令及应用，再关闭 SQL 准入并排空普通 handler；真实恢复不被已升级 WebSocket 阻塞，旧连接仍保留会话、新握手被维护拒绝，非升级 HTTP 和辅助请求仍完整持有许可；任何排空超时保留门禁且不恢复数据库。最终停止等待已开始的 Cron 回调，失败不虚报旧执行者退出，也不提前关闭其依赖。 |

条件领取或事务修改同时在生产 SQLite 单连接配置与隔离 PostgreSQL 验证；后者通过 `QMS_TEST_POSTGRES_DSN` 与对应 `-tags=integration` 用例运行，跳过不计 PostgreSQL 通过。不增加数据库版本或放宽持久化设置来使测试通过。

前端沿[前端命令](#前端命令)运行 lint、type-check 和受影响 Vitest；删除或合并测试后运行完整 Vitest。复用媒体设置、通知渠道、代理／线程设置与刮削设置的公开行为用例，验证真实保存失败保留草稿、应用警告不回滚已提交开关或被回读覆盖、可选警告缺省为空列表，以及 AI 连接测试发送当前草稿超时。下载状态通过队列组件的过滤选项与详情状态／标签验证，不绑定帮助文案或源码导入格式。无需为删除重启文案或目录拆分增加源码扫描测试。

实际 Emby 播放器的旧播放／新请求、网盘传输暂停和速率、Telegram 重配及 fnOS 体验单独验收。本地 HTTP／WebSocket 替身与 PostgreSQL 测试保护并发、协议和持久化边界，不代替实机结果。

## Emby 代理下载验证

修改下载策略、权限、同步下载映射或文件回源时，在 `backend/` 运行：

```bash
go test -p 1 ./internal/helpers ./internal/emby302/... ./internal/controllers . ./internal/app
go test -p 1 -race ./internal/emby302/service/emby ./internal/emby302/web ./internal/emby302/web/cache ./internal/emby302/util/https
go vet -p 1 ./internal/emby302/... ./internal/app
```

下载回归覆盖当前凭据与明确 `CanDownload`、无效或缺失权限拒绝且不取链、缓存命中后撤销权限、同步映射与异常停止，以及原有 `origin`／`403` 策略。`TestNewRouterDownloadRouting` 经过完整生产中间件与分发器，验证 HEAD 真正执行下载，以及编码路径和查询串不能改派同步授权或触发字幕回源。`TestDirectDownloadLocalAndProxyResources` 检查实际发送的下载响应头、不同 Range 和无 Body 的 HEAD，确认本地／代理资源没有自跳转或响应缓存复用；`TestRequestCacherStreamsDisabledResponses` 确认禁用缓存的文件流不进入内存缓冲。普通播放与 115 UA／签名回归继续运行。

本地 HTTP 替身不代表真实客户端离线同步或网盘 CDN 下载成功。人工验证时使用有／无下载权限的普通 Emby 用户，分别从代理下载远程 STRM、本地文件并继续离线下载；已签发直链的撤销边界见[下载权限](../architecture/authentication-sessions.md#emby-代理下载权限)。

## 后端命令

Emby 删除修复回归包含：未知存活来源的跨目录引用、百度历史 fsid 缺失／替换及独立真实父目录、收件重试造成的观察顺序倒置（含同时间戳、无效状态候选及 PostgreSQL）、首次父目录缺失与临时列表／详情故障、移动或替换对象保护、初始缺失结果原子保存和重启恢复。`TestWebhookCleanupSourceVerificationCountsBaiduHTTP` 使用真实 provider／SDK 和本地 HTTP 替身，分别断言列表、详情、删除及 Emby 请求数；单页夹具的计数不代表线上固定成本。提取回归验证完整音视频流不重复入队，字幕不计入流数量。`TestAppWebhookStartup` 通过子进程验证恢复失败时非零退出、队列停止与资源释放，以及成功恢复；Windows 构建验证不能替代真实桌面的托盘验收。

删除诊断回归运行 `cd backend && go test ./internal/v115/openapi ./internal/emby`。`TestDeletionFailureDiagnostics` 使用本地 HTTP 传输替身覆盖业务拒绝、限流、HTTP 错误、响应损坏、网络失败、超时、取消和发送前拒绝，检查数值诊断、不泄露上游原文及单次删除不重放；`TestWebhookCleanupPartialBatchRecoversOnlyUnfinishedVideo` 同时验证通知与文件／父目录 ID、处理轮次和发送次数关联，已完成目标不输出失败诊断，恢复不重发已成功目标。真实 115 的具体失败原因仍需用运行日志确认。

来源反查另覆盖 115／百度真实客户端 HTTP：账本命中不反查、未知存活来源查明在目录外后整删、目录内来源和异常查询回退、缺失或冲突账号／URL、同来源跨核验阶段去重，以及陌生 TXT／图片不逐项查归属。115 使用独立账号客户端并在首次请求前设置测试传输；不得改运行中共享实例。缓存回归覆盖读开始时间、失败复用、取消、过期、账号／地址配置改变和长读取后拒绝。已移出成员的回归通过真实收件事务验证最新有效观察可排除旧 state 归属，排除项无 owner、目标及删除屏障；无效观察、未知归属、直接删除和其他真实成员保持原行为，并在 SQLite／隔离 PostgreSQL 验证。

一层目录保护覆盖账本旧位置在外、真实存活来源被移入直接子项的 115／百度场景，包括只有实时 Emby 来源而缺少本地关联的情况。分别计数列表页、详情与删除请求，验证同轮复用、多个待删目录、陌生元数据不逐项读取及普通子目录不递归；保留子目录外部移入风险这一明确边界。OpenList 单文件／共同批删夹具使用真实生成并脱敏的下载 URL 作为冻结 PickCode，验证视频及专属旁车可匹配，同时继续拒绝对象、哈希、大小、时间和位置变化。

发送上限恢复覆盖第四次已删除但未保存结果、已填写 FinishedAt 但远端结果仍不明、确认读取失败后有限重试，以及目录缺失而已知成员移出的情况；断言没有第五次删除、确认不增加发送次数、失效 claim 不能保存，目录缺失不直接完成成员。目录自身未耗尽但覆盖成员已耗尽时也不能发送；同 claim 的第四次 guard 可复用登记，成员确认缺失后其余目录操作可继续。

文件批次重试覆盖临时 Emby 核验失败后恢复：同批视频与专属旁车共同完成、通知正常结束、关联按原身份收尾。通过缩小模拟请求预算触发真实分组的回填，覆盖附件早于依赖视频进入批次的情况；后续视频成功后，暂缓附件应汇总分批处理，不能逐文件发送或遗留为终态。继续验证本轮身份或共享冲突、跨批保留、发送失败、发送次数耗尽及历史成功后原对象重现时的附件保护；同一 owner 的不同视频目标不得相互豁免。合批及分包预算由 provider 替身断言，不冒充真实网盘 HTTP 请求计数，也不据缩小预算的实验推断线上发生频率。

观察范围索引在 SQLite／隔离 PostgreSQL 验证新库、65→66 建表、修复与新旧备份恢复、故障回滚和重建失败。查询回归用无关已完成历史和 500／501 个相关候选验证：无关历史不增加逐条查询，相关读取按批次增长；保留重复证据引用的不同预期状态、无效新观察后的有效旧观察、移出排除及直接删除语义。只报告实际 SQL 数和数据规模，不把批量查询描述为任意规模下固定次数或固定耗时。

历史成员索引回归另外构造 0／10,000 条无关状态及其真实证据，通过完整删除收件验证候选定位和冻结读取范围；不能仅增加没有对应状态的观察历史。保留原 0／500 条观察规模测试和 500／501 的分批边界。覆盖当前媒体索引清空、成员移出、带屏障的历史分段关系、仅有父项关系的分段、投影随快照原子更新，以及迁移、修复和备份恢复后的重建。检查读取的证据行数及查询计划，避免少量 SQL 掩盖单次全库查询。

单条同步回归保留 10,000 条无关删除屏障，断言核验请求仅涉及目标及实际关联成员，无关历史不增加 HTTP 或逐条 SQL。全量／增量仍验证全范围恢复；单条另覆盖隐藏分段、完整版本组、缺失或未请求响应、暂时失败、准入后整组重新读取及并发版本变化。核验计数来自本地 Emby HTTP 替身，不代表真实服务耗时或网盘联调。

115 反查取消必须由实际 HTTP transport 观察请求 context 结束，不能仅断言上层方法提前返回；取链和文件详情均需覆盖。单 pickcode 返回多个文件时，普通客户端和播放客户端都必须拒绝。整目录删除的最终发送检查验证过期、缺失或仍在读取的缓存只导致拒绝，不能增加全库扫描／网盘反查请求或发出删除。URL 回归按真实 STRM 生成器覆盖基础地址含路径／查询参数时生成的根路由；带凭据 URL 的取消错误须归一为安全错误后再缓存。

Go 工具链或直接依赖升级须运行全部后端测试、`go vet ./...`、`go mod verify`，并按发布参数交叉构建 Linux / Windows 的 amd64、arm64。约 2 GiB 内存、4 个逻辑 CPU 的环境使用 `GOMAXPROCS=4 GOFLAGS=-p=1 GOMEMLIMIT=1GiB GOGC=100`，测试加 `-parallel=4`；允许单个进程使用 4 个 CPU，包级编译和独立验证命令仍串行执行。`GOMEMLIMIT` 是每进程的 Go 内存软限制，不是所有进程的内存总额上限；保留 `-p=1`，避免多个编译进程同时占用接近 1 GiB。`GOMAXPROCS` 不限制创建的 goroutine 总数，仍须观察 RSS；Linux 可额外用 `taskset` 限定 CPU。不要并行运行基准与其他编译任务。

Emby 入库通知时间回归运行 `go test -race ./internal/controllers -run '^TestEmbyNotification'`，覆盖 UTC 跨日、小数秒与时区偏移、创建时间 → 事件时间 → 接收时间回退、本批单集最大时间、缺失或查询失败的单集、分批查询、取消及并发缓冲合并。使用本地 Emby HTTP 替身，不代表真实通知渠道联调；时间来源见 [入库通知时间](../architecture/emby-library-sync.md#入库通知时间)。

YAML 配置变更运行 `go test ./internal/helpers ./internal/emby302/config ./internal/controllers . ./internal/app`，覆盖统一 v3 后的布尔字段、八进制、锚点合并、主配置保存回读和非法合并键返回错误；顶层与嵌套重复键必须报错，原文件保持不变，不能因解析失败退回旧 `config.yml`。同时保留首次配置、管理员恢复、JWT 自动保存、日志设置和可信来源配置回归；格式与兼容边界见 [配置文件](../operations/configuration.md#配置文件与默认端口)。反射转换回归运行 `go test ./internal/emby302/util/jsons ./internal/emby302/service/emby`，覆盖导出字段、嵌套对象、空值、指针和 map 键类型边界。

性能比较使用同一工具链、CPU 和 GC 参数，至少重复 6 次并用 `benchstat` 比较：`go test ./internal/emby302/util/jsons ./internal/helpers -run '^$' -bench 'Benchmark(FromObject|ConfigYAML)$' -benchmem -benchtime=200ms -count=6 -cpu=1`。以改动前工作区为对照，同时报告耗时与分配；无显著差异不得宣称提速，依赖维护收益与运行时性能收益分开记录。

备份压缩回归通过 `go test ./internal/helpers ./internal/backup` 验证 Deflate 输出、备份恢复往返和旧版 Store 包兼容。性能测量可运行 `go test ./internal/helpers ./internal/medialibrary/client -run '^$' -bench 'Benchmark(ZipDir|FetchMediaItemsPage)$' -benchmem`；使用合成 JSON 数据，ZIP 结果包括文件 I/O，不代表真实数据库导出总耗时。

网络升级回归覆盖非法百度 STRM 地址与转码 Host、WebSocket 原始请求语义，以及私有 HTTP transport 在成功、错误和重定向后的连接释放；运行 `go test -race ./internal/helpers ./internal/syncstrm ./internal/emby302/service/emby`。密码与 NFO 的 Unicode 分类随工具链升级，分别由 `requests` 和 `helpers` 包测试保护；Windows 证书环境变量须按 [出站证书信任](../operations/configuration.md#emby-302-出站-https) 在目标机器验收。

Pongo2 升级运行 `go test ./internal/models -run 'Test(NewSyntax|OldSyntax|BackwardCompatibility|SyntaxDetection|GenerateNameByTemplateOrKeep)'`，并对模型包运行 `-race`。覆盖普通变量转义、显式 `safe`、父块字面量与变量的原生继承输出，以及 `removetags` 正则元字符、无 `else` 的 `ifchanged` 不发生 panic；文件名契约见 [模板渲染流程](../reference/scrape-rename-templates.md#模板渲染流程)。

GitHub 私有连接池回收运行 `go test -race ./internal/github -run '^TestManagerRetiresPrivateConnections$'`，覆盖更新配置、清缓存、过期重探测、有效缓存复用，以及共享默认连接池隔离和重探测失败后的旧客户端回退。

```bash
# 全部测试
(cd backend && go test ./...)

# 常用包
(cd backend && go test ./internal/helpers/)
(cd backend && go test ./internal/models/)
(cd backend && go test ./internal/synccron/)

# 指定测试
(cd backend && go test ./internal/helpers/ -run TestExtractFilename)
(cd backend && go test ./internal/models/ -run TestOldSyntax_BasicMovie)

# 覆盖率与静态检查
(cd backend && go test -cover ./...)
(cd backend && go vet ./...)

# 统一维护 import 分组
(cd backend && goimports -local qmediasync -w .)
```

项目没有配置 Go lint 工具。Go 文件的 import 以 `goimports -local qmediasync` 的实际输出为准；仅在用户请求或本次变更确实需要格式化时运行会写入文件的命令，并检查不会带入无关改动。

`TestProxyCustomJsWaitsForEmby` 通过 Node.js 执行处理器生成的脚本，验证等待初始化、单次执行及异常隔离。运行相关 Go 测试前确认 `node --version` 可用；没有 Node.js 时该项会明确跳过，不能据此声称脚本行为已验证。

## STRM 预加载验证

Emby 预加载的状态、待播候选、元数据、分集列表及季观看状态回归使用已有 `runEmbyPreloadTest`／`runEmbyPreloadCase` 和 `newEmbyPreloadTestHarness`，每个表格子项使用独立 `testing/synctest` 时钟及 `httptest.NewTestServer` 内存网络，保留生产防抖、截止时间及原断言。新增此类用例沿用该夹具，避免每个子项真实等待 2 秒防抖而再次拖慢 CI；第三方取链集成和连接行为使用显式命名的 `newEmbyPreloadRealNetworkHarness`。夹具退出时恢复共享元数据客户端的 TLS 配置，验证退出后仍能执行真实 HTTP。定时夹具调整后运行 `go test -count=3 -shuffle=on ./internal/emby302/service/emby`、该包的 race 和 vet（工作目录 `backend/`）；整包普通测试保留 `go test` 默认超时，不能只依靠本地扩大超时通过验收。

飞牛预加载的定时与协议场景使用 `testing/synctest` 和 `httptest.NewTestServer` 的内存网络，客户端、反代及后台元数据请求共用测试服务的 transport；2 秒防抖、10 秒账号间隔与 30 秒重试冷却按虚拟时间执行，不缩短生产期限。每个表格子项使用独立时钟，worker 同步键不依赖当前时间；停服／配置替换、监听端口、HTTPS 和连接生命周期仍由真实网络回归覆盖。未知响应回退通过实际 handler 核对状态、编码和原始正文，配合有效详情正例及跨越防抖后的取链次数，避免请求提前被拒绝或立即断言导致假通过。定时夹具调整后运行 `go test -count=3 -shuffle=on ./internal/fnosproxy`、该包的 race 和 vet；HTTP 维护准入的改动同时运行 `internal/backup` 的普通、race 和 vet，覆盖多个在途请求及重复释放后仍等待最后一个请求。

飞牛兼容响应调整运行 `go test -count=1 ./internal/fnosproxy`、`go test -race -count=1 ./internal/fnosproxy` 和 `go vet ./internal/fnosproxy`（工作目录 `backend/`）。`TestPlaybackInfoExternalSubtitles` 经真实反代请求核对外挂字幕路径、独立条目／源 ID、Token 编码、文本／图形标记及已有地址／内嵌／未接管源保留；`TestCompatibleItemRuntimeResponses` 核对预加载关闭时的详情／列表时长对齐、未知大整数精度、gzip 与超限／歧义／未探测回退。短详情 `/Items/{id}` 与带用户路径共用原始字节、用户身份、剧季续播、最新拒绝及旧拒绝响应回归；原生展示使用 `tv_title`，不改变来源身份。仅调整飞牛适配器时，无须重复未改动的 Emby 或前端验证；HTTP 替身不代表物理播放器验收。

以同样的授权源、UA、模式和缓存状态对照关闭／开启，区分元数据 HTTP、实际网盘签名、缓存 HEAD、CDN、复制／删除和 SQL。关闭、重复信号、未到窗口、冷却、已知普通电影进度或关联不明时新增后台查询为零；有效预加载命中后，普通播放少一次签名，实际播放原有探活与回退单独计数。快切详情只保留最新项，并验证已知源缺 codec、时长或 PlaySessionId 仍能成功，不能以全部跳过验收。

第三方 HTTP(S) STRM 在共享解析层及 Emby、飞牛真实 handler 分别验证：Docker 内网地址、编码路径、重复／有序查询参数、无 userid／pickcode／特定签名或媒体扩展名、缺媒体字段及首次 UA 的正例。已配置 QMediaSync origin＋完整前缀＋实际端点保留自有参数校验，非法自有参数不能转成第三方绕过。只提供本地路径时保留安全有限补源及受限读文件，不扫描或触发冷源探测。分别计数媒体服务器元数据、第三方跳转服务与最终视频服务请求，后者允许一次有界 GET，不得当作完整视频预读。

URL 编码回归须覆盖 MoviePilot 裸中文／空格与对应百分号编码在同 UA 下共用缓存、在途解析和播放接手，Emby 的 PlaybackInfo、详情、普通列表和 Latest 输出一次完整解码的 HTTP 展示 Path，字面加号保留、非法转义回退，本地路径与直播仍按原规则处理。内部补全、普通／空间响应缓存和预加载保留原始 HTTP 源；自然 PlaybackInfo 与内部补全交错时不因展示文本误判换源。核对源 ID、权限、源清单顺序、转码资料和大整数保留，缓存命中也只解码一次，客户端与内部缓存各自的 Content-Length 对应各自正文。LitePan 已转义路径签名保持可用。保留字符、已有转义大小写、重复参数、顺序和空参数不得改写或错误合并；路径混合裸竖线、花括号、反斜杠与 `%2F` 时仍须保留编码分隔符，不能因标准库丢弃无效 RawPath 而改变签名或合并不同源；验证每跳实际请求采用与身份一致的规范化地址。飞牛兼容及原生分别验证等价地址缓存命中和在途等待，不新增前台解析。用假时钟确认预加载超过原 6 秒（例如 7 秒）仍能成功、10 秒到期取消且不迟到发布，接手共享原轮剩余期限。

通用解析使用本地 HTTP 链覆盖 301／302／303／307／308、相对 Location、10 次跳转及 10 秒总预算，核对 `Range: bytes=0-0`、完整 UA 和每跳响应关闭，不携带 Authorization／Cookie／authx；终端 200／206、缺类型和 octet-stream 为正例，HTML／JSON 错页、无效跳转、失败、取消和近过期结果不发布。同源 URL＋同 UA 的后台结果及在途请求必须供正式播放复用；不同源或完整 UA 不能串用，命中不续期，115 CDN 的 `t − 5 分钟` 与 10 分钟上限分别覆盖。Emby 命中后不重复解析，飞牛兼容和原生各验证命中改写及未命中原 URL、零前台解析；保留 QMediaSync 115／百度原缓存、槽位、UA、无 CDN 请求的回归。外部同 origin 串行、10 秒起始间隔、429／401／403 冷却及瞬时故障受限第二次机会须有并发与取消回归；第三方解析改动运行受影响共享层、app 和两个适配器的普通、race 与 vet，不以单一 MoviePilot 示例代替通用性验证。

第三方直链缓存期限与共享取消回归须分别在 `TZ=UTC` 和 `TZ=Asia/Shanghai` 下运行 `CGO_ENABLED=0 go test ./internal/playback -count=1`（工作目录 `backend/`）。`ExternalLink` 跨 JSON 缓存往返后，分别比较 URL、状态和 `ExpiresAt.Equal()`；不得用整个结构体的 `==`／`!=` 比较时间，避免 UTC 与本地时区的内部表示差异造成误报。保留缓存命中不续期、不重复取链及有效等待者可复用结果的断言。

预加载发布回归运行 `go test ./internal/db ./internal/playback ./internal/controllers` 及同包 race／vet，使用真实 freecache 过大值错误和未初始化缓存验证错误传递；已过期、不足一秒、取消及发布门等待后期限缩短均不得报告完成。失败回调不能设置 published 或登记有效 115 槽位，也不能在外链 leader 完成后重复尝试写入；成功发布应能由相同完整 UA 的普通播放复用，正常播放在缓存失败时仍返回有效链接。

Emby 展示与原始地址隔离运行 `go test ./internal/emby302/service/emby ./internal/emby302/web ./internal/emby302/web/cache ./internal/emby302/util/urls` 及同包 race／vet。真实 HTTP 替身对请求 URI 的编码、签名、重复参数和顺序严格校验，改写参数会返回 400；确认预加载成功后正常播放复用原地址的结果并返回原签名 Location 和 307。内部全量补全应复用原缓存，指定源的缓存缺失分支直接使用本次补全结果，不递归等待异步缓存入队。覆盖直播详情、直播与普通项目的混合列表，以及非直播条目中的无限流源，直播地址保持原值；使用真实 HTTP 写入完整 JSON 首块后继续写换行，已知和未知长度均须透传且不报长度错误。实机另检查 Emby 和 RodelPlayer 的地址文字与播放请求；使用代理返回的播放入口和直接使用展示 Path 的客户端行为分别记录，HTTP 替身不替代该验收。

正式取链并发取消回归须先确认两个请求正在共享同键解析，再分别取消发起者、等待者或全部请求：取消发起者后，仍有效的请求应取得最终 URL 并写入同一缓存；取消等待者不影响发起者；全部取消不得迟到发布。连续更换已取消的发起者不能重置仍有效请求的 15 秒总期限，提供方／网络错误不得借此自动重试；原后台 10 秒到期、代际撤销与普通播放接手回归仍须通过。

播放器身份兼容在 `internal/playback`、`emby302/service/emby` 和 `internal/fnosproxy` 包验证：脱敏的 Yamby 无引号与 Hills 双引号请求、Emby／MediaBrowser 前缀、等号空格、字段顺序／大小写、非 UUID DeviceId、可选 Client，以及引号内逗号／转义和边界输入。多处同值可按调用方既有规则接受，冲突、显式空值、非法控制字符及超限不能降级成缺失。无 DeviceId 时验证 Token＋完整 UA 临时隔离、不读写跨次映射、当前会话实际 UA 的下一项正例和缺可靠关联反例；保留原生 Cookie／裸凭据、固定代理及真实播放正常缓存回退。对照解析前后转发字节，不能把协议夹具通过计为物理播放器实测。

Emby 的换源／换会话取消测试必须先建立真实的新 Playing 或取流关联；只改变普通 Progress 的源或会话属于不匹配报告，应保留当前后继及在途取流观察，与迟到进度回归保持一致。不能为满足旧测试断言恢复误取消行为。上述三个包运行完整普通测试、race 和 vet，覆盖已有契约，不只运行新增用例。

Emby 后继缓存回归覆盖浏览下一分段后 AdditionalParts 返回新地址，以及分段查询在途时收到更晚自然详情；最终取链分别采用查询的新地址和更晚详情，保持原查询次数。NowPlayingQueue 指向自然 Resume／NextUp 中省略 Type 的同剧条目时，须补一次详情并成功取链；字段完整时零查询复用，明确类型、归属或权限矛盾仍拒绝。

Emby 当前播放关联修正须覆盖剧集页、季页直接播放和自动连播，并以先打开单集详情为对照：当前 PlaybackInfo、成功取流和 Playing／Progress 能准备明确后继，浏览详情保持原项，签名使用本次实际 UA。类型缺失只允许在合格窗口内按原额度补查当前条目；窗口外不补查，补查为普通电影后不查后继。过期、选源歧义、源路径变化及明确会话不匹配不能串用资料；保留迟到进度／停止、暂停撤销和 Range 的已有回归。本项仅涉及 Emby 适配器时，完整运行该包的普通测试、race 和 vet，无须重复未改动的飞牛包验证。

Emby 待播集选择验证自然 Resume／NextUp 与详情两种到达顺序、多项列表的服务端顺序、零播放进度与 `TotalRecordCount=0`、跨用户／季隔离、旧响应和可靠空结果撤销；列表先于详情时，全局或其他剧集的空结果不能抹掉当前范围的有效候选，同范围的新空结果仍须按原规则重新查询。初始详情仍在排队、尚无选定候选且未消耗查询或签名额度时，分别验证 Resume／NextUp 的首次候选及重复空结果不重置两秒防抖、期限或预算，不重复补查。连续空列表须能撤销尚未确定候选的旧查询，也覆盖同一剧集／季的详情刷新在途时收到空结果，并确认详情响应前不提交新准备、响应后仍保留 Resume／NextUp 查询机会。分页或筛选的局部空列表不能误撤销。直接打开电影或单集时，挂起普通详情或条件 PlaybackInfo 补查，再提供较新自然播放源，最终取链须使用新资料；覆盖迟到补查失败、返回空源或旧选源消失，以及当前条目或父剧集／季详情刷新在途时收到较新 PlaybackInfo，分别让补查先于和后于详情刷新响应结束。没有较新有效源时，空源和选源变化仍须拒绝；仅缺字段仍可补齐，不增加补查次数。主动查询覆盖 Resume 空结果及 404／405 后 NextUp，授权／限流失败不能当作空列表继续查询；独立 IsResumable 方法保留验证，但预加载出站不得调用它。少字段回归覆盖查询范围补足类型和归属、唯一 HTTP 地址缺源 ID、无关不完整源不否定有效源、顶层 HTTP Path，以及源存在却缺地址时普通详情补查。混合 HTTP／完整本地版本未选源时须拒绝，明确选择 HTTP 源仍可准备，刷新为这种歧义列表须撤销旧准备；相同源 ID 只省略地址的 Resume／NextUp 刷新不得误撤销、重复补查或阻止原任务发布，明确空源清单、源移除和新地址仍须生效；连续 PlaybackInfo 先清空、再省略源字段时，直接详情和父页候选都不能恢复旧地址。当前条目或父页详情刷新尚未响应时，较新源清空须立即阻止旧准备发布，不能靠详情响应或后续进度补取消，同时核对详情响应前不提交新准备。直接详情及列表补字段均须拒绝归属冲突、无限流或不可播放的旧源，覆盖新源省略 ItemID 的情况，并以较新合法地址仍可使用为正例；明确多版本选择、权限拒绝、变更后的源和实际 UA 关联仍需保留原保护。沿用有界资料关联；普通候选保留两次／条件第三次 HTTP 额度，Emby 剧集／季详情候选共用七次上限，不为晚响应重置预算，不新增冷源 PlaybackInfo。扩充现有行为用例，运行 Emby 适配器与共享 playback 包的完整普通测试、race 和 vet；未改动的飞牛无需重复验证。

列表证据回归须在后台首项查询在途时插入较新分页，仍选择查询确认的首个未看集并补入同条目新资料；较新可信起点仍可替换候选。过期 NextUp 与新 Resume 省略源字段组合时须补查地址；季页收到明确限定另一季的空结果须保留原候选和在途发布。首次 Episodes 查询在途且尚无首集记录时，较新 Seasons 的已看状态也须阻止旧结果取链，并重新选择当前未看季；既要覆盖没有分集缓存，也要覆盖缓存首项缺季号、旧查询先被失效序号拒绝的情况，季状态不变时继续保留原查询。明确打开的季已看时停止首集准备。自然季详情较新地标记已看时，旧分集缓存、首集查询及签名阶段均不得继续发布；显式 Resume／NextUp 仍可取链。剧集根分集首项省略季号但提供 SeasonId 时，新季观看资料仍须撤销旧从未观看证明，先查询当前 Resume。季通用 Items 的 ParentId 大小写及同值别名组合均应零查询复用已知完整首项。首集签名期间 Seasons 将已选季标记已看或换首季时，旧发布须被阻止，新准备使用当前选集证据；不变、分页缺项、季别名和明确 NextUp 继续保留，迟到的旧 Seasons 不得撤销较新首项证据。季归属核验换源后，仍可在七次额度内补地址；共享协调器同时覆盖重复 `FinalMetadataGET`、第八次拒绝和一次累计重试。

资料时效与观看状态回归覆盖父页刷新后直接播放：明确队列中的目标资料超过 60 秒时须查询新地址，仍在窗口内时保留复用。新 Episodes、Resume 或 PlaybackInfo 省略地址时也不能回填过期候选的 URL；隔离后台补查后，须断言新响应确实已被观察，再检查自然资料合并结果，并保留窗口内补齐的正例。播放及停止后，省略 UserData 和源字段的新完整 Episodes 仍可补源，但不得从旧成员或详情恢复从未观看证明；迟到旧列表、旧详情也不能回填旧观看状态，未发生失效的资料保留复用对照。Episodes 先于较新已看 Seasons、最后才打开剧集详情时，须先查询续播／待播并按新季状态选择；季别名适用同一规则，较新 Episodes、其他剧集和明确 NextUp 不被旧季信息覆盖。首集签名期间收到自定义排序或降序 Seasons，明确已看状态须阻止旧发布；状态未变时保留原任务，不能把这些排序当作首项证据。`Seasons?IsPlayed=true` 同样保留明确观看资料用于撤销旧准备，不提供未看起点。较新自然 Seasons／Episodes 起点先于后台查询返回且省略 UserData 或同源 Path 时，迟到查询须补齐同条目资料，保留新列表的成员与顺序，并避免额外单集 GET。首集补源后明确已看须跳过，显式 Resume／NextUp（包括补查期间到达的同项候选）仍使用原有资格。

首集普通详情补查与较新 PlaybackInfo 交错时，须覆盖详情明确已看而 PlaybackInfo 未带 UserData 的情况，仍跳过首集兜底；明确未看、较新自然观看状态和显式 Resume／NextUp 保留对应资格。播放开始／停止后的完整无过滤 Seasons 须保留季存在性与原有效期：只有特别篇的场景继续只查询 Resume、NextUp 和 Episodes，过滤、分页及过期季列表不能提供同样证明。

新增失效回归须覆盖 NextUp 缓存后该单集详情返回 403，再打开父页时不得零复核使用旧 URL；同条目旧列表或 PlaybackInfo 在途、其他范围保留，以及更新授权恢复复用都要验证；拒绝后更晚的同条目 PlaybackInfo 可以恢复，其他条目的在途 PlaybackInfo 不受误伤。顶层 HTTP Path 已开始准备后，明确替换为有源 ID、无地址的清单须阻止旧 Publish，并允许原额度补查；同源 ID 省略地址保持原任务。控制 UA/client 变化后，省略源字段不能继承旧身份顶层 Path，新合法地址仍可使用。并发发起全局 Resume、NextUp，再由较新后台 Resume 确定 A，旧 Resume 返回同 A 后，较旧 NextUp 的 B 不能替换 A；同父页选集序号单调，其他父页仍可独立选集。

待播回归还须先发起新的 Resume 列表请求，再让旧候选的补源 GET 先完成：列表随后返回空或改选时，旧候选不能发布；同候选刷新仍保留较新补源结果。列表先于详情时，覆盖 Resume 旧地址、NextUp 明确空源、Resume 省略源字段的交替响应，不能零补查恢复旧地址；也覆盖同条目改由全局列表返回并随后变空的情况，保留单纯省略源字段的兼容正例。同类 Resume 和 NextUp 分别验证限定范围候选后收到全局空结果，完整地址仍零补查复用。

补查资料回归须覆盖自然 PlaybackInfo 先发起、后发起的补查失败、自然请求再成功的顺序，最终仍采用自然响应的新选源。同样覆盖普通补查成功但省略全部源字段的情况，较早发起的自然 PlaybackInfo 仍须保留明确选源；季归属核验返回同源 ID、缺少地址时，应在原三次额度内使用已知地址，不能新增补地址请求。普通详情和季归属补查取得新地址后，刷新同源但省略地址的列表、离开父页再返回，均不得恢复旧地址或撤销新地址的有效准备；补查在途时收到省略地址的新列表，也不能把继承的旧地址当作更新的明确证据。保留新地址、明确空源和源成员变更的对照。自然 Episodes 的明确权限拒绝须覆盖列表先于详情、父页或直接单集的旧准备正在执行，以及后台候选查询尚未返回三种情况，断言旧地址不能取链／发布，并验证更新授权恢复与其他候选保留；Episodes 资料本身不得成为待播选集依据。

并发回归先挂起后台 Resume 或普通详情补查，再送达较新的自然候选／PlaybackInfo，核对最终准备的条目及地址，不能只检查取消标志。列表先于详情时，全局列表对同条目的明确权限拒绝须阻止复用旧授权，也覆盖后台 Resume／NextUp 在途时收到拒绝的情况。季页多项列表的首项缺少季关系时，须先验证首项；首项未列入本季时可使用后续已确认项，但本次核验对后项的新权限和源清单不能被旧资料覆盖。

用假时钟和本地 transport 验证 2 秒详情防抖、15 秒候选保留、10 秒执行、10 秒账号间隔及一条 32 项队列／256 复合状态。两个已确认不同账号可同时执行，同账号、别名或未知账号不能并行；绑定账号后复核，繁忙账号不占其他账号名额。飞牛缺列表补查须覆盖共享队列满时首次提交被拒绝，排空后新的合格进度仍可补查并签名，且后续进度不再补查。取消、接手、关闭和 Stop 必须排空两作业，无晚发布或泄漏。覆盖动态窗口的短片、60／90／120 分钟和超长内容边界，所有并发／压力输入仅使用替身。

元数据默认最多两次实际 HTTP；普通第三次拒绝，只有前两次均成功且无失败重试、明确最后一层普通资料的 `FinalMetadataGET` 正例可达到三次，无第四次、无第三次 PlaybackInfo／失败连试。安全 GET 的唯一 400ms 退避重试占默认额度，PlaybackInfo 不重试；取消、超时或新信号不重置额度。签名每轮一次，30 秒后只因新合格信号允许唯一重入，不得因心跳重置预算。飞牛缺自然分集列表时，补查成功后的瞬时签名失败同样须保留第二次机会；核对冷却前、新信号缺失、候选已撤销或首次有效期已过时不重试，冷却后合格进度可重试且不再补查，第三次签名被拒绝。协调器须覆盖重试因同账号繁忙而排队时收到重复候选，原执行回调及已解析资料不被替换，第二次签名仍能执行。特别验证 `NewPlaybackClient` 在错误下只有一次 SDK 出站，普通客户端默认重试和多端副本原有重试保持。

按入口分别验证电影／单集／剧集／季／特别篇、续播优先、跨季、明确 part、末段和多版本反例；当前用户／权限／源／UA 不可跨用。自然详情／PlaybackInfo 等资料相隔 15–60 秒仍可关联，超过 60 秒、旧详情及乱序选源须拒绝；资料齐全不等待 60 秒，不占作业等待响应，不增加 SQL 或网盘请求。缺媒体信息冷源不主动 PlaybackInfo 或提取，完整 Emby 源必要补查最多一次；响应覆盖 200 HTML、错误 schema、gzip 损坏和解压超限。飞牛原生三类 ID、裸 record 和可靠响应关联分别验证，不能以兼容接口通过代替原生支持。

飞牛兼容与原生详情须验证：同项最新 401／403 撤销防抖中和已执行的详情准备，旧自然补源不能恢复；迟到拒绝不取消更新的成功详情，其他设备不受影响。同项新成功详情跨越 60 秒后仍可获得新机会；签名失败后至少 30 秒的新合格详情可按原额度重入，重复详情不重置防抖或增加重试次数。自然 Episodes 更新须覆盖锚点消失、锚点成为末项、空／单项及不能证明同季后继；可靠新列表立即取消旧后继，后续 Progress 同样不能沿用旧关系，旧响应不取消较新的有效准备。核对实际补查、签名和发布次数，并保留有效详情及同季后继正例；当前会话的可靠队列早于 60 秒仍能使用，避免长内容退化。

飞牛详情与自然 PlaybackInfo 须分别覆盖唯一源变成未选定多源，核对防抖中、准备中及签名中的旧详情取消，仍保留明确选源及缺少源字段的补齐正例。剧集／季的唯一续播项变为空、多项或另一集，以及同一集的来源变化／变歧义时须撤销旧详情，迟到／无关列表及单集详情不受误伤。覆盖父页所选单集的自然 PlaybackInfo、列表与来源响应乱序、列表仅缺源字段和同父页刷新；父页刷新不能盖过更新的单集选源。兼容 Progress 的暂停／转码报告在上游响应悬挂时就应取消后继，迟到旧条目／源／明确会话报告不能推进当前播放顺序或干扰新流的实际 UA；缺省可选字段仍按现有规则核对。全部经真实 handler，断言签名、发布次数和请求体原样转发，不能靠下一次进度掩盖漏取消。

飞牛缺少自然分集列表时，用 `TestPreloadMissingQueue*`、`TestPreloadQueriedNext*` 核对限定同用户／剧／季的一页补查、当前锚点、严格索引顺序、缺源最终 GET、总预算和重复进度单次提交；满 64 项即跳过，即使 `TotalRecordCount` 等于页长。已观察空／末集／歧义列表不补查；分别在 Playing 前后插入其他剧集列表，原负证据仍须保留，仅有其他剧集历史时仍允许首次补查。查询或签名期间的暂停／停止／切源／权限／新详情及自然列表须阻止旧发布，迟到补查不能覆盖自然列表。实机使用独立剧集分别验证缺列表、末集与暂停／停止，并记录真实查询次数。STRM 的三种成对引号在兼容与原生入口分别验证；错配、嵌套、不同 URL 和多行原生 URL 保持回退，签名字符不变，不放松路径与身份核对。

原生详情另覆盖 HTTP 200 的 `can_play=0`、非空 `play_error`：最新明确拒绝清除旧关联，撤销等待中及已签名但未发布的任务；迟到拒绝不伤更新的成功详情或独立播放后继。兼容停止报告覆盖自动连播后的旧条目、同项旧源／旧会话及其拒绝响应，确认新播放关联、实际 UA 与后续合格 Progress 仍有效；匹配的停止须正常清理，省略可选字段及取流先于开始报告的正常顺序仍可处理。另覆盖当前集已开始但取流仍在途时的旧停止，确保它不推进播放顺序，而匹配的停止仍能阻止迟到旧流恢复资料。核对上游响应字节与状态不变。

原生网页后台补源须用真实 Cookie／裸 Authorization 对照兼容接口所需客户端描述，最终正例不能由测试桥手工补头；冲突／重复凭据拒绝，authx 不进入后台 GET。季页辅助父 GET 在 play/info 之前、途中和之后均保留原季候选，基于已成功父子关系、请求顺序、完整 UA 和同 Host 的 HTTP(S) 当前季页 Referer；HTTPS 在外层终止的 HTTP 入站仍有正例，非 HTTP(S) Referer、真正返回 TV 页、其他父项／Host、最新拒绝及旧辅助响应分别回归。play/info 缺 `video_guid` 仍可用，字段存在但非法或缺文件／逻辑 GUID 仍拒绝。真实媒体文件与当前代码补查复验只证明观察及补源，签名替身不能计为真实网盘端到端通过。

兼容缺省 `PlaySessionId` 正例必须先有当前代次的成功真实取流、准确 item 和唯一源；覆盖开始先于流、流先于开始、缺省报告在明确会话内的情况。实际流明确为 A 会话时，不能用于确认 B 开始；实际 B 流先于 B 开始、开始缺少会话而实际流已确认会话均须保留正例，并核对重复／非法取流会话参数。无取流、旧源／旧会话、无暂停证据、新代次沿用旧 UA、旧流迟到和慢 Playing 期间先到 Progress 均不得发后继签名；同一明确会话重复 Playing 保持代次。通过真实 handler 核对 Playing 请求体只读一次、原样转发及错误回放，不能只靠人工设置 GetBody。

Emby 也须经真实 middleware 验证取流请求的明确会话：A 流后 B 开始不得使用 A 的 UA 准备后继，B 流先于 B 开始及迟到 A 停止仍可用 B。保留省略会话、同值重复及 opaque 非 UUID 会话正例；冲突、空值、非法或超限会话只跳过观察，原查询和响应字节保持。飞牛同会话重复 Playing 分别在后继排队、补资料和签名中回归，随后多次 Progress 不重置任务或导致永久失效；同会话 Range 交错仍保留候选，切源（含相同源 ID 的路径变化）、会话变化、无会话重启、明确暂停、转码和资格失效仍撤销。暂停或转码开始不等待下一次 Progress 即取消，并在上游响应仍悬挂时验证入口已撤销；最新资料多源无法选定时也撤销，签名中候选须核对 Publish 被拒。普通播放鉴权 GET 与后台元数据分开计数，不把门闩或计数 fixture 失败记成产品复现。

Emby 停止报告分别覆盖自动切集、同项换源、同源换会话及 401／403：更新播放顺序前和响应处理时均须校验关联，旧报告不能取消新后继；新流仍在途时不得推进播放序号，成功后仍须记录本次实际 UA 并响应合格后继进度。保留匹配停止、可选字段省略、取流先于开始报告、当前播放未知时的旧流阻断正例；停止开始后才建立新播放的乱序响应也须保护。检查有界请求体观察和异常输入原样转发，禁止新增锁内读取或无界等待。

飞牛同源 Range 与正常 Progress 交错须与串行顺序对照，两者均使用本次已确认实际 UA 准备后继；覆盖可选会话省略、完整 UA 版本变化、源路径变化及迟到流，不能只比较源 ID。Emby 须在原流程读完匹配暂停／停止正文、上游响应仍悬挂时验证排队或在途后继已撤销，旧签名 Publish 被拒；旧条目／源／会话、未读完／错误／超限正文不误伤，暂停后正常恢复仍可准备后继。通过真实 handler／middleware 核对签名次数和原转发字节，不用响应结束或额外一次进度掩盖竞争。

本轮播放关联与来源撤销回归应另外覆盖：Emby 未暂停的旧条目／源／明确会话 Progress 在更新播放序号前被排除，正在签名的新后继和在途新流实际 UA 不受影响；飞牛 PlaybackInfo 同时包含 STRM 与本地视频时保留完整多源歧义，明确选源仍有效；可靠 Episodes 中同一后继 ID 的路径改变或单源变多源时取消旧发布，并允许后续进度使用新来源，缺源字段仍保留原有补查。原来源在歧义解除后重新获可靠确认时，核对新准备机会被接纳、旧发布被拒，且仍受原账号间隔限制；重复同源列表不重置机会。断言必须发生在旧签名／上游响应释放前，不能用后续取消掩盖旧缓存已发布。

UA 用有界内存和真实播放观察验证：首次、重启、映射过期或控制端 A 更新为 A2 时，详情以本次合法 UA 准备；可靠 A→B 后后续 A 详情可用 B，实际改用 C 时必须查 C 的原缓存、命中则不新增签名、miss 才正常取链，成功后更新为 A→C。控制 UA 大小写、空格和版本完整比较；映射跨认证／设备／实例／模式隔离，72 小时闲置过期、活跃续期、满容量淘汰，generation／实例清理后不可复活。确认映射寿命不延长短期资料。下一项使用当前会话实际 UA；飞牛明确响应 UA 可与控制 UA 不同，但缺可靠关联不学习，不能靠外部播放器名单推断。115 签名与媒体 UA 完全一致，不跨 UA 试播或复用；计量预测失配带来的额外预热和原副本等待，固定代理 UA 保持。映射更新及版本失配只输出必要 Debug，不转储完整 UA、链接或凭据。

版本边界须覆盖自然 PI／play-info／Episodes 在没有新详情时采用本次 UA、旧控制资料慢响应跨新版本详情返回，以及旧 stream 跨新版本资料返回。会话 UA 须覆盖真实 B 取流后控制端 A 开始／进度仍用 B、同源取流先于 SessionId，以及换 item／源／明确新会话而没有新成功取流时不复用旧 UA。

覆盖普通播放早于防抖、准备中、同键签名中和缓存成功后的顺序；未签名不人为等待，已签名至多等待本轮剩余预算，失败回原 miss，后台不追加重试。关开关、账号提交／失效、Emby／飞牛切换、恢复维护和退出取消旧工作，不晚发布、无预留或 goroutine 泄漏；设置保存失败运行态不变。并发测试配合 race 核对复合快照和取消，受控阻塞 SQL、transport 及 logger 验证设置快读不等持久化、队列／槽位／发布锁不跨 I/O；counting logger 核对无逐心跳 SQL／写入。各日志等级、100 次重复事件、冷却去重、敏感哨兵和阻塞 writer 证明日志不泄漏完整链接、不误报播放失败，也不延长共享锁占用。

日志断言以 [日志契约](../operations/configuration.md#日志行为与脱敏) 为准：INFO 成功不含任务／账号／尝试或未知零码，说明真实入口、触发及最终目标；DEBUG 包含确切安全原因，HTTP／业务码仅输出已知且正确标注来源的值。电影、单集、剧集／季页待播集及后继分段分别核对，目标名称缺失、控制字符、超长、含裸 Token／authx 等签名键值或带敏感 URL 时净化或安全回退且不影响签名。每次跳过只输出一次结果，保留冷却去重与阻塞 logger 的锁外检查；日志不增加 SQL／网络／文件读取，普通播放原有日志保持原契约。

同步目录来源修改／删除提交后，同时覆盖 Emby 与飞牛的等待中、准备中及签名中旧作业；播放设置 Generation 未变化也必须撤销，旧任务无法发布。失败提交和幂等重放不误撤销，来源清单重建失败不能放过飞牛旧签名。取消不重置账号间隔、风控冷却或候选尝试次数；后续合法的新候选仍可正常进入队列。

配置前缀与生命周期测试覆盖 Emby 已配置全局／目录路径前缀、多个／重叠前缀和原查询保留，Resolve 与 Account 均无热路径 SQL。QMediaSync 自有规范化继续拒绝非法路径和参数；不同 origin 或非 QMediaSync 端点的合法 HTTP(S) 源进入通用第三方流程，编码路径与重复参数不会因此被拒绝。用户信息、fragment、非法地址及试图绕过自有校验的输入分别回归；模式代际变化、失败／过旧快照和来源通知后才运行的旧 resolver 不能签名或补查。

后端运行以下包的普通测试和 vet，受影响的并发路径另运行 race；SQLite 和隔离 `QMS_TEST_POSTGRES_DSN` 验证新库／69→70、失败回滚重跑、字段省略／null／显式 0、旧逻辑 67–69／旧格式 66–69 适配及 70 往返，未知 shape 继续拒绝。未设置 DSN 的 skip 不算 PostgreSQL 通过。

```sh
cd backend
go test . ./internal/app ./internal/playback ./internal/controllers ./internal/models ./internal/requests ./internal/backup ./internal/strm/config ./internal/fnosproxy ./internal/v115/openapi ./internal/baidupan ./internal/emby302/...
go test -race . ./internal/app ./internal/playback ./internal/controllers ./internal/models ./internal/backup ./internal/strm/config ./internal/fnosproxy ./internal/v115/openapi ./internal/baidupan ./internal/emby302/service/emby
go vet . ./internal/app ./internal/playback ./internal/controllers ./internal/models ./internal/requests ./internal/backup ./internal/strm/config ./internal/fnosproxy ./internal/v115/openapi ./internal/baidupan ./internal/emby302/...
go test -tags=integration ./internal/models ./internal/backup ./internal/db
```

前端用 Vitest 验证默认值／合法包络、保存失败、窄屏和键盘、飞牛跳转、同步目录不出现覆盖项，保留多端与本地代理相邻；运行类型检查、改动文件 lint／格式检查、构建和 `check:build`。用户文案说明收益、开启位置及支持范围，不展示内部配额或承诺所有客户端有效。

真实客户端矩阵分别记录 Emby 网页／App、飞牛原生／兼容和实际版本，未观测入口单列。性能计时分别报告链接就绪、代理响应、媒体首字节和播放器首帧；本地延迟替身每条件至少 30 次，报告 p50／p95、样本和失败数。真实网盘仅少量串行正常请求并拉开间隔，遇风控、授权或超时停止，不为凑统计压测或造副本；少量真实签名样本不能宣称新开关、同时多端或首帧提速。测试会话、临时媒体与凭据验证后清理，正常缓存和服务日志不整库回滚。

Emby 首集与资料复用回归按实际 HTTP 和最终选中源断言：普通剧集无资料时 Resume → NextUp → Seasons → Episodes 通常四次，普通季三次；只有特别篇且需无过滤季列表证明时五次。覆盖完整自然资料零补查、成功空结果复用、正片已看完不能冒充只有特别篇、缺第 1 季／第 1 集、别名季 ID、跨剧拒绝，以及分页／排序／过滤不具备选集证据的反例。季页的系列级候选经成功归属核验排除、且原列表已无剩余可选候选时，继续首集回退；覆盖缓存首集和补查首集，确认原列表的已确认本季后项仍优先，仍有较早的归属未知项时保持原有停止规则。核验授权／限流／网络失败、格式错误或明确拒绝不得触发回退。后继复用保留显式 nextID、可信连续锚点、跨季补查与同一普通详情不重复 GET；迟到响应、源清空、权限拒绝和观看状态变化仍须撤销旧准备。七次候选覆盖第七次／第八次边界、第二轮继承、全流程一次安全 GET 重试和取消；普通候选原额度仍须通过。测试只维护长期行为契约，不把临时调查、简单格式或重构步骤固定成断言。

缓存命中日志通过正式返回分支验证：Emby 第三方直链与外层媒体流跳转、飞牛兼容跳转与原生响应改写。断言缓存确实被采用、取消／停止／下载等非流／未改写不误报、原生多个质量只记录一次，且不新增解析请求或重复现有 115／百度日志；不单独测试短辅助函数的格式。完成本轮改动后运行 Emby、共享 playback、响应 cache 和飞牛包的完整普通测试、race 与 vet，helpers 运行相关文件名提取回归。实机验收另外记录服务版本、候选 ID、每个新增元数据请求和观看状态前后对照；只替代网盘签名的实机测试不能称为真实播放或首帧提速验证。

## 双端媒体库验证

媒体库变更先验证共享客户端与固定入口，再验证 SQLite／PostgreSQL 共表隔离、迁移恢复和生命周期。覆盖相同 item/library ID、不同连接及 ServerID 的索引、版本、状态、缓存、刷新、收件和提取；一端失败、关闭或运行缓慢不能改写另一端。旧删除证据、整数关联、NULL、序列与终态仍按原保护执行，不能因产品适配放宽授权。

Jellyfin STRM 兼容回归覆盖正常 HTTP 来源零补读、管理列表与用户详情差异、受管本地 STRM 来源恢复、路径或账号冲突不误绑定，以及隐藏分段通过当前主项关系解析媒体库。目录回归同时验证受管 Movie 不经刮削也能取得有效目录资格、根与共享存活成员保护，并分别实测电影／整季／整剧的最终网盘目录缺失；文件模式成功不能替代目录模式验收。合集按 `CollectionType=boxsets` 从两端共用入口排除，Jellyfin Playlists 按原生类型排除，同名普通库保留；Series／Season 新增跳过不影响删除处理。双端日志回归覆盖原生季号字段差异、特殊季 S00、本次冻结资料补缺和冲突回退、名称与 ItemId 位置、同步／删除动作结果，以及未授权处理不误报网盘已删除。

下载重试回归须证明调度阶段不访问远端，另一端提取和普通下载仍能入队；原身份、权限与旧 URL 的拒绝在执行入口验证，关闭端不消耗重试。页面交互须覆盖保存已返回应用警告后，状态请求迟到失败和后续恢复均不覆盖保存结果。不用源码函数名、注释文案或组件源码顺序代替这些行为断言。

下载队列的空闲重试还须覆盖一次临时数据库错误后的连续调度：恢复后普通下载及两端提取均可入队，已达上限和关闭端的失败任务不被重试；成功且无可重试任务时，同一空闲周期不重复扫描。SQLite 回归与隔离 PostgreSQL 验证共用行为断言，并运行定向 race。

受管 STRM 来源与离线刷新入队的局部修复可在 `backend/` 定向运行以下回归，并以相同选择运行 `-race`。删除测试应通过完整 worker 确认：未入索引的新 GUID 存活条目，其已确认受管的 STRM 暂不可读时不调用 provider；恢复后按共享或独立来源判断，不误阻止正常 HTTP 来源。完整同步测试应从下游提交入口确认两端 item／library 目标在 503 时保留原 ServerID 入库，恢复后执行；实例变更、缺少原身份或索引已属另一实例仍受保护。已有收尾恢复／公平性测试应使用真实入队失败或既有提交钩子，不能继续把远端 503 当作已冻结目标的入队失败。

存活清单的受管 STRM 不可读用例应断言在清单阶段核验失败；可读文件与原生 HTTP 用例继续验证来源恢复和目录共享保护。连接切换的 HTTP 夹具须允许重复身份查询，进入信号只发送一次；最终断言旧任务因版本失效进入重试，不能仅以状态非成功掩盖夹具 panic 或请求失败。

```bash
go test ./internal/emby -run '^TestJellyfinDeletionRetainsUnresolvedManagedLiveSource$' -count=1
go test ./internal/syncstrm -run '^TestFullSyncDownstreamRetainsOfflineRefresh$' -count=1
```

仅修改配置读取错误传播或刷新停止边界时，可在 `backend/` 定向运行下列回归，并用同一选择加 `-race` 检查并发。配置错误必须传回重试入口，恢复后空闲队列能继续调度；未配置、关闭或连接不完整仍跳过。停止刷新时，当前任务收尾后不再发起下一条请求，剩余待办在协调器重新启动后可继续执行。

```bash
go test ./internal/models -run '^Test(DownloadQueueRetriesAfterConfigReadError|DownloadRetryPropagatesConfigReadError|DownloadRetryKeepsUnconfiguredAndDisabledSourcesPaused|MediaLibraryRefreshStopRetainsRemainingBatch)$' -count=1
```

刷新提交的配置错误应从持久收尾入口验证：一次配置查询失败后保留该端原目标，健康端可入队；重载并恢复查询后只提交剩余目标，已成功端防抖时间不变。未配置、明确关闭或连接不完整仍跳过。以下回归也用同一选择运行 `-race`。

```bash
go test ./internal/models -run '^TestMediaLibraryRefreshSubmissionSkipsUnavailableConfig$' -count=1
go test ./internal/syncstrm -run '^TestStrmRefreshConfigReadFailureRetainsTargets$' -count=1
```

```bash
cd backend
go test -p 1 . ./internal/app ./internal/medialibrary/client ./internal/emby ./internal/models ./internal/controllers ./internal/requests ./internal/synccron ./internal/syncstrm ./internal/backup ./internal/fnosproxy ./internal/emby302/...
go test -p 1 -race ./internal/medialibrary/client ./internal/emby ./internal/models ./internal/controllers ./internal/synccron ./internal/backup
go vet -p 1 . ./internal/app ./internal/medialibrary/client ./internal/emby ./internal/models ./internal/controllers ./internal/requests ./internal/synccron ./internal/syncstrm ./internal/backup
go test -p 1 -tags=integration ./internal/models ./internal/backup ./internal/db
```

PostgreSQL integration 必须提供 `QMS_TEST_POSTGRES_DSN`，在随机临时 schema 内验证；没有 DSN 的跳过不能算 PostgreSQL 通过。恢复验证包括当前 schema 两端显式零值、旧 Emby 启用／通知回填和 Jellyfin 默认关闭、完整／部分归档、身份冲突回滚以及修复真实复合索引。

前端回归使用实际的新入口和轮询测试：

```bash
cd frontend
pnpm exec vitest run test/components/AppMediaLibrarySettings.test.ts test/composables/useMediaLibrarySyncStatus.test.ts test/components/AppEmbySettings.errors.test.ts test/components/AppEmbySettings.path-mappings.test.ts test/components/AppFnosProxySettings.test.ts
pnpm run test
pnpm run lint
pnpm run build
pnpm run check:build
```

实际浏览器验证生产构建的三标签深链／旧路径、独立草稿、隐藏时保存与迟到响应、关闭保留设置、应用警告与回读失败，以及桌面和窄屏按钮可达。媒体操作还须运行当前 QMediaSync 与真实 Emby、Jellyfin 两个目标版本的完整业务闭环：配置→全量／Cron／Webhook 索引→本端刷新→提取→渠道通知→授权删除→重启恢复。记录真实 ServerID、服务／插件版本、HTTP 与最终条目／队列／消息／文件效果，插件样例和孤立上游 API 实验不能替代当前产品验收，也不能据此宣称所有历史版本均兼容。

实机分页须实际触发第二页并记录 `StartIndex`／`Limit`，核对无重复及完整条目、版本／分段成员；小于单页上限的总数不能证明分页。增量须先正常同步建立非零保存游标，再产生远端变化，核对实际请求的 `MinDateLastSaved`、本地结果及成功水位；保留 600 秒重叠语义，不把空游标读取当作已有水位上的增量验证。

已有 NFO 更新须证明本次确实创建并完成复制任务，记录实际生效的同步配置、文件时间、原生 `DateLastSaved`、刷新参数及服务端完成证据，再独立核对确切字段值。没有创建任务或只收到刷新 HTTP 成功均不足以关闭验收；短间隔及不替换模式的限制按实际条件记录，既不能承诺立即覆盖，也不能预设服务端必须保留旧值。一次性夹具通过正常入口加载配置时，应核对持久设置，不能假定构造函数传入值就是执行值。

最终浏览器记录须匹配当前生产构建的 `index.html` 与相关资源指纹；旧构建通过不替代修改后的页面验证。报告区分真实认证／配置提交回读、故障注入、HTTP／provider 替身和真实媒体服务器；分轮补验可以复用已通过步骤，但须保留原失败及每轮准确范围，不将合并结果写成整条命令一次成功。

## Windows 本地路径兼容验证

账本路径保存格式由 [`sync_files` 字段契约](../reference/database-schema.md#sync_files)定义。在 `backend/` 执行以下长期保存回归，原生 Windows 和 POSIX 均需运行：

```bash
go test -p 1 ./internal/models -run '^(TestSaveSyncFilePositionLocalPathFormat|TestSameSyncFilePosition|TestSyncPositionCache|TestEmbyLocalDirectoryReusesEvidenceAfterPathFormatting|TestEmbyFrozenMatchesLedgerKeepsIdentityChecks|TestEmbyDeleteProviderCacheTracksSavedPositions)$' -count=1 -v
go test -p 1 ./internal/syncstrm -run '^TestResolveLatest115StrmOwner$' -count=1 -v
go test -p 1 ./internal/syncstrm -run '^(TestSyncLedger|TestSyncExclusions|TestStrmGenerationServiceGenerateUpsertsSyncFileAndProcessesStrm|TestStrmGenerationServiceGenerateSkipsRefreshWhenStrmUnchanged|TestCleanupOldGeneratedStrm|TestStrmGenerationServiceCleansOldStrmAfterRemotePathChanges|TestStrmGenerationServiceKeepsNewStrmWhenOldPathCleanupFails)' -count=1 -v
go test -p 1 ./internal/medialibrary/client -run '^TestFindItemByPathUsesPathQuery$' -count=1
go test -p 1 ./internal/backup -run '^(TestLogicalBackupPreservesDatabaseValues|TestRestorePreservesDatabaseZeroNullAndHiddenValues)$' -count=1
go vet -p 1 ./internal/models ./internal/syncstrm
```

`TestSaveSyncFilePositionLocalPathFormat` 与 `TestSyncLedgerLocalPathFormat` 通过真实 SQLite 入口保存并读回，覆盖新增和实际改名、原生／正斜杠／实际重复及混合分隔符、UNC、旧原生及重复拼写正常重存后统一、保留字段及保护行；同时核对纯格式更新真正落库、位置缓存保留旧逻辑副本且不失效。Windows 保存用例只使用字符串和临时数据库，无需实际盘符、NAS、管理员权限或网盘连接。特殊命名空间只验证整值保留，不据此声称设备或长路径读写通过；POSIX 核对反斜杠名称及重复 `/` 原值。复用既有批次、回滚、内容更新、生成与清理回归，不新增路径准入测试框架或性能基准。

`TestSyncPositionCacheReusesSeparatorOnlySave` 在原生 Windows 验证格式重存后暖缓存中的旧原生路径仍保护同一实际目录。`TestSameSyncFilePosition` 验证真实位置、账号、来源、根或远端变化仍不等价，大小写和点组件不折叠。`TestEmbyLocalDirectoryReusesEvidenceAfterPathFormatting` 通过真实快照与 SQLite 验证缺少根资料时仍能复用目录祖先，摘要变化后不可复用，冻结 JSON 不变且零网盘请求；`TestEmbyFrozenMatchesLedgerKeepsIdentityChecks` 保护其余身份字段。`TestEmbyDeleteProviderCacheTracksSavedPositions` 核对格式保存后继续复用已有清单，真实移动后重新请求。符号链接解析、并发构建及等待后版本核验继续复用既有 `TestSyncPositionCache*`，缺少权限或 DSN 的跳过明确记录。

`TestResolveLatest115StrmOwner` 覆盖未重存的旧原生历史账本仍能发现冲突、较旧视频不能接管、最新视频仍可写入，以及无冲突时零目录请求；POSIX 另核对反斜杠名称不会被合并。临时 overlay 可定位 Windows 字符串分支的回归，但不能替代原生 Windows 执行。

有隔离的 `QMS_TEST_POSTGRES_DSN` 时复用 models 位置缓存与带 `integration` 标签的 `TestSyncLedgerPostgresSerializesBeforeSourceRows`，分别核对按保存规则确定的落库路径和扫描缓存的原始路径，不能要求两者在 Windows 上逐字相等。未设置导致的跳过不计 PostgreSQL 通过。保存改动不增加查询或外部 I/O；测试不替代实际运行性能测量。Windows 特有分支必须在原生 Windows 执行，交叉编译只证明能够构建。

以下长期回归使用临时目录、SQLite 与本地文件，分别保护生成成果、季海报授权、媒体来源恢复和飞牛定位顺序。在 `backend/` 执行：

```bash
go test -p 1 ./internal/syncstrm -run '^(TestCleanupOldGeneratedStrm|TestStrmGenerationServiceCleansOldStrmAfterRemotePathChanges|TestStrmGenerationServiceKeepsNewStrmWhenOldPathCleanupFails)$' -count=1 -v
go test -p 1 ./internal/models -run '^(TestEmbyPathMapping.*|TestNormalizeEmbyPathMappings|TestInferEmbyPathMapping.*|TestEmbySeasonPosterPathRepresentationsReachPlan|TestJellyfinManagedSTRMPathRepresentations|TestEmbySnapshotLocalPathDisambiguation|TestEmbySnapshotWindowsMixedSeparatorDisambiguation|TestJellyfinManagedSTRMSourceRecovery|TestJellyfinManagedSTRMRecoveryFailurePreservesBoundSnapshot)$' -count=1 -v
go test -p 1 ./internal/fnosproxy -run '^(TestSTRMWindowsPathFallbackOrder|TestSTRMWindowsRootsValidateBeforeClean|TestSTRMMappingPrecedenceAndCacheFileInvalidation|TestSTRMAutomaticIdentityRequiresUniqueEvidence)$' -count=1 -v
```

Windows 用例须在原生 Windows 实际运行；Linux 上跳过或 Windows 交叉编译成功不算平台验收。默认 NTFS 验证文件名、父目录仅变大小写时新成果仍在，真实移动仍清旧；大小写敏感目录另作不同文件对照，不可用时记录未覆盖。季海报验证冻结、持久化与删除计划，并复跑实际存活成员保护。Jellyfin 覆盖直接、有限回退及显式映射查询，核对账号、对象和来源；飞牛覆盖旧身份成功优先、无候选后的补充定位、映射失败和其他终止失败不换位置。

POSIX 运行同组可执行用例、既有 `TestEmbyDirectoryScopedSeasonMetadata` 和受限读取回归，核对名称大小写、反斜杠与原有失败语义不被合并；该既有成员夹具含固定 POSIX 本地路径，Windows 成员保护由新的便携海报用例验证。Windows 链接拒绝另复用 `TestSTRMRestrictedRead`，需要创建链接权限；缺少权限须记录未验收。SQL 仍采用既有等值／IN 参数语法，既有 PostgreSQL 验证入口继续保留，不为分隔符修复增加 schema 或测试服务。真实云端删除、飞牛客户端播放、UNC 和同目标大小写 owner／锁别名问题，不能据本组本地回归宣称通过。

## Emby 本地资料与外部 STRM 验证

根链、来源快照和删除执行必须一起验证。普通回归覆盖 `syncstrm`、`emby`、`models`、`controllers`、`requests`、`backup`、`medialibrary/client` 及三个网盘客户端；相关并发执行 race 和 vet。低内存机器用 `GOMAXPROCS=2 GOMEMLIMIT=300MiB`、`-p 1` 串行运行，避免多个编译／链接进程挤占内存。

```bash
cd backend
go test -p 1 ./internal/syncstrm ./internal/emby ./internal/models ./internal/controllers ./internal/requests ./internal/backup ./internal/medialibrary/client ./internal/v115/openapi ./internal/baidupan ./internal/openlist . ./internal/app
go vet -p 1 ./internal/syncstrm ./internal/emby ./internal/models ./internal/controllers ./internal/requests ./internal/backup ./internal/medialibrary/client ./internal/v115/openapi ./internal/baidupan ./internal/openlist . ./internal/app
go test -p 1 -race ./internal/syncstrm ./internal/emby ./internal/models ./internal/backup
```

- `TestSTRMLocalEvidenceSurvivesReopenAndEmbySync` 用正常 115 HTTP 响应建立空库资料，完成后台账本后重开数据库，再验证 Emby 文件、目录、专属附件、季海报及联动删除；不能只预填根资料表代替正常 STRM 链路。
- `sync_pipeline*`、`TestEmbyLocalDirectory*` 和来源账号测试覆盖两次全量、增量、单条及 Webhook 的零网盘预采集，乱序／有界／取消／删除屏障、读取失败保旧、Windows／UNC 映射和不同账号的同码来源。`TestEmbySeasonPosterQueryUsesExactDirectory` 同时核对 SQL 目录条件及实际返回行数。
- `TestEmbySnapshotDecoupledPipeline*` 覆盖三个准备／三个提交 worker、24 个在途组、四组合批、尾批、复杂及已有成员屏障、重复 ID 等待、失败时收齐成功提交与取消退出；SQLite 继续验证单提交的非阻塞合批。`TestEmbySnapshotGroups*` 验证整批回滚、批大小边界和不同组成员互不误删。`TestEmbySnapshotOptimized*` 覆盖差量写、原始 URL、全量标记的 SQL NULL 保留、缺失／NULL 派生记录修复与全局条目身份；这些行为在证据未变化时也必须成立。`TestEmbyItemMembershipReusedItemMatchesJSON` 核对 SQLite 条目复用与持久 JSON 等价，`TestEmbySnapshotFinishAdvancesSuccessfulCursorMonotonically` 验证全量／增量成功和失败水位。
- 取消回归同时核对最初错误与成功提交计数；需要在事务取消后查询 SQLite 状态的夹具使用临时文件库，避免唯一连接被驱动丢弃后私有内存库消失。全量游标回归须区分未扫描、选库缺失和完整空库扫描，配置范围切换的合法游标重置不能混作全量推进结果。
- 自动 STRM 路径对应另覆盖已有文件绑定、115／百度／OpenList 的无文件记录外部候选、相同路径与不同前缀、POSIX／Windows／UNC、单个条目即可识别、错误来源／账号、候选冲突及符号链接边界。核对候选只在已知根中有界查找，普通绑定不增加网盘请求；提交与删除重验冻结依据，根／账号／手工配置变化不重定向旧通知，外部自动定位不增加整目录权限，原 STRM 仍在或根不可访问时阻止删除。`TestEmbyAutoSTRMDeletionAfterReopen` 与带 `integration` 标签的 `TestEmbyAutoSTRMPostgres` 共用重开后执行固定文件删除计划及根变化保留的用例；PostgreSQL 用例同时验证路径引用持久化。新引用还需覆盖旧引用兼容。
- 补查与执行使用真实 provider／SDK 和本地 HTTP 替身计数，区分详情、列表、删除与确认。完整身份不增加补查，已知 FileID 不走 downurl，同目录已取得的完整清单应复用；保留共享引用、来源隔离、过期与写后失效、部分成功及重启核验。
- `TestWebhookCleanupExternalAccountConflictIsolated`、`TestWebhookCleanupExternalLookupFailureKeepsRetryBudget` 和 `TestWebhookCleanupExternalGlobalFailureNeverSavesPartialPlan` 验证同条目多来源、账号冲突、临时补查恢复／四次耗尽、健康目标完成及重开不变；全局快照、未知影响范围和取消不能保存局部计划。`TestWebhookCleanupExternalRetryIsolatesConfirmedAccountConflict` 验证计划保存后账号删除／换主体仍能处理其他账号，并拒绝将任意 provider 或数据库错误降级为局部冲突；日志测试核对中文原因汇总与请求次数表述。
- 设置隔离 `QMS_TEST_POSTGRES_DSN` 后，以 `-tags=integration` 运行 `TestSyncRootEvidencePostgres`、`TestEmbySyncMigrationPostgres`、`TestEmbyExternalDeletionPostgresResume`、`TestEmbyCleanupPostgresPersistence`、`TestRestoreEmbySyncSchemaCompatibilityPostgres`、`TestRestoreLegacyRootEvidenceDependenciesPostgres` 和 `TestLogicalBackupRestoreCrossEngine`。冷库与并发删除屏障另有真实 PostgreSQL 入口 `TestSTRMLocalEvidenceSurvivesReopenAndEmbySyncPostgres`、`TestEmbySnapshotPipelineDeletionDuringParallelPreparationPreservesOldStatePostgres`，与普通 SQLite 用例共用场景；缺 DSN 的 skip 不算 PostgreSQL 通过。当前及旧版备份必须验证完整性、原子回滚、目标根资料不混用和无关部分恢复兼容。
- 文件名称索引另验证 SQLite／PostgreSQL 新库、67→68 升级、修复与恢复；建索引失败与前序 DDL、版本一并回滚，重开后可重试。保留长名称、重复名称、空值及原记录；目录身份查询继续拒绝同名替换和稳定 ID 移动，不因索引优化跳过提交期核验。
- `TestSQLiteEmbyLookup*` 和 `TestRestoreEmbyMediaLookupIndexes` 覆盖 SQLite 查询索引的独立建表、真实查询结果／计划、新库、修复及单表恢复；PostgreSQL 不创建 SQLite 专用索引。目录名称或多 ID 成员查询可以选择其他有效索引，不强制规划器使用某一个索引。
- SQLite 已迁移至 `modernc.org/sqlite v1.64.0`（封装于叶子包 `internal/db/sqlite`，默认启用 `_time_format=sqlite` 与 `_pragma=busy_timeout(5000)`，业务单连接另设 `busy_timeout(10000)` 并执行 `PRAGMA optimize=0x10002` 与每日 `PRAGMA optimize`）。v75 把 `idx_sync_files_directory_name` 调整为两列 `(sync_path_id, file_name)`，同时保留未执行 `ANALYZE` 的目录查询计划回归。
- PG 真实并发证明使用 `TestEmbySnapshotPipelineThreeCommitWorkersPostgresDML` 和 `TestEmbySnapshotOptimizedPostgres*`：前者从 `syncEmbyLibrary` 入口证明三个提交 worker 的真实 DML 可以同时在途，后者验证独立提交可前进、同一全局条目首次插入被串行化，以及删除同步根在写来源记录之前等待快照完成。这些并发回归及 STRM 冷启动／重开辅助使用生产的 `pgx` 驱动；局部模型夹具的四条连接不是生产默认值。
- `TestSyncLedgerPostgresSerializesBeforeSourceRows` 用真实差异页验证批量账本写入先等待索引保护，再修改目录与视频；位置变化和仅更新时间两种批次都必须成功提交，不能靠取消中断掩盖死锁，也不能因协调而推进索引版本。

媒体与目录的性能对照由 `TestEmbySyncPerformancePostgres` 和 `TestEmbySyncPerformanceSQLite` 显式启用，两者共用媒体、HTTP 响应和数据断言。默认两万条媒体／两千个目录；`QMS_PERF_ITEMS` 可调整规模，`QMS_PERF_ID_KIND=guid` 使用散列分布的 UUID，未设置时使用数字身份。身份维度只改变远端 ID，路径、来源和数据分布保持一致。PostgreSQL 使用 pgx 和 25/25 连接上限，`QMS_TEST_POSTGRES_DSN` 必须指向可丢弃的专用测试库，每个场景新建并清理独立 schema；SQLite 在临时目录使用单连接、WAL 和 NORMAL 同步模式：

```bash
cd backend
GOMAXPROCS=2 GOMEMLIMIT=300MiB QMS_EMBY_PERFORMANCE=1 QMS_TEST_POSTGRES_DSN='postgres://用户:密码@127.0.0.1:端口/测试库?sslmode=disable' go test -p 1 -tags=integration -run '^TestEmbySyncPerformancePostgres$' -count=1 -timeout=40m -v ./internal/emby
GOMAXPROCS=2 GOMEMLIMIT=300MiB QMS_EMBY_PERFORMANCE=1 go test -p 1 -tags=integration -run '^TestEmbySyncPerformanceSQLite$' -count=1 -timeout=40m -v ./internal/emby
```

改动前后使用相同工具链、数据、分页和 HTTP 配额，夹具调用各版本的生产索引辅助，不能只执行模型 AutoMigrate；新版同时调用 `EnsureEmbySyncFileLookupIndexes` 与 `EnsureEmbyMediaLookupIndexes`，由数据库方言决定是否创建专用索引。默认分别执行全量与增量的两轮；只核对首次／重复全量时，在测试正则后加 `/^full_delete_off$`。记录完整同步耗时、Emby／网盘请求、SQL 数量及累计耗时，以及从 BeginTx 调用到提交返回的累计耗时；每轮结束核对全部条目、文件、目录证据和 membership 与持久 evidence JSON 的等价性。合批后事务数不再要求等于条目数。该事务指标包含连接等待，多个 worker 的区间可以重叠；不能从同步墙钟减去累计值推算事务外耗时，也不能与 SQL 累计相加。数据准备和断言耗时不计入同步耗时，重复轮继承首次数据核验后的状态。两版测量必须串行且避免同时构建；本地 HTTP 服务的高配额不能代表真实网盘限速，单轮结果不能证明稳定加速比，也不能替代真实增量变化负载。

`TestEmbyIndexPerformanceSQLite` 与 `TestEmbyIndexPerformancePostgres` 使用同一开关和身份／规模参数，单独计时非空清理及单条／四条关联读取。清理保留当前批次、其他媒体库、同步文件、状态、成员和不可变证据；读取核对实际结果和原生查询计划，不预先 `ANALYZE` 或强制索引。按上述命令将测试正则换为 `^TestEmbyIndexPerformance(SQLite|Postgres)$` 即可运行。

旧索引清理共用固定本地主键范围和字符串关联查询，SQLite 每批最多 1000 条、PostgreSQL 每批最多 20000 条；所有批次仍在同一事务内，任一批失败全部回滚。调整批量时验证跨批尾项、当前批次／其他库保留和后续批次失败回滚。仅比较 PostgreSQL 清理时，使用 `^TestEmbyIndexPerformancePostgres$/^cleanup$`，在同一隔离实例上交错串行测量改动前后的数字 ID／GUID，准备与保留断言不计时；两万条场景应分别核对批量调整前后的 45／7 条 SQL，不将减少 SQL 等同于稳定提速。

字符串身份变更先点检两引擎 2k 首次／重复全量、20k 非空清理及 PostgreSQL 关联读取；需要稳定性能结论时再对存在疑问的场景增加样本，六轮对照可作为参考。增量场景首轮执行全量并核对成功游标，第二轮才计作增量；当前 HTTP 夹具仍返回固定媒体，不代表真实媒体变更负载。增量先验证正确性，不默认铺开多轮规模矩阵。预编译后按基线、数字候选、GUID 候选交错串行运行，避免与构建、回归或媒体扫描并行。发现退化信号时先检查关键 SQL、计划和阶段耗时，报告原因与绝对成本；少量点检不能证明稳定加速比或统计意义上的无退化。

STRM 的规模对照使用 `TestSTRMSyncPerformancePostgres`，同样需要专用 PostgreSQL 测试库：

```bash
cd backend
GOMAXPROCS=2 GOMEMLIMIT=300MiB QMS_STRM_PERFORMANCE=1 QMS_TEST_POSTGRES_DSN='postgres://用户:密码@127.0.0.1:端口/测试库?sslmode=disable' go test -p 1 -tags=integration -run '^TestSTRMSyncPerformancePostgres$' -count=1 -timeout=40m -v ./internal/syncstrm
```

该夹具从空账本开始，用真实 HTTP 分页响应同步两万个视频和两千个目录，依次执行首次全量、重复全量及无变化增量，每轮都创建新同步器，并等正常后台账本完成后停止计时。建库同时包含 Emby 与 Jellyfin 配置表，覆盖正常同步收尾对两端配置的读取。分别记录生成阶段、后台剩余时间、完整耗时、SQL 和网盘详情／列表／写入数量，核对全部账本及输出文件；账本路径按现有写入规整规则比较，兼容 Windows 分隔符。重开数据库后再核对完整根链。分页大小为 `1000`，两版沿用同一数据和配额，分别创建各版本的生产索引，以计入新增索引的写入成本；旧版仅适配不支持的根链初始化及断言，不能改动其扫描、HTTP 或保存逻辑。

前端运行 `pnpm exec vitest run test/components/AppEmbySettings.path-mappings.test.ts test/components/AppEmbySettings.errors.test.ts test/unit/emby-proxy-api.test.ts`，以及类型检查、改动文件 lint 和生产构建。覆盖手工映射组件未挂载、不发起隐藏组件的同步目录请求、有／无既有映射时普通设置均可保存、同步启用／停用时保留原映射、保存期间锁定、失败保留输入和坏响应。普通设置请求省略 `path_mappings`，由后端保留当前值；浏览器复核窄屏布局、键盘操作及原删除开关的停用范围。

## 数据库启动与部署验证

```bash
# 配置读写、首次配置、旧状态拒绝、数据库连接和 schema 升级
(cd backend && go test ./internal/helpers ./internal/db/... ./internal/models . ./internal/app)

# 安装入口语法
bash -n scripts/install/linux-init.sh
bash -n packaging/fnos/qmediasync-amd64/cmd/install_callback packaging/fnos/qmediasync-arm64/cmd/install_callback

# 本地源码镜像；正式发布镜像按发布流程准备独立构建上下文
docker build -f docker/source.local.Dockerfile -t qmediasync:verify .
```

回归须覆盖默认 PostgreSQL、两种引擎配置保存后回读、旧 SQLite 配置中无效的 `postgresType` 不影响连接，以及内嵌或未知模式在写配置、开库前被拒绝。正常启动和管理员恢复遇到 `backups/migrate.zip` 必须拒绝且保留文件；缺少主配置但存在 `config/postgres` 时不得启动空实例向导。

空库初始化改动须分别验证 SQLite 单连接和隔离 PostgreSQL：完整建表与默认数据、后段 DDL／必要索引／默认数据／最终版本写入失败、事务回滚、关闭重开连接后重试，以及重复启动保留已配置值。失败时不得留下本次创建的版本表、业务表和默认记录，也不得记录初始化成功；启动入口须返回初始化错误并停止后续步骤。保留无默认管理员、默认分类顺序和既有数据库修复行为；已有库的历史迁移保证按对应版本测试验收。

定向回归可运行 `cd backend && go test -tags=integration ./internal/models . ./internal/app -run 'TestMigrateFresh|TestStartDatabaseRejectsInitializationFailure'`；PostgreSQL 用例要求 `QMS_TEST_POSTGRES_DSN` 指向可丢弃测试库，缺少 DSN 的跳过不算通过。驱动变更另运行 `go test -tags=integration ./internal/db/...`，验证 pgx 的 SQLSTATE 错误链、维护门禁下的预编译语句和重复 AutoMigrate，以及已有库恢复的单连接、缺库不创建和取消行为。

镜像在临时配置目录和专用PostgreSQL 中验证启动；确认不含 PostgreSQL 服务端和旧 `DB_*` 默认环境变量，且 `GUID` / `GPID` 权限切换、`su-exec`、`inotifywait` 仍可用。fnOS 两架构验证模板不生成业务配置，数据库生成复用 QMediaSync 网页；真实系统分别验证 SQLite 和独立 PostgreSQL 保存后进入正式服务；Linux 脚本使用隔离替身检查参数传递和 systemd 内容，不在验证中安装或修改主机数据库。

fnOS / Windows 首次配置和打包变更还运行：

```bash
python3 -m unittest discover -s scripts/tests -p 'test_*.py'
bash -n scripts/release/release.sh scripts/release/package-fnos.sh scripts/release/package-release-asset.sh scripts/release/install-fnpack.sh packaging/fnos/common/service.sh
for script in packaging/fnos/qmediasync-*/cmd/*; do bash -n "$script"; done
(cd backend && go test ./internal/helpers . ./internal/app)
(cd backend && go vet ./internal/helpers . ./internal/app)
(cd frontend && pnpm exec vitest run test/components/DirectorySelector.test.ts test/components/DbConfigPage.test.ts test/components/AppUpdate.errors.test.ts)
```

回归覆盖一次落盘、并发保存、准备失败保留服务和重试、Docker 原协议、旧/新 fnOS 请求能力边界、共享目录优先和迁移锁。`TestFnOSConfigMigrationFailureRetry` 在 Linux 的临时目录与 `/dev/shm` 间制造 YAML 已搬走、密钥和数据库仍留在旧目录的真实复制失败，验证再次启动拒绝不完整实例；缺少第二文件系统时跳过。未完成标记另覆盖旧目录缺失、已空、仅剩锁文件和文件已搬完但尚未清除标记，成功迁移验证标记被清除。生命周期测试使用隔离进程验证启动早退、重复启动、PID 身份、错误/过期请求、仅交接一次、停止优先和超时；安装保留及删除边界不操作本机实例。FPK 测试读取归档及真实二进制架构，覆盖假成功、旧产物、资源缺失、源码/二进制构建记录/FPK 版本不符和源码不被修改。fnpack 发现使用官网替身验证排序、平台、覆盖参数、下载和执行失败；普通 CI 不依赖官网可用。

`TestFnOSConfigMigrationSourceLockRetry` 验证旧目录被实例或恢复命令占用时不写迁移标记、不移动文件，释放占用后可直接重试，成功与搬移失败后均释放源锁且保留两侧锁文件。生命周期权限回归覆盖 `start` 与直接 `run`、平台 umask `0022` / `0002` / `0077`，检查首次配置前后两次应用进程的掩码与实际新建目录、STRM 权限，同时确认 PID、控制锁、诊断日志和停止文件保持私有。

目录授权回调沿用 `scripts/tests/test_fnos_lifecycle.py` 的现有用例，覆盖两架构的路径编码、HTTP 与正文 `status` 成功条件、状态不一致、字段缺失和连接失败。

发版测试在临时 Git 仓库和远端中验证两份 manifest 与 changelog/发布说明同提交、tag、分支同步、重选、中止/EOF、部分写入失败、推送失败、dry-run 不改写、simulate 仅改沙箱。CI 的 `release-scripts` job 运行上述脚本回归；`windows-restart` 在原生 Windows 执行 `TestInitialConfigWindowsRestart` 等定向测试，验证等待旧实例退出、原参数、带中文/空格的工作目录和锁释放。Linux 交叉编译不能代替此测试，也不能证明 Windows 托盘与无控制台行为已验收。

真实 fnOS 需另验新装、网页保存后自动启动、日志初始化码、配置/密钥保留、实际平台升级、保留数据重装、明确删除、目录授权和系统自启。FPK 两架构均能构建不代表 ARM64 已实测。恢复后 fnOS 仍手动重启；不把首次配置交接当成通用重启。前端验证平台条件提示、识别失败和旧响应不影响目录，配置保存消息与重试，不自动跳转。

systemd 在线更新中“进程退出后由 systemd 用新版本拉起”只能在真实 systemd 环境验证。步骤：

1. 用不同版本号构建两个二进制，用 `scripts/release/package-release-asset.sh` 打出新版本的 Linux 包，按发布流程用 `sha256sum` 生成 `checksums.txt`，一起由本机 HTTP 服务提供下载。
2. 按 `linux-init.sh` 的写法创建带 `Restart=always` 和 `Environment=QMS_SYSTEMD_UPDATE=1` 的临时服务，运行旧版本。
3. 从更新页或接口发起更新，确认 `QMediaSync` 与 `web_statics/` 已替换、`old/` 保留旧版本、`update/` 和下载包已删除、服务重启次数加一，且 `/api/version` 返回新版本。
4. 改用对安装目录无写权限的服务用户运行，确认下载前即被拒绝；去掉标记后确认返回不支持在线更新，再按部署文档添加 drop-in 确认可重新启用。

更新地址来自 GitHub Release，本地验证需要真实发布版本，或只在临时构建副本中改写下载地址和校验文件地址，不提交该改动。验证结束后删除临时服务、drop-in、测试目录和本机 HTTP 服务。

## 管理员恢复验证

```bash
# 命令参数、已有数据库连接、进程锁、认证事务与应用日志
(cd backend && go test ./internal/helpers ./internal/db ./internal/models . ./internal/app -run 'Test(AcquireInstanceLock|OpenExisting|RecoverAdmin|ParseAdminRecoveryOptions|PerformAdminRecovery|AdminRecoveryConfigDir|StartupConfigMigrationLock)')

# Docker 命令替身覆盖脚本边界，不操作真实部署；只依赖 Python 3 标准库
python3 scripts/tests/test_recover_admin.py

# 真实 PostgreSQL：使用可创建 schema 的专用测试库 URL
(cd backend && QMS_TEST_POSTGRES_DSN='postgres://用户:密码@127.0.0.1:端口/测试库?sslmode=disable' go test -tags=integration ./internal/models -run '^TestRecoverAdminPostgres$')

# Windows 无控制台发布方式的编译检查
(cd backend && GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -ldflags='-H=windowsgui' -o /tmp/QMediaSync-recovery.exe .)
```

PostgreSQL 测试在测试库内为每个场景创建独立 schema，并在结束后删除；不要使用生产数据库。SQLite 与 PostgreSQL 共同覆盖已有数据库连接、重置、删除、事务中途失败回滚、损坏旧凭据、非固定管理员 ID、会话审计、API Key 和业务数据保留。命令入口还覆盖数据库连接错误不泄密，以及旧配置迁移前必须持有源、目标实例锁。

脚本检查覆盖当前目录发现、显式部署参数、候选歧义与自定义镜像的容器选择、管道执行时的终端交互、无效编号重试与取消、无容器或无终端、多容器、镜像和配置不一致、服务级环境文件、容器内更新、只读挂载、实际卷与网络复用、卷子目录拒绝、bind 选项保留、原运行状态保留、失败后启动原服务，以及启动失败或收尾被中断时仍交付新密码。修改 Compose 调用方式后，还应在隔离测试项目中确认真实 `config`/`run` 行为和临时容器清理。

Windows 的窗口可见性和 `Ctrl+C` 复制不能由交叉编译证明，需在真实交互式桌面人工验证：先退出托盘程序，执行重置，确认能复制并登录；再次启动后确认旧会话失效。无法执行时必须记录该限制。

## 前端命令

```bash
# Vitest 测试、代码检查、格式、类型和生产构建
(cd frontend && pnpm run test)
(cd frontend && pnpm run test:watch)
(cd frontend && pnpm lint)
(cd frontend && pnpm format:check)
(cd frontend && pnpm run type-check)
(cd frontend && pnpm run build)
(cd frontend && pnpm run check:build)
```

Vitest 5 通过 `vite.config.ts` 中的 `environments.client.resolve.noExternal: ['element-plus']` 使用 Vite 内联依赖处理，让真实表单校验获得与浏览器构建一致的 `async-validator` CommonJS 互操作；否则 Node 的嵌套默认导出可能使校验异常被表单聚合逻辑忽略。该设置替代已弃用的 `test.server.deps.inline`，仅在 `mode === 'test'` 时启用；Vitest 会将环境中的内联规则汇总为项目级配置。调整此配置须回归真实 Element Plus 表单的非法输入拦截与保存行为。

`pnpm run check:build` 执行 `frontend/test/regression/charts-chunk-cycle.check.mjs`，基于生产产物校验六项分包边界：全量 JS 分包图通过三色 DFS 校验无静态循环依赖（覆盖全部 `*.js` 产物，不局限于图表与 `vendor-*`）；`vendor-vue-*.js` 存在、承载 Vue 响应式运行时（`__v_isRef`）且不反向依赖 `vendor-element-*`（`vendor-element-core-*.js` 不包含 Vue 运行时）；入口 `index-*.js` 及首屏可达闭包不静态吞入非首屏重型分包（`vendor-element-form`、`vendor-element-table`、`vendor-markdown`、`vendor-dompurify`、`vendor-qrcode`、`backup`、`GlobalBackupProgressDialog`、`message-box`）或 `backup`／`ElMessageBox`／`ElDropdown` 源码定义，同时解析 `dist/index.html` 校验声明的入口 `<script type="module">`、`modulepreload` JS 与 `stylesheet` CSS 均位于首屏允许集合内；不存在 `<100B` 的 JS 微碎片或纯转发空桩，且不存在 `<100B` 或去注释后纯空的 CSS 碎片（放行合法路由级单页 CSS）；全局共享分包 `app-shared-*.js` 不包含备份接口或回执代码（`/backup/status`、`X-Restore-Receipt`、`backup` store），且表格共享分包 `app-shared-table-*.js` 不静态耦合表单分包 `app-shared-form-*.js`；以及首页 `AppHome-*.js` 不静态拉入非首页重型分包（`vendor-element-form`、`vendor-element-table`、`vendor-dompurify`、`vendor-markdown`、`vendor-qrcode`、`backup`、`GlobalBackupProgressDialog`）或备份代码，非备份路由（`AppLogin`、`AppDatabaseRepair`）不静态依赖 `backup` 分包或备份代码。

`pnpm lint`（`frontend/eslint.config.js`）同步执行 5 条分目录架构门禁，并同时拦截静态导入与动态 `ImportExpression`（含字符串字面量与无插值模板字面量）：禁止 `src/`（仅放行 `src/http/client.ts`、`src/http/errors.ts` 与 `*.d.ts`）直接值导入或动态导入 `axios`、禁止通过 `@/utils/`、同级 `./`（如 `./utils/deviceUtils`）或任意多段相对路径绕过 `useDeviceType` 静态导入 `onDeviceTypeChange` 或动态导入 `deviceUtils`、`src/api/` 禁止通过 `@/` 或相对路径静态或动态反向依赖 `components/`/`views/`/`stores/` 及非总线 `composables/`、`src/components/common/` 禁止通过 `@/` 或相对路径静态或动态依赖 `api/`/`http/`/`stores/` 或 `views/`，以及全仓禁止通过 `CustomEvent`、`window.CustomEvent` 或变量／计算属性中转构造字符串事件总线。修改规则后可使用 `pnpm exec eslint --stdin --stdin-filename <src/...>` 探针逐条验证相对路径、动态 `import()` 与 Flat Config 分目录叠加生效（不互相覆盖）。

## 构建和发布命令

```bash
# 使用 Node 26 构建前端静态文件
(cd frontend && npm install --global pnpm@12 && pnpm install --frozen-lockfile && pnpm run build)

# 本地后端构建
(cd backend && go build -o QMediaSync .)

# 注入版本信息的构建
(cd backend && CGO_ENABLED=0 go build -ldflags="-s -w -X main.Version=v1.0.0 -X 'main.PublishDate=2026-01-01'" -o QMediaSync .)

# 本地 Docker 构建
docker build -f docker/source.local.Dockerfile -t qmediasync:local .
```

发布脚本的交互、回滚、dry-run 和沙箱模拟验证（临时仓库 + git-cliff 替身，不触碰真实仓库与远端；修改 `scripts/release/` 时必须运行）：

```bash
python3 scripts/tests/test_release.py
```

跨平台构建、GitHub Actions 和 FPK 打包以 [发布流程](../operations/release.md) 为准。

## CI 覆盖边界

当前 `.github/workflows/ci.yaml` 会在 `main`、`dev`、`feature/**` 推送和 Pull Request 上依次执行前端 `pnpm run test`、`pnpm run build`（其中包含类型检查）和 `pnpm run check:build`，以及后端 `go vet ./...`、`go test ./...` 和 `go build -trimpath -tags=nomsgpack`。它不会运行前端 ESLint 或 Prettier。

因此，涉及行为、校验或兼容性的改动不能只依赖 CI 构建通过；仍应按本文档的改动范围运行相关本地验证。`feature.yaml` 负责分支镜像，`beta.yaml` 负责 Beta 镜像和 Windows / Linux / fnOS 安装包，两者都不替代 CI 或测试。

Beta 元数据与打包改动沿用 `python3 -m unittest discover -s scripts/tests -p 'test_*.py'`。其中 `test_beta_metadata.py` 覆盖“手动输入 > 仓库变量 > 90 天”、保留期上下界及非法值不回退、两架构基础版本一致、统一 UTC 时间与提交号；`test_package_release_asset.py` 覆盖正式版及 Beta 的四平台文件名和包内布局、Linux 执行权限；`test_package_fnos.py` 另覆盖两架构 Beta 成品版本、成功与失败时源码模板哈希不变、错误基础版本、二进制版本及损坏成品拒绝。Windows 下 fnpack 替身仅在归档中模拟 Unix 执行位，真实权限及依赖 PTY 的发布脚本测试由 Linux CI 验证。shell 语法检查同时包含 `scripts/release/package-release-asset.sh`。工作流变更另用 actionlint 检查，并在实际 Actions 上验收六份完整安装包的下载、保留期和独立镜像 job；本地脚本测试不能替代 fnpack 真包及 fnOS 安装升级验证。

## 稳定回归验证

- 首页请求趋势由 `frontend/test/components/HourlyStatsChart.test.ts` 保护图例切换、小时明细、空值边界与刷新失败保留，随 Vitest 执行；响应式布局在浏览器复核。
- 长期回归风险优先由相关 Go 包内测试保护；新增或修改测试时遵循 table-driven 模式。
- Emby 附件跨批删除与重试运行 `(cd backend && go test ./internal/emby -run '^TestWebhookCleanupDeferred' -count=1)`，并加 `-race` 检查。用例须实际形成附件先于依赖视频的分包，覆盖初始无结果、暂缓后的临时核验失败、待核验转发送失败后的连续失败与恢复、共享和身份冲突、发送次数耗尽，以及视频结果已保存但附件补处理前中断后的恢复；断言冻结计划不变、附件保护、成功视频不重发、发送范围与次数、通知与关联正确收尾。使用隔离 SQLite、本地 Emby HTTP 和内存网盘替身，不代表真实网盘或断电持久化验收。
- Emby 目录旁车问题隔离运行 `(cd backend && go test ./internal/models -run '^TestEmbyDeletionMatrix(SidecarPlanningIssues|FinalizePlanningIssue)' -count=1)`。覆盖旁车身份变化和历史身份未确认时只保留相关目录的媒体关联，其他目录、账号或来源已完成的成员独立收尾；未知问题仍保留，历史证据与 `SyncFile` 账本不变。
- 分类保存回归在 `models` 包中使用隔离 SQLite，确认电影／电视剧分类写入失败时 `Save` 返回数据库错误而非固定成功。运行 `(cd backend && go test ./internal/models -run TestCategorySaveReturnsDBError)`。
- 上传后的 STRM 收尾与 OpenList 上传队列回归须覆盖生产 SQLite 单连接配置；信息准备、事务回滚和幂等边界见 [上传与 STRM 处理](../architecture/upload-and-strm-processing.md#验证方式)。
- OpenList 凭据变更须验证内存与数据库两处的过时结果保护，并覆盖临时验证失败、条件保存冲突与正常刷新；认证重试变更还须验证一次独立认证恢复、完整 multipart 重发及普通网络重试次数不变。契约和回归范围见 [账号授权与更换](../reference/account-authorization.md#openlist-登录与-token-回写)。
- 当前端行为或源码契约需要自动保护时，在 `frontend/test/` 下按 `components/`、`composables/`、`router/`、`unit/`、`utils/` 或 `regression/` 分类创建 `*.test.ts` / `*.test.mjs`，由 Vitest 统一运行；测试应断言公开行为或稳定契约，避免绑定组件内部实现细节。合并与核心行为测试位置：`frontend/test/components/shell/AppSidebar.test.ts`（合并原 `AppMenuIcons` 与 `iconRegistry` 用例，覆盖中文分页配置提供者、侧边栏零依赖原生就地退出确认气泡的开关／取消／`Escape`／外部点击与抽屉关闭／桌面缩窄自动收起、移动顶栏 `AppMobileHeader` 用户菜单的两段式确认／焦点恢复／`Escape`／外部点击／抽屉展开与路由切换自动关闭、`.mobile-aside--animated` 仅在移动端打开后启用过渡、`.qms-main` 与 `.qms-mobile-header` `:inert` 焦点隔离以及移动端抽屉展开时清除侧栏 `:inert` 并移入焦点、关闭恢复焦点至移动菜单按钮、切回桌面端移除 `tabindex`）、`frontend/test/components/shell/SafeThemeBanner.test.ts`、`frontend/test/components/common/SettingRow.test.ts`（覆盖 `SettingRow` 在 `<el-form>` 宿主下的 `.el-form-item__label` 精确文本、`aria-labelledby` 绑定、`validate()` 校验流式错误、`stacked`/`danger`/`#extra` 及缺省 `required` 不覆盖规则契约）、`frontend/test/components/common/PageHeader.test.ts`（覆盖页头元信息、动态 `#actions` 插槽增删状态类同步及移动端身份显隐布局）、`frontend/test/components/common/StatusFilterBar.test.ts`（覆盖桌面分段+更多下拉、`.more-status-trigger.is-active` 品牌按压色变量、移动端 `select` 哨兵值与禁用项、移动端 `pills` `ResizeObserver` 均衡分列、2D 滑动滑块、WAI-ARIA `radiogroup` roving `tabindex` 与方向键循环跳过禁用项切换、胶囊 `:focus-visible` 层叠、同帧桌面→移动过渡无竞态及 KeepAlive 失活清理）、`frontend/test/components/common/ResponsiveActionBar.test.ts`（覆盖常规与 `embedded` 内嵌末卡底栏契约）、`frontend/test/components/common/ResponsiveIconButton.test.ts`（覆盖移动端 `iconOnly` `aria-label` 与省略 `#default` 标签且 `iconOnly && loading` 时不渲染空 `<span>`、桌面端文字显示、桌面与移动端 `loading` 状态切换对 `#icon` 插槽静态图标 `svg[aria-hidden="true"]` 的门控防双图标以及 `enableAutoUnmount(afterEach)` 清理）、`frontend/test/components/records/ResponsiveRecordTable.test.ts`（合并原 `useResponsiveRecordTable`、`RecordDetailDescriptions` 及去 CSS 正则锁后的 `RecordActionButtons` 真实挂载行为用例，并覆盖内层 `.el-table.qms-table`、自定义 `#actions`/`#empty`/`#mobile-row` 插槽、默认 `RecordDetailDescriptions` 详情展开与 2/3 列行打包（遇到超出行剩余宽度的 `span: 2`/`span: 3` 长字段自动补全前序字段跨度、1 列全回退 `1`）及刷新保留、`.hidden-columns` 零幽灵按钮／展开详情体与自定义 `#cell-*` 探测节点、移动端 100% 流体摘要列与无多选自动隐藏冗余表头、无宽主标题列及 `clearSelection()`）、`frontend/test/components/AppHome.test.ts`（覆盖首页日志弹窗按需挂载、关闭调用 `logViewerRef?.disconnect?.()`、`.qms-usage-tips` 序号契约及真实 `PageHeader` + `AppMobileHeader` + `<KeepAlive>` 移动端顶栏动作传送与视口缩放回退）、`frontend/test/components/AnnouncementCard.test.ts`（覆盖公告富文本内联黑字／白底／超大字号清洗与 `--qms-danger`／`--qms-warning` 语义映射）、`frontend/test/components/common/CopyTextButton.test.ts`（覆盖已复制态与 1500ms 复原、卸载清定时器、异步卸载竞态、失败分支与空文本禁用）、`frontend/test/components/common/InlineConfirmPopover.test.ts`（覆盖 `strategy: 'fixed'`、`disabled` 自动关闭、`loading` 禁双按钮与阻断 `Escape`/外部关闭、`Escape` `stopPropagation` 与 `cancel`、随视口缩放在 `left`/`right` 与 `top-end` 间动态重映射、打开时聚焦取消按钮或 `loading` 态容器且取消／`Escape`／外部关闭恢复焦点至触发元素并防止确认／外部主动移焦／卸载回抢，以及 `onDeactivated`／`onUnmounted` 清理）、`frontend/test/components/DirectorySelector.test.ts`（覆盖 115 特殊根与 fnOS 本地目录授权提示隔离、并发请求代次保护，以及点击「取消」仅重置选择并触发 `cancel`/`reset` 不发额外 `/path/list` 请求而默认 `resetOnSelect` 选择仍重载根目录）、`frontend/test/components/BrowseSortControl.test.ts`（覆盖上游排序能力过滤、方向文案切换、`role="group"`、缺省 `folders_first` 与 `disabled` 透传及默认排序隐藏「恢复默认」）、`frontend/test/components/StrmResultsDialog.test.ts`（覆盖目录统计、子项下钻、桌面端真实 `ElTable` `.hidden-columns` 零幽灵按钮与状态标签、移动端真实 `ElTable` 摘要行与 KeepAlive 失活清理）、`frontend/test/components/accounts/AccountCard.test.ts`（覆盖空间进度条色阶与 `[0, 100]` 边界钳位、到期时间哨兵／非法日期格式化、30 天临期 `.expire-warning` 与 `statusTone` 三态映射）、`frontend/test/components/AppScrapeRecords.errors.test.ts`（覆盖刮削记录请求失败、批量互斥锁、`ScrapeRecordDetailDialog` 桌面端「刮削时间」／「失败原因」独占整行 `:span="fullSpan"`／`colSpan === 2` 布局及 `vi.stubGlobal('innerWidth', ...)` 清理）、`frontend/test/components/AppFileManager.batch-operations.test.ts`（覆盖文件批量模式操作与 `FileBatchBar` 经 `useDeviceType()` 在移动端按摘要→`退出批量`→操作区顺序渲染 DOM 对齐视觉顺序）和 `frontend/test/components/AppNotificationChannels.test.ts`（覆盖通知渠道管理与 `WebhookHeadersEditor` 经 `useDeviceType()` 在移动端按请求头名→删除钮→请求头值顺序渲染 DOM 对齐视觉顺序）。Wave 11 视觉与原语收敛回归已通过全量 6 项前端门禁（`pnpm lint`、`pnpm run format:check`、`pnpm run type-check`、`pnpm run test` 149 文件 / 1,936 用例、`pnpm run build` 与 `pnpm run check:build` 54 JS + 44 CSS / 首屏 7 JS + 2 CSS 零重型侵入），以及 4 套内置主题（`light`、`dark`、`starlight`、`midnight-titanium`）独立 WCAG 2.1 AA 对比度核验（208 项组合 0 失败、最低 4.72:1）。Wave 12 细节打磨与布局收敛回归已通过全量 6 项前端门禁（`pnpm lint`、`pnpm run format:check`、`pnpm run type-check`、`pnpm run test` 149 文件 / 1,937 用例、`pnpm run build` 与 `pnpm run check:build` 54 JS + 44 CSS / 首屏 7 JS + 2 CSS 零重型侵入），以及 4 套内置主题受影响控件组合 WCAG 2.1 AA 对比度核验（40 项组合 0 失败、最低 4.80:1）。Wave 13 统一壳布局宽度、标签紧邻复制图标与消除嵌套警示回归已通过全量 6 项前端门禁（`pnpm run format:check`、`pnpm lint`、`pnpm run type-check`、`pnpm run test` 149 文件 / 1,939 用例、`pnpm run build` 与 `pnpm run check:build` 54 JS + 44 CSS / 首屏 7 JS + 2 CSS 零重型侵入），以及 4 套内置主题受影响控件组合 WCAG 2.1 AA 对比度核验（40 项组合 0 失败：正文与悬停／聚焦／按压／已复制态均 ≥ 4.5:1，最低 5.41:1，其中 `.danger-callout` 最低 8.08:1、`.upload-retention-note` 最低 5.66:1；`CopyTextButton` 默认 `iconOnly` `--qms-text-muted` 图标满足 WCAG 1.4.11 非文本 ≥ 3.0:1，最低 3.62:1）。Wave 14 页头图标与堆叠返回链接、首页／更新卡片对齐、文件目录树 Finder 化及 115 APP ID 选择器防闪烁回归已通过全量 6 项前端门禁（`pnpm --dir frontend run format:check`、`pnpm --dir frontend lint`、`pnpm --dir frontend run type-check`、`pnpm --dir frontend run test` 149 文件 / 1,942 用例、`pnpm --dir frontend run build` 与 `pnpm --dir frontend run check:build` 54 JS + 44 CSS / 首屏 7 JS + 2 CSS 零重型侵入），以及 4 套内置主题受影响控件组合 WCAG 2.1 AA 对比度核验（68 项组合 0 失败，最低 4.77:1，对应 `dark` 主题 `TreeNode` 选中文本 `--qms-brand` 叠于 `--qms-bg-active` + `--qms-bg-grouped` 合成底色）。
- 刮削与同步目录表单回归覆盖桌面／移动端媒体类型禁用、整理方式未选拦截与合法选择保留、仅刮削往返及提交值、来源／账号切换后目录身份清理和独立本地配置保留，以及编辑回填后直接保存不改变已有命名模板和目录监控规则。沿用上述 Vitest、类型检查及改动文件 lint 入口。
- 公共请求错误和认证 API 回归随 `pnpm run test` 执行，覆盖统一包络与真实 HTTP 状态一致、顶层错误与字段定位、合法空值、取消／超时／无响应与普通异常的区别、诊断脱敏、安全消息与缺省回退、字段文案改写、登录统一文案、匿名会话查询及并发认证失效只处理一次。内部故障、来源／CSRF 拒绝和恢复回执失效不清除有效网页会话。后端 `controllers`、`helpers` 测试保护第三方错误中的已知密钥和常见凭据脱敏。业务页面迁入 API 模块时还须验证失败保留输入、不误报成功和不执行成功回调；契约见 [API 响应与请求错误](frontend-development.md#api-响应与请求错误)。
- 刮削请求迁移的回归覆盖 AI / TMDB 保存失败、TMDB 连接测试 `data=false`、来源／CSRF 拒绝、刮削搜索与重新识别参数和专用超时，以及记录删除、目录保存和启停失败不执行成功后续动作。组件错误提示测试应同时确认表单输入保留、提示条关闭后新错误仍可显示，以及取消／已处理认证错误不重复提示。刮削目录须实际触发已订阅的事件回调，验证突发事件的请求合并、连续失败只提示一次、成功后恢复提示，以及停用／卸载后的旧响应失效。
- 账号请求与授权回归覆盖无响应、来源／CSRF、业务失败的提示和输入保留，以及 QR / OAuth 会话 ID、取消、隐藏／卸载、过期请求和 APP ID 搜索竞态。账号状态查询还须覆盖在途时删除或替换列表、同一行再次请求及卸载，确保旧请求不会抛出数组越界异常、写回过时状态、清除新加载状态或弹出过期错误。旧请求不得覆盖新授权或新搜索状态，错误诊断不得包含授权载荷和凭据；`frontend/test/components/AppCloudAccounts.errors.test.ts` 亦验证编辑模式提交前拒绝空白／超长（`>64` 字符）账号备注与空白 OpenList `base_url`（弹出 `ElMessage.warning` 且零请求提交）；复用 [账号授权与更换](../reference/account-authorization.md#验证方式) 的前端验证入口。
- 设置领域请求回归覆盖 Emby 轮询失败去重与成功后复位、配置和媒体库读取分离、Cron 字段错误及旧预览失效、代理凭据保留和脱敏回读、通知统一成功包络和顶层警告、STRM 安全校验提示、Emby 保存、提取与启动同步在途时互相禁用、通知规则切换渠道或关闭后重开同一渠道时旧规则与晚到结果失效，以及当前用户、两步验证和设备撤销失败不执行成功动作。保存失败保留输入、取消／已处理认证错误静默、回读失败不得被成功说明覆盖，错误与日志不含敏感载荷；均随 Vitest 执行。提取媒体信息同一时间只运行一轮由 `(cd backend && go test -race ./internal/emby)` 验证。
- 设置页共享原语与反馈通知回归运行 `(cd frontend && pnpm exec vitest run test/unit/settingsFeedback.test.ts test/composables/useSettingsDirty.test.ts test/composables/useLifecycleComposables.test.ts test/components/common/SettingsPrimitives.test.ts test/components/common/CronPreviewInput.test.ts)`，并回归接入设置页的组件测试。覆盖右上角 `ElNotification` 作用域替换与路由切换自动清理、`buildSettingsSaveFeedback` 与 `showOperationResult` 可选 `duration`、短/长成功信息定时关闭与警告/失败持久保留、不触发视口滚动或不强制转移焦点、`<=768px` 移动端避让移动顶栏、`SettingsFeedbackAlert` 首次读取失败持久重试（无自动关闭计时器）；`useSettingsDirty` 与 `SettingsDirtyBar` 的快照深比较、保存前快照清脏、加载失败禁保存与放弃更改恢复；`useActiveRequestGate`、`useScopedSettingsFeedback`、`useCronPreview`、`useDirectoryRelationDialog` 的生命周期失活／卸载清理；以及 `CronPreviewInput` 的输入、示例复制、执行时间预览与 `#input` 插槽。交互契约见 [前端开发约定](frontend-development.md#api-响应与请求错误)。
- 同步目录与队列请求回归覆盖聚合保存的字段定位、成功警告和幂等键复用、详情与关联读取失败保护，以及队列操作成功后刷新失败只提示一次、取消／已处理认证错误静默。请求参数、分页统计、刷新合并和生命周期保护仍由 API、composable 与组件测试共同验证；原始版本对象另有 API 契约测试。
- 剩余领域请求回归覆盖文件与目录操作、同步记录、API Key、分类、备份恢复、更新和后台统计的业务成功校验与输入保护。日志及任务 HTTP 快照测试同时验证错误状态保留、HTML 响应、JSON 解析异常与传输故障区分、取消静默和旧结果失效；原生 SSE 错误不额外探测 HTTP 错误原因；任务流进入 CLOSED 时允许读取任务快照降级，明确认证／来源／CSRF 拒绝或 HTTP `401`、`403`、`404` 会停止轮询，包含首次请求失败的场景；若首包遇瞬时 5xx 或网络错误且尚未加载任务，仍按间隔继续轮询，详情页非终态错误告警提供手动重试。备份下载额外验证 JSON 错误不生成下载文件，更新取消失败继续保留进度状态，页面只在下载中显示取消，重启导致任务状态丢失时须核对目标版本后才提示成功，版本不匹配时仅提示一次“更新未生效”并结束轮询；后端 `controllers` 测试同时验证已结束的更新任务不能被取消改写、进入安装与取消互斥且安装后拒绝取消、不支持的运行方式拒绝在线更新，以及 systemd 在线更新的启用条件、安装目录不可写或运行中程序不在安装目录时下载前拒绝、更新包 SHA-256 校验、发布包替换与中途失败回滚。`go test . ./internal/app ./internal/controllers ./internal/helpers` 同时覆盖 Windows / Docker 更新包准备与交付失败、残留临时文件、正常发布包结构，以及 Linux 下 Docker 入口脚本的成功、损坏包和替换失败回滚；Windows 更新入口还运行 `CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o /tmp/qms-update-verification.exe .` 验证编译。

- 请求失败后的连续交互也必须验证：APP ID 新关键词失败后不能混用旧分页；同步与刮削目录的双向关联窗口在候选或已有绑定加载失败时不能保存，关闭／重开或切换目录后旧读取与保存结果失效；刮削编辑、AI、TMDB、代理、Emby、线程、日志及 STRM 首次读取失败时禁止默认配置写回，关闭提示仍不能保存，重试成功恢复保存；更新启动与取消 POST 在途时切换页面可见性，仍处理该次写入的真实结果。以上均纳入组件和 composable 的 Vitest 回归。
- 备份与恢复运行 `(cd backend && go test -race ./internal/db ./internal/backup ./internal/controllers)`，覆盖持久化隐藏字段、零值／NULL／大整数、字段自动纳入、跨表快照、清单及全文件校验、应用版本写入与缺字段／不同应用版本兼容、最后一表失败时整库回滚、用户与 API Key 外键、会话排除、派生索引及旧包版本边界；旧包扫描结果须覆盖对象、空对象、`null` 和省略字段，验证单层 JSON 文本与 SQL `NULL`；旧下载任务 ZIP 须逐项验证执行地址、本地源路径、Emby 条目 ID、两个去重摘要、替换基线和已发布内容摘要，确认 7 个隐藏字段均能通过通用旧格式路径恢复。数据库连接门禁需用真实事务、未关闭结果集和预编译语句验证等待、拒绝晚到 SQL、超时后保持维护和单连接恢复许可，不能只模拟暂停函数。运行 `(cd backend && go test -tags=integration ./internal/backup ./internal/models ./internal/db)` 并提供独立 `QMS_TEST_POSTGRES_DSN`，验证 SQLite ↔ PostgreSQL 完整 ZIP 双向恢复、生产 pgx 时间精度（PG 来源按实存时间精确往返，SQLite 来源仍验证微秒舍入）、文本放宽迁移、完整索引和序列并发／回滚；无 DSN 的跳过不算 PostgreSQL 验证。
- 备份格式和运行收尾继续使用上述普通／race 验证：真实 ZIP 覆盖格式 2 的根清单与 `tables/`、无清单旧包兼容、不支持的格式版本和错误表路径拒绝；SQLite 文件库在导出事务中通过同一业务单连接池完成并发读写，核对跨表快照、只读限制、专用连接关闭及共用维护门禁。权限验证覆盖既有目录收紧、ZIP 和上传文件 `0600`、符号链接拒绝和已有 ZIP 不覆盖；旧包依赖检查须覆盖预检后目标结构变化。两个单表兼容辅助入口仅置于测试文件。
- 备份可靠性补强运行 `go test ./internal/backup ./internal/controllers ./internal/requests ./internal/helpers ./internal/synccron ./internal/models . ./internal/app`，对备份／恢复、上传／Cron 和文件发布边界运行相应普通、race、vet 检查：导出前清理、数量预留一份、同秒按 ID 保留最新、列出候选后并发删除不影响后续清理与新备份完成、手动删除缺失记录仍报错、真实清理错误停止导出、后续失败不恢复已删除旧包、目录外历史路径仅清记录且保留两处同名文件、真实配置目录迁移后连续手动／自动备份成功、符号链接仍拒绝删除、未纳管 ZIP 保留、并发发布不覆盖、启动临时清理不跟随符号链接且保留正式文件。归档测试用小型限额验证压缩／展开／目录解析／清单／单条记录及条目数，保留 17 MiB 大记录往返；覆盖重复和额外文件、CRC 损坏、实际读入超限，以及超限上传的 `413`、multipart／暂存清理和恰好上限。
- 备份历史保留须通过真实新包与无清单旧包验证：目标 `backup_records` 的行、状态和序列保持不变，来源历史不导入，但来源记录内容仍校验；其他业务表及 `backup_configs` 正常恢复，恢复事务失败回滚。启动中断处理覆盖 `pending`／`running` 转 `unconfirmed`、不补完成时间、已有终态保留，且在后台任务和 Cron 启动前执行。文件接口验证根层 ZIP、空目录、损坏包仍可列出、元数据读取不校验内容、目录与符号链接排除、缺失／不可访问区别，以及 `record_id`／`file_name` 互斥和路径越界拒绝。上传须覆盖完整预检后发布、同名不覆盖、预检失败清理、数据库恢复失败仍保留正式文件，并以保留的文件再次恢复及重新校验。
- TOTP 预检覆盖正确／错误／未加载密钥、生效和待确认密文、无密文库及无清单旧包；不得为测试导出重置运行时密钥的入口。恢复结果测试注入事务失败、panic、提交／回滚异常和提交后收尾失败，验证明确回滚与结果不确定的区别，日志和公开错误不含敏感值。前端备份 store、API 及恢复组件回归覆盖安全原因和数据库结果、未知结果保守回退、重启保留结果、`413` 保留选择且不清认证。Windows 文件发布至少交叉编译，实际 Windows 文件系统行为仍需平台验证。
- 恢复后重启运行 `cd backend && go test -race ./internal/backup ./internal/controllers ./internal/helpers . ./internal/app`，覆盖本轮回执、明确终态、可信来源、准备失败重试、并发重复只触发一次以及恢复结果不变。平台测试通过隔离子进程与入口脚本替身验证 Docker 普通退出／纯重启／陈旧信号／错误 PID、既有更新路径、延迟退出和能力判断，不重启开发实例。Windows 使用发布标签交叉编译：`CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -tags=nomsgpack -o /tmp/qms-restart-verification.exe .`；这不能替代实际 Windows 托盘、systemd 和容器托管重启验收。
- 前端恢复验证运行 `cd frontend && pnpm exec vitest run test/stores/backup.test.ts test/unit/backup-update-api.test.ts test/components/Backup.errors.test.ts test/components/AppBackupRestore.test.ts test/components/GlobalBackupProgressDialog.test.ts`，并执行类型检查与改动文件 lint。覆盖启动回执仅经请求头传递、全局弹窗轻量信号激活与按需懒挂载及复位、备份进度查询重试耗尽后提供「重新查询」与「关闭」操作（不再自动刷新页面）、备份任务遇 `401` 或 `clearAuth()` 自动停止轮询并关闭弹窗而恢复弹窗保持打开、会话清空后的查询、明确成功／失败／未知结果、重启能力与按钮、请求失败保留结果、重复点击、响应丢失及代理错误先只读核验、页面隐藏与恢复、等待超时后重新检查。点击“检查服务状态”不得直接刷新；只有 `401` 加 `RESTORE_RECEIPT_INVALID` 后，会话查询也成功才能引导重新登录，普通代理 `401` 或仍在维护不能误判就绪。服务器文件列表须覆盖加载失败和重试、文件选择及恢复参数；历史状态与文件状态分别展示，`unconfirmed` 不补猜成功；`AppBackupRestore.test.ts` 同时验证不渲染 `.el-upload-list`（`:show-file-list="false"`）且触发 `ElUpload` `on-remove` 清空已选文件并禁用「开始恢复」，`Backup.errors.test.ts` 同时覆盖 `AppBackupRecords` 越界页码单次钳位补读（最多 1 次）与 `total: 0` 归位第 1 页不重复请求。登录与普通请求的 `DATABASE_MAINTENANCE` 使用专门维护提示。另在部署环境核验恢复后重启、重新登录及原验证器继续使用；数据库测试不替代真实网盘、断电或进程管理器验收。契约见 [备份和恢复状态](../operations/database.md#备份和恢复状态)。
- 下载、上传队列的统计由 `frontend/test/components/QueueTotals.test.ts` 覆盖全局“剩余 / 排队 / 处理中”、分页和筛选不改变统计口径、快照刷新与空队列归零；表格展开状态与浮层边界由 `frontend/test/components/QueueTableBehavior.test.ts` 通过真实挂载覆盖受控 `expandedRowKeys` 读写、`aria-expanded`/`aria-controls` 同步、刷新自动修剪消失行、桌面/移动视口切换不误展开、桌面与移动端 `.hidden-columns` 探测渲染零幽灵按钮与状态 `.el-tag`，以及表格内 0 行级 `el-tooltip`、页面级单例 `strategy: 'fixed'`（配 `preventOverflow` / `flip` 12px 视口约束）Tooltip 与刷新移除悬停行时自动清理脱离 DOM 的 Tooltip；下载预取和上传完成处理均沿用后端 `processing` 口径。相关组件测试随 `pnpm run test` 执行。
- 外观主题与自定义 CSS 安全护栏由 `frontend/test/unit/appearance.test.ts` 与 `frontend/test/components/shell/SafeThemeBanner.test.ts` 覆盖 4 套内置主题与 `system` 解析、`localStorage` 降级容错、安全模式逃生条操作（含经 `useSafeThemeActions()` 退出／清空时同步剥离地址栏与 Vue Router `route.query.safe_theme`、不重建当前非缓存设置页以保留未保存草稿，且动态路径参数切换仍按 `routeView.path` 重建）及 6 道自定义 CSS 护栏（`textContent` 注入、32 KB 上限、禁 `@import`、风险提示、登录/初始化路由隔离与 `?safe_theme=1` 安全模式，含 hash 查询尾随片段保留）。视觉渲染与首屏零 FOUC 须在真实浏览器人工验收：依次切换 4 套内置主题与「跟随系统外观」，核对暗色主题（`dark`、`midnight-titanium`）及浅色主题下首页、表格、弹窗、日志查看器、筛选胶囊、radio/radio-button 选中态、`ElMessage` 不透明衬底、`soft`/`active` 浅底、暗色禁用态层级及路由加载/错误态无硬编码浅底或低对比度文本，且硬刷新无明显浅/暗闪烁；在 `/settings/operations#appearance`（旧 `/settings/appearance` 重定向）写入自定义 CSS 并点击「应用样式」确认生效，退出至登录页确认样式已被物理隔离；分别通过 `/?safe_theme=1` 与 `/#/?safe_theme=1` 验证安全模式逃生条可读可点且跳过自定义 CSS，点击「清空并恢复」后恢复默认并清理地址栏参数。
- KeepAlive 生命周期与页面状态恢复由 `frontend/test/regression/keep-alive-lifecycle.test.ts`（真实 `<KeepAlive>` / `<KeepAlive :max="1">` 挂载覆盖同步记录、刮削记录、文件管理与上传／下载队列 5 个列表页，验证停用退订 SSE 与停轮询、重激活不重复首刷、卸载清理及 LRU 淘汰再入滚动恢复）、`frontend/test/composables/usePageScrollRestore.test.ts`（延迟恢复、手势让位、上下文变更归零及卸载／清认证不回写）、`frontend/test/unit/page-state.test.ts`（原型污染防护、`peekPageState` 只读访问、损坏数据容错、`sessionStorage` 写入去重、`clearAuth()` 同步清理）及 `frontend/test/components/AppFileManager.list.test.ts`（淘汰重建恢复账号/嵌套面包屑/分页、失效账号零无效请求回退及左侧栏仅展示异常状态）共同保护。
- STRM 处理结果按需弹窗由 `frontend/test/components/StrmResultsDialog.test.ts` 与 `frontend/test/unit/strmResults.test.ts` 持续保护查询范围、跳过原因、父子项展开、历史未知数量展示、KeepAlive 停用关闭弹窗与在途请求失效以及桌面端真实 `ElTable` `.hidden-columns` 零幽灵按钮与状态标签；表格与目录树 Tooltip 边界由 `frontend/test/regression/tooltip-containment.test.ts` 真实挂载验证 `qms-contained-tooltip` + `strategy: 'fixed'` 及目录树无原生 `title`/`ElTooltip`；`frontend/test/regression/settings-save-feedback.test.mjs` 精简保留全仓防 `<el-button>` 内手写非右置 `<el-icon>` 守卫（表单内联保存反馈已纳入 `test/components/UserSettings.test.ts`，同步目录保存前置校验已纳入 `test/components/AppSyncDirectoryForm.errors.test.ts`，路由加载无障碍已纳入 `test/router/async-route-component.test.ts`）。
- 上传并发由 `frontend/test/components/AppThreadSettings.upload-concurrency.test.ts` 覆盖默认值、保存回读、整数范围及保存失败提示；后端 `requests`、`controllers` 和 `models` 测试覆盖旧请求兼容、写库失败不生效、默认设置和迁移重试。队列测试使用受控在途任务验证增减并发、暂停后保存与恢复、重复领取及清空后的旧任务，并额外运行相关 `models` 测试的 `-race` 检查。百度网盘和 OpenList 还须通过真实队列与本地 HTTP 替身验证驱动共享状态的并发安全，覆盖范围与命令见[上传和 STRM 处理的验证方式](../architecture/upload-and-strm-processing.md#验证方式)。
- 局部加载遮罩与导航的层级及 144Hz 侧栏动效由 `frontend/test/regression/sidebar-menu-motion.test.ts`（面向 `components/shell/AppSidebar.vue`）保护样式、滚动态与移动端闭合抽屉 `inert` 可访问性契约（已移除侧栏宽度像素公式正则锁）；真实绘制和点击命中需在浏览器复核：分别使用移动和桌面视口，延迟首页、更新页及队列接口，确认移动菜单及背景遮罩可点击、关闭菜单后加载区域仍阻止操作、响应结束后遮罩消失，并确认模态对话框仍覆盖侧栏。路由模块加载骨架和全屏加载不得被局部遮罩规则改变。
- STRM 正则预检由 `frontend/test/utils/strmRegex.test.ts` 与 Go `validation` 包共同读取 [兼容性样例](../../backend/internal/validation/testdata/strm_regex_cases.json)，保护合法 Go 表达式不被前端误拦截、明确不兼容项能提示，以及无法可靠预检的语法交由后端判断。新增样例需同时通过两端测试。
- STRM 原文输入和保存由 `frontend/test/components/StrmRegexInput.test.ts`、`frontend/test/components/AppStrmSettings.test.ts` 保护，覆盖输入法组合、大小写、空白、分隔符、转义、桌面与移动表单保存回读、服务端错误展示和清空列表；随 `pnpm run test` 执行。后端 `controllers` 包以真实保存接口和 SQLite 覆盖原文落库、失败不改旧配置及清空；`models` 包覆盖旧库迁移和迁移重试，`syncstrm` 包覆盖手动文件 / 目录生成、全局继承与自定义覆盖、115 目录缓存 / 预取 / 路径补全中的祖先目录排除。
- 标签输入的折叠、展开、添加和输入保留由 `frontend/test/components/MetadataExtInput.test.ts` 与 `frontend/test/components/StrmRegexInput.test.ts` 保护，同时保留普通名称 / 扩展名的规范化和正则原文的区别，并在 `disabled` 时禁用添加、删除与清空（其中 `MetadataExtInput.vue` 通过 `:closable="!disabled"` 隐藏 `.el-tag__close` 删除按钮）。浏览器检查需覆盖多个控件同时展开时的焦点、添加后的焦点恢复、桌面输入尺寸，以及移动端长名称 / 正则换行和删除操作可达性。
- STRM 列表的清空确认、取消与草稿重置由上述输入组件测试保护；`AppStrmSettings.test.ts` 同时覆盖桌面 / 移动表单四类列表的合并导入、去重、逐项清空、保存回读、导入失败保留原值及导入期间禁止保存。后端 `requests` 和 `controllers` 包覆盖全局扩展名空数组校验、默认值回退、空数组 / `null` / 字段省略时统一落库为空数组，以及保存失败不改内存；浏览器还需复核窄屏按钮换行与就地确认的可达性。
- 仅依赖构建产物的检查使用 `*.check.mjs`，通过独立脚本在 `pnpm run build` 后执行，不能使用 Vitest 测试文件后缀。
- 当包内 Go 测试、前端测试、lint、类型检查和生产构建都无法覆盖明确的长期风险时，优先补充对应测试；无法自动覆盖时，在对应契约文档中写明人工检查步骤和剩余风险。

## 文档验证

文档改动完成后执行（需安装 Lychee 最新正式版）：

```bash
git diff --check
git -c core.quotepath=false ls-files --cached --others --exclude-standard --deduplicate '*.md' '*.markdown' > /tmp/qms-doc-files.txt
lychee --offline --include-fragments --no-progress --files-from /tmp/qms-doc-files.txt
```

`ci.yaml` 的 `docs` job 与 Wiki 发布前检查使用同样的 Git 文件列表和 Lychee 参数，工作流通过 `lycheeVersion: latest` 跟随最新正式版。生成列表时显式设置 `core.quotepath=false`，让中文路径按原名输出；Lychee 的 `--files-from` 按行读取路径，不会还原 Git 默认输出的引号与八进制转义。该设置只作用于本次命令，不依赖开发机或 runner 的全局 Git 配置。扫描已跟踪及未被 Git 忽略的未跟踪 Markdown（包括隐藏目录中的发布说明），检查本地文件、图片和标题锚点，不访问外链。不要改用全仓库递归 glob，以免扫描依赖或本地忽略目录；检查报告写入 runner 临时目录和 job summary。

检查所有相对 Markdown 链接均指向存在的文件或锚点。新增或移动正式文档后，确认仓库中的旧路径和旧名称已更新；修改 AI 入口时，确认两个兼容入口内容完全一致。

涉及 Wiki 时，在主仓库检查 `wiki/` 源文件的普通 Markdown 链接、锚点和图片；发布转换由 Wiki Action 负责，发布后抽查线上链接。旧式 `[[页面名]]` 和 `[[显示名称|页面名]]` 不在本次 Lychee 检查契约内，源文件统一使用普通 Markdown 链接。确认所有内容页可从 `Home.md` 或 `_Sidebar.md` 到达，并被 [Wiki 来源映射](wiki-maintenance.md#页面与来源) 覆盖；必要操作说明不能依赖跳转主仓库 `docs/` 或 README。核对命令示例的语法与参数来源，不为验证文档而在真实实例执行安装、删除或恢复。

同步任务扫描结果前端回归使用 `cd frontend && pnpm exec vitest run test/composables/useSyncTaskStream.test.ts test/components/AppSyncTaskDetail.scan-result.test.ts test/components/AppSyncDirectories.errors.test.ts test/components/FileAndSyncPages.errors.test.ts test/utils/syncRefreshDecision.test.ts`，验证部分完成／扫描不完整／取消、失败范围、历史缺字段、HTTP 降级停止和目录重新可启动；同时运行类型检查及对应文件 lint。这些验证不替代真实网盘分页一致性或 NAS 权限验收。

STRM 后台验证必须分别断言生成结果和后台结果：慢／失败通知不阻塞账本与来源队列，后台失败／取消不改生成计数或水位，旧进度不覆盖终态，删除后的记录和日志不复活。启动中断恢复只说明未知退出，不可当作真实断电持久化验证。详情 snapshot／live complete／HTTP fallback 覆盖后台 pending、成功、失败、已知与未知中断、无需后台及历史缺字段；总耗时取实际较晚终点，不能累加重叠阶段。

后台前端回归沿用上述定向 Vitest 命令，额外覆盖旧任务后台事件／历史删除不清空同目录新任务运行态（包括只收到 HTTP 运行快照的情况）、冻结生成计数和双耗时。`FileAndSyncPages.errors.test.ts` 用真实同步记录组件和延迟 HTTP 响应验证旧快照不覆盖后台完成/失败事件、普通事件合并在途快照、结构事件使在途旧快照失效并合并必要补读（即使补读失败也不复活已删除行或回退旧总数）、过期序号不刷新、失效请求错误不提示，以及 KeepAlive 停用期间忽略 `sync_task_updated` 并在重新激活时拉取最新列表状态。迁移测试同时覆盖 64→65、迁移中断后的重试与新库初始化，重复执行保持已有结果和版本号。

STRM 缓存与队列优化验证使用同一数据和工具链对照旧版、改动前及改动后，分别计数 HTTP、账本查询、路径解析和等待，不以局部阶段耗时替代整轮生成或后台耗时。115 覆盖 600 个已有目录连续三轮、新增 8 个目录、全量重新确认、已知移动、规则改变及空目录详情复用；实际远端一致性仍需真实账号复核。

范围缓存运行 `models` 的 `TestSyncPositionCache*`，覆盖冷构建、热复用、内容变化不失效、位置变化、构建期间写入、取得许可后版本变化、跨轮符号链接及部分清库失败；结合 `syncstrm` 账本部分提交和 `backup` 恢复失败测试。`syncscope`、`scrape`、`syncstrm` 运行相关 race，检查独立刮削并行、同目标与配置修改等待、根链接转向拒绝写入。内存位置版本保守全局失效，位置变化后可能重建其他目录缓存；这不是所有轮次 O(变化量) 的保证。

Windows 路径解析运行 `go test ./internal/strm/scope -run 'Test(ResolveLocalPathWindows|AcquireWindowsDirectoryJunction)'` 及对应 race、vet，覆盖大小写与分隔符别名、未创建祖先、长路径、显式前缀与末尾点／空格名称、文件不能充当父目录，以及目录联接与真实目标互相等待。联接目标自身或祖先名称末尾含点／空格时，重复解析仍保持位置且不与普通名称混淆；名称中间的点和空格继续使用普通路径。文件符号链接用例缺少权限时明确跳过，不能计为通过；刮削 STRM 内容断言按平台路径核对，链接夹具共用 `testfs.Symlink`。其他平台复用原解析实现并检查编译。性能对照使用生产数据库配置和相同资源限制，先用小样本记录完整生成、后台账本及各阶段计时，推算须区分固定开销与数据规模，不能把单轮外推当作大规模实测。

生成队列运行 `TestStrmGenerationQueue*`，在 SQLite 和隔离的 `QMS_TEST_POSTGRES_DSN` 下核对真实 EXPLAIN：LIMIT 5 无额外排序，后续页能按排序键定位；同时覆盖依赖阻塞、重试公平性、NULL 历史时间、64→65、新库、修复和恢复失败。下载重复任务及元数据复制运行 helpers/syncstrm 的元数据测试及 race，验证去重发生在摘要之前、已有安排不增加计数、独立目标并行与别名目标互斥。

## 同步详情与日志性能回归

本组只保留任务与日志的长期行为回归；详情结果展示通过 `AppSyncTaskDetail.scan-result.test.ts` 验证，流状态由组合式函数用例保护。不通过读取 Vue 源文件断言具体模板、CSS 选择器或样式数值，布局在真实浏览器中验收。

长期回归沿用现有 Go 与 Vitest 命令，不提交临时压测服务器或机器相关耗时断言。后端 `models`／`controllers`／`realtime`／`logstream` 保护轻量查询排除结果 JSON、列表及事件只输出摘要、文件与目录失败分页、状态不等待日志、完整行 cursor、实际 HTTP JSON 中未换行尾行的零 cursor、轮转和慢订阅恢复，以及完整纯文本预览、原生 Range、预览与下载的鉴权和路径拒绝。文件身份回归覆盖正常追加、旧 tailer 释放后的同大小及更大替换、历史位置失效与订阅前轮转；Windows／Linux 身份实现须验证相应平台，tailer 并发变化加测对应包 race。存储 JSON 格式和迁移版本不变。

前端 `useSyncTaskStream`、`useLogBuffer`、`useLogScroll`、`AppLogViewer` 和 `SyncTaskFailures` 覆盖首屏独立加载、旧 HTTP 与 patch 过期保护、首屏请求在途时 CLOSED 切换降级与停止保护、日志 CLOSED 单次恢复及成功／显式连接后的下一轮、突发日志有界刷新、超长完整行与未换行尾行继续翻页、历史双向滚动的有界渲染与锚点保持、整页隐藏与不足一屏的等级筛选翻页及等级恢复后的中间页重读、首页及中间页本地提示不影响磁盘重读、慢请求合并与反向滚动、失败原位重试、空日志继续跟随与终态清空后重读、历史不被实时输入替换、携带文件身份的 cursor 重连补读、文件变化时取消旧历史、失败翻页保留正文并重试失败页，以及卸载后的取消；日志工具栏验证图标操作的可访问名称、默认查看与下拉下载的原生 URL。运行类型、ESLint、格式、构建与 `check:build`。集成压测另在隔离临时库和真实浏览器验证万条／十万条日志、大文件及高延迟，记录主线程、状态延迟、缓存和 cursor；小屏核对失败分页与合并按钮布局，完整日志预览确认原生搜索及文本内容。不以原型或 SQLite 结果替代 PostgreSQL、真实 NAS 和完整部署验收。


## 目录配置保存与运行应用

运行 `go test ./internal/directoryops ./internal/strm/config ./internal/synccron ./internal/directoryupload ./internal/controllers ./internal/app`，并定向验证 models 与 backup 的目录操作及恢复用例。并发变更对 directoryops、strm/config、synccron 运行 race，控制器和监控的保存、重载、停止用例补充定向 race；运行相关包 vet 与 `go build ./...`。

长期用例验证普通保存不等待文件占用、位置及规则边界变化保留协调、配置与应用待办原子回滚、同目录先后顺序与幂等重放、旧配置不覆盖任务运行字段、固定应用覆盖集合、失败及重启恢复、慢服务不阻塞其他服务、慢 SQL 不持共享状态锁，以及停止后旧监控不复活。并发夹具用通道控制工作阶段，不依赖精确耗时或偶然的重载次数。PostgreSQL 用隔离 `QMS_TEST_POSTGRES_DSN` 执行 `go test -tags integration ./internal/directoryops -run TestDirectoryApplicationsPostgres -v`，未配置时跳过必须记为未验证。

`TestApplicationsBackOffOnDatabaseFailure` 使用 `testing/synctest` 的虚拟时间与数据库故障夹具，验证应用覆盖集合查询或领取写入失败时不会空转、数据库恢复后继续应用，以及停止服务立即取消退避。配置保存回归验证事务回滚、本地目录创建失败警告和提交后创建目录的行为。

前端复用已有两类响应解析，定向运行目录操作、同步与刮削 API、表单及保存组合式函数用例，核对导航、刷新和请求错误；无新增普通文案、样式或文件结构断言。

## Telegram 与任务受理

运行 `go test -p 1 ./internal/telegram ./internal/taskcontrol ./internal/notificationmanager ./internal/synccron ./internal/controllers ./internal/notification/config ./internal/models ./internal/syncstrm ./internal/backup ./internal/app`；并发变更对 telegram、taskcontrol、notificationmanager、synccron 运行 `-race`，对控制器受理、通知配置、维护停止和同步范围的相关用例补充定向 race，最后运行全后端测试、vet 和构建。

长期回归验证真实 HTTP 的长文本与实体、纯空白分段过滤及末段键盘、图片 multipart、确定失败回退、限流取消和文件释放；同 Token 的代理/渠道/启停/凭据变更去重、重复渠道与撤权准入、慢 Bot 隔离、初始化取消及重复重配排空；受理拒绝、全量意图与范围刷新、独立终结结果，以及慢汇总下的队列推进、容量拒绝和完整结果计数。`TestPolling*` 验证处理完成前不发送下一批确认、重载保留未领取更新、损坏更新隔离与轮询限流取消；`TestQueueLateCancellationPreservesTerminalOutcome` 通过隔离子进程运行真实本地 STRM，验证已完成后取消、已完成后停止、已失败后取消均保留持久终态。测试通过公开接口或传输替身验证行为，不保留一次性的 SDK 对比程序或机器相关耗时断言。

消息与导航回归复用 `telegram/commands_test.go`、`client_test.go`、`runtime_test.go`：保护首页范围与全量顺序、原 ID 和默认全部语义、只读导航的页大小与来源、逻辑大页和全部刮削不漏目录、空状态和零时间、部分受理后中断的真实反馈，以及错误只回复一次且不重复提交。真实 HTTP 验证段落边界、跨段实体、媒体名与正年份加粗、缺失年份省略和六类批次计数；`scrape/scrape_notification_test.go` 验证完成事件使用已保存媒体年份而非识别提示，`notification` 与 `notificationmanager/handlers_test.go` 验证快照不进入 JSON 且其他渠道负载不变。

`telegram/panels_test.go` 通过真实 SDK 和本地 HTTP 保护导航原地编辑、任务单次受理与独立回执、通知不被覆盖、旧回调兼容、查询重试保留参数、多段增长清空旧按钮和收缩仅删除本组消息。回归覆盖明确不可编辑时重建、内容无变化、未知结果不补发、部分成功后的消息追踪与再次清理、会话隔离、历史有界及淘汰后旧按钮仍可用；通过命令处理入口连续处理两次回调，验证分段删除后已排队的点击仍更新原菜单，并保护重建前旧回调、已移除分段关联的会话隔离和有界保留。限流等待使用可控屏障取消，不保留一次性实机夹具或真实凭据。

阻塞回归使用可控查询、慢回复、慢汇总、限流和上传屏障验证取消及退出，复用现有队列结果压力和重载用例；不依赖长时间 Sleep、机器相关耗时门槛或实现结构判断正确性。审查触达的锁范围，确认格式化、SQL、网络和等待在登记／计数锁外；race 只检查数据竞争，不能代替阻塞和退出验证。同 Bot 的同步命令、渠道分发和批次发送仍会串行等待，操作系统文件 I/O 也不保证立即响应取消。手机端按钮排列、真实海报题注、长消息和指定会话中的操作范围需单独进行 Telegram 实机验收，本地 HTTP 通过不能记为实机通过。

性能对照使用同工具链、合法图片、本地 HTTP 替身和相同并发，分别记录请求数、连接数、延迟、分配量、SQL 与队列等待；真实 Telegram、外部代理、PostgreSQL 和 NAS 文件系统另行验收。通知 PostgreSQL 验证运行 `go test -p 1 -tags=integration ./internal/models -run '^TestNotification(Persistence|WriteDeleteSerialization)Postgres$' -v`，未配置隔离 DSN 的跳过不算通过。协议和生命周期见[Telegram 配置](../operations/configuration.md#telegram-通知与控制)，队列和批次见[任务受理](../architecture/sync-orchestration.md#任务受理与命令批次)。
