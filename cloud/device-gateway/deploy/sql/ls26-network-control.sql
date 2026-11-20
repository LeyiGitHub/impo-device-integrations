-- Additive, operator-reviewed migration. Not run by application startup.
-- Do not delete unknown or completed operations to permit replay.
CREATE TABLE IF NOT EXISTS device_gateway_ls26_operation (
  action_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  grant_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  fingerprint CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  payload MEDIUMBLOB NOT NULL,
  PRIMARY KEY (action_id)
) ENGINE=InnoDB;
