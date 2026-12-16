# 刮削命名模板与其他类型 NFO 契约

> 职责：定义刮削命名模板的配置回填、渲染与回退、三层路径安全、NFO 日期格式及「其他」类型 NFO 解析契约。
>
> 权威范围：本文档唯一维护模板渲染回退、生成 NFO 的 `dateadded` 格式及「其他」类型 NFO 解析；可用变量见 [模板实现](../../backend/internal/scrape/template.go) 与 [`ScrapeMediaFile`](../../backend/internal/models/scrapemedia.go)，字段见 [数据库 schema](database-schema.md)，用户变量表见 [Wiki 维护](../engineering/wiki-maintenance.md)。
>
> 修改时机：修改命名模板配置回填、旧语法/Pongo2 v6 渲染与回退顺序、三层路径安全清理、NFO `dateadded` 格式或「其他」类型 NFO 解析规则时必须更新本文档。
>
> 相关代码：`frontend/src/views/scrape/{AppScrapePaths,AppScrapePathForm}.vue`、`backend/internal/scrape/{template,scrape_movie,scrape_tvshow,scrape_season,scrape_episode,rename_movie,rename_tvshow}.go`、`backend/internal/scrape/{config/command.go,rename/}`、`backend/internal/web/requests/scrape_path_test.go`、`backend/internal/mediautil/nfo_{decode,movie,tvshow,season,episode}.go`。

## 配置表单

新增刮削目录时，仅当用户主动切换媒体类型才应用默认模板；编辑回填原样保留已保存的 `folder_name_template` 与 `file_name_template`（含新旧语法及空串），不因加载媒体类型重设。

## 模板渲染流程

生成新文件夹名与文件名时按以下顺序渲染：

