# LiteGate（Go 重写）

LiteGate 的 Go 重写：对齐 Erlang 版 **LiteGate 1.7.4** 的对外行为，兼容 OpenAI 与 Anthropic 两套接口格式，提供多凭证路由、失败回退、额度与预算、规则路由、会话粘性、脱敏、告警、用量计费与管理控制台。

- **单二进制**：网关、控制台 API、内嵌 React 控制台打包为一个可执行文件。
- **1:1 兼容**：请求/响应、错误信封、SSE、配置键、`/api/*` 契约按参考实现逐项核对。
- **前端复用**：`web/` 是原控制台前端，构建产物经 `embed` 打进二进制。

## 当前状态

| 项 | 状态 |
|---|---|
| 版本基线 | `e588fad`（M7 修复提交；本 README 提交后 `main` 会前进，以 `git log -1` 为准） |
| golden 回放 | **97/97 PASS**（热库环境） |
| A–D 行为套件 | **56/56**（其中 `a7` 为有意差异，见下） |
| OpenAPI 覆盖 | 85 path / **108 operation**：49 项 golden + 59 项 Go 测试，0 未验证 |

逐条覆盖矩阵、验证方式与已知差异见 [docs/coverage.md](docs/coverage.md)。

## 快速开始

### 依赖

| 组件 | 版本 | 用途 |
|---|---|---|
| Go | `1.25`（见 [go.mod](go.mod)） | 编译网关 |
| Node.js | `>=26`（[web/package.json](web/package.json) 的 `engines`） | 构建控制台 |
| Python | 3.x | `scripts/` 下的 golden 录制/回放脚本 |
| Docker | 可选 | [deploy/Dockerfile](deploy/Dockerfile)、[deploy/docker-compose.yml](deploy/docker-compose.yml) |

> [deploy/Dockerfile](deploy/Dockerfile) 的前端构建阶段使用 `node:24-alpine`，与 `web/package.json` 的 `engines.node >=26` 不一致。本地重建控制台请使用满足 `>=26` 的 Node，或先更新 Dockerfile 的镜像标签。

### 构建

```sh
# 1) 构建控制台（可选；仓库只跟踪 internal/webui/static/.gitkeep）
make web

# 2) 构建二进制
make build          # 输出 bin/litegate
# 等价于：
go build -trimpath -ldflags "-X github.com/husanpao/llmgate/internal/buildinfo.Commit=$(git rev-parse --short HEAD)" \
  -o bin/litegate ./cmd/litegate
```

未执行 `make web` 时二进制仍可编译运行，但 `/console/` 会返回 “Console not built: run npm run build in web/”。

迁移 SQL、OpenAPI 文档、脱敏目录与前端产物都已通过 `//go:embed` 编进二进制；运行时只读取 `--config` 指定的配置文件和 `data_dir` 下的数据库、`secret.key`、备份与插件目录。因此 `litegate.exe` 可以直接放在 `bin/` 等任意目录，从任意工作目录启动，不依赖仓库源码树。

### 运行

```sh
LITEGATE_CONSOLE_AUTH=true \
LITEGATE_ADMIN_PASSWORD='change-me-123' \
./bin/litegate
```

默认监听 `127.0.0.1:4000`，数据目录为 **`./data`**（相对启动目录）：

- `data/litegate.db`：SQLite（日志、用量、配置、凭证密文等）
- `data/secret.key`：主密钥，首次启动自动生成（32 字节 base64，权限 `0600`）

启动后：

- 控制台：<http://127.0.0.1:4000/console/>
- 仪表盘实时数据：WebSocket `/api/dashboard/ws`，失败时自动降级 SSE `/api/dashboard/stream`，再失败回到 60 秒轮询
- 控制台“精简模式”：在左下角用户菜单切换，只隐藏导航项，不删除任何端点
- 健康检查：`GET /health`（正常返回 `{"status":"ok"}`）
- 指标：`GET /metrics`（Prometheus 文本格式；设置 `metrics_token` 后需 `Authorization: Bearer <token>`）
- 版本：`GET /api/version`（`{"version":"...","commit":"..."}`）

### 管理员密码

`console_auth=true` 时首次启动会创建用户 `admin`：

