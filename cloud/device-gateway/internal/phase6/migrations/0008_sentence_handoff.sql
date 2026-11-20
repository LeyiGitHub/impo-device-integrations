-- Immutable Runtime ownership for asynchronous sentence effects. A handoff is
-- not proof of dispatch or execution. NULL terminal means reconciliation due.
CREATE TABLE IF NOT EXISTS device_gateway_sentence_handoff (
    tenant_id VARCHAR(191) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
    command_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    device_id VARCHAR(191) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
    session_id VARCHAR(191) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
    payload JSON NOT NULL,
    terminal_payload JSON NULL,
    next_check_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    PRIMARY KEY (tenant_id, command_id),
    KEY sentence_handoff_due (next_check_at)
);
