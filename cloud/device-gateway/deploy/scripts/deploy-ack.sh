#!/usr/bin/env bash
set -Eeuo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
ENV_FILE="${ENV_FILE:-$REPO_ROOT/deploy/.env.ack.local}"
SHARED_ENV_FILE="${SHARED_ENV_FILE:-$REPO_ROOT/../llm-gateway/deploy/.env.ack.local}"

if [[ -f "$SHARED_ENV_FILE" ]]; then
  set -a
  # shellcheck source=/dev/null
  source "$SHARED_ENV_FILE"
  set +a
fi

if [[ -f "$ENV_FILE" ]]; then
  set -a
  # shellcheck source=/dev/null
  source "$ENV_FILE"
  set +a
fi

REGISTRY="${REGISTRY:-yxcj-acr-registry.cn-hangzhou.cr.aliyuncs.com}"
K8S_IMAGE_REGISTRY="${K8S_IMAGE_REGISTRY:-$REGISTRY}"
IMAGE_NAMESPACE="${IMAGE_NAMESPACE:-yxcj}"
IMAGE_REPOSITORY="${IMAGE_REPOSITORY:-device-gateway}"
IMAGE_TAG="${IMAGE_TAG:-auto}"
K8S_NAMESPACE="${K8S_NAMESPACE:-dev}"
RELEASE_NAME="${RELEASE_NAME:-device-gateway}"
HELM_VALUES_FILE="${HELM_VALUES_FILE:-}"
INGRESS_HOST="${INGRESS_HOST:-*}"
SECRET_NAME="${SECRET_NAME:-device-gateway-secret}"
INTERNAL_AUTH_SECRET_NAME="${INTERNAL_AUTH_SECRET_NAME:-}"
INTERNAL_AUTH_SECRET_KEY="${INTERNAL_AUTH_SECRET_KEY:-token}"
IMAGE_PULL_SECRET_NAME="${IMAGE_PULL_SECRET_NAME:-acr-pull-secret}"
ROLLOUT_TIMEOUT="${ROLLOUT_TIMEOUT:-5m}"
SKIP_DOCKER_LOGIN="${SKIP_DOCKER_LOGIN:-false}"
SKIP_BUILD_PUSH="${SKIP_BUILD_PUSH:-false}"
SKIP_HELM_DEPLOY="${SKIP_HELM_DEPLOY:-false}"
CREATE_RUNTIME_SECRET="${CREATE_RUNTIME_SECRET:-true}"
HELM_IMAGE="${HELM_IMAGE:-alpine/helm:3.15.4}"
BUILD_MODE="${BUILD_MODE:-docker}"
LOCAL_BINARY_PATH="${LOCAL_BINARY_PATH:-bin/device-gateway-linux-amd64}"
LOCAL_CA_CERT_PATH="${LOCAL_CA_CERT_PATH:-bin/ca-certificates.crt}"
KUBE_CONTEXT_CHECKED=false

require_command() {
  if ! command -v "$1" >/dev/null 2>&1; then
    echo "Missing command: $1" >&2
    exit 1
  fi
}

helm_escape() {
  printf '%s' "$1" | sed 's/\\/\\\\/g; s/,/\\,/g'
}

append_set_if_present() {
  local helm_key="$1"
  local env_name="$2"
  local value="${!env_name:-}"

  if [[ -n "$value" ]]; then
    HELM_ARGS+=(--set-string "$helm_key=$(helm_escape "$value")")
  fi
}

sha256_stdin() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 | awk '{print $1}'
  elif command -v openssl >/dev/null 2>&1; then
    openssl dgst -sha256 | awk '{print $2}'
  else
    echo "Missing command: sha256sum, shasum, or openssl" >&2
    exit 1
  fi
}

