# 反向代理与 SSE

> 职责：说明 QMediaSync 的同源部署、可信代理和 SSE 反向代理配置要求。
>
> 权威范围：本文档维护代理层行为；SSE 消息和恢复语义见 [实时事件](../architecture/realtime-events.md)，Cookie 与可信来源见 [认证会话](../architecture/authentication-sessions.md)。
>
> 修改时机：修改代理拓扑、SSE 路由、可信转发 header、跨源策略或开发代理时必须更新本文档。
>
> 相关代码：`backend/internal/configruntime/configruntime.go`、`backend/internal/httpapi/client_ip.go`、`backend/internal/controllers/origin_policy.go`、`backend/internal/controllers/settings.go`、`backend/internal/controllers/event_stream.go`、`backend/internal/controllers/log_stream.go`、`frontend/vite.config.ts`。

生产环境由 QMediaSync 在同一 origin 托管前端；开发环境由 Vite 将相对 `/api` 代理到后端。当前前端 axios 和 `EventSource` 都使用相对 `/api/...`，不配置跨 origin Cookie SSE。可信来源（`trusted_origins`）与可信反向代理网段（`trusted_proxies`）均持久化在数据库 `settings` 表并通过 `configruntime` 热生效，维护入口为网页 **系统设置 → 账号与安全 → 访问与代理**（`GET/POST /api/setting/access-security`，仅浏览器会话可访问）。`trusted_origins` 只用于明确受控的额外浏览器来源，不应替代同源部署。

`/api/events/stream`、`/api/logs/stream` 和 `/api/sync/tasks/:id/stream` 是持续 SSE 响应。代理必须关闭缓冲并提供足够长的读取超时。NGINX 对应 location 至少设置 `proxy_http_version 1.1`、`proxy_buffering off`、`proxy_cache off`、`gzip off` 和较长 `proxy_read_timeout`；Caddy 使用 `flush_interval -1`。

## 浏览器侧 HTTP/2

在证书、TLS 终止和客户端兼容条件允许时，浏览器到反向代理应使用 HTTPS + HTTP/2。HTTP/1.1 浏览器通常按同一 origin 限制约 6 条并发连接；SSE 会长时间占用其中的连接。当前前端单个页面最多可同时建立全局事件、日志和同步任务详情 3 条 SSE，多标签页或其他长连接可能使后续 SSE 或普通请求排队。

这不是 QMediaSync 后端的 6 客户端限制，后端没有 SSE 订阅数上限。HTTP/2 会在浏览器与代理之间多路复用 stream，避免 HTTP/1.1 的同源连接上限成为 SSE 使用瓶颈。代理到 QMediaSync 的 upstream 仍可使用 HTTP/1.1，因此 NGINX 的 `proxy_http_version 1.1` 与浏览器侧启用 HTTP/2 并不冲突。直接向浏览器暴露默认 HTTP `12333` 端口时，仍存在 HTTP/1.1 连接上限风险。

## 可信代理与转发头处理

后端在全部 Gin 路由装配点统一设置 `SetTrustedProxies(nil)`，由 `httpapi.ClientIP`、`httpapi.RequestScheme` 和 `httpapi.IsHTTPS` 从 `configruntime` 原子读取预解析的 `trusted_proxies` 网段前缀：

- **默认信任网段**：未自定义前，系统默认信任回环与 RFC1918／ULA 私网代理网段：`127.0.0.1/8`、`::1/128`、`10.0.0.0/8`、`172.16.0.0/12`、`192.168.0.0/16`、`fc00::/7`。本机、局域网与常规 Docker 网桥反代开箱即用，同时拦截公网直连客户端伪造转发头。
- **转发头解析规则**：只有当 TCP 直连对端 `RemoteAddr` 命中受信任代理网段时，后端才会采信 `X-Forwarded-Proto`（决定 Cookie `Secure` 与同源协议判断）和客户端 IP 头（优先从右向左解析 `X-Forwarded-For` 并跳过受信任代理链，否则回退 `X-Real-IP`）；未命中受信任网段时忽略所有转发头，直接以 `RemoteAddr` 作为客户端 IP、以实际连接是否 TLS 决定协议。
- **网页热配置与完全禁用**：若反向代理位于公网服务器或非标准网段，前往 **系统设置 → 账号与安全 → 访问与代理**（或调用 `POST /api/setting/access-security`）追加对应代理 IP 或 CIDR，保存后即时生效，无需重启；若希望完全禁用代理头信任，可显式保存空数组 `[]`。
- **Host 保留要求**：同源校验始终使用实际请求的 `Host`（不用 `X-Forwarded-Host` 替代），代理必须保留原始 `Host`（含非默认端口）。仍建议通过防火墙或内网隔离后端 HTTP 监听端口，减少暴露面。

## 不变量

