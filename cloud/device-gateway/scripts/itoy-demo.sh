#!/usr/bin/env bash
set -Eeuo pipefail

# iToy 本地演示编排器。
#
# 每个服务放进独立的 detached GNU Screen 会话，终端、SSH 或 Codex 任务结束后
# 服务仍会运行。结构化日志和启动日志统一写到
# device-gateway/.local-run/itoy-demo/logs/。

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
WORKSPACE_ROOT="$(cd "$ROOT/.." && pwd)"
RUNTIME_DIR="${ITOY_DEMO_RUNTIME_DIR:-$ROOT/.local-run/itoy-demo}"
BIN_DIR="$RUNTIME_DIR/bin"
LOG_DIR="$RUNTIME_DIR/logs"
SESSION_PREFIX="itoy-demo"
SELF="$ROOT/scripts/itoy-demo.sh"

AGENT_DIR="$WORKSPACE_ROOT/agent-service"
CONSUMER_DIR="$WORKSPACE_ROOT/consumer-service"
LLM_DIR="$WORKSPACE_ROOT/llm-gateway"
SPEECH_IDENTITY_DIR="$WORKSPACE_ROOT/speech-identity"
SPEECH_SYNTHESIS_DIR="$WORKSPACE_ROOT/speech-synthesis"
MEMORY_DIR="$WORKSPACE_ROOT/memory-service"
FRONTEND_DIR="$WORKSPACE_ROOT/config-frontend"
VIEWER_DIR="$WORKSPACE_ROOT/itoy-3d-viewer"

readonly ROOT WORKSPACE_ROOT RUNTIME_DIR BIN_DIR LOG_DIR SESSION_PREFIX SELF
readonly AGENT_DIR CONSUMER_DIR LLM_DIR SPEECH_IDENTITY_DIR SPEECH_SYNTHESIS_DIR MEMORY_DIR FRONTEND_DIR VIEWER_DIR

die() {
  echo "iToy demo: $*" >&2
  exit 1
}

require_command() {
  command -v "$1" >/dev/null 2>&1 || die "缺少命令：$1"
}

screen_name() {
  printf '%s-%s' "$SESSION_PREFIX" "$1"
}

screen_running() {
  local session sessions
  session="$(screen_name "$1")"
  # 不直接使用 `screen -ls | grep -q`：启用 pipefail 时 grep 提前退出会让
  # macOS Screen 因 SIGPIPE 返回非零，从而把存活会话误判为不存在。
  sessions="$(screen -ls 2>/dev/null || true)"
  grep -Eq "[[:space:]][0-9]+\\.${session}[[:space:]]+\\((Detached|Attached)\\)" <<<"$sessions"
}

service_port() {
  case "$1" in
    llm-gateway) printf '8080' ;;
    speech-synthesis) printf '8089' ;;
    agent-service) printf '18081' ;;
    consumer-service) printf '18090' ;;
    viewer) printf '3000' ;;
    device-gateway) printf '18080' ;;
    frontend) printf '5174' ;;
    *) return 1 ;;
  esac
}

http_code() {
  curl --noproxy '*' --silent --show-error --max-time 2 --output /dev/null --write-out '%{http_code}' "$1" 2>/dev/null || true
}

http_ready() {
  local code
  code="$(http_code "$1")"
  [[ "$code" =~ ^2[0-9][0-9]$ ]]
}

wait_for_http() {
  local name="$1" url="$2" attempts="${3:-80}"
  local attempt
  for ((attempt = 1; attempt <= attempts; attempt += 1)); do
    if http_ready "$url"; then
      return 0
    fi
    sleep 0.5
  done
  echo "${name} 未能就绪：${url}" >&2
  return 1
}