runtime_secret_checksum() {
  printf '%s\0%s\0%s\0%s\0%s\0%s\0%s\0%s\0%s\0%s\0%s\0%s' \
    "${DEVICE_GATEWAY_TOKEN_SIGNING_KEY:-}" \
    "${DEVICE_GATEWAY_XIAOZHI_DEV_BOOTSTRAP_TOKEN:-}" \
    "${DEVICE_GATEWAY_INTERNAL_TOKEN:-}" \
    "${DEVICE_GATEWAY_MYSQL_DSN:-}" \
    "${DEVICE_GATEWAY_PHASE6_MYSQL_DSN:-}" \
    "${DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_API_TOKEN:-}" \
    "${DB_URL:-}" \
    "${DB_USERNAME:-}" \
    "${DB_PASSWORD:-}" \
    "${DEVICE_GATEWAY_AGENT_TLS_CA_FILE:-}" \
    "${DEVICE_GATEWAY_AGENT_TLS_CERT_FILE:-}" \
    "${DEVICE_GATEWAY_AGENT_TLS_KEY_FILE:-}" \
    "${DEVICE_GATEWAY_AGENT_TLS_SERVER_NAME:-}" |
    sha256_stdin
}

generated_image_tag() {
  local timestamp
  local git_sha
  local dirty_suffix=""

  timestamp="$(date +%Y%m%d%H%M%S)"
  git_sha="$(git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null || printf 'nogit')"

  if git -C "$REPO_ROOT" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    if ! git -C "$REPO_ROOT" diff --quiet --ignore-submodules -- 2>/dev/null ||
      ! git -C "$REPO_ROOT" diff --cached --quiet --ignore-submodules -- 2>/dev/null; then
      dirty_suffix="-dirty"
    fi
  fi

  printf 'dev-%s-%s%s' "$timestamp" "$git_sha" "$dirty_suffix"
}

current_deployed_image_tag() {
  local image

  image="$(kubectl -n "$K8S_NAMESPACE" get deployment "$RELEASE_NAME" -o jsonpath='{.spec.template.spec.containers[0].image}' 2>/dev/null || true)"
  if [[ "$image" == *:* ]]; then
    printf '%s' "${image##*:}"
  fi
}

resolve_image_tag() {
  local current_tag

  if [[ "$IMAGE_TAG" != "auto" ]]; then
    return
  fi

  if [[ "$SKIP_BUILD_PUSH" == "true" && "$SKIP_HELM_DEPLOY" != "true" ]]; then
    current_tag="$(current_deployed_image_tag)"
    if [[ -z "$current_tag" ]]; then
      echo "IMAGE_TAG=auto cannot be used with SKIP_BUILD_PUSH=true before an existing deployment is available." >&2
      echo "Set IMAGE_TAG explicitly, or run without SKIP_BUILD_PUSH to build a new image." >&2
      exit 1
    fi
    IMAGE_TAG="$current_tag"
    echo "Auto image tag: reuse currently deployed tag $IMAGE_TAG"
    return
  fi

  IMAGE_TAG="$(generated_image_tag)"
  echo "Auto image tag: $IMAGE_TAG"
}

check_kube_context() {
  local current_context
  local cluster_name
  local server

  current_context="$(kubectl config current-context 2>/dev/null || true)"
  if [[ -z "$current_context" ]]; then
    echo "kubectl has no current context. Set KUBECONFIG to your ACK kubeconfig file." >&2
    exit 1
  fi

  cluster_name="$(kubectl config view --minify -o jsonpath='{.contexts[0].context.cluster}' 2>/dev/null || true)"
  server="$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}' 2>/dev/null || true)"

  if [[ -z "$server" || "$server" == "http://localhost:8080" || "$server" == "https://localhost:8080" ]]; then
    echo "kubectl is not pointing to ACK. Set KUBECONFIG to your ACK kubeconfig file." >&2
    exit 1
  fi

  echo "Kubernetes context: $current_context"
  echo "Kubernetes cluster: $cluster_name"
  echo "Kubernetes server: $server"
  KUBE_CONTEXT_CHECKED=true
}

docker_login() {
  if [[ "$SKIP_DOCKER_LOGIN" == "true" ]]; then
    echo "Skip docker login."
    return
  fi

  if [[ -n "${ACR_USERNAME:-}" && -n "${ACR_PASSWORD:-}" ]]; then
    printf '%s' "$ACR_PASSWORD" | docker login "$REGISTRY" --username "$ACR_USERNAME" --password-stdin
  else
    echo "Docker login to $REGISTRY"
    docker login "$REGISTRY"
  fi
}