内置 Emby WebSocket 回源保留客户端的 `Host`、转义路径和原始查询串；已有转发头及 `X-Forwarded-For` 追加规则保持兼容，但 `Connection` 指定的逐跳头不得转发。转码重定向遇到非法请求 Host 时按既有拒绝或回源策略处理，不生成无效播放地址。

- SSE 代理不得缓存或缓冲事件流。
- 前端和 API 的生产访问必须同源；本项目不支持跨 origin Cookie SSE。
- 只有命中 `trusted_proxies` 的可信代理传递的 `X-Forwarded-Proto`、`X-Forwarded-For`／`X-Real-IP` 可以参与 Secure Cookie、同源判断与限流／会话客户端 IP 解析。

## 最小代理配置

以下 NGINX 示例将同源流量转发到本机 HTTP `12333`。证书、域名、访问控制和上传体积限制按实际部署补充；SSE 的 location 必须保留在所有 API 路由之前。

```nginx
server {
    listen 443 ssl http2;
    server_name qms.example.com;

    location ~ ^/api/(events/stream|logs/stream|sync/tasks/[^/]+/stream)$ {
        proxy_pass http://127.0.0.1:12333;
        proxy_http_version 1.1;
        proxy_set_header Host $http_host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_buffering off;
        proxy_cache off;
        gzip off;
        proxy_read_timeout 1h;
    }

    location / {
        proxy_pass http://127.0.0.1:12333;
        proxy_set_header Host $http_host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Real-IP $remote_addr;
    }
}
```

使用 Caddy 时，对三个 SSE 路由使用单独的 `reverse_proxy` 并设置 `flush_interval -1`；其他同源请求再代理到 `127.0.0.1:12333`。若代理位于非默认私网段或独立公网主机，须同步在 **系统设置 → 账号与安全 → 访问与代理** 添加该代理 IP／CIDR，否则 `X-Forwarded-Proto` 与 `X-Forwarded-For` 不会被采信。

## 飞牛影视播放入口

飞牛影视反代使用固定 HTTP `9005` 和完整根路径，外部代理应另设子域名，回源到该端口或 Docker 实际发布的宿主机端口；不要回源到管理站端口，也不放在主站子路径下。需要保留原路径、查询和客户端信息，支持 WebSocket 升级、Range 与长流，关闭播放响应缓存和不必要缓冲。可由外部代理终止 HTTPS 并直接回源 HTTP，无需使用自动附加的内置 HTTPS `9006`。

这不会增加管理站 SSE 路由或专用日志站点；管理站仍沿用本页原有配置。证书位置、容器端口和可替换 Caddy 示例见 [飞牛影视反代运维](fnos-proxy.md#容器端口与外部反代)。

## 浏览器写入请求被拒绝

搜索、列表读取正常，但保存、删除或手动启动失败时，先查看失败请求的 HTTP 状态和响应体。HTTP `403` 中的顶层 `REQUEST_ORIGIN_INVALID` 表示来源校验失败；正文 `status` 与 HTTP 状态一致，通用字段见 [公共响应契约](../reference/api-response.md)。其他错误含义见 [请求错误码](../architecture/authentication-sessions.md#请求错误码)。

来源校验比较浏览器 `Origin`（缺失时使用 `Referer`）与后端识别的协议、主机和端口。当前同源判断使用实际请求 `Host`，不会用 `X-Forwarded-Host` 替代它，因此仅设置后者不能修复被改写为 `127.0.0.1` 的 `Host`。

代理应保留浏览器访问的 `Host`，包括非默认外部端口；示例使用 `$http_host`，避免 `$host` 丢失外部端口。TLS 在可信代理终止时，还需传递正确的 `X-Forwarded-Proto`，并确保代理出口地址已包含在「系统设置 → 账号与安全 → 访问与代理」的受信任代理列表中。存在多层代理时，应逐层核对最终到达 QMediaSync 的值，不能以代理之间的内部 HTTP 协议覆盖外部 HTTPS；同时确保传递 `X-Forwarded-For` 以避免多客户端共享代理 IP 触发登录限流。来源缺失或格式无效也会被拒绝，不应直接放宽来源校验来绕过错误。

`CSRF_TOKEN_INVALID`（旧文案“CSRF 校验失败”）则应先刷新页面后重试，持续失败时重新登录。错误截图和诊断记录可以包含请求方法、接口路径、HTTP 状态与错误码，不能包含 Cookie、CSRF Token、API Key、完整 URL 参数或登录请求体。

## 验证方式

- 运行 `(cd backend && go test ./internal/httpapi ./internal/configruntime)` 和 `(cd backend && go test ./internal/controllers/ -run 'Test.*(Stream|Event|Log|AccessSecurity)')`。
- 在代理测试环境订阅三个 SSE 路由，确认连接持续、心跳或事件及时到达，且响应没有代理缓存；核对 `X-Forwarded-Proto` 与 `X-Forwarded-For` 在受信任代理与非受信任直连下的行为。