load_env_literal() {
  local env_file="$1" line key value
  [[ -f "$env_file" ]] || die "缺少环境文件：$env_file"
  while IFS= read -r line || [[ -n "$line" ]]; do
    line="${line%$'\r'}"
    [[ -z "$line" || "$line" == \#* ]] && continue
    if [[ "$line" == "export "* ]]; then
      line="${line#export }"
    fi
    [[ "$line" == *=* ]] || die "环境文件格式错误：$env_file"
    key="${line%%=*}"
    value="${line#*=}"
    [[ "$key" =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || die "环境变量名称无效：$key"
    value="$(unquote_env_value "$value")"
    export "$key=$value"
  done <"$env_file"
}

require_agent_mysql_dsn() {
  [[ -n "${AGENT_MYSQL_DSN:-}" ]] || die "iToy 创作持久化需要在 $AGENT_DIR/.env.local 配置 AGENT_MYSQL_DSN"
}

unquote_env_value() {
  local value="$1" first last
  if (( ${#value} >= 2 )); then
    first="${value:0:1}"
    last="${value: -1}"
    if [[ "$first" == "$last" && ( "$first" == "'" || "$first" == '"' ) ]]; then
      value="${value:1:${#value}-2}"
    fi
  fi
  printf '%s' "$value"
}

launch_screen() {
  local service="$1"
  local session log_file
  session="$(screen_name "$service")"
  log_file="$LOG_DIR/${service}-bootstrap.log"
  if screen_running "$service"; then
    echo "${service} 已由此脚本托管（Screen: ${session}）。"
    return 0
  fi
  screen -dmS "$session" bash -c 'log_file="$1"; shift; exec "$@" >"$log_file" 2>&1' \
    bash "$log_file" bash "$SELF" "__run_${service}"
  echo "已启动 ${service}（Screen: ${session}；启动日志：${log_file}）。"
}

stop_screen() {
  local service="$1" port attempt
  if screen_running "$service"; then
    screen -S "$(screen_name "$service")" -X quit
    port="$(service_port "$service" || true)"
    if [[ -n "$port" ]]; then
      for ((attempt = 1; attempt <= 20; attempt += 1)); do
        if ! lsof -nP -iTCP:"$port" -sTCP:LISTEN >/dev/null 2>&1; then
          break
        fi
        sleep 0.25
      done
      if lsof -nP -iTCP:"$port" -sTCP:LISTEN >/dev/null 2>&1; then
        # macOS Screen 退出时，服务进程可能不会收到 TERM；仅按该服务的
        # 固定演示端口补发一次优雅停止，避免残留进程妨碍下次 restart。
        stop_port_listener "$service" "$port"
      fi
    fi
    echo "已停止 ${service}。"
  fi
}

stop_port_listener() {
  local service="$1" port="$2" pids pid attempt
  pids="$(lsof -t -nP -iTCP:"$port" -sTCP:LISTEN 2>/dev/null | sort -u || true)"
  [[ -n "$pids" ]] || return 0
  echo "停止占用端口 ${port} 的旧 ${service} 进程：${pids}"
  while IFS= read -r pid; do
    [[ -n "$pid" ]] && kill "$pid"
  done <<<"$pids"
  for ((attempt = 1; attempt <= 20; attempt += 1)); do
    if ! lsof -nP -iTCP:"$port" -sTCP:LISTEN >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.25
  done
  die "${service} 未在 5 秒内停止，拒绝继续接管端口 ${port}"
}

assert_port_available() {
  local service="$1" port="$2"
  if lsof -nP -iTCP:"$port" -sTCP:LISTEN >/dev/null 2>&1; then
    die "${service} 需要端口 ${port}，但该端口已被未托管进程占用；请先停止旧服务，或执行 '$SELF status' 定位。"
  fi
}

build_go() {
  local service="$1" source_dir="$2" package="$3"
  local output="$BIN_DIR/${service}"
  echo "构建 ${service}..."
  (
    cd "$source_dir"
    GOWORK=off go build -o "$output" "$package"
  )
}

start_external_dependency() {
  local name="$1" health_url="$2" script="$3"
  if http_ready "$health_url"; then
    echo "${name} 已就绪。"
    return 0
  fi
  echo "启动前置服务：${name}..."
  "$script" start
  wait_for_http "$name" "$health_url"
}

build_all() {
  mkdir -p "$BIN_DIR" "$LOG_DIR"
  build_go llm-gateway "$LLM_DIR" ./cmd/llm-gateway
  build_go speech-synthesis "$SPEECH_SYNTHESIS_DIR" ./cmd/speech-synthesis
  build_go agent-service "$AGENT_DIR" ./cmd/agent-service
  build_go consumer-service "$CONSUMER_DIR" ./cmd/consumer-service
  if command -v pkg-config >/dev/null 2>&1 && pkg-config --exists opus; then
    build_go device-gateway "$ROOT" ./cmd/device-gateway
  else
    echo "未检测到 libopus/pkg-config，以 PCM-only 模式构建 device-gateway（虚拟设备聊天可用）..."
    (
      cd "$ROOT"
      CGO_ENABLED=0 GOWORK=off go build -o "$BIN_DIR/device-gateway" ./cmd/device-gateway
    )
  fi
  echo "构建 iToy 3D Viewer..."
  (
    cd "$VIEWER_DIR"
    ITOY_DEPLOY_TARGET=node ITOY_VIEWER_BASE_PATH=/itoy-viewer \
      NEXT_PUBLIC_ITOY_VIEWER_BASE_PATH=/itoy-viewer npm run build
  )
}

start_all() {
  require_command curl
  require_command go
  require_command lsof
  require_command npm
  require_command pnpm
  require_command screen
  require_command node
  screen -wipe >/dev/null 2>&1 || true

  # 语音主链路仍需要这两个适配器；角色设计和发布状态由 MySQL 持久化。
  start_external_dependency "Speech Identity" "http://127.0.0.1:8088/healthz" "$SPEECH_IDENTITY_DIR/scripts/start-local.sh"
  start_external_dependency "Memory Service" "http://127.0.0.1:18082/readyz" "$MEMORY_DIR/scripts/start-local.sh"

  build_all
  apply_agent_migrations

  # 如果这些端口已有旧进程，拒绝接管，避免误杀其他开发任务。
  local service port
  for service in llm-gateway speech-synthesis agent-service consumer-service viewer device-gateway frontend; do
    if screen_running "$service"; then
      continue
    fi
    port="$(service_port "$service")"
    assert_port_available "$service" "$port"
  done

  launch_screen llm-gateway
  wait_for_http "LLM Gateway" "http://127.0.0.1:8080/readyz"
  launch_screen speech-synthesis
  wait_for_http "Speech Synthesis" "http://127.0.0.1:8089/healthz"
  launch_screen agent-service
  wait_for_http "Agent Service" "http://127.0.0.1:18081/readyz"
  wait_for_http "Creative Agent" "http://127.0.0.1:18081/internal/creative/v1/categories"
  launch_screen consumer-service
  wait_for_http "Consumer Service" "http://127.0.0.1:18090/readyz"
  launch_screen viewer
  wait_for_http "iToy 3D Viewer" "http://127.0.0.1:3000/itoy-viewer/itoy-embed"
  launch_screen device-gateway
  wait_for_http "Device Gateway H5" "http://127.0.0.1:18080/debug/device/"
  wait_for_http "Gateway iToy Viewer proxy" "http://127.0.0.1:18080/itoy-viewer/itoy-embed"
  launch_screen frontend
  wait_for_http "创作者端" "http://127.0.0.1:5174/itoy"

  status_all
  cat <<'EOF'

演示地址：
  创作者端              http://127.0.0.1:5174/itoy
  Consumer Service       http://127.0.0.1:18090/readyz
  Agent Service          http://127.0.0.1:18081/readyz
  Speech Synthesis       http://127.0.0.1:8089/healthz
  LLM Gateway            http://127.0.0.1:8080/readyz
  3D Viewer              http://127.0.0.1:3000/itoy-viewer/itoy-embed
  Device Gateway H5      http://127.0.0.1:18080/debug/device/
  Gateway Viewer 代理    http://127.0.0.1:18080/itoy-viewer/itoy-embed
EOF
}

status_all() {
  printf '%-24s %-8s %s\n' "服务" "状态" "地址"
  status_line "创作者端" "http://127.0.0.1:5174/itoy"
  status_line "Consumer Service" "http://127.0.0.1:18090/readyz"
  status_line "Agent Service" "http://127.0.0.1:18081/readyz"
  status_line "Speech Synthesis" "http://127.0.0.1:8089/healthz"
  status_line "LLM Gateway" "http://127.0.0.1:8080/readyz"
  status_line "3D Viewer" "http://127.0.0.1:3000/itoy-viewer/itoy-embed"
  status_line "Device Gateway H5" "http://127.0.0.1:18080/debug/device/"
  status_line "Gateway Viewer 代理" "http://127.0.0.1:18080/itoy-viewer/itoy-embed"
}

status_line() {
  local name="$1" url="$2" code state
  code="$(http_code "$url")"
  state="未就绪"
  [[ "$code" =~ ^2[0-9][0-9]$ ]] && state="正常"
  printf '%-24s %-8s %s (%s)\n' "$name" "$state" "$url" "${code:-000}"
}

run_llm_gateway() {
  load_env_literal "$LLM_DIR/.env.local"
  export LLM_GATEWAY_LOG_FILE="$LOG_DIR/llm-gateway.jsonl"
  export LLM_GATEWAY_RUNTIME_LOG_FILE="$LOG_DIR/llm-gateway-runtime.log"
  cd "$LLM_DIR"
  exec "$BIN_DIR/llm-gateway" -config configs/gateway.local.json
}

run_speech_synthesis() {
  export SERVICE_ENV=local
  export SPEECH_SYNTHESIS_LOG_FILE="$LOG_DIR/speech-synthesis.jsonl"
  cd "$SPEECH_SYNTHESIS_DIR"
  exec "$BIN_DIR/speech-synthesis"
}

run_agent_service() {
  load_env_literal "$AGENT_DIR/.env.local"
  require_agent_mysql_dsn
  export SERVICE_ENV=local
  export AGENT_DIAGNOSTIC_LOG_FILE="$LOG_DIR/agent-service.jsonl"
  export AGENT_RUNTIME_LOG_FILE="$LOG_DIR/agent-service-runtime.log"
  export AGENT_CREATIVE_ENABLED=true
  export AGENT_MANAGEMENT_ADDRESS=127.0.0.1:18081
  export AGENT_GRPC_ADDRESS=127.0.0.1:19091
  export AGENT_SPEECH_IDENTITY_URL=http://127.0.0.1:8088
  export AGENT_SPEECH_IDENTITY_GRPC_ADDRESS=127.0.0.1:19088
  export AGENT_SPEECH_SYNTHESIS_URL=http://127.0.0.1:8089
  export AGENT_SPEECH_SYNTHESIS_GRPC_ADDRESS=127.0.0.1:19089
  export AGENT_DEVICE_GATEWAY_URL=http://127.0.0.1:18080
  export AGENT_DEV_CONSOLE_ENABLED=true
  cd "$AGENT_DIR"
  exec "$BIN_DIR/agent-service"
}

run_consumer_service() {
  load_env_literal "$AGENT_DIR/.env.local"
  require_agent_mysql_dsn
  local shared_mysql_dsn="${AGENT_MYSQL_DSN:-}"
  load_env_literal "$LLM_DIR/.env.local"
  # iToy 角色发布与 Agent 创作使用同一个数据库；不要让外部环境变量把
  # Consumer 悄悄指向另一个库，否则重启恢复链路会被拆断。
  export CONSUMER_MYSQL_DSN="$shared_mysql_dsn"
  export SERVICE_ENV=local
  export CONSUMER_SERVICE_LOG_FILE="$LOG_DIR/consumer-service.jsonl"
  export CONSUMER_MYSQL_MIGRATIONS=true
  export CONSUMER_HTTP_ADDR=127.0.0.1:18090
  export CONSUMER_CREATIVE_ENABLED=true
  # 创作者端当前没有独立登录页。本地演示仅对 Creative API 使用固定的
  # demo owner，避免刷新 /itoy 后因无 Cookie 而无法进入创作流程；普通
  # Consumer 设备配置接口仍然保留登录校验。
  export CONSUMER_CREATIVE_DEMO_AUTH_BYPASS_ENABLED=true
  export CONSUMER_CREATIVE_DEMO_OWNER_ID=consumer-test-user
  export AGENT_SERVICE_URL=http://127.0.0.1:18081
  export SPEECH_IDENTITY_URL=http://127.0.0.1:8088
  export SPEECH_SYNTHESIS_URL=http://127.0.0.1:8089
  export DEVICE_GATEWAY_URL=http://127.0.0.1:18080
  export LLM_GATEWAY_URL=http://127.0.0.1:8080
  export LLM_GATEWAY_AUTH_TOKEN="${LLM_GATEWAY_AUTH_TOKEN:-${GATEWAY_AUTH_TOKEN:-}}"
  cd "$CONSUMER_DIR"
  exec "$BIN_DIR/consumer-service"
}

apply_agent_migrations() {
  load_env_literal "$AGENT_DIR/.env.local"
  require_agent_mysql_dsn
  echo "执行 Agent 创作持久化迁移..."
  (
    cd "$AGENT_DIR"
    AGENT_MYSQL_DSN="$AGENT_MYSQL_DSN" "$BIN_DIR/agent-service" migrate
  )
}

run_viewer() {
  cd "$VIEWER_DIR"
  export PORT=3000
  export ITOY_INTERNAL_PORT=3001
  export ITOY_VIEWER_BASE_PATH=/itoy-viewer
  export ITOY_DEPLOY_TARGET=node
  export VINEXT_OUT_DIR="$VIEWER_DIR/dist"
  exec node deploy/server.mjs
}

run_device_gateway() {
  load_env_literal "$ROOT/.env"
  export DEVICE_GATEWAY_LOG_FILE="$LOG_DIR/device-gateway.jsonl"
  export DEVICE_GATEWAY_ADDR=127.0.0.1:18080
  export DEVICE_GATEWAY_AGENT_ENABLED=true
  export DEVICE_GATEWAY_CONSUMER_SERVICE_URL=http://127.0.0.1:18090
  export DEVICE_GATEWAY_ITOY_VIEWER_URL=/itoy-viewer/itoy-embed
  export DEVICE_GATEWAY_ITOY_VIEWER_UPSTREAM_URL=http://127.0.0.1:3000
  cd "$ROOT"
  exec "$BIN_DIR/device-gateway"
}

run_frontend() {
  cd "$FRONTEND_DIR"
  export VITE_CONSUMER_API_PROXY_TARGET=http://127.0.0.1:18090
  exec pnpm dev
}

stop_all() {
  local service
  for service in frontend device-gateway viewer consumer-service agent-service speech-synthesis llm-gateway; do
    stop_screen "$service"
  done
}

replace_all() {
  # replace 是显式接管命令：仅终止本脚本所管理的八个本地演示端口，
  # 不会碰 Speech Identity、Memory 或其他端口上的开发服务。
  stop_all
  stop_port_listener "LLM Gateway" 8080
  stop_port_listener "Speech Synthesis" 8089
  stop_port_listener "Agent Service" 18081
  stop_port_listener "Consumer Service" 18090
  stop_port_listener "iToy 3D Viewer" 3000
  stop_port_listener "Device Gateway" 18080
  stop_port_listener "创作者端" 5174
  start_all
}

show_logs() {
  local service="${1:-}" kind="${2:-service}" log_file
  [[ -n "$service" ]] || die "用法：$SELF logs <服务名> [service|runtime|bootstrap]"
  case "$kind" in
    service)
      log_file="$LOG_DIR/$service.jsonl"
      if [[ ! -f "$log_file" ]]; then
        log_file="$LOG_DIR/$service-bootstrap.log"
      fi
      ;;
    runtime)
      log_file="$LOG_DIR/$service-runtime.log"
      ;;
    bootstrap)
      log_file="$LOG_DIR/$service-bootstrap.log"
      ;;
    *)
      die "日志类型必须是 service、runtime 或 bootstrap"
      ;;
  esac
  [[ -f "$log_file" ]] || die "没有 $service 的 $kind 日志：$log_file"
  tail -n 160 -f "$log_file"
}

usage() {
  cat <<EOF
用法：
  $SELF start       构建并启动全部 iToy 演示服务
  $SELF replace     显式停止这八个演示端口上的旧进程后，再重新构建并启动
  $SELF stop        停止本脚本托管的服务（不停止 Speech Identity / Memory）
  $SELF restart     停止后重新构建并启动
  $SELF status      检查全部演示地址
  $SELF logs <name> [service|runtime|bootstrap]
                     跟随某个服务日志，例如：$SELF logs agent-service

后台 Screen 会话前缀：$SESSION_PREFIX-
日志目录：${LOG_DIR}（业务日志为 *.jsonl，Screen 启动日志为 *-bootstrap.log）
EOF
}

case "${1:-start}" in
  start)
    start_all
    ;;
  stop)
    stop_all
    ;;
  restart)
    stop_all
    start_all
    ;;
  replace)
    replace_all
    ;;
  status)
    status_all
    ;;
  logs)
    show_logs "${2:-}" "${3:-service}"
    ;;
  __run_llm-gateway)
    run_llm_gateway
    ;;
  __run_speech-synthesis)
    run_speech_synthesis
    ;;
  __run_agent-service)
    run_agent_service
    ;;
  __run_consumer-service)
    run_consumer_service
    ;;
  __run_viewer)
    run_viewer
    ;;
  __run_device-gateway)
    run_device_gateway
    ;;
  __run_frontend)
    run_frontend
    ;;
  *)
    usage
    exit 2
    ;;
esac
