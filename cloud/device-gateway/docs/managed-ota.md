# Managed OTA controlled deployment

The managed device allowlist is a fail-closed boundary, independent of Platform profile availability. All four OTA paths require dedicated credentials; do not remove the allowlist when rolling back a service. Never route managed devices back to the old 7012dd9 Gateway while an execution could exist.

Environment: DEVICE_GATEWAY_OTA_MANAGED_DEVICE_IDS (comma separated), DEVICE_GATEWAY_OTA_PLATFORM_URL (internal service), DEVICE_GATEWAY_OTA_PLATFORM_TOKEN (Gateway identity only), DEVICE_GATEWAY_OTA_MATERIAL_FILE (dedicated Secret projection).

Material file is a strict JSON array of device_id/key_id/key. Keys are exactly 32 random bytes encoded as 64 hex characters. No world-readable mode; use 0440 and the process's Pod fsGroup. Never use voice SID, registered-ID auth, URLs, cookies or browser storage as credentials. Invalid or absent material keeps the affected device paths closed and does not enable a fallback.

Requests use X-OTA-Device-ID, X-OTA-Key-ID, X-OTA-Timestamp (UTC seconds), X-OTA-Nonce (32 lowercase hex), X-OTA-Signature (HMAC-SHA256 hex). Canonical LF-separated fields (no trailing LF): uppercase method, exact fixed path, SHA256 raw query, device ID, key ID, timestamp, nonce, SHA256 exact body. Query duplicates, duplicate headers/JSON fields and encoded paths are rejected. Maximum body/response 32KiB. Retries use a fresh nonce with the same business event_id/idempotency_key. Platform persists nonces and resolves evidence source.

Current increment deliberately returns no executable physical offer. Reports and simulation are ready; full resource executor, signed release validation, protected USB provisioning and physical bootstrap remain separate gates. Acknowledgment or simulated_applied is not hardware acceptance.