1. **语法判定**：模板同时包含 `{{` 与 `}}`，或包含 `{% if` 时按 **Pongo2 v6 新语法**渲染；否则按**旧语法**变量替换。
2. **变量替换与保留**：旧语法先替换旧语法变量，残留的单花括号占位符继续按新语法变量名取值补齐（如 `{videoFormat}` 等价于 `{{videoFormat}}`）。仍无法取值的占位符原样保留并写 WARN 日志（`命名模板 ... 中的变量 ... 无法取值，已原样保留`）；`{tmdb_id}` 生成的 `{tmdbid-157336}` 含数字与连字符，不当作占位符。
3. **逐层清理与空值回退**：按 `/` 与 `\` 拆分逐层去首尾空白并丢弃空层级、`.`、`..`；清理后为空时触发回退。

**Pongo2 v6 沙箱与转义**：新语法通过隔离专用 `scrapeTemplateSet` 渲染，绑定始终拒绝读盘的 `noopTemplateLoader` 并经 `BanTag` 禁用 `ssi`、`include`、`extends`、`import`、`macro`、`lorem` 以及 `for`、`set`、`with`、`filter`、`spaceless`、`ifchanged`、`cycle`、`widthratio`、`block` 共 15 类文件加载、宏、随机文本、循环/赋值与内部缓冲标签，同时经 `BanFilter` 禁用 `center`、`ljust`、`rjust`、`stringformat`、`floatformat`、`truncatechars`、`truncatechars_html`、`truncatewords`、`truncatewords_html`、`join`、`escapejs`、`addslashes`、`urlize`、`urlizetrunc`、`wordwrap` 共 15 个无界、指数放大或易 panic 的内置过滤器；`executeNewTemplate`（由 `renderNewTemplate` 调用）在解析前先校验原始模板长度上限（`4096` 字节），渲染写入超出 `4096` 字节输出上限时立即触发 panic 中断执行并由 `defer recover()` 捕获返回错误（`renderNewTemplate` 记日志并返回空串触发回退，防止 Pongo2 忽略 writer 错误导致循环或内存放大），彻底阻断 SSTI 任意宿主机文件读取、未捕获 panic 与 CPU/OOM DoS；合法变量表达式（如 `{{ title }}`）与条件控制流（如 `{% if %}`）正常运行。普通变量默认 HTML 转义（如标题 `A&B` 经 `{{ title }}` 输出 `A&amp;B`，显式 `{{ title|safe }}` 输出 `A&B`）。升级不批量改名已有文件。

## 渲染为空时的回退与互通规则

- **留空语义**：`file_name_template` 留空保留原文件名；`folder_name_template` 留空保留原文件夹名，但散放电影（来源端无影片文件夹）由调用方以 `{title} ({year})` 生成，再为空时回退不含扩展名的视频文件名。
- **扩展名与 `original_name`**：文件名模板产物不含扩展名，最终追加原扩展名；`fileExt` 已含点号，因此需保持原名时应留空而非填 `original_name`，避免扩展名重复。
- **显式模板为空回退顺序**（旧语法未知占位符原样保留，不算空结果；显式模板全空回退时向 `app.log` 记 WARN `命名模板 ... 的变量全部为空，保留原名称`，字段本身留空不记警告）：

|位置|回退顺序|
|---|---|
|电影文件夹名|来源端原文件夹名 → 视频文件名（不含扩展名）|
|电视剧文件夹名|来源端原文件夹名 → 剧集名称 → 视频文件名（不含扩展名）|
|电影与单集文件名|来源端原文件名（不含扩展名）|

- **新旧语法互通与格式**：除旧语法专有格式（`{tmdb_id}`→`{tmdbid-157336}`、`{bitrate}`→`20Mbps`、`{season_number}`/`{episode_number}` 不补零）外，单花括号可混用新语法变量名；当前媒体类型不支持的变量（如电影里的 `{season_episode}`）按取不到值原样保留。
- **演员变量**：`{actors}`（现用）与 `{actor}`（历史别名）取值一致，新旧语法均可用：无演员为空串，1–2 位以 `, ` 连接，3 位及以上输出 `多人演员`。

## 三层路径安全

命名模板与二级分类名均作外控输入，执行三层防护：

1. **保存时校验**（`internal/scrape/config/command.go`）：`folder_name_template`、`file_name_template` 限制长度不超过 `4096` 字节并拒绝绝对路径、`\` 与 `..` 片段；二级分类名须为单层目录名，拒绝分隔符、`.`、`..` 及纯空白（详见 [请求校验约定](../engineering/request-validation.md)）。
2. **取值时清理**：渲染结果与分类名经 `helpers.SanitizePathSegments` 丢弃空层级、`.` 与 `..`（含网盘逻辑路径，截断 TMDB/NFO 注入字符）。
3. **落盘前边界校验**：建立剧集/季目录前经 `helpers.EnsureWithinDir` 校验仍处目标根目录内（越界则失败并记 ERROR）；本地二级分类目录使用 `helpers.SafeJoin`。

### 目标冲突、回滚与源目录清理防线

- **目标冲突与合法重试**：本地／115／OpenList／百度网盘四类驱动在整理移动／复制／链接及回滚 `MoveFiles`/`Rename`/`ExistsAndRename` 阶段遇到目标路径已存在不同文件时均显式报错，拒绝覆盖或绑定无关 `VideoFileId`（本地移动优先调用单次内核原子 `platform.RenameNoReplace` 仅跨设备错误回退 `O_CREATE|O_EXCL` 独占复制，仅在不支持原生 `RenameNoReplace` 的平台或文件系统才对普通文件尝试 `os.Link`+删除并最终退回进程内互斥复检，旁车文件同受防覆盖保护且 `ExistsAndRename` 先经 `os.Lstat` 检查条目并在符号链接／重解析点时经 `os.Stat` 验证目标可达（悬空软链直接报错中止，防止复制模式回滚误删整理目录唯一副本）；115 复制视频／字幕／图片／NFO 与 OpenList 移动／复制在异名跨目录两步法前同步预检中转原名，115 复制优先采用 `CopyWithResult` 新 ID 并校验异于源文件 ID，OpenList 视频与旁车重命名统一使用 `RenameNoReplaceContext` `overwrite:false`；百度网盘 `Rename`/`RenameBatch`/`Move`/`MoveBatch`/`Copy`/`CopyBatch` 统一传 `ondup=fail`；三类云盘预检仅将明确不存在错误——含 OpenList `APIStatusError.IsNotFound()`——视为缺失，其余错误直接失败关闭，115 单文件重命名冲突由 115 服务端约束）；仅确认是同一文件（同路径、同 inode／同软链目标、同 115 `file_id`、同百度 `fs_id`）或本条未与其他刮削记录共享 `Media`/`MediaEpisode` 的已落库整理产物（含已落库旁车）的合法幂等重试时放行。
- **源目录清理保护**：整理后清理源目录（`RemoveMediaSourcePath`）时，无论媒体类型及是否开启 `ForceDeleteSourcePath`，只要源目录下存在任意子目录或其他视频文件即拒绝删除。

## 生成 NFO 的日期

电影、电视剧、季与单集新生成 NFO 中，`dateadded` 使用生成时刻北京时间（UTC+8），格式为 `YYYY-MM-DD HH:mm:ss`（如 `2026-10-18 09:53:03`），与 Emby 一致；`premiered`、`releasedate`、`aired` 保持年月日格式。升级不重写既有 NFO，重新刮削后生效。

## 媒体类型为「其他」的 NFO 契约

「其他」类型固定为仅整理（不查 TMDB），全部元数据取自视频同目录 NFO：

- **NFO 发现**：接受 `<视频文件名>.nfo`、`movie.nfo`、`tvshow.nfo`、`season.nfo` 与 `season*.nfo`；缺失时跳过该视频并在扫描完当前目录后记 WARN 统计跳过数。
- **解析与容错**：按根节点 `movie` / `tvshow` / `season` / `episodedetails` 分派（其它根节点失败）；支持 XML 声明的非 UTF-8（如 GBK）编码；带单位数值（如 `120 min`、`8.6 分`）提取数字重试并记 WARN，无数字按空值处理。
- **字段取值顺序**：
  - 标题：`title` → `originaltitle` → `sorttitle` → 不含扩展名视频文件名；
  - 年份：`year` → `premiered` → `releasedate` → `aired`；
  - 番号：`num` → `uniqueid[type=num]` → `code` → `id`（`code`/`id` 仅接受同时含 Unicode 字母和数字且非 `tt<数字>` IMDb 形式的值）；命中已有刮削记录且缺番号/演员时用 NFO 补全而不覆盖已有值。

## 不变量与验证

- **核心不变量**：仅刮削（`only_scrape`）不触发重命名或模板渲染；Pongo2 命名模板必须经 `noopTemplateLoader`、`BanTag` 与 `BanFilter` 彻底禁用 `ssi`/`include`/`extends`/`import`/`macro`/`lorem`/`for`/`set`/`with`/`filter`/`spaceless`/`ifchanged`/`cycle`/`widthratio`/`block`（15 个标签）及 15 个无界、指数放大或易 panic 内置过滤器，在解析前限制原始模板不超过 `4096` 字节，并在输出超过 `4096` 字节时立即 panic 中断且由新语法渲染出口 `defer recover()` 捕获回退；渲染清理后禁止为空或塌回目标根目录、禁止含 `.` / `..` 层级；旧语法未命中占位符原样保留。
- **验证命令**（命令边界见 [验证说明](../engineering/verification.md)；跨网盘落盘结果仍需人工在 115 / OpenList / 百度各核验一次）：

```bash
(cd backend && go test -race ./internal/scrape/... ./internal/mediautil ./internal/web/requests ./internal/helpers)
```

> 契约覆盖范围：覆盖新旧模板语法渲染、空值回退与变量互通、`scrapeTemplateSet` 拒绝 15 类危险/循环/缓冲标签与 15 个无界/指数放大/易 panic 内置过滤器、原始模板与输出双 `4096` 字节上限及 panic 立即中断与 `defer recover()`、三层路径安全清理与根边界约束、「其他」类型 NFO 解析与番号识别及日期格式契约。
