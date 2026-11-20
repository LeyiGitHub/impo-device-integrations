# agentbridge

## Owns

The Device Gateway client implementation for Agent Service's existing
`AgentRuntimeDataPlane.Run` bidirectional gRPC stream. One bridge stream is
bound to one authenticated `(device_id, session_id)` WebSocket session.

## Does Not Own

This package does not parse firmware packets, select active device sessions,
discover MCP tools, execute device actions, perform ASR/TTS, or make Agent
decisions. Its caller supplies trusted scope and the `esp_device` execution
callback.

## Contract

`StartTurn` carries gateway-owned product/device/session metadata. Agent's
`ToolRequest` is converted to a callback and the callback result is returned as
one fenced `ExternalResult` on the same stream. `action_id`, `execution_id`,
generation and expected state version are copied, never reconstructed.
