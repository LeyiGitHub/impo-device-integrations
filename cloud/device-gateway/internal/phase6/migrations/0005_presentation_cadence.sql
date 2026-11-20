CREATE TABLE IF NOT EXISTS device_gateway_presentation_cadence (
  cadence_key CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL PRIMARY KEY,
  semantic_value VARCHAR(128) NOT NULL DEFAULT '',
  next_allowed_ms BIGINT NOT NULL DEFAULT 0,
  repeat_until_ms BIGINT NOT NULL DEFAULT 0
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
