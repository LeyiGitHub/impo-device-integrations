CREATE TABLE IF NOT EXISTS device_gateway_phase6_runtime_event_cursors (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    session_id VARCHAR(191) NOT NULL,
    client_turn_id VARCHAR(191) NOT NULL,
    runtime_run_id VARCHAR(191) NOT NULL DEFAULT '',
    delivery_sequence BIGINT UNSIGNED NOT NULL,
    created_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
    deleted_at TIMESTAMP(6) NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uk_phase6_runtime_event_cursor (session_id, client_turn_id),
    KEY idx_phase6_runtime_event_run (runtime_run_id, delivery_sequence),
    KEY idx_phase6_runtime_event_updated (updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
