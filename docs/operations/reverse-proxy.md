# 反向代理与 SSE

> 职责：说明 QMediaSync 管理站的同源部署、SSE 反向代理配置、HTTP/2 并发边界、转发头要求及浏览器写入被拒排因边界。
>
> 权威范围：本文档维护代理层运维配置与转发要求；`trusted_proxies` 信任代理模型、Cookie 与可信来源归属见 [认证会话](../architecture/authentication-sessions.md)，SSE 协议与恢复语义见 [实时事件](../architecture/realtime-events.md)。
>
> 修改时机：修改代理拓扑、SSE 路由、转发头要求或开发环境 `/api` 代理时必须更新本文档。
>
> 相关代码：`backend/internal/config/runtime/configruntime.go`、`backend/internal/httpapi/client_ip.go`、`backend/internal/web/controllers/{origin_policy,settings,event_stream,log_stream,sync_task_stream}.go`、`frontend/vite.config.ts`。

## 同源部署与 SSE 代理要求

生产环境由 QMediaSync 在同一 origin 托管前端，开发环境由 Vite 将相对 `/api` 代理至后端；`axios` 与 `EventSource` 统一使用相对 `/api/...`，**不支持跨 origin Cookie SSE**。`trusted_origins` 只用于明确受控的额外浏览器来源。

三条持久 SSE 路由（`/api/events/stream`、`/api/logs/stream`、`/api/sync/tasks/:id/stream`）要求反向代理关闭响应缓冲、缓存与压缩并提供足够长的读取超时（NGINX 设 `proxy_http_version 1.1`、`proxy_buffering off`、`proxy_cache off`、`gzip off` 与长 `proxy_read_timeout`；Caddy 设 `flush_interval -1`）。

## 浏览器侧 HTTP/2

浏览器与代理之间应启用 HTTPS + HTTP/2（HTTP/1.1 按单 origin 限制约 6 条并发连接，而单页最多同时打开全局、日志与任务详情 3 条 SSE，多标签页易耗尽连接槽导致普通请求排队；后端本身无固定客户端并发上限）。代理至 QMediaSync 上游仍使用 HTTP/1.1 即可，与客户端 HTTP/2 互不冲突。

## 转发头与可信代理边界

后端对 `trusted_proxies` 的完整默认网段、无锁解析模型及热配置接口统一由 [可信来源、可信代理与下载代理](../architecture/authentication-sessions.md#可信来源可信代理与下载代理) 维护。反代运维层必须保证：

- **必须透传原始 `Host`（含非默认端口）**：同源校验直接比对实际 `Host`（不采用 `X-Forwarded-Host`），NGINX 须使用 `$http_host`（不用会丢失端口的 `$host`）。
- **准确传递 `X-Forwarded-Proto` 与 `X-Forwarded-For` / `X-Real-IP`**：多层代理须保持外部实际协议不降级并附带真实客户端 IP（避免多用户共享反代 IP 误触登录限流）；若代理位于公网或非默认私网段，须在「系统设置 → 账号与安全 → 访问与代理」追加对应代理 IP/CIDR，否则转发头将被忽略；同时建议防火墙隔离后端 `12333` 端口减少直连暴露面。

## 不变量

- SSE 路由不得被缓存或缓冲；生产环境不支持跨 origin Cookie SSE。
- 内置 Emby WebSocket 回源保留客户端 `Host`、转义路径与原始查询串及转发追加头，但不得转发 `Connection` 指定的逐跳头；非法请求 Host 的转码重定向按既有拒绝或回源策略处理。
- 仅命中 `trusted_proxies` 的可信代理转发头参与 `Secure` Cookie、同源判断与限流／会话客户端 IP 解析。

## 最小代理配置

以下 NGINX 示例转发至本机 `12333`（SSE location 须位于通用 `/` 之前）：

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

使用 Caddy 时对三条 SSE 路由单独配置 `flush_interval -1`。

## 飞牛影视播放入口

飞牛影视反代固定 HTTP `9005`，应另设独立子域名和完整根路径回源到 `9005`（或实际发布宿主机端口），不要挂在主站子路径下，具体配置见 [飞牛影视反代运维](fnos-proxy.md#容器端口与外部反代)。

## 浏览器写入请求被拒绝

只读查询正常但写操作失败时按 HTTP `403` 响应体 `error_code`（通用包络见 [API 响应与请求错误](../reference/api-response.md)，全量码表见 [请求错误码](../architecture/authentication-sessions.md#请求错误码)）定位边界原因：

- **`REQUEST_ORIGIN_INVALID`**：浏览器 `Origin`（缺失时用 `Referer`）与后端按 `Host` + 实际/受信任 `X-Forwarded-Proto` 计算的外部源不一致，或来源缺失／非法。核查反代是否保留 `$http_host`、是否正确传递多层 `X-Forwarded-Proto` 且反代地址已列入 `trusted_proxies`；**禁止**靠放宽来源校验或伪设 `X-Forwarded-Host` 绕过。
- **`CSRF_TOKEN_INVALID`**：刷新页面重新获取令牌，持续失败重新登录。

诊断记录仅限请求方法、路径、HTTP 状态与错误码，严禁包含 Cookie、CSRF Token、API Key、完整签名 URL 或登录请求体。

## 验证方式

- 运行 `(cd backend && go test ./internal/httpapi ./internal/config/runtime)` 与 `(cd backend && go test ./internal/web/controllers/ -run 'Test.*(Stream|Event|Log|AccessSecurity)')`。
- 在目标反代下订阅三条 SSE 路由，核对连接持续、心跳／事件无缓冲及时到达，以及受信任代理与非受信任直连下 `X-Forwarded-Proto`/`X-Forwarded-For` 解析正确。
