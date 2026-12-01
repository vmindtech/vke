ALTER TABLE `node_bootstrap_tokens`
  ADD COLUMN `agent_type` varchar(16) NOT NULL DEFAULT '' COMMENT 'RKE2 role the node starts as: server or agent' AFTER `role`,
  ADD COLUMN `kube_version` varchar(64) NOT NULL DEFAULT '' COMMENT 'RKE2 version the node installs' AFTER `agent_type`,
  ADD COLUMN `server_address` varchar(255) NOT NULL DEFAULT '' COMMENT 'Cluster API address the node registers with' AFTER `kube_version`,
  ADD COLUMN `node_labels` text DEFAULT NULL COMMENT 'Comma-separated node labels' AFTER `server_address`,
  ADD COLUMN `node_taints` text DEFAULT NULL COMMENT 'Comma-separated node taints' AFTER `node_labels`;
