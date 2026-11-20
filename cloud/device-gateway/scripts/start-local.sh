#!/usr/bin/env bash

set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
agent_env_file="${AGENT_SERVICE_ENV_FILE:-"$repo_root/../agent-service/.env.local"}"

read_dotenv_value() {
  local target_key="$1"
  local env_file="$2"
  local line key value

  while IFS= read -r line || [[ -n "$line" ]]; do
    line="${line#"${line%%[![:space:]]*}"}"
    [[ -z "$line" || "$line" == \#* ]] && continue
    [[ "$line" == export\ * ]] && line="${line#export }"
    [[ "$line" == *=* ]] || continue

    key="${line%%=*}"
    key="${key%"${key##*[![:space:]]}"}"
    [[ "$key" == "$target_key" ]] || continue

    value="${line#*=}"
    value="${value#"${value%%[![:space:]]*}"}"
    value="${value%"${value##*[![:space:]]}"}"
    if [[ ${#value} -ge 2 ]]; then
      if [[ "${value:0:1}" == '"' && "${value: -1}" == '"' ]] ||
         [[ "${value:0:1}" == "'" && "${value: -1}" == "'" ]]; then
        value="${value:1:${#value}-2}"
      fi
    fi
    printf '%s' "$value"
    return 0
  done < "$env_file"

  return 1
}

if [[ -z "${DEVICE_GATEWAY_MYSQL_DSN:-}" && -z "${AGENT_MYSQL_DSN:-}" ]]; then
  if [[ ! -f "$agent_env_file" ]]; then
    printf 'Device Gateway 启动失败：找不到 Agent Service 环境文件 %s\n' "$agent_env_file" >&2
    exit 1
  fi
  if ! AGENT_MYSQL_DSN="$(read_dotenv_value AGENT_MYSQL_DSN "$agent_env_file")" ||
     [[ -z "$AGENT_MYSQL_DSN" ]]; then
    printf 'Device Gateway 启动失败：%s 中缺少 AGENT_MYSQL_DSN\n' "$agent_env_file" >&2
    exit 1
  fi
  export AGENT_MYSQL_DSN
fi

if [[ -z "${DEVICE_GATEWAY_INTERNAL_TOKEN:-}" && -f "$agent_env_file" ]]; then
  if gateway_internal_token="$(read_dotenv_value AGENT_DEVICE_GATEWAY_INTERNAL_TOKEN "$agent_env_file")" &&
     [[ -n "$gateway_internal_token" ]]; then
    export DEVICE_GATEWAY_INTERNAL_TOKEN="$gateway_internal_token"
  fi
fi

export DEVICE_GATEWAY_CONSUMER_SERVICE_URL="${DEVICE_GATEWAY_CONSUMER_SERVICE_URL:-http://127.0.0.1:18090}"
export DEVICE_GATEWAY_AUTO_BIND_CONSUMER_DEVICE="${DEVICE_GATEWAY_AUTO_BIND_CONSUMER_DEVICE:-true}"

cd "$repo_root"
if [[ $# -eq 0 ]]; then
  exec go run ./cmd/device-gateway
fi
exec "$@"
