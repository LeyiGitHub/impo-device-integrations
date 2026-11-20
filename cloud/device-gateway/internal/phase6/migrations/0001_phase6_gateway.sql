CREATE TABLE IF NOT EXISTS device_gateway_phase6_schema_migrations (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    version VARCHAR(64) NOT NULL,
    checksum_sha256 CHAR(64) NOT NULL,
    applied_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    created_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
    deleted_at TIMESTAMP(6) NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uk_phase6_schema_version (version)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS device_gateway_phase6_connection_fences (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    session_id VARCHAR(191) NOT NULL,
    connection_epoch BIGINT UNSIGNED NOT NULL,
    created_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
    deleted_at TIMESTAMP(6) NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uk_phase6_connection_session (session_id),
    KEY idx_phase6_connection_updated (updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS device_gateway_phase6_terminals (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    terminal_key_sha256 CHAR(64) NOT NULL,
    fingerprint_sha256 CHAR(64) NOT NULL,
    terminal_kind VARCHAR(32) NOT NULL,
    terminal_status VARCHAR(32) NOT NULL,
    session_id VARCHAR(191) NOT NULL,
    run_id VARCHAR(191) NOT NULL,
    turn_id VARCHAR(191) NOT NULL,
    delivery_id VARCHAR(191) NOT NULL DEFAULT '',
    command_id VARCHAR(191) NOT NULL DEFAULT '',
    generation BIGINT UNSIGNED NOT NULL,
    connection_epoch BIGINT UNSIGNED NOT NULL,
    payload JSON NOT NULL,
    created_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
    deleted_at TIMESTAMP(6) NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uk_phase6_terminal_key (terminal_key_sha256),
    KEY idx_phase6_terminal_delivery (session_id, terminal_kind, delivery_id, generation),
    KEY idx_phase6_terminal_command (session_id, terminal_kind, command_id, generation),
    KEY idx_phase6_terminal_turn (session_id, run_id, turn_id),
    KEY idx_phase6_terminal_status (terminal_status, updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS device_gateway_phase6_device_commands (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    command_id VARCHAR(191) NOT NULL,
    session_id VARCHAR(191) NOT NULL,
    idempotency_key VARCHAR(191) NOT NULL,
    fingerprint_sha256 CHAR(64) NOT NULL,
    connection_epoch BIGINT UNSIGNED NOT NULL,
    payload JSON NOT NULL,
    created_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
    deleted_at TIMESTAMP(6) NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uk_phase6_device_command (command_id),
    UNIQUE KEY uk_phase6_device_idempotency (session_id, idempotency_key),
    KEY idx_phase6_device_command_epoch (session_id, connection_epoch)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS device_gateway_phase6_surface_heads (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    session_id VARCHAR(191) NOT NULL,
    revision BIGINT UNSIGNED NOT NULL,
    created_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
    deleted_at TIMESTAMP(6) NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uk_phase6_surface_head (session_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS device_gateway_phase6_runtime_surface_checkpoints (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    session_id VARCHAR(191) NOT NULL,
    runtime_revision BIGINT UNSIGNED NOT NULL,
    created_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
    deleted_at TIMESTAMP(6) NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uk_phase6_runtime_surface_checkpoint (session_id),
    KEY idx_phase6_runtime_surface_updated (updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS device_gateway_phase6_surface_events (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    session_id VARCHAR(191) NOT NULL,
    revision BIGINT UNSIGNED NOT NULL,
    event_type VARCHAR(32) NOT NULL,
    payload JSON NOT NULL,
    created_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
    deleted_at TIMESTAMP(6) NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uk_phase6_surface_revision (session_id, revision),
    KEY idx_phase6_surface_created (session_id, created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
