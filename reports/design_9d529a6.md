# 前端设计稿 `9d529a6` 集成验收

## 1. 分支

| 项 | 结果 |
|---|---|
| 前端 bundle | 校验通过，`dashboard-redesign` = `9d529a6` |
| 远端 | `origin/dashboard-redesign` = `9d529a6` |
| 集成分支 | 从 main `f8b1f8a` 建 `dashboard-design-integrated`，merge `9d529a6`，**无冲突** |
| commit | **`9ff57e3`**，已推 `origin/dashboard-design-integrated` |
| main | **暂未合并**（等后端 `dashboard-realtime` 收口 bundle 一起合） |

## 2. 构建与测试

| 项 | 结果 |
|---|---|
| `npm ci` | 通过 |
| `npm test` | **55/55**（6 个测试文件） |
| `npm run lint` | 0 warning / 0 error（201 文件） |
| `npm run build` | 通过 |
| `go test ./...` | 串行复跑全部通过 |
| `go build` | 通过 |

注：首次与 `npm run build` 并行跑 `go test` 时 `internal/webui/server` 失败，原因是 embed 的 `internal/webui/static` 正被前端构建重写（产物竞态）；构建结束后 `-count=1` 复跑全绿。

## 3. 浏览器 E2E：19/20 PASS

| 检查 | 结果 |
|---|---|
| admin 6 KPI | 请求速率/延迟 P95/Token 吞吐/错误率/在途·并发/成本·分钟 全部渲染 |
| admin 图表 | dashboard **12 canvas**，4 秒内 9 个随 WS delta 变化 |
| 4 范围 | 实时 5 分钟 / 1 小时 / 24 小时 / 7 天，切换均成功 |
| 暗色 | 菜单切换成功，`html.dark` 生效 |
| 实时页 | 在途请求 / 最近完成 / 事件与背压 / 脱敏 / 50ms 文案齐全，**3 mini 图** |
| token 滚动 | 3 次采样文本均变化；pause 后文本冻结、resume 恢复 |
| 清屏 | 正文长度 1467 → 1079（TokenStream 清空） |
| 脱敏 | `脱敏：开 → 关` 可切换 |
| 旧 `/console/live` | 2 SSE 订阅者 + 持续流量：`/api/health=200`，日志无 panic/concurrent map |
| 横向溢出 | 无（`scrollWidth <= clientWidth`） |
| viewer | `scope=user`，只收到自己请求（22 帧，key 仅 `golden-tmp-design-viewer`），无「路由拓扑」，未请求 admin 接口 |
| viewer 正文锁定 | 页面提示「正文默认不下发…」 |
| WS→SSE | 阻断 WS 后自动请求 `/api/dashboard/stream`，页面正常 |

### 失败项（1）

**`viewer_session_delta_text` FAIL**：viewer 的 WS `session.delta` 仍带正文，19 帧有文本，样例 `"part-14 "`。
后端当前代码中没有 `live_text_for_users` 设置（`grep` 全仓 0 命中），因此未做服务端过滤；等架构师 `dashboard-realtime` 收口 bundle 补齐后需复测。

## 4. `top_models` / `top_routes`

`top_models=['qwen4-35b-a3b']`、`top_routes=['qwen4-35b-a3b']`，**当前数据下完全重复**。原因是测试配置 route 名与 upstream model 名相同；两个维度字段独立，但在该配置下展示冗余，建议前端在名称集合完全相同时合并/隐藏其一，或后端 top_routes 用 route 别名区分。

## 5. 预览实例（保持运行）

- 地址：`http://127.0.0.1:4121/console/`
- admin：`admin` / `goldenDesign2026`
- viewer：`golden-tmp-design-viewer` / `designViewer2026`
- mock 上游 `127.0.0.1:18091`，持续流量每 0.6s 交替 admin/viewer 流式请求。
- 未改线上 `:21007`。

截图：

- [admin dashboard](computer:///workspace/go-src/reports/design_admin_dashboard.png)
- [live 页](computer:///workspace/go-src/reports/design_live_page.png)
- [viewer live](computer:///workspace/go-src/reports/design_viewer_live.png)
- [SSE 回退](computer:///workspace/go-src/reports/design_fallback_sse.png)

## 6. 待办

- 后端 `dashboard-realtime` 收口 bundle：`live_text_for_users` 服务端过滤（viewer delta 去正文）。
- 两侧到齐后一起合 main/push。