find_ca_cert_bundle() {
  local -a candidates=(
    "${CA_CERT_BUNDLE:-}"
    /etc/ssl/cert.pem
    /etc/ssl/certs/ca-certificates.crt
    /etc/pki/tls/certs/ca-bundle.crt
  )
  local candidate

  for candidate in "${candidates[@]}"; do
    if [[ -n "$candidate" && -f "$candidate" ]]; then
      printf '%s' "$candidate"
      return
    fi
  done

  echo "Cannot find a CA certificate bundle. Set CA_CERT_BUNDLE to a PEM bundle path." >&2
  exit 1
}

build_local_binary() {
  local ca_bundle

  require_command go
  mkdir -p "$REPO_ROOT/bin"

  echo "Build local linux/amd64 binary $LOCAL_BINARY_PATH"
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
    -trimpath \
    -ldflags='-s -w' \
    -o "$REPO_ROOT/$LOCAL_BINARY_PATH" \
    ./cmd/device-gateway

  ca_bundle="$(find_ca_cert_bundle)"
  cp "$ca_bundle" "$REPO_ROOT/$LOCAL_CA_CERT_PATH"
}

docker_build_local() {
  local image="$1"
  local dockerfile="$2"

  docker buildx build \
    --platform linux/amd64 \
    --load \
    -t "$image" \
    -f "$dockerfile" \
    "$REPO_ROOT"
}

build_and_push() {
  local image="$REGISTRY/$IMAGE_NAMESPACE/$IMAGE_REPOSITORY:$IMAGE_TAG"
  local dockerfile="$REPO_ROOT/Dockerfile"

  if [[ "$BUILD_MODE" == "local" ]]; then
    build_local_binary
    dockerfile="$REPO_ROOT/deploy/docker/Dockerfile.local"
  elif [[ "$BUILD_MODE" != "docker" ]]; then
    echo "BUILD_MODE must be either local or docker." >&2
    exit 1
  fi

  echo "Build $image"
  docker_build_local "$image" "$dockerfile"

  echo "Push $image"
  docker push "$image"
}

ensure_namespace() {
  kubectl get namespace "$K8S_NAMESPACE" >/dev/null 2>&1 || kubectl create namespace "$K8S_NAMESPACE"
}

secret_literal_args() {
  SECRET_LITERAL_ARGS=()

  if [[ -n "${DEVICE_GATEWAY_TOKEN_SIGNING_KEY:-}" ]]; then
    SECRET_LITERAL_ARGS+=(--from-literal=DEVICE_GATEWAY_TOKEN_SIGNING_KEY="$DEVICE_GATEWAY_TOKEN_SIGNING_KEY")
  fi
  if [[ -n "${DEVICE_GATEWAY_XIAOZHI_DEV_BOOTSTRAP_TOKEN:-}" ]]; then
    SECRET_LITERAL_ARGS+=(--from-literal=DEVICE_GATEWAY_XIAOZHI_DEV_BOOTSTRAP_TOKEN="$DEVICE_GATEWAY_XIAOZHI_DEV_BOOTSTRAP_TOKEN")
  fi
  if [[ -n "${DEVICE_GATEWAY_INTERNAL_TOKEN:-}" ]]; then
    SECRET_LITERAL_ARGS+=(--from-literal=DEVICE_GATEWAY_INTERNAL_TOKEN="$DEVICE_GATEWAY_INTERNAL_TOKEN")
  fi
  if [[ -n "${DEVICE_GATEWAY_MYSQL_DSN:-}" ]]; then
    SECRET_LITERAL_ARGS+=(--from-literal=DEVICE_GATEWAY_MYSQL_DSN="$DEVICE_GATEWAY_MYSQL_DSN")
  fi
  if [[ -n "${DEVICE_GATEWAY_PHASE6_MYSQL_DSN:-}" ]]; then
    SECRET_LITERAL_ARGS+=(--from-literal=DEVICE_GATEWAY_PHASE6_MYSQL_DSN="$DEVICE_GATEWAY_PHASE6_MYSQL_DSN")
  fi
  if [[ -n "${DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_API_TOKEN:-}" ]]; then
    SECRET_LITERAL_ARGS+=(--from-literal=DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_API_TOKEN="REPLACE_WITH_YOUR_DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_API_TOKEN")
  fi
  if [[ -n "${DB_URL:-}" ]]; then
    SECRET_LITERAL_ARGS+=(--from-literal=DB_URL="$DB_URL")
  fi
  if [[ -n "${DB_USERNAME:-}" ]]; then
    SECRET_LITERAL_ARGS+=(--from-literal=DB_USERNAME="$DB_USERNAME")
  fi
  if [[ -n "${DB_PASSWORD:-}" ]]; then
    SECRET_LITERAL_ARGS+=(--from-literal=DB_PASSWORD="$DB_PASSWORD")
  fi
  if [[ -n "${DEVICE_GATEWAY_AGENT_TLS_CA_FILE:-}" ]]; then
    SECRET_LITERAL_ARGS+=(--from-literal=DEVICE_GATEWAY_AGENT_TLS_CA_FILE="$DEVICE_GATEWAY_AGENT_TLS_CA_FILE")
  fi
  if [[ -n "${DEVICE_GATEWAY_AGENT_TLS_CERT_FILE:-}" ]]; then
    SECRET_LITERAL_ARGS+=(--from-literal=DEVICE_GATEWAY_AGENT_TLS_CERT_FILE="$DEVICE_GATEWAY_AGENT_TLS_CERT_FILE")
  fi
  if [[ -n "${DEVICE_GATEWAY_AGENT_TLS_KEY_FILE:-}" ]]; then
    SECRET_LITERAL_ARGS+=(--from-literal=DEVICE_GATEWAY_AGENT_TLS_KEY_FILE="$DEVICE_GATEWAY_AGENT_TLS_KEY_FILE")
  fi
  if [[ -n "${DEVICE_GATEWAY_AGENT_TLS_SERVER_NAME:-}" ]]; then
    SECRET_LITERAL_ARGS+=(--from-literal=DEVICE_GATEWAY_AGENT_TLS_SERVER_NAME="$DEVICE_GATEWAY_AGENT_TLS_SERVER_NAME")
  fi
}

