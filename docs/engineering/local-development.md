# 开发调试

> 职责：说明本地前后端开发服务的启动方式、代理配置、常用构建入口与退出方式。
>
> 权威范围：本文档仅维护本地开发与构建入口；编码规范见 [后端开发约定](backend-development.md) 与 [前端开发约定](frontend-development.md)，验证流程见 [验证说明](verification.md)。
>
> 修改时机：调整本地启动参数、Vite 开发代理、依赖最低版本或生产构建命令时必须更新本文档。
>
> 相关代码：`backend/main.go`、`backend/internal/app/`、`frontend/vite.config.ts`、`frontend/package.json`。

## 后端启动

要求 Go 1.27.3 或更新兼容版本（以 `backend/go.mod` 为准）：

```bash
cd backend
go run .
```

若 `config/config.yaml`（及兼容的旧 `config/config.yml`）不存在，后端会启动首次配置向导（监听 `:12333`，本机访问 `http://127.0.0.1:12333`）；保存数据库配置后需重启后端进入正式服务。

## 前端启动

前端依赖基线以 `frontend/package.json` 与 `frontend/pnpm-lock.yaml` 为准（要求 Node `>=26` 与 pnpm `12.x`，本地与 CI 均按主版本选用）。Node 25 起不再内置 Corepack，可通过 npm 安装 pnpm：

```bash
cd frontend
npm install --global pnpm@12
pnpm install
pnpm run dev
```

- **同源开发代理**：前端请求相对 `/api`，Vite 开发服务器将其代理到 `http://localhost:12333`（HTTP API 与 SSE 均经过同源代理）。
- **跨源调试配置**：非发布构建下后端默认允许 `http://localhost:5173`、`http://127.0.0.1:5173` 与 `http://[::1]:5173` 携带登录 Cookie；若更换 Vite 端口或使用自定义开发域名，可在完成初始化后前往网页「系统设置 → 账号与安全 → 访问与代理」配置 `trusted_origins`，保存后免重启热生效。
- **供应链安全与 peer 兼容**：前端依赖升级默认遵循 pnpm 最小发布时间供应链安全策略，未满期版本暂缓升级并保留上一可用版本，仅在用户明确允许时按精确包名与版本添加例外，严禁降低全局门槛；Pinia 4 的必需 peer `@vue/devtools-api` 当前由 `vue-router` 与 pnpm `autoInstallPeers` 传递满足，升级 Pinia 或 `vue-router` 时须同步核查该 peer 与 Vue / TypeScript 的兼容范围。

## 本地构建

后端生产构建默认禁用 Gin MsgPack 支持以减小体积：

```bash
(cd backend && CGO_ENABLED=0 go build -trimpath -tags=nomsgpack -ldflags="-s -w" -o QMediaSync .)
```

前端生产构建（`cd frontend && pnpm run build`）输出至 `frontend/dist`；发布流程、Docker 镜像与离线包会将其放置为运行目录下的 `web_statics/`。

## 退出

- **Linux / macOS**：按 `Ctrl+C` 触发优雅退出。
- **Windows**：在系统托盘找到 QMediaSync 图标右键退出（非发布调试控制台按 `Ctrl+C`）。
