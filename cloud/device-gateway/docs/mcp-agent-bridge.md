# MCP Device Bridge

## Device Capabilities

The connected robot owns its current MCP tool contract. Device Gateway forwards
the active session's `tools/list` result unchanged to Agent Service:

```text
robot tools/list (session scoped)
    -> catalog snapshot for one Agent Run
```

`MCPCapabilityRequest` and `MCPToolRequest` must include `product_id`. The
returned snapshot includes the robot's `catalog_version`. Gateway freezes that
version for the active Agent stream and uses it for every tool execution. A
product mismatch, stale session, stale catalog, or a tool absent from the
robot's current `tools/list` result is rejected before a device frame is sent.
Agent Service owns tool-selection policy; Gateway does not apply a local tool
allowlist or rewrite descriptions and schemas.

## Boundary

The device stays connected only to Device Gateway. Device Gateway owns the
AIUI WebSocket session and acts as the MCP client/proxy; Agent Service never
dials a device WebSocket and never sends raw MCP frames.

```text
robot MCP server
        | AIUI WebSocket (action=mcp)
Device Gateway: session + catalog + command ledger
        | AgentRuntimeDataPlane bidirectional gRPC stream
Agent Service: ToolRequest / ExternalResult + Agent Loop
```

Agent Service already uses `ToolRequest` and `ExternalResult` on its existing
`AgentRuntimeDataPlane` stream. Device Gateway must initiate and keep that
stream for the active device session. It receives `ToolRequest`, invokes this
Gateway's MCP Runtime, then sends `ExternalResult` on the **same** stream.
There must not be a second Agent-to-device transport.

## Current MCP Runtime

`internal/httpapi.Server` now exposes in-process methods for the forthcoming
Agent stream adapter:

- `MCPCapabilities(ctx, MCPCapabilityRequest)` sends `initialize` and paged
  `tools/list`, then returns a frozen `MCPCapabilitySnapshot`.
- `ExecuteMCPTool(ctx, MCPToolRequest)` validates `device_id`, `session_id`,
  `catalog_version`, tool membership and stable `action_id`; it sends one
  `tools/call` frame and waits for the matched device result.

The firmware transport remains AIUI-compatible:

```json
{"action":"mcp","data":{"id":"<action_id>","method":"tools/call","params":{"name":"<mcp_tool_name>","arguments":{}}}}
```

The response is correlated by the same `id`. Gateway writes command ledger
states `dispatched`, `ack_success`, `ack_failed`, `dispatch_failed` or
`timed_out`. A timed-out or in-flight `action_id` is never automatically sent
again, because a physical action might already have occurred.

## Agent Tool Mapping

The Agent catalog already defines `esp_device` with:

```json
{"action":"<exact MCP tool name>","arguments":{}}
```

The Device Gateway stream adapter must map:

| Agent ToolRequest | MCPToolRequest |
| --- | --- |
| `action_id` | `action_id` |
| Run's trusted `device_id` / active `session_id` | `device_id` / `session_id` |
| capability snapshot `catalog_version` | `catalog_version` |
| `esp_device.arguments.action` | `tool_name` |
| `esp_device.arguments.arguments` | `arguments` |

On success the adapter sends `ExternalResult.status=ACTION_SUCCEEDED` with the
MCP result. On MCP failure it sends a terminal failed result with the stable
Gateway error code (`MCP_NOT_FOUND`, `MCP_INVALID_PARAM`, `MCP_TIMEOUT`,
`MCP_BUSY` or `MCP_ERROR`). The Agent action's `execution_id` and generation
must be copied unchanged from `ToolRequest` into `ExternalResult`.

## Agent Runtime Bridge

The Device Gateway now vendors the canonical data-plane proto under
`api/proto/agent/v1` and creates one `AgentRuntimeDataPlane.Run` stream for an
active `(device_id, session_id)` WebSocket session. Local development uses the
Agent Service's allow-listed `x-yxcj-workload-id=device-gateway` metadata;
deployments can configure the same mTLS material used by Agent Service.
If the initial stream cannot be opened, the WebSocket session remains online
and retries with bounded backoff until Agent Service is available or the device
disconnects. A broken established stream follows the same recovery path.

Gateway forwards decoded microphone PCM through `StreamAudio`. Only Agent's
normalized `utterance_committed` response opens `StartTurn` and sends the final
`InputRevision`; firmware-provided transcript events are not treated as Agent
input while the Agent audio stream is active.
The Gateway includes trusted product/device/session metadata and, once
discovered, the robot MCP catalog version and unmodified tool list in
`StartTurn` attributes. Discovery is prewarmed after the AIUI `connected`
frame and never blocks an ASR final event. Agent Service admits the bounded
`mcp_catalog_version` and valid `mcp_tools_json` attributes; it adds them to
**Main** context only.
Quick never receives device tool data, and arbitrary gateway attributes cannot
become prompt text.

For Agent `ToolRequest.tool_name=esp_device`, Gateway validates the exact
execution fence, resolves `arguments.action` and `arguments.arguments`, calls
the local MCP Runtime, then sends a terminal `ExternalResult` on the same gRPC
stream. `action_id`, `execution_id`, generation and `expected_state_version`
are copied exactly. Other Agent device tools are rejected as unsupported rather
than being misrouted to a robot MCP server.

Still outside this bridge:

1. Dynamic publication of device tools as separate Agent aliases. The current
   supported contract intentionally keeps one `esp_device` alias and permits
   only exact actions from the frozen robot catalog.

This separation keeps connection ownership, MCP retries, tool discovery and
device action audit in Device Gateway while Agent owns planning and Run state.