ensure_runtime_secret() {
  if [[ "$CREATE_RUNTIME_SECRET" != "true" ]]; then
    echo "Skip runtime secret."
    return
  fi

  if [[ -z "${DEVICE_GATEWAY_TOKEN_SIGNING_KEY:-}" ]]; then
    echo "DEVICE_GATEWAY_TOKEN_SIGNING_KEY must be set before updating $SECRET_NAME." >&2
    echo "Refusing to replace the runtime Secret without the required signing key." >&2
    exit 1
  fi
  if [[ "${DEVICE_GATEWAY_XIAOZHI_OTA_BOOTSTRAP_ENABLED:-false}" == "true" &&
    -z "${DEVICE_GATEWAY_XIAOZHI_DEV_BOOTSTRAP_TOKEN:-}" ]]; then
    echo "DEVICE_GATEWAY_XIAOZHI_DEV_BOOTSTRAP_TOKEN must be set when OTA bootstrap is enabled." >&2
    exit 1
  fi

  secret_literal_args
  if [[ "${#SECRET_LITERAL_ARGS[@]}" -eq 0 ]]; then
    echo "Skip runtime secret because no sensitive device-gateway values are set."
    return
  fi

  ensure_namespace

  kubectl -n "$K8S_NAMESPACE" create secret generic "$SECRET_NAME" \
    "${SECRET_LITERAL_ARGS[@]}" \
    --dry-run=client \
    -o yaml | kubectl apply -f -
}

ensure_image_pull_secret() {
  if [[ -z "$IMAGE_PULL_SECRET_NAME" ]]; then
    echo "Skip image pull secret."
    return
  fi

  if [[ -z "${ACR_USERNAME:-}" || -z "${ACR_PASSWORD:-}" ]]; then
    echo "Skip image pull secret because ACR_USERNAME or ACR_PASSWORD is not set."
    return
  fi

  ensure_namespace

  kubectl -n "$K8S_NAMESPACE" create secret docker-registry "$IMAGE_PULL_SECRET_NAME" \
    --docker-server="$K8S_IMAGE_REGISTRY" \
    --docker-username="$ACR_USERNAME" \
    --docker-password="$ACR_PASSWORD" \
    --dry-run=client \
    -o yaml | kubectl apply -f -
}