- 设置了 `LITEGATE_ADMIN_PASSWORD`（至少 8 位）→ 使用该密码；
- 未设置 → 生成随机密码，并在启动日志（JSON）中打印一次。

### 命令行参数

| 参数 | 说明 |
|---|---|
| `--config <path>` | JSON 配置文件，等价于 Erlang 的 `sys.config` |
| `--version` | 打印版本与 commit 后退出 |
| `--pprof <addr>` | 在独立监听地址暴露 `/debug/pprof`（如 `127.0.0.1:6060`） |

## Docker / Compose

```sh
docker build -f deploy/Dockerfile -t llmgate:dev .

LITEGATE_ADMIN_PASSWORD='change-me-123' \
  docker compose -f deploy/docker-compose.yml up -d
```

Compose 已处理：

- 容器内绑定 `0.0.0.0`，并默认开启 `LITEGATE_CONSOLE_AUTH=true`；
- 端口 `4000:4000`，数据卷 `./data:/data`（相对 compose 文件所在目录，即 `deploy/data`）；
- 健康检查 `curl -fsS http://127.0.0.1:4000/health`，`stop_grace_period: 60s`（大于 `shutdown_drain_ms`）。

## systemd

仓库提供 [deploy/litegate.service](deploy/litegate.service)，约定：

- 可执行文件：`/usr/local/bin/litegate`
- 工作目录：`/opt/litegate`
- 环境文件：`/etc/litegate/litegate.env`（`EnvironmentFile=-`，可不存在）
- 可写数据目录：`/var/lib/litegate`（`StateDirectory=litegate`）

示例安装：

```sh
sudo install -m 0755 bin/litegate /usr/local/bin/litegate
sudo install -d -o litegate -g litegate /opt/litegate /etc/litegate /var/lib/litegate
sudo cp deploy/litegate.service /etc/systemd/system/litegate.service
# /etc/litegate/litegate.env 至少包含：
#   LITEGATE_DATA_DIR=/var/lib/litegate
#   LITEGATE_CONSOLE_AUTH=true
#   LITEGATE_ADMIN_PASSWORD=<至少 8 位>
sudo systemctl daemon-reload
sudo systemctl enable --now litegate
```

## 配置

配置键共 **87** 个，定义在 [internal/config/specs.go](internal/config/specs.go)。优先级从高到低：

1. **运行时设置**：控制台“设置”页写入 SQLite，立即生效；
2. **环境变量**：`LITEGATE_<KEY>`，如 `LITEGATE_HTTP_PORT`、`LITEGATE_CONSOLE_AUTH`；
3. **配置文件**：`--config <path>` 指定的 JSON；
4. **内置默认值**。

查看完整清单的方式：

- 源码：[internal/config/specs.go](internal/config/specs.go)（`Specs`，含类型、默认值、枚举项）；
- 运行中：登录控制台后 `GET /api/settings`，返回每个键的生效值与来源（`runtime` / `env` / `app` / `default`）。

常用键：

| 键 | 默认值 | 说明 |
|---|---|---|
| `data_dir` | `data` | 数据目录；启动时解析，运行期只读 |
| `http_bind` | `127.0.0.1` | 监听地址 |
| `http_port` | `4000` | 监听端口；运行期只读 |
| `console_auth` | `false` | 控制台登录开关；对外暴露时务必开启 |
| `metrics_token` | 空 | 非空时 `/metrics` 需要 Bearer Token |
| `log_retention_days` | 见 specs | 请求日志保留天数 |
| `usage_retention_days` | 见 specs | 用量聚合保留天数 |
| `otlp_enabled` | `false` | 按请求导出 OTLP trace |
| `otlp_endpoint` | 空 | OTLP/HTTP 收集器地址 |
| `otlp_headers` | 空 | `k=v, k2=v2`，值支持百分号编码 |
| `otlp_bodies` | `false` | trace 是否携带请求/回复内容（截断 256KB） |

> 响应缓存不是全局配置，而是**路由选项** `cache_ttl_s`（秒，`>0` 启用），语义见 [docs/coverage.md](docs/coverage.md) 的 “M7 补齐”。

