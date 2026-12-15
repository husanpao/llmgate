#!/usr/bin/env bash
# 用最新 origin/main 构建 Go 实例并对 97 个黄金用例回放。
#
# 用法：
#   LITEGATE_KEY=lgk-... LITEGATE_ADMIN_PASS=... \
#     scripts/golden-baseline/rerun_go.sh <go仓库工作区> [端口] [数据目录]
#
# 退出码：0 回放完成；2 命中已知启动阻断（catalog Start 同步阻塞）；3 其它失败。
set -uo pipefail

REPO=${1:?用法: rerun_go.sh <go仓库工作区> [端口] [数据目录]}
PORT=${2:-4100}
DATA=${3:-/tmp/lg-go}
HERE=$(cd "$(dirname "$0")" && pwd)
BASELINE=$(cd "$HERE/.." && pwd)   # golden-baseline 根目录（含 golden/ 与 collector/）

: "${LITEGATE_KEY:?需要网关 Key: LITEGATE_KEY}"
: "${LITEGATE_ADMIN_PASS:?需要管理员密码: LITEGATE_ADMIN_PASS}"

cd "$REPO" || exit 3
git fetch origin --quiet || exit 3
REV=$(git rev-parse --short origin/main)
echo "[rerun] origin/main = $REV"

# 预检：main.go 里 catalogSvc.Start 必须异步，否则主 goroutine 永不返回、端口不监听。
# 注意读 origin/main 的内容，工作区可能还停在旧提交。
if git show origin/main:cmd/litegate/main.go | grep -qE '^\s+catalogSvc\.Start\(ctx\)'; then
  echo "[rerun] BLOCKED: cmd/litegate/main.go 中 catalogSvc.Start(ctx) 仍为同步调用" >&2
  echo "[rerun]          启动会卡在 internal/catalog.Start 的无限循环，HTTP 端口不监听" >&2
  echo "[rerun]          修复：改为 go catalogSvc.Start(ctx)" >&2
  exit 2
fi

git checkout -q --detach "origin/main" || exit 3
go build -trimpath -o bin/litegate ./cmd/litegate || exit 3
echo "[rerun] built $REV"

pkill -f "bin/litegate" 2>/dev/null
sleep 1
setsid env LITEGATE_DATA_DIR="$DATA" LITEGATE_HTTP_PORT="$PORT" LITEGATE_HTTP_BIND=127.0.0.1 \
  LITEGATE_CONSOLE_AUTH=true LITEGATE_ADMIN_USER=admin LITEGATE_ADMIN_PASSWORD="$LITEGATE_ADMIN_PASS" \
  ./bin/litegate >"$DATA/rerun_$REV.log" 2>&1 </dev/null &

for i in $(seq 1 20); do
  sleep 3
  if [ "$(curl -sS -m 2 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$PORT/health")" = "200" ]; then
    echo "[rerun] /health 200（启动耗时约 $((i*3))s）"
    break
  fi
done
if [ "$(curl -sS -m 2 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$PORT/health")" != "200" ]; then
  echo "[rerun] /health 未就绪，日志：$DATA/rerun_$REV.log" >&2
  tail -5 "$DATA/rerun_$REV.log" >&2
  exit 3
fi

cd "$BASELINE" || exit 3

# 预检：上游凭证有效，否则全部 /v1 会 401，整轮结果作废（不是代码缺陷）。
PROBE=$(curl -sS -m 60 -o /tmp/rerun_probe.json -w '%{http_code}' \
  -X POST "http://127.0.0.1:$PORT/v1/chat/completions" \
  -H "Authorization: Bearer $LITEGATE_KEY" -H 'Content-Type: application/json' \
  -d '{"model":"'"${LITEGATE_ROUTE:-qwen4-35b-a3b}"'","messages":[{"role":"user","content":"ping"}],"max_tokens":4}')
if [ "$PROBE" = "401" ]; then
  echo "[rerun] 上游凭证失效（/v1 返回 401）。请在线上建测试 Key 后执行：" >&2
  echo "[rerun]   curl -X PUT http://127.0.0.1:$PORT/api/credentials/<id> -H 'Authorization: Bearer <admin>' \\" >&2
  echo "[rerun]     -H 'Content-Type: application/json' -d '{\"api_key\":\"lgk-...\"}'" >&2
  echo "[rerun]   注意字段名是 api_key（不是 secret），传 secret 会静默不生效" >&2
  exit 4
fi
echo "[rerun] 上游探针 /v1/chat/completions = $PROBE"

python3 collector/replay.py --base "http://127.0.0.1:$PORT" --golden golden \
  --out "reports" --key "$LITEGATE_KEY" \
  --admin-user admin --admin-pass "$LITEGATE_ADMIN_PASS"
RC=$?
# replay.py 在有 FAIL 时返回 1，属正常结果；只有 >=2 才是执行错误。
if [ "$RC" -ge 2 ]; then exit 3; fi

OUT=$(ls -t reports/replay_*.json | head -1)
cp "$OUT" "reports/replay_go_${REV}.json"
python3 collector/summarize_replay.py "reports/replay_go_${REV}.json" \
  --target "go-${REV}" --out "reports/go_replay_${REV}.md"
