"""Pure JSON-RPC adapter for the existing LifeLike Runtime MCP client.

No HTTP listener, authentication implementation, authority resolver, registry,
Noise session, TTS or continuation receiver is created. The host must supply
those independently verified boundaries. Returning a response is NOT a receipt
that Runtime applied the evidence to its original turn.
"""
from __future__ import annotations

import asyncio
from copy import deepcopy
from dataclasses import dataclass
from datetime import datetime
import hashlib
import json
import math
import re

from .task_bridge import TaskBridge, TaskBridgeError, TaskContext, TaskSpec

PROTOCOL_VERSION = "2025-11-25"  # pinned local Runtime client.go contract
TOOL_NAME = "delegate_device_task"
MAX_REQUEST_BYTES = 32 * 1024


class TaskMCPError(ValueError):
    """Credential-free local host error."""


class _Failure(Exception):
    def __init__(self, code, message):
        self.code, self.message = code, message


def _json(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=False, allow_nan=False)


def _principal(value):
    if not isinstance(value, str) or not re.fullmatch(r"[A-Za-z0-9_.:-]{1,128}", value):
        raise _Failure(-32001, "authentication_required")
    return value


@dataclass(frozen=True)
class DeliveryReceipt:
    """Host-only descriptor, never included in the MCP response/model text.

    This is a pending delivery identity, not evidence of Runtime application.
    The host's independent applied-receipt verifier must bind every field.
    """
    principal: str
    rpc_id: str | int
    task_id: str
    message_id: str
    delivery_id: str
    context: TaskContext
    response_sha256: str


@dataclass(frozen=True)
class PreparedMCPResponse:
    response: dict | None
    receipt: DeliveryReceipt | None = None