```sh
# 环境变量示例
export LITEGATE_HTTP_BIND=0.0.0.0
export LITEGATE_HTTP_PORT=4000
export LITEGATE_DATA_DIR=/var/lib/litegate
export LITEGATE_CONSOLE_AUTH=true
export LITEGATE_LOG_LEVEL=info   # debug | info | warn | error
export LITEGATE_ENCRYPTION_KEY="$(cat /path/to/secret.key)"  # 可选，替代 data/secret.key
```

## API 兼容面

网关 API Key 使用 `Authorization: Bearer lgk-...`（Anthropic 客户端也接受 `x-api-key`）。

| 端点 | 说明 |
|---|---|
| `POST /v1/chat/completions` | OpenAI Chat Completions，支持流式与工具调用 |
| `POST /v1/messages` | Anthropic Messages，支持流式、工具、`max_tokens` 缺省补齐 |
| `POST /v1/messages/count_tokens` | 上游支持时透传，否则本地估算（`x-litegate-estimated: true`） |
| `POST /v1/responses` | OpenAI Responses；凭证开启 `responses_api` 时原生透传，否则在 Chat 协议上转换 |
| `GET /v1/models` | 可用路由/模型列表 |
| `POST /v1/embeddings` | Embeddings |
| `POST /v1/images/generations` | 图片生成 |
| `POST /v1/audio/speech` | 语音合成 |
| `POST /v1/systemone` | 参考实现的 systemone 端点 |
| `POST /v1/live` | Realtime 信令（SDP 透传、`session.model` 改写、`Location` 改写） |
| `GET /v1/live/{callId}` | Realtime sideband WebSocket 反向代理 |
| `/api/*` | 控制台 API：登录、用户、Key、路由、凭证、设置、日志、用量、目录、套餐、余额、健康、告警、脱敏、中间件、备份、配置导入导出、OTLP 测试等 |
| `GET /api/dashboard/ws` | 仪表盘实时流（WebSocket，1 秒帧，admin/user 隔离） |
| `GET /api/dashboard/stream` | 仪表盘实时流（SSE 回退，帧格式与 WS 相同） |
| `GET /api/openapi.json` | OpenAPI 文档（`?lang=en` 或 `Accept-Language`） |
| `GET /health` | 进程与存储健康检查 |
| `GET /metrics` | Prometheus 指标 |
| `GET /console/` | 内嵌控制台（SPA） |

控制台 API 的会话鉴权、错误信封与参考实现一致；`GET /api/openapi.json` 与 `/health` 不需要登录。

## 架构与目录

```text
cmd/litegate/            进程入口：参数、配置、存储、服务装配、优雅退出
internal/
  gateway/               /v1 代理：鉴权、路由、上游调用、SSE、Realtime、缓存、日志
  protocol/              OpenAI <-> Anthropic <-> Responses 请求/响应/流转换
  server/                chi 路由、控制台静态资源、Playground、启动/关闭
  api/                   控制台 API 与 OpenAPI 文档
  routing/ route/        路由表、规则路由、候选选择
  credential/ catalog/   凭证、models.dev 目录与定价
  limits/ plans/ balance/ 限流、套餐、余额
  auth/ session/         控制台用户、会话、登录防爆破
  alerts/ redact/        告警渠道/规则、脱敏
  middleware/            内置中间件与 route-level 改写
  obs/metrics/ obs/otlp/ Prometheus 指标与 OTLP 导出
  store/                 SQLite 访问、日志写入、用量聚合、响应缓存
  config/                87 键配置、分层解析、导入导出（exchange）
  webui/                 控制台 embed 与静态资源
web/                     React 19 + Vite 8 + TypeScript 7 控制台前端
deploy/                  Dockerfile、docker-compose.yml、systemd unit
scripts/                 golden 录制/回放、兼容性冒烟、压测、影子对比
docs/                    覆盖矩阵与兼容说明
testdata/golden/         golden 用例与 M0/M1 样本
```

请求主链路：`server` → `gateway`（鉴权/会话/中间件/脱敏/路由/凭证）→ `protocol`（必要时转换）→ 上游；结果统一落入 `store/logs` 并更新 `obs/metrics`，按配置导出 OTLP。

## 测试与 golden 回放

```sh
make fmt-check vet test build   # 全量门禁
go test ./... -count=1          # 单元 + 集成测试
```

