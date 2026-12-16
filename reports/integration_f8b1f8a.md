# dashboard 前后端集成验收（`dashboard-integrated`）

## 1. 分支与合并

| 项 | 结果 |
|---|---|
| 前端 bundle | `673ebb4` 校验通过，`origin/dashboard-redesign` 已存在该 commit |
| 集成分支 | 从 `origin/main` `9e802f8` 建 `dashboard-integrated` |
| merge backend | `fc094fc`（含 `d166254`、`83227ac`） |
| merge frontend | `673ebb4` |
| 冲突 | **无**，合并提交 `f8b1f8a` |
| 远端 | `origin/dashboard-integrated` = `f8b1f8a` |
| main | 已快进合并并推送：`origin/main` = **`f8b1f8a`** |

## 2. 构建与测试

| 项 | 结果 |
|---|---|
| `go test ./...` | 全部通过 |
| `npm ci` | 通过（Node 22 对 engines≥26 仅警告；HOME 不可写，使用临时 npm cache） |
| `npm test` | **45/45 通过**（4 个测试文件） |
| `npm run lint` | **0 warning / 0 error**（169 文件） |
| `npm run build` | 通过，产出 `index-B5jMl6QJ.js`、`echarts-UzWhNXOj.js` 等 |
| `go build` | 通过（22.8 MB） |

## 3. 浏览器 E2E：10/10 PASS

| 检查 | 结果 |
|---|---|
| admin ECharts 数量 | **13 个 canvas**（≥8） |
| 图表随 WS delta 更新 | 4 秒内 **10/13** 个 canvas 变化 |
| KPI 非零 | cards 含 `active_streams=1`、`p50_ms=1000` 等，DOM 有数值 |
| 实时面板生命周期 | 80 条 session 事件，`start/first_token/delta/end` 齐全 |
| token 递增 | 7 个请求的 delta tokens 单调递增，样例 `[2,4,6,7,9,11,13,14]` |
| 面板渲染 | 页面含流式文本/模型名 |
| 旧 `/console/live` | 1 浏览器页 + 2 SSE 订阅者 + 持续流量：`/api/health=200`，服务日志无 panic/concurrent map |
| viewer 隔离 | `scope=user`，未请求 `/api/users|credentials|keys|backups|settings|store|redact` |
| viewer 页面 | 正常渲染（1667 字符） |
| WS 阻断回退 | 自动请求 `/api/dashboard/stream`，页面可用 |

截图：

- [admin dashboard](computer:///workspace/go-src/reports/e2e_admin_dashboard.png)
- [live 页](computer:///workspace/go-src/reports/e2e_live_page.png)
- [viewer](computer:///workspace/go-src/reports/e2e_viewer_dashboard.png)
- [SSE 回退](computer:///workspace/go-src/reports/e2e_fallback_sse.png)

## 4. 预览实例（保持运行）

- 地址：`http://127.0.0.1:4118/console/`
- admin：`admin` / `goldenPreview2026`
- viewer：`golden-tmp-viewer` / `viewerPass2026`
- 上游：`127.0.0.1:18091` 确定性 mock；持续流量脚本每 0.6s 交替 admin/viewer 流式请求，图表与实时面板持续更新。
- 未部署、未改线上 `:21007`。

## 5. 遗留

- 无功能性遗留；Node 版本低于 `engines` 要求（22 < 26）仅警告，构建/测试正常。
- 会话 `delta.tokens` 按请求递增、跨请求重置属预期（每个 request_id 独立）。
