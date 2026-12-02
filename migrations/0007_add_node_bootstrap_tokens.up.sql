CREATE TABLE IF NOT EXISTS `node_bootstrap_tokens` (
  `id` bigint NOT NULL AUTO_INCREMENT,
  `cluster_uuid` varchar(36) NOT NULL,
  `token_hash` char(64) NOT NULL,
  `role` varchar(16) NOT NULL,
  `expires_at` datetime NOT NULL,
  `created_at` datetime NOT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `uniq_node_bootstrap_tokens_token_hash` (`token_hash`),
  KEY `idx_node_bootstrap_tokens_cluster_uuid` (`cluster_uuid`),
  KEY `idx_node_bootstrap_tokens_expires_at` (`expires_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COMMENT='Hashes of single-use tokens new nodes trade for their join secrets';
