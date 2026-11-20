-- Immutable one-shot dispatch claims. Existence does NOT mean the write or
-- device execution succeeded. No automatic resend after process recovery.
CREATE TABLE IF NOT EXISTS device_gateway_sentence_device_command (
    tenant_id VARCHAR(191) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
    command_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    device_id VARCHAR(191) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
    session_id VARCHAR(191) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
    payload JSON NOT NULL,
    created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    PRIMARY KEY (tenant_id, command_id)
);

-- Raw immutable observations, serialized by locking the original command.
-- No body, audio, credentials, or interpretation of UI versus motors.
CREATE TABLE IF NOT EXISTS device_gateway_sentence_device_execution (
    tenant_id VARCHAR(191) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
    command_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    event_seq BIGINT UNSIGNED NOT NULL,
    payload JSON NOT NULL,
    created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    PRIMARY KEY (tenant_id, command_id, event_seq),
    CONSTRAINT sentence_execution_command_fk FOREIGN KEY (tenant_id, command_id)
        REFERENCES device_gateway_sentence_device_command (tenant_id, command_id)
);
