-- Additive operator-reviewed migration; never executed by application startup.
-- Preserve cancelled/output_intent rows: deleting them would permit replay.
CREATE TABLE IF NOT EXISTS device_gateway_ls26_uplink (
  record_key VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  scope_hash CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  session_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  run_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  fingerprint CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  state VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  deadline_ms BIGINT NOT NULL,
  payload MEDIUMBLOB NOT NULL,
  PRIMARY KEY (record_key),
  UNIQUE KEY uq_ls26_uplink_run (session_id,run_id),
  KEY ix_ls26_uplink_pending (scope_hash,state,deadline_ms)
) ENGINE=InnoDB;