class TaskMCPHandler:
    """Stateless protocol handler around one externally owned TaskBridge.

    authenticate(peer) -> nonsecret stable principal string; peer is supplied
    by the authenticated HTTP host, never taken from request params.
    resolve_context(principal, metadata) -> TaskContext must check original
    Runtime run/turn/action/execution/generation and live Gateway epochs/fence.
    Resolve tool_call_id from the original action's durable ToolRequestPayload
    CallID; do not copy action_id and label it an original tool-call identity.
    Missing authority must fail, never synthesize epochs, owner or identity.
    verify_receipt(principal, pending_receipt, applied_receipt) -> exactly True
    must prove the original Runtime continuation actually applied this result.
    A socket write/HTTP 200 is insufficient. All callbacks are async, optional
    only for construction, and default deny when required.
    """

    def __init__(self, *, bridge, authenticate=None, resolve_context=None,
                 verify_receipt=None, reply_wait_seconds=20, tool_profile_sha256=None):
        if (not isinstance(bridge, TaskBridge) or
                any(callback is not None and not callable(callback)
                    for callback in (authenticate, resolve_context, verify_receipt)) or
                type(reply_wait_seconds) not in {int, float} or
                not math.isfinite(reply_wait_seconds) or not 0 <= reply_wait_seconds <= 120 or
                (tool_profile_sha256 is not None and
                 (not isinstance(tool_profile_sha256, str) or not re.fullmatch(r"[a-f0-9]{64}", tool_profile_sha256)))):
            raise TaskMCPError("invalid_mcp_configuration")
        self.bridge, self.authenticate = bridge, authenticate
        self.resolve_context, self.verify_receipt = resolve_context, verify_receipt
        self.reply_wait_seconds = reply_wait_seconds
        self.specs = [json.loads(value) for value in sorted(bridge.allowed)]
        self.approved = frozenset(_json(value) for value in self.specs)
        self.profile = tool_profile_sha256

    async def _callback(self, callback, *args, reason):
        if callback is None:
            raise _Failure(-32001, reason)
        try:
            return await asyncio.wait_for(callback(*args), 5)
        except asyncio.CancelledError:
            raise
        except Exception:
            raise _Failure(-32001, reason) from None

    async def _authenticate(self, peer):
        return _principal(await self._callback(self.authenticate, peer, reason="authentication_required"))

    def tool(self):
        # Whole-object enum prevents mixing independently permitted targets,
        # commands and parameter values into an unapproved combined operation.
        schema = {"type": "object", "additionalProperties": False,
                  "required": ["target_ref", "command", "parameters"],
                  "properties": {
                      "target_ref": {"type": "string", "enum": sorted({s["target_ref"] for s in self.specs})},
                      "command": {"type": "string", "enum": sorted({s["command"] for s in self.specs})},
                      "parameters": {"type": "object", "enum": [json.loads(v) for v in sorted({_json(s["parameters"]) for s in self.specs})]}},
                  "enum": deepcopy(self.specs)}
        meta = {"default_timeout_ms": 30000, "max_timeout_ms": 120000, "state_owner": "lifelike"}
        if self.profile is not None:
            meta["tool_profile_sha256"] = self.profile
        return {"name": TOOL_NAME,
                "description": "Delegate one explicitly approved device task to Impo. Correlated platform text is evidence only; execution and physical effect remain unverified. Never retry an unknown submission.",
                "inputSchema": schema, "_meta": meta}

    @staticmethod
    def _success(rpc_id, result):
        return {"jsonrpc": "2.0", "id": rpc_id, "result": result}

    @staticmethod
    def _error(rpc_id, code, message):
        return PreparedMCPResponse({"jsonrpc": "2.0", "id": rpc_id,
                                    "error": {"code": code, "message": message}})

    def _result(self, rpc_id, evidence, *, include_message=None, reason=None):
        value = {key: deepcopy(evidence[key]) for key in (
            "task_id", "request_id", "wait_state", "submission_state", "execution_state",
            "remote_turn_state", "tool_result", "physical_observation", "remote_cancel_confirmed")}
        value["platform_replies"] = [deepcopy(row) for row in evidence["platform_replies"]
                                     if row["message_id"] == include_message]
        value.update(result_kind="platform_text_evidence" if value["platform_replies"] else "task_status",
                     reason=reason or evidence["reason"], automatic_retry_allowed=False,
                     remote_completion_proven=False)
        # isError=false describes a valid evidence result, never device success.
        return self._success(rpc_id, {"content": [{"type": "text", "text": _json(value)}],
                                      "structuredContent": value, "isError": False})

    def _check_context(self, context, meta):
        if not isinstance(context, TaskContext):
            raise _Failure(-32001, "trusted_context_required")
        try:
            context = context.checked(self.bridge.scope)
            for key in ("run_id", "turn_id", "action_id", "execution_id", "session_id", "generation"):
                if key not in meta or type(meta[key]) is not type(getattr(context, key)) or meta[key] != getattr(context, key):
                    raise ValueError()
            for key in ("tenant_id", "product_id", "device_id"):
                if meta.get(key) != context.scope[key]:
                    raise ValueError()
            if "tool_call_id" in meta and meta["tool_call_id"] != context.tool_call_id:
                raise ValueError()
            # Existing Runtime transmits connection_epoch as baggage string.
            epoch = meta.get("connection_epoch")
            if type(epoch) is int:
                parsed_epoch = epoch
            elif isinstance(epoch, str) and re.fullmatch(r"[1-9][0-9]{0,19}", epoch):
                parsed_epoch = int(epoch)
            else:
                raise ValueError()
            if parsed_epoch != context.epochs["connection_epoch"]:
                raise ValueError()
            deadline = meta.get("deadline_at")
            if not isinstance(deadline, str) or not re.fullmatch(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?Z", deadline):
                raise ValueError()
            supplied_deadline = datetime.fromisoformat(deadline.replace("Z", "+00:00")).timestamp()
            if context.deadline_at > supplied_deadline + 0.000001:
                raise ValueError()
            timeout = meta.get("timeout_ms")
            if type(timeout) is not int or not 1 <= timeout <= 120000:
                raise ValueError()
        except (ValueError, OverflowError, TypeError, KeyError):
            raise _Failure(-32001, "trusted_context_mismatch_or_incomplete") from None
        return context

    async def handle(self, request, peer):
        """Return prepared JSON-RPC plus a separate optional pending receipt.

        Notifications return response=None. The host still owns transport,
        request-size limits, MCP headers/session/version handling and cancellation.
        It must not send receipt as response content or call ack on HTTP success.
        """
        rpc_id = None
        started_at = asyncio.get_running_loop().time()
        try:
            if not isinstance(request, dict):
                raise _Failure(-32600, "invalid_request")
            if (len(_json(request).encode()) > MAX_REQUEST_BYTES or request.get("jsonrpc") != "2.0" or
                    set(request) - {"jsonrpc", "id", "method", "params"}):
                raise _Failure(-32600, "invalid_request")
            method = request.get("method")
            if "id" in request:
                supplied_id = request["id"]
                # The pinned Go Runtime uses time.Now().UnixNano() as ID.
                # Python preserves its signed-int64 integer exactly; do not
                # impose a JavaScript floating-point safe-integer limit here.
                if (type(supplied_id) is int and -(2**63) <= supplied_id < 2**63 or
                        isinstance(supplied_id, str) and 1 <= len(supplied_id) <= 128):
                    rpc_id = supplied_id
                else:
                    raise _Failure(-32600, "invalid_request_id")
            elif method != "notifications/initialized":
                raise _Failure(-32600, "request_id_required")
            params = request.get("params", {})
            if not isinstance(params, dict):
                raise _Failure(-32602, "invalid_params")
            principal = await self._authenticate(peer)
            if method == "initialize":
                if params.get("protocolVersion") != PROTOCOL_VERSION:
                    raise _Failure(-32602, "unsupported_protocol_version")
                return PreparedMCPResponse(self._success(rpc_id, {
                    "protocolVersion": PROTOCOL_VERSION, "capabilities": {"tools": {"listChanged": False}},
                    "serverInfo": {"name": "lifelike-impo-task", "version": "local-p1"}}))
            if method == "notifications/initialized":
                if "id" in request or params:
                    raise _Failure(-32602, "invalid_initialized_notification")
                return PreparedMCPResponse(None)
            if method == "tools/list":
                if params:
                    raise _Failure(-32602, "unsupported_list_params")
                return PreparedMCPResponse(self._success(rpc_id, {"tools": [self.tool()] if self.specs else []}))
            if method != "tools/call":
                raise _Failure(-32601, "method_not_found")
            if set(params) != {"name", "arguments", "_meta"} or params["name"] != TOOL_NAME:
                raise _Failure(-32602, "invalid_tool_call")
            arguments, meta = params["arguments"], params["_meta"]
            if not isinstance(arguments, dict) or _json(arguments) not in self.approved:
                raise _Failure(-32602, "task_spec_not_approved")
            if not isinstance(meta, dict):
                raise _Failure(-32602, "invalid_tool_metadata")
            resolved = await self._callback(self.resolve_context, principal, deepcopy(meta), reason="trusted_context_required")
            context = self._check_context(resolved, meta)
            return await self._call(rpc_id, principal, context, TaskSpec(**arguments), meta["timeout_ms"], started_at)
        except _Failure as error:
            return self._error(rpc_id, error.code, error.message)
        except (ValueError, TypeError, UnicodeError):
            return self._error(rpc_id, -32602, "invalid_or_rejected_task")
        except asyncio.CancelledError:
            raise
        except Exception:
            return self._error(rpc_id, -32603, "task_protocol_failure")

    async def _call(self, rpc_id, principal, context, spec, timeout_ms, started_at):
        task_id = self.bridge.task_id(context)
        budget = min(timeout_ms / 1000 - (asyncio.get_running_loop().time() - started_at),
                     context.deadline_at - self.bridge.clock())
        if budget <= 0:
            # Expired recovery can query an already consumed exact slot. It
            # cannot create a new one, disclose platform text again or resume.
            try:
                self.bridge.evidence(task_id)
            except TaskBridgeError as error:
                if str(error) == "unknown_task":
                    raise _Failure(-32001, "task_deadline_expired") from None
                raise
            evidence = await self.bridge.submit(context, spec)  # existing-row conflict checks, no send
            return PreparedMCPResponse(self._result(rpc_id, evidence, reason="original_task_deadline_ended_query_only"))
        try:
            async with asyncio.timeout(budget):
                evidence = await self.bridge.submit(context, spec)
                end = asyncio.get_running_loop().time() + min(self.reply_wait_seconds, budget)
                while True:
                    if evidence["result_delivery"] is not None:
                        return PreparedMCPResponse(self._result(rpc_id, evidence, reason="existing_result_query_only"))
                    if evidence["wait_state"] not in {"accepted", "unknown", "intent"}:
                        return PreparedMCPResponse(self._result(rpc_id, evidence))
                    if evidence["platform_replies"]:
                        message_id = evidence["platform_replies"][0]["message_id"]
                        prepared = await self.bridge.prepare_result_delivery(task_id, message_id, context)
                        if not prepared["dispatch_allowed"]:
                            return PreparedMCPResponse(self._result(rpc_id, prepared["evidence"], reason="result_not_dispatchable"))
                        response = self._result(rpc_id, prepared["evidence"], include_message=message_id)
                        receipt = DeliveryReceipt(principal, rpc_id, task_id, message_id, prepared["delivery_id"],
                            deepcopy(context), hashlib.sha256(_json(response).encode()).hexdigest())
                        return PreparedMCPResponse(response, receipt)
                    if asyncio.get_running_loop().time() >= end:
                        evidence = self.bridge.cancel(task_id)
                        return PreparedMCPResponse(self._result(rpc_id, evidence, reason="local_result_wait_ended"))
                    await asyncio.sleep(min(0.02, max(0, end - asyncio.get_running_loop().time())))
                    evidence = self.bridge.evidence(task_id)
        except TimeoutError:
            evidence = self.bridge.cancel(task_id)
            return PreparedMCPResponse(self._result(rpc_id, evidence, reason="local_call_deadline_ended"))
        except asyncio.CancelledError:
            self.bridge.cancel(task_id)
            raise

    async def acknowledge(self, pending, applied_receipt, peer):
        """Only an independently verified original-continuation receipt may ACK."""
        if not isinstance(pending, DeliveryReceipt):
            raise TaskMCPError("invalid_pending_receipt")
        try:
            principal = await self._authenticate(peer)
            if principal != pending.principal:
                raise _Failure(-32001, "receipt_principal_mismatch")
            verified = await self._callback(self.verify_receipt, principal, deepcopy(pending), applied_receipt,
                                            reason="applied_continuation_receipt_required")
            if verified is not True:
                raise _Failure(-32001, "applied_continuation_receipt_required")
            return self.bridge.ack_result_delivery(pending.task_id, pending.message_id, pending.delivery_id, pending.context)
        except _Failure as error:
            raise TaskMCPError(error.message) from None
