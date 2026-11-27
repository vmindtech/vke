CREATE TABLE IF NOT EXISTS `cluster_secrets` (
  `id` bigint NOT NULL AUTO_INCREMENT,
  `cluster_uuid` varchar(36) NOT NULL,
  `purpose` varchar(32) NOT NULL,
  `credential_id` varchar(64) DEFAULT NULL,
  `secret_enc` text NOT NULL,
  `expires_at` datetime NOT NULL,
  `created_at` datetime NOT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `uniq_cluster_secrets_cluster_purpose` (`cluster_uuid`, `purpose`),
  KEY `idx_cluster_secrets_expires_at` (`expires_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COMMENT='Short-lived sealed credentials for in-flight cluster create/delete jobs';
