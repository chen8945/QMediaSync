# 飞牛影视反代运维

> 职责：说明飞牛影视反代的运行范围、热应用与重启边界、路径映射规则、固定端口与证书边界、容器／外部反代约束及缓存限制。
>
> 权威范围：本文档仅维护飞牛反代的部署、运行与架构约束；接口格式、接管判定与回退契约见 [飞牛影视反代 API](../reference/fnos-proxy-api.md)，数据表结构见 [数据库 schema](../reference/database-schema.md#fnos_proxy_configs)，`CertReloader` 机制见 [配置、密钥与日志](configuration.md#已有-https-监听的-tls-证书热重载)。
>
> 修改时机：修改飞牛反代启用／应用生命周期、路径映射规则、固定端口（`9005`/`9006`）、外部反代示例、来源缓存或备份边界时必须更新本文档。
>
> 相关代码：`backend/internal/app/proxies.go`、`backend/internal/proxy/fnos/`、`backend/internal/proxy/http/tls_reload.go`、`backend/internal/helpers/config.go`、`backend/internal/web/controllers/fnos_proxy.go`、`frontend/src/components/media-library/{FnosProxySettings,FnosPathMappings}.vue`。

## 范围与默认行为

飞牛影视反代在独立端口透传飞牛影视，并在可靠识别 STRM 后复用 QMediaSync 现有取链与播放策略：

- 当前接管覆盖 Emby 兼容协议与飞牛影视 0.9.8 原生网页 STRM 直播放接口（其余客户端／版本以实际响应为准）；飞牛账号被禁用、禁播或要求转码时绝不强行改直播放，下载严格遵守禁止下载策略，边界见 [播放接管与回退](../reference/fnos-proxy-api.md#播放接管与回退)。
- 功能默认关闭，不新增 YAML、环境变量、飞牛管理员代登录或独立媒体库扫描，配置独立存库（`fnos_proxy_configs`）。

## 配置应用与生命周期

- **热应用边界**：通过 `GET/POST /api/setting/fnos-proxy` 保存入库后即时应用飞牛模块（不重启主站或 Emby 302）；启停、上游地址或路径映射变化会重建飞牛实例（中断当前模块播放与 WebSocket 并清空来源缓存；健康同配置重复保存不重建）。
- **错误状态语义**：新实例校验／构造失败发生在停止旧实例前；进入切换后失败不自动回退。状态字段 `restart_required` 在此模块表示配置未应用（结合 `last_error` 定位），普通配置保存无需重启进程；仅首次新增证书开启 HTTPS `9006` 监听或数据库恢复／清库仍须按流程重启。本模块不新增 SSE 实时诊断面板。

## 路径映射

映射仅用于服务端本地读取 STRM 文件（`fnos_root → local_root`，Docker 中 `local_root` 为容器内路径，fnOS 原生包须已授权对应共享目录访问），不改写播放 URL、不修改或删除远端文件：

- **解析优先序**：显式前缀映射优先（映射到不可读文件时直接放弃，不猜其他同名文件）；无显式映射时仅尝试可信输出根的相同路径或具备可靠来源身份且唯一确认的有限候选。

## HTTP 与内置 HTTPS

| 协议 | 监听端口 | 监听主机来源 | 故障与冲突策略 |
| --- | --- | --- | --- |
| HTTP | 固定 `9005` | 继承主站 `httpHost` | 与主站／Emby 302 配置端口冲突时绑定前拒绝并报错；绑定失败导致模块停止 |
| HTTPS | 固定 `9006` | 继承主站 `httpsHost` | 统一通过 `helpers.ResolveTLSCertPair()` 查找成对 `server.crt`/`server.key` 并接入 `CertReloader` 自动热重载（详见 [TLS 证书热重载](configuration.md#已有-https-监听的-tls-证书热重载)）；缺文件或失败仅关闭 HTTPS 并报错，**HTTP `9005` 继续运行** |

上游地址协议与反代入口独立；上游 HTTPS 默认强制校验证书，不沿用 Emby `insecure_skip_verify` 跳过校验。

## 容器端口与外部反代

容器与外部反代不会随网页保存自动重配；Docker 须显式映射（如 `-p 9005:9005` 或宿主机映射 `19005:9005`，按需映射 `9006:9006`），并同时挂载可读取 STRM 文件的目录。

外部反代须使用**独立子域名 + 完整根路径**直指飞牛 HTTP 端口（不要挂到 QMediaSync 管理站子路径下，也不要跳过 QMediaSync 直指原飞牛服务）；需开启 WebSocket 升级、长连接、Range 与流式透传，关闭播放跳转或鉴权响应缓存。HTTPS 在外层终止时直接回源 HTTP `9005` 即可，Caddy 最小示例：

```caddyfile
video.example.com {
    reverse_proxy 127.0.0.1:9005
}
```

管理站仍沿用 [反向代理与 SSE](reverse-proxy.md)，不为飞牛新增管理 SSE 路由。

## STRM 地址、缓存与备份边界

- **内部转交与外链透传**：已核实属于本实例的 STRM URL（支持一层成对双引号／单引号／反引号）内部直接转交现有取链入口（保留对应 UA、缓存、多端播放与流代理）；外部 OpenList `/d/...` 等其他 HTTP URL 按原地址跳转（须确保 CDN 对客户端可达）。兼容详情与列表在包含唯一已探测 STRM 源时对齐时长，外挂字幕地址补齐但内容仍经飞牛鉴权；原生网页仅在文件与 STRM 路径均核对时替换直接播放地址并保留飞牛 UA。
- **来源缓存与预加载**：进程内来源缓存固定 **24 小时过期、上限 256 条**（每次接管仍实时核对飞牛账号权限与文件状态；停机／重建清空）。开启全局 [STRM 预加载](configuration.md#strm-预加载) 后，兼容详情在停留约 `2s` 后准备链接（优先复用已认证设备映射 UA，首次或重连用当次合法 UA，本地代理用固定 UA；原生裸播放因缺可靠会话不触发下一项预加载，详情见 [预加载观察与限制](../reference/fnos-proxy-api.md#预加载观察与限制)）。
- **备份与迁移**：数据库逻辑备份包含 `fnos_proxy_configs`（开关、上游与映射），**不包含**内存来源缓存、TLS 证书、STRM 文件或平台目录授权；旧 schema 备份无飞牛配置，恢复后保持默认关闭。

## 不变量

- 默认关闭并独立存库，不修改既有 Emby 302、同步、刮削或主站生命周期；固定 HTTP `9005` / HTTPS `9006` 端口冲突与配置校验在停止旧实例前完成，缺少 TLS 证书仅关闭 HTTPS 并保持 HTTP `9005` 继续运行。
- 上游 HTTPS 默认强制校验证书、不继承系统代理；QMediaSync 会话与 CSRF Cookie 绝不发往飞牛上游，飞牛响应也不得覆盖保留 Cookie；管理员配置与播放鉴权各自独立且禁止下载策略不可绕过。
- 路径映射与来源缓存仅在本地核实身份并转发 STRM 取链，绝不修改或删除远端文件、不缓存明文凭据或权限结果；协议与接管细则见 [飞牛影视反代 API](../reference/fnos-proxy-api.md#不变量)。

## 验证方式

- 按 [验证说明](../engineering/verification.md) 与 [飞牛影视反代 API](../reference/fnos-proxy-api.md#验证方式) 运行后端回归与前端检查：
  `(cd backend && go test -race ./internal/proxy/fnos ./internal/proxy/playback ./internal/proxy/http ./internal/app ./internal/web/controllers ./internal/web/requests ./internal/models ./internal/backup)`。
- 变更端口、反代配置或接管路径后，须按 [飞牛影视反代 API](../reference/fnos-proxy-api.md#验证方式) 实机复核飞牛登录、兼容／原生 STRM 播放、WebSocket、Range 拖动、外挂字幕与禁止下载边界。
