CREATE TABLE IF NOT EXISTS device_gateway_phase6_runtime_terminal_outbox (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    terminal_key_sha256 CHAR(64) NOT NULL,
    terminal_kind VARCHAR(32) NOT NULL,
    delivery_status VARCHAR(16) NOT NULL DEFAULT 'PENDING',
    attempt_count INT UNSIGNED NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    submitted_at TIMESTAMP(6) NULL,
    last_error VARCHAR(1024) NOT NULL DEFAULT '',
    payload JSON NOT NULL,
    created_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
    deleted_at TIMESTAMP(6) NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uk_phase6_runtime_terminal_key (terminal_key_sha256),
    KEY idx_phase6_runtime_terminal_pending (delivery_status, next_attempt_at),
    KEY idx_phase6_runtime_terminal_kind (terminal_kind, updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