helm_cmd() {
  if command -v helm >/dev/null 2>&1; then
    helm "$@"
    return
  fi

  docker_helm "$@"
}

docker_helm() {
  local kubeconfig="${KUBECONFIG:-$HOME/.kube/config}"
  local -a docker_args
  local -a helm_args

  if [[ ! -f "$kubeconfig" ]]; then
    echo "Missing command: helm" >&2
    echo "Helm is not installed, and kubeconfig was not found at $kubeconfig for Docker-based Helm." >&2
    exit 1
  fi

  docker_args=(
    run
    --rm
    -v "$REPO_ROOT/deploy/helm:/chart:ro"
    -v "$kubeconfig:/tmp/kubeconfig:ro"
    -e KUBECONFIG=/tmp/kubeconfig
  )

  helm_args=()
  for arg in "$@"; do
    if [[ "$arg" == "$REPO_ROOT/deploy/helm" ]]; then
      helm_args+=("/chart")
    elif [[ "$arg" == "$REPO_ROOT/deploy/helm/"* ]]; then
      helm_args+=("/chart/${arg#"$REPO_ROOT/deploy/helm/"}")
    else
      helm_args+=("$arg")
    fi
  done

  echo "Local helm not found; using Docker image $HELM_IMAGE"
  docker "${docker_args[@]}" "$HELM_IMAGE" "${helm_args[@]}"
}

