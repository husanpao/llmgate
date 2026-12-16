# 线上 9e802f8 部署只读诊断（`ddns.showserver.icu:21007`）

时间：2026-12-16；全程只读，未重启、未改配置/数据。

## 1. 结论

**服务端构建与运行正常，控制台可用；“不可用”最可能是浏览器/代理缓存了旧 `index.html`，其引用的旧 assets 已在重新部署后 404（白屏）。** 用 headless Chrome 实际登录后控制台完整渲染，WS 收到 snapshot/heartbeat/delta，SSE 正常。

不是代码缺陷；无需改代码。修复方式：强刷/清缓存（必要时清反向代理缓存），或按下方命令重建并重启。

## 2. 证据

### 2.1 基础端点

| 路径 | 状态 | 响应头/大小 |
|---|---|---|
| `/health` | 200 | `application/json`，15B `{"status":"ok"}` |
| `/api/version` | 200 | `application/json`，34B `{"version":"1.7.4","commit":"dev"}` |
| `/` | 302 | → `/console/` |
| `/console`、`/console/`、`/console/index.html` | 200 | `text/html`，664B，`Cache-Control: no-cache` |
| `/console/favicon.svg` | 200 | `image/svg+xml`，345B |
| `/console/assets/index-Q8_uOuHt.js` | 200 | `text/javascript`，342617B |
| `/console/assets/rolldown-runtime-BLXQ4ufn.js` | 200 | 779B |
| `/console/assets/utils-K68fU3e7.js` | 200 | 151704B |
| `/console/assets/index-BgWE-ozw.css` | 200 | `text/css`，97668B |

HTML 引用与 assets 哈希一致（`Q8_uOuHt`/`BgWE-ozw`），全部 200，无缺失 chunk（主 JS 只引用 runtime/utils，无动态 import）。

旧构建资源已 404（正常）：

- `/console/assets/index-BrzvtYU8.js` → **404**
- `/console/assets/index-BDi4WWQt.css` → **404**

> 旧 HTML + 新部署 = 白屏。`/console/` 返回 `no-cache`，但 assets 未带 `ETag/Last-Modified`；若浏览器或中间代理未遵守 revalidate，就会继续用旧 HTML。

### 2.2 登录与 Cookie

`POST /api/auth/login`（admin）→ **200**，`Set-Cookie`：

```
lg_session=...; Path=/; Max-Age=604800; HttpOnly; SameSite=Strict
```

无 `Secure`，HTTP 下可正常写入/回传；`Path=/`、`HttpOnly`、`SameSite=Strict` 均正常。无登录循环。

### 2.3 WS / SSE

| 请求 | 结果 |
|---|---|
| `GET /api/dashboard/ws` 无 Cookie | **401** `application/json` |
| 带 Cookie、无 `Origin` | **403**（CSRF/Origin 校验，预期） |
| 带 Cookie + `Origin: http://ddns.showserver.icu:21007` | **101 Switching Protocols** |
| `GET /api/dashboard/stream` + Cookie | 200 `text/event-stream`，收到 `event: snapshot` 与 `event: delta` |

### 2.4 浏览器实测（headless Chrome，只读）

- 页面内登录 **200**；`/console/` 渲染后 `#root.innerHTML` ≈ 56KB，仪表文本正常；
- WS 事件：`open` → `msg:snapshot` ×2 → `msg:heartbeat` → `msg:delta` ×2；
- 控制台唯一 401 是登录前的 `/api/auth/me` 探测（预期），无 JS 异常、无资源 404；
- 截图：`reports/console_diag.png`。

### 2.5 重启与 DB 版本

- `/api/version` 返回 `commit: "dev"`，说明构建时**未注入版本 ldflags**；版本接口不暴露启动时间，无法远程确认重启时刻。
- `user_version` 无法通过现有只读 API 读取；`/api/store` 显示 `cache`/`responses` 等 cask 存在（与 v3 迁移一致），但**不能替代** `PRAGMA user_version`。需在宿主机执行：

```bash
sqlite3 <LITEGATE_DATA_DIR>/litegate.db 'PRAGMA user_version;'
```

## 3. 根因判定

| 可能原因 | 判定 | 依据 |
|---|---|---|
| assets 缺失/哈希不匹配 | 否 | HTML 与 5 个资源全部 200、哈希一致 |
| 404 / 白屏 | 仅“旧 HTML 缓存”场景 | 旧 JS/CSS 已 404，新资源正常 |
| Secure Cookie 导致登录失效 | 否 | Cookie 无 `Secure`，登录 200 |
| WS/SSE 代码缺陷 | 否 | 101 + snapshot/heartbeat/delta；SSE 正常 |
| 服务未重启/旧二进制 | 部分：`commit=dev` 不可判定 | 资源已是新构建；建议核对启动时间 |
| 代码缺陷 | 否 | headless 登录后完整可用 |

## 4. 修复建议（不改数据、不重启即可先验证）

1. 浏览器 **Ctrl+Shift+R** 强刷，或清站点缓存后重开 `/console/`；确认 Network 中加载的是 `index-Q8_uOuHt.js` 且 200。
2. 若有 Nginx/CDN，确认 `/console/` 不被缓存（当前源站为 `no-cache`），并对 `/console/assets/*` 关闭启发式缓存或加 `ETag`。
3. 需要重建时（在仓库根）：

```bash
cd web && npm ci && npm run build && cd ..
go build -trimpath -ldflags "-X main.version=1.7.4 -X main.commit=$(git rev-parse --short HEAD)" -o bin/litegate ./cmd/litegate
# 或 Docker
docker compose build --no-cache && docker compose up -d
```

4. 重建后核对：`/api/version` 的 `commit` 应为实际提交（当前为 `dev`）；`/console/` 引用哈希应与 `web/dist/assets` 一致。

## 5. 未做/限制

- 未重启服务、未修改任何配置或数据；
- 无法远程读取 DB `user_version` 与进程启动时间，需宿主机权限确认；
- 未验证用户侧具体浏览器缓存状态，但服务端所有证据与 headless 实测均正常。
