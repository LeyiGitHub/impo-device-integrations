#!/usr/bin/env bash
# Regenerate only the canonical Agent wire snapshots; speech snapshots stay pinned.
set -euo pipefail

gateway_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
contracts_dir="${1:?Usage: bash scripts/sync-phase6-contracts.sh /path/to/agent-contracts}"
contracts_dir="$(cd "$contracts_dir" && pwd)"
contracts_git_root="$(git -C "$contracts_dir" rev-parse --show-toplevel)"
test -f "$contracts_dir/contracts/gateway/v1/application_event.proto"
if ! git -C "$contracts_git_root" diff --quiet HEAD -- "$contracts_dir/contracts"; then
  printf 'Refusing to pin uncommitted canonical contract changes.\n' >&2
  exit 1
fi
for dependency in protoc protoc-gen-go protoc-gen-go-grpc node; do
  command -v "$dependency" >/dev/null
done
generated_dir="$(mktemp -d "${TMPDIR:-/tmp}/device-contract-sync.XXXXXX")"
mapping=(
  'Mcontracts/common/v1/common.proto=device-gateway/api/gen/canonical/common/v1'
  'Mcontracts/affective/v1/affective.proto=device-gateway/api/gen/canonical/affective/v1'
  'Mcontracts/gateway/v1/gateway_runtime.proto=device-gateway/api/gen/canonical/gateway/v1'
  'Mcontracts/gateway/v1/device_state.proto=device-gateway/api/gen/canonical/gateway/v1'
  'Mcontracts/gateway/v1/device_resource.proto=device-gateway/api/gen/canonical/gateway/v1'
  'Mcontracts/gateway/v1/application_event.proto=device-gateway/api/gen/canonical/gateway/v1'
  'Mcontracts/gateway/v1/task_feedback.proto=device-gateway/api/gen/canonical/gateway/v1'
)
go_options=(--go_opt=module=device-gateway)
grpc_options=(--go-grpc_opt=module=device-gateway)
for option in "${mapping[@]}"; do
  go_options+=("--go_opt=$option")
  grpc_options+=("--go-grpc_opt=$option")
done
protos=(
  contracts/common/v1/common.proto
  contracts/affective/v1/affective.proto
  contracts/gateway/v1/gateway_runtime.proto
  contracts/gateway/v1/device_state.proto
  contracts/gateway/v1/device_resource.proto
  contracts/gateway/v1/application_event.proto
  contracts/gateway/v1/task_feedback.proto
)
(
  cd "$contracts_dir"
  protoc -I . --go_out="$generated_dir" "${go_options[@]}" "${protos[@]}"
  protoc -I . --go-grpc_out="$generated_dir" "${grpc_options[@]}" contracts/gateway/v1/gateway_runtime.proto
)
snapshots=(
  common/v1/common.pb.go affective/v1/affective.pb.go
  gateway/v1/gateway_runtime.pb.go gateway/v1/gateway_runtime_grpc.pb.go
  gateway/v1/device_state.pb.go gateway/v1/device_resource.pb.go
  gateway/v1/application_event.pb.go gateway/v1/task_feedback.pb.go
)
for snapshot in "${snapshots[@]}"; do
  test -s "$generated_dir/api/gen/canonical/$snapshot"
done
for snapshot in "${snapshots[@]}"; do
  mkdir -p "$(dirname "$gateway_root/api/gen/canonical/$snapshot")"
  cp "$generated_dir/api/gen/canonical/$snapshot" "$gateway_root/api/gen/canonical/$snapshot"
done
contracts_revision="$(git -C "$contracts_git_root" rev-parse HEAD)"
# Mechanical checksum refresh: preserve separately-owned speech provenance.
node - "$gateway_root" "$contracts_revision" <<'JAVASCRIPT'
const fs = require("fs"), crypto = require("crypto");
const [root, revision] = process.argv.slice(2);
const lockPath = root + "/api/gen/phase6-contracts.lock";
const lock = fs.readFileSync(lockPath, "utf8").split("\n").map(line => {
  if (line.startsWith("agent-contracts-revision ")) return "agent-contracts-revision " + revision;
  const match = line.match(/^[a-f0-9]{64} (api\/gen\/canonical\/\S+\.go)$/);
  if (!match) return line;
  const sha = crypto.createHash("sha256").update(fs.readFileSync(root + "/" + match[1])).digest("hex");
  return sha + " " + match[1];
});
fs.writeFileSync(lockPath, lock.join("\n"));
JAVASCRIPT
printf 'Canonical contract revision: %s\nGenerated diagnostics: %s\n' "$contracts_revision" "$generated_dir"
(cd "$gateway_root" && GOWORK=off go test ./internal/phase6 -run TestCanonicalWireSnapshotChecksums -count=1)
