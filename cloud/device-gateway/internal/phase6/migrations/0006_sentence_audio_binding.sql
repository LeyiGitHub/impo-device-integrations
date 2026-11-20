-- Immutable local audio association. Not device dispatch authorization.
CREATE TABLE IF NOT EXISTS device_gateway_sentence_audio_binding (
  tenant_id VARCHAR(191) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  binding_key CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  content_hash CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  payload JSON NOT NULL,
  created_at DATETIME(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
  PRIMARY KEY (tenant_id, binding_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
