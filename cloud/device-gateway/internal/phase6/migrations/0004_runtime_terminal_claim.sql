ALTER TABLE device_gateway_phase6_runtime_terminal_outbox
    ADD COLUMN lease_owner VARCHAR(191) NOT NULL DEFAULT '' AFTER last_error,
    ADD COLUMN lease_token CHAR(64) NOT NULL DEFAULT '' AFTER lease_owner,
    ADD COLUMN lease_expires_at TIMESTAMP(6) NULL AFTER lease_token,
    ADD KEY idx_phase6_runtime_terminal_claim (
        delivery_status,
        next_attempt_at,
        lease_expires_at,
        id
    );