helm_deploy() {
  echo "Deploy Helm release $RELEASE_NAME to namespace $K8S_NAMESPACE"

  if [[ -z "$HELM_VALUES_FILE" ]]; then
    local namespace_values="$REPO_ROOT/deploy/helm/values-$K8S_NAMESPACE.yaml"
    if [[ -f "$namespace_values" ]]; then
      HELM_VALUES_FILE="$namespace_values"
    fi
  fi

  HELM_ARGS=(
    upgrade
    --install
    "$RELEASE_NAME"
    "$REPO_ROOT/deploy/helm"
    -n "$K8S_NAMESPACE"
    --create-namespace
    --set-string image.registry="$K8S_IMAGE_REGISTRY"
    --set-string image.namespace="$IMAGE_NAMESPACE"
    --set-string image.repository="$IMAGE_REPOSITORY"
    --set-string image.tag="$IMAGE_TAG"
    --set-string ingress.host="$INGRESS_HOST"
    --set-string deviceGateway.secret.existingSecret="$SECRET_NAME"
    --set-string deviceGateway.secret.checksum="$(runtime_secret_checksum)"
  )
  if [[ -n "$HELM_VALUES_FILE" ]]; then
    if [[ ! -f "$HELM_VALUES_FILE" ]]; then
      echo "Helm values file does not exist: $HELM_VALUES_FILE" >&2
      exit 1
    fi
    echo "Helm values file: $HELM_VALUES_FILE"
    HELM_ARGS+=(--values "$HELM_VALUES_FILE")
  fi
  if [[ -n "$INTERNAL_AUTH_SECRET_NAME" ]]; then
    HELM_ARGS+=(--set-string "deviceGateway.internalAuth.existingSecret=$INTERNAL_AUTH_SECRET_NAME")
    HELM_ARGS+=(--set-string "deviceGateway.internalAuth.key=$INTERNAL_AUTH_SECRET_KEY")
  fi
  if [[ -n "$IMAGE_PULL_SECRET_NAME" && -n "${ACR_USERNAME:-}" && -n "${ACR_PASSWORD:-}" ]]; then
    HELM_ARGS+=(--set-string "imagePullSecrets[0].name=$IMAGE_PULL_SECRET_NAME")
  fi

  append_set_if_present "deviceGateway.config.env" "DEVICE_GATEWAY_ENV"
  append_set_if_present "deviceGateway.config.devConsoleEnabled" "DEVICE_GATEWAY_DEV_CONSOLE_ENABLED"
  append_set_if_present "deviceGateway.config.devConsoleSharedCanvasUrl" "DEVICE_GATEWAY_DEV_CONSOLE_SHARED_CANVAS_URL"
  append_set_if_present "deviceGateway.config.sharedCanvasDeviceId" "DEVICE_GATEWAY_SHARED_CANVAS_DEVICE_ID"
  append_set_if_present "deviceGateway.config.addr" "DEVICE_GATEWAY_ADDR"
  append_set_if_present "deviceGateway.config.publicBaseUrl" "DEVICE_GATEWAY_PUBLIC_BASE_URL"
  append_set_if_present "deviceGateway.config.productId" "DEVICE_GATEWAY_PRODUCT_ID"
  append_set_if_present "deviceGateway.config.deviceLookupTimeoutSeconds" "DEVICE_GATEWAY_DEVICE_LOOKUP_TIMEOUT_SECONDS"
  append_set_if_present "deviceGateway.config.logLevel" "DEVICE_GATEWAY_LOG_LEVEL"
  append_set_if_present "deviceGateway.config.tokenTtlSeconds" "DEVICE_GATEWAY_TOKEN_TTL_SECONDS"
  append_set_if_present "deviceGateway.config.curtimeSkewSeconds" "DEVICE_GATEWAY_CURTIME_SKEW_SECONDS"
  append_set_if_present "deviceGateway.config.allowInsecureRegisteredDeviceAuth" "DEVICE_GATEWAY_ALLOW_INSECURE_REGISTERED_DEVICE_AUTH"
  append_set_if_present "deviceGateway.config.acceptExpiredRobotTokens" "DEVICE_GATEWAY_ACCEPT_EXPIRED_ROBOT_TOKENS"
  append_set_if_present "deviceGateway.config.xiaozhiOtaBootstrapEnabled" "DEVICE_GATEWAY_XIAOZHI_OTA_BOOTSTRAP_ENABLED"
  append_set_if_present "deviceGateway.config.wakeWordResourceBaseUrl" "DEVICE_GATEWAY_WAKE_WORD_RESOURCE_BASE_URL"
  append_set_if_present "deviceGateway.config.wakeWordResourceTimeoutSeconds" "DEVICE_GATEWAY_WAKE_WORD_RESOURCE_TIMEOUT_SECONDS"
  append_set_if_present "deviceGateway.config.icoDecodeTimeoutSeconds" "DEVICE_GATEWAY_ICO_DECODE_TIMEOUT_SECONDS"
  append_set_if_present "deviceGateway.config.ttsDeliveryMode" "DEVICE_GATEWAY_TTS_DELIVERY_MODE"
  append_set_if_present "deviceGateway.config.forceContinuousInteraction" "DEVICE_GATEWAY_FORCE_CONTINUOUS_INTERACTION"
  append_set_if_present "deviceGateway.config.agentEnabled" "DEVICE_GATEWAY_AGENT_ENABLED"
  append_set_if_present "deviceGateway.config.agentGrpcAddress" "DEVICE_GATEWAY_AGENT_GRPC_ADDRESS"
  append_set_if_present "deviceGateway.config.agentManagementUrl" "DEVICE_GATEWAY_AGENT_MANAGEMENT_URL"
  append_set_if_present "deviceGateway.config.agentWorkloadId" "DEVICE_GATEWAY_AGENT_WORKLOAD_ID"
  append_set_if_present "deviceGateway.config.agentId" "DEVICE_GATEWAY_AGENT_ID"
  append_set_if_present "deviceGateway.config.agentContractVersion" "DEVICE_GATEWAY_AGENT_CONTRACT_VERSION"
  append_set_if_present "deviceGateway.config.agentRequestTimeoutSeconds" "DEVICE_GATEWAY_AGENT_REQUEST_TIMEOUT_SECONDS"
  append_set_if_present "deviceGateway.config.agentServiceUrl" "DEVICE_GATEWAY_AGENT_SERVICE_URL"
  append_set_if_present "deviceGateway.config.consumerServiceUrl" "DEVICE_GATEWAY_CONSUMER_SERVICE_URL"
  append_set_if_present "deviceGateway.config.autoBindConsumerDevice" "DEVICE_GATEWAY_AUTO_BIND_CONSUMER_DEVICE"
  append_set_if_present "deviceGateway.config.audioVADUrl" "DEVICE_GATEWAY_AUDIO_VAD_URL"
  append_set_if_present "deviceGateway.config.easyTurnV2Url" "DEVICE_GATEWAY_EASY_TURN_V2_URL"
  append_set_if_present "deviceGateway.config.phase6Mode" "DEVICE_GATEWAY_PHASE6_MODE"
  append_set_if_present "deviceGateway.config.phase6SpeechIdentityGrpcAddress" "DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_GRPC_ADDRESS"
  append_set_if_present "deviceGateway.config.phase6SpeechIdentityHttpUrl" "DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_HTTP_URL"
  append_set_if_present "deviceGateway.config.phase6SpeechIdentityGrpcSecurityMode" "DEVICE_GATEWAY_PHASE6_SPEECH_IDENTITY_GRPC_SECURITY_MODE"
  append_set_if_present "deviceGateway.config.phase6SpeechSynthesisGrpcAddress" "DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_GRPC_ADDRESS"
  append_set_if_present "deviceGateway.config.phase6SpeechSynthesisGrpcSecurityMode" "DEVICE_GATEWAY_PHASE6_SPEECH_SYNTHESIS_GRPC_SECURITY_MODE"
  append_set_if_present "deviceGateway.config.phase6RequestTimeoutSeconds" "DEVICE_GATEWAY_PHASE6_REQUEST_TIMEOUT_SECONDS"
  append_set_if_present "deviceGateway.config.phase6SemanticEouUrl" "DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_URL"
  append_set_if_present "deviceGateway.config.phase6SemanticEouTimeoutMs" "DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_TIMEOUT_MS"
  append_set_if_present "deviceGateway.config.phase6SemanticEouWeakHoldMs" "DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_WEAK_HOLD_MS"
  append_set_if_present "deviceGateway.config.phase6SemanticEouStrongHoldMs" "DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_STRONG_HOLD_MS"
  append_set_if_present "deviceGateway.config.phase6SemanticEouHoldMaxMs" "DEVICE_GATEWAY_PHASE6_SEMANTIC_EOU_HOLD_MAX_MS"
  append_set_if_present "deviceGateway.config.chatAudioMaxPcmBytes" "DEVICE_GATEWAY_CHAT_AUDIO_MAX_PCM_BYTES"

  helm_cmd "${HELM_ARGS[@]}"
}

