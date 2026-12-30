# QMediaSync 系统公告分支

本分支为独立孤儿分支（无主仓库源码历史），仅用于维护 QMediaSync 首页展示的系统公告文件 `desc.json`。

- **直连地址**：`https://raw.githubusercontent.com/chen8945/QMediaSync/announcements/desc.json`
- **内置加速源**：`https://gh-proxy.968899.xyz/https://raw.githubusercontent.com/chen8945/QMediaSync/announcements/desc.json`

## 字段规范

`desc.json` 顶层必须是 JSON 数组（无公告时填 `[]`，前端会自动隐藏公告卡片）：

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `id` | `number` | 是 | 唯一正整数，新增公告递增（避免重复） |
| `title` | `string` | 是 | 公告标题，简洁明确 |
| `content` | `string` | 是 | 公告正文，支持原生 Markdown（换行请写成 `\n`） |
| `time` | `string` | 否 | 发布时间展示文案（如 `2026-03-04 19:00:00` 或 `2026-03-04`） |
| `level` | `string` | 否 | 语义级别：`info`（默认，可省略）、`warning`（提醒）、`danger`（重要） |
| `pinned` | `boolean` | 否 | 为 `true` 时前端自动置顶展示并显示「置顶」标签 |

## 编写原则

1. **优先使用标准 Markdown**：使用 `**加粗**`、有序/无序列表、`` `行内代码` ``、`>` 引用块与 `[文字](https://...)` 链接，自动适配 QMediaSync 全部 6 套亮/暗主题。
2. **禁止硬编码内联样式**：不要手写 `style="color:..."`、`background`、超大 `font-size` 或 `<font>` 标签，避免在深色主题下文字隐身或破坏卡片排版；需要醒目提醒请使用 `level`、`pinned` 与引用块。
3. **控制标题层级**：首页已有页面 `<h1>`、卡片 `<h2>` 与公告标题 `<h3>`，正文内如需分小节请使用 `####` 或 `**加粗**`，避免使用 `#` / `##`。
4. **外链与安全**：链接优先使用完整 `https://` 地址，前端会自动通过 `DOMPurify` 清洗并补齐 `target="_blank" rel="noopener noreferrer"`；禁止放入脚本或危险协议。
5. **校验 JSON 格式**：提交前确保为合法 JSON（双引号规范、无尾逗号、正文换行使用 `\n`），且单文件体积控制在 `1 MiB` 以内。

## 示例模板

```json
[
  {
    "id": 1,
    "time": "2026-12-30 12:00:00",
    "title": "版本更新提醒",
    "level": "info",
    "pinned": false,
    "content": "新版本已发布，支持 **Markdown 公告** 与内置加速源兜底。\n\n详见 [使用手册](https://github.com/chen8945/QMediaSync/wiki)。"
  }
]
```

## 生效与缓存说明

提交推送到 `announcements` 分支后，各客户端会在缓存过期后自动获取最新内容（上游 `raw.githubusercontent.com` CDN 约 5 分钟、内置加速源 60 秒、QMediaSync 服务端内存缓存 15 分钟并支持 `ETag` / `304` 续期）。