协议转换另有 golden 文件：[internal/protocol/testdata](internal/protocol/testdata)。

仓库内的回放工具（需要已运行实例与管理员账号）：

```sh
# 录制基线（对参考实例执行一次）
python3 scripts/golden_record.py --base http://127.0.0.1:4000 \
  --out testdata/golden/erlang-1.7.4

# 回放并逐字段比对（known_gap 只报告不判失败）
python3 scripts/shadow_diff.py --base http://127.0.0.1:4000 \
  --golden testdata/golden/erlang-1.7.4

# 等价的 Make 目标
make golden-record BASE=http://127.0.0.1:4000 GOLDEN=erlang-1.7.4
make shadow-diff   BASE=http://127.0.0.1:4000 GOLDEN=erlang-1.7.4
```

用例定义与样本：[testdata/golden/cases.json](testdata/golden/cases.json)、[testdata/golden/go-m0](testdata/golden/go-m0)、[testdata/golden/go-m1](testdata/golden/go-m1)。完整的 97 例基线与 A–D 套件由测试任务在热库环境回放（结果见上方“当前状态”），回放时用 `--golden` 指向对应基线目录。

客户端兼容性冒烟与 Claude Code / Codex / opencode 配置见 [scripts/compat/README.md](scripts/compat/README.md)。

## 从 Erlang 版迁移

- **配置可迁移**：在 Erlang 控制台导出配置，在 Go 控制台导入；或直接调用：
  - `POST /api/config/export`（body 含 `passphrase`）
  - `POST /api/config/import`（body 含 `data`、`passphrase`、可选 `mode=merge|replace`、`dry_run`）
  - 文件格式、KDF、AEAD 布局与 `lg_config_io` 一致，双向可导入。
- **运行数据不迁移**（既定决策）：请求日志、用量聚合、会话、响应缓存等运行期数据从零开始；`data/litegate.db` 与 Erlang 的 bitcask 数据目录不通用。

## 已知差异

| 编号 | 差异 | 处理 |
|---|---|---|
| KNOWN-GAP-1 | 中间件 `.beam` 插件 ABI / Erlang 远程节点 | Go 只支持内置实现（`model_map`、`param_override`、`system_prompt`、`word_guard` 等）；既有 `.beam` 插件需改写为内置实现或 HTTP 钩子 |
| KNOWN-GAP-2 | `/v1/live` Realtime 媒体面 | 信令与 sideband 1:1；网关不解析/不终结 WebRTC 媒体，媒体由客户端与上游直连（参考实现同样只做反向代理） |
| KNOWN-GAP-3 | `a7` 坏 SDP | Erlang 返回 500 空体（解析崩溃）；Go 返回 400 `invalid_request_error`。**有意差异**，不回退 |
| G14 | 测试噪声 | 回放/测试侧已标注，不作为网关行为缺陷处理 |

更多上下文见 [docs/coverage.md](docs/coverage.md#已知差异)。

## 安全注意

- **改默认密码**：首次登录后立即修改 `admin` 密码；生产环境用 `LITEGATE_ADMIN_PASSWORD` 注入至少 8 位密码，不要依赖日志里的随机密码。
- **开启 `console_auth`**：默认值是 `false`（与参考实现一致）。服务监听公网或容器外可达时，务必设置 `LITEGATE_CONSOLE_AUTH=true`。
- **保护主密钥**：`data/secret.key` 用于加密上游凭证，权限保持 `0600`，并纳入备份；也可用 `LITEGATE_ENCRYPTION_KEY` 注入（32 字节 base64）。丢失主密钥将无法解密既有凭证。
- **不要提交数据目录**：`data/`、`*.db`、`*.db-wal`、`*.db-shm` 已在 [.gitignore](.gitignore) 中忽略；备份文件同样不要入库。
- **保护 `/metrics`**：对外暴露时设置 `metrics_token`。
- **备份口令**：使用备份功能时设置强 `backup_passphrase`，并妥善保存。

## Credit

- 原项目：[AILinkIO/litegate](https://github.com/AILinkIO/litegate)（Erlang/OTP 实现，兼容目标版本 1.7.4）。
- 控制台前端基于 shadcn-admin，许可见 [web/LICENSE.shadcn-admin](web/LICENSE.shadcn-admin)。