rollout_status() {
  if kubectl -n "$K8S_NAMESPACE" rollout status deployment/"$RELEASE_NAME" --timeout="$ROLLOUT_TIMEOUT"; then
    return
  fi

  echo "Rollout did not complete for deployment/$RELEASE_NAME."
  echo "Current pods:"
  kubectl -n "$K8S_NAMESPACE" get pods -l app.kubernetes.io/instance="$RELEASE_NAME"
  echo "Recent events:"
  kubectl -n "$K8S_NAMESPACE" get events --sort-by=.lastTimestamp | tail -n 30
  exit 1
}

main() {
  cd "$REPO_ROOT"

  require_command docker
  require_command kubectl

  if [[ "$SKIP_BUILD_PUSH" == "true" && "$SKIP_HELM_DEPLOY" != "true" && "$IMAGE_TAG" == "auto" ]]; then
    check_kube_context
  fi
  resolve_image_tag

  echo "Registry: $REGISTRY"
  echo "K8s image registry: $K8S_IMAGE_REGISTRY"
  echo "Image namespace: $IMAGE_NAMESPACE"
  echo "Image repository: $IMAGE_REPOSITORY"
  echo "Image tag: $IMAGE_TAG"
  echo "K8s namespace: $K8S_NAMESPACE"
  echo "Release name: $RELEASE_NAME"
  echo "Ingress host: $INGRESS_HOST"
  echo "Build mode: $BUILD_MODE"
  echo "Rollout timeout: $ROLLOUT_TIMEOUT"

  if [[ "$SKIP_BUILD_PUSH" != "true" ]]; then
    docker_login
    build_and_push
  else
    echo "Skip image build and push."
  fi

  if [[ "$SKIP_HELM_DEPLOY" != "true" ]]; then
    if [[ "$KUBE_CONTEXT_CHECKED" != "true" ]]; then
      check_kube_context
    fi
    ensure_runtime_secret
    ensure_image_pull_secret
    helm_deploy
    rollout_status
  else
    echo "Skip Helm deploy."
  fi

  echo "Done."
}

main "$@"
