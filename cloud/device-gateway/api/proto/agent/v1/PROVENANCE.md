# Agent Runtime Proto Provenance

This source and the generated files in `api/gen/agent/v1` are vendored from
`agent-service/api/proto/agent/v1/agent_runtime.proto` so Device Gateway stays
an independent Go module.

- Source SHA-256: `6f9fff45d1a407885e6450e740065b131cb0baac8501e7b1b671aba2bf88277b`
- Generated with `protoc 3.20.3`, `protoc-gen-go 1.36.10`, and
  `protoc-gen-go-grpc 1.5.1`.

When the Agent contract changes, update the source, regenerate both Go files,
and refresh this checksum in the same change.
