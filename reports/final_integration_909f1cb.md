# 前端设计稿 + 后端收口 最终集成（`909f1cb`）

## 1. 合并与分支

| 项 | 结果 |
|---|---|
| 后端 bundle | 校验通过，`dashboard-realtime` = `d872c0f` |
| 远端 | `origin/dashboard-realtime` = `d872c0f` |
| 集成分支 | `dashboard-design-integrated` merge `d872c0f`，commit **`909f1cb`** |
| main | 快进到 **`909f1cb`** 并已推送（`f8b1f8a..909f1cb`） |

## 2. 构建与测试

| 项 | 结果 |
|---|---|
| `npm ci` | 通过（临时 HOME，规避只读 HOME） |
| `npm test` | **55/55**（7 文件） |
| `npm run lint` | 0 warning / 0 error（183 文件） |
| `npm run build` | 通过 |
| `go test -count=1 ./...` | 全部通过 |
| `go build` | 通过 |

## 3. 收口契约 13/13 PASS

| 检查 | 结果 |
|---|---|
| `live_text_for_users=false` | viewer `session.delta` 全空（4 帧 0 文本）；viewer 帧无 `credential`/`user`；admin 仍有正文 `stream-ok` 与 `tokens=3` |
| 默认 `true` | viewer delta 有正文 |
| top_models | `['design-upstream-model', 'stream-slow', 'x']`，为**上游模型名** |
| top_routes | `['design-alt-route', 'qwen4-35b-a3b', 'golden-tmp-bad-final']`，为**路由名**，不再重复 |
| session 字段 | `upstream_model=stream-slow`、`credential=golden-tmp-final-cred`、`user=user_06H7XA…`（first_token 起齐全） |
| session.error | 坏上游 `dial tcp 127.0.0.1:9: connection refused`，`kind=api_error` |
| charts 字段 | `series`/`totals` 均含 `requests_4xx/5xx`、`input_tokens`、`output_tokens`、`ttft_p95_ms` |
| 重连快照 | `snapshot.sessions[]` 含在途请求（`count=1`，`elapsed_ms`、`user`、`route` 等） |

观察（非失败）：

- `start` 帧只带 `user`，`upstream_model/credential` 在 `first_token` 起才有（此时上游尚未选定），前端展示会先占位后填充。
- `snapshot.sessions[]` 的 `upstream_model` 在请求刚进入时为空串，同上原因。
- `user` 为内部 user_id（`user_06H7XA…`），不是登录名；`credential` 为凭证名。

## 4. 浏览器 E2E：20/20 PASS

- admin：6 KPI、12 图（9 幅随 delta 更新）、4 范围切换、暗色生效；
- 实时页：3 mini 图、token 滚动、暂停冻结/恢复、清屏、`脱敏：开→关`；
- 旧 `/console/live`：2 SSE 订阅者 + 流量，health 200，无 panic；
- viewer：`scope=user`、只收自己 16 帧、无拓扑、未请求 admin 接口、`delta` 无正文、正文锁定提示正确；
- WS 阻断自动降级 SSE；桌面无横向溢出。

## 5. 预览（保持运行，持续 mock 流量）

- 地址：`http://127.0.0.1:4122/console/`
- admin：`admin` / `goldenFinal2026`
- viewer：`golden-tmp-final-viewer` / `finalViewer2026`
- `live_text_for_users=false`（当前预览为过滤态）；mock 上游 `127.0.0.1:18091`。

截图：

- [admin dashboard](computer:///workspace/go-src/reports/design_admin_dashboard.png)
- [live 页](computer:///workspace/go-src/reports/design_live_page.png)
- [viewer live](computer:///workspace/go-src/reports/design_viewer_live.png)
- [SSE 回退](computer:///workspace/go-src/reports/design_fallback_sse.png)

## 6. 结论

前后端能力齐备且全绿：正文服务端过滤、top_models/top_routes 区分、新字段与重连快照均验证通过；已合 main。未改线上 `:21007`。遗留仅 `start`/`snapshot.sessions` 上游字段晚到（设计使然，前端已占位）。
