-- Baseline: the tables VKE had before migration 0001. With it, make migrate-up builds the whole schema in
-- an empty database, and that database has a migration record from the start.
--
-- Every statement is CREATE TABLE IF NOT EXISTS, so nothing changes where the tables already exist, and a
-- database whose record is at version 1 or later does not run this file at all.

CREATE TABLE IF NOT EXISTS `audit_log` (
  `id` int NOT NULL AUTO_INCREMENT,
  `project_uuid` varchar(255) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci DEFAULT NULL,
  `cluster_uuid` varchar(36) DEFAULT NULL,
  `event` text,
  `create_date` datetime DEFAULT NULL,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE IF NOT EXISTS `clusters` (
  `id` int NOT NULL AUTO_INCREMENT,
  `cluster_uuid` varchar(36) DEFAULT NULL,
  `cluster_name` varchar(50) DEFAULT NULL,
  `cluster_create_date` datetime DEFAULT NULL,
  `cluster_delete_date` datetime DEFAULT NULL,
  `cluster_update_date` datetime DEFAULT NULL,
  `cluster_version` varchar(30) DEFAULT NULL,
  `cluster_status` enum('Active','Creating','Updating','Deleting','Deleted','Error') DEFAULT NULL,
  `cluster_project_uuid` varchar(255) DEFAULT NULL,
  `cluster_loadbalancer_uuid` varchar(255) DEFAULT NULL,
  `cluster_register_token` varchar(255) DEFAULT NULL,
  `cluster_subnets` json DEFAULT NULL,
  `cluster_node_keypair_name` varchar(140) DEFAULT NULL,
  `cluster_endpoint` varchar(144) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci DEFAULT NULL,
  `cluster_api_access` enum('public','private') DEFAULT 'public',
  `cluster_agent_token` varchar(255) DEFAULT NULL,
  `floating_ip_uuid` varchar(255) DEFAULT NULL,
  `cluster_cloudflare_record_id` varchar(36) DEFAULT NULL,
  `cluster_shared_security_group` varchar(50) DEFAULT NULL,
  `application_credential_id` varchar(36) DEFAULT NULL,
  `cluster_certificate_expire_date` datetime DEFAULT NULL,
  `delete_state` enum('INITIAL','LOADBALANCER','DNS','FLOATING_IP','NODES','SECURITY_GROUPS','CREDENTIALS','COMPLETED') DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `cluster_uuid` (`cluster_uuid`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE IF NOT EXISTS `errors` (
  `id` bigint NOT NULL AUTO_INCREMENT,
  `cluster_uuid` varchar(36) DEFAULT NULL,
  `error_message` text NOT NULL,
  `created_at` datetime NOT NULL,
  PRIMARY KEY (`id`),
  KEY `idx_cluster_uuid` (`cluster_uuid`),
  KEY `idx_created_at` (`created_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='Stores cluster operation errors for monitoring and debugging';

CREATE TABLE IF NOT EXISTS `kubeconfigs` (
  `id` int NOT NULL AUTO_INCREMENT,
  `cluster_uuid` varchar(36) DEFAULT NULL,
  `kubeconfig` text,
  `create_date` datetime DEFAULT NULL,
  `update_date` datetime DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `cluster_uuid` (`cluster_uuid`),
  CONSTRAINT `kubeconfigs_ibfk_1` FOREIGN KEY (`cluster_uuid`) REFERENCES `clusters` (`cluster_uuid`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE IF NOT EXISTS `node_groups` (
  `id` int NOT NULL AUTO_INCREMENT,
  `cluster_uuid` varchar(36) DEFAULT NULL,
  `node_group_name` varchar(255) DEFAULT NULL,
  `node_group_labels` json DEFAULT NULL,
  `node_group_taints` json DEFAULT NULL COMMENT 'Kubernetes taints for node group scheduling',
  `node_group_uuid` varchar(36) DEFAULT NULL,
  `node_group_min_size` int DEFAULT NULL,
  `node_group_max_size` int DEFAULT NULL,
  `node_disk_size` int DEFAULT NULL,
  `node_flavor_uuid` varchar(36) DEFAULT NULL,
  `node_groups_status` enum('Active','Updating','Deleted','Creating') DEFAULT NULL,
  `node_groups_type` enum('master','worker') DEFAULT NULL,
  `node_group_security_group` varchar(50) DEFAULT NULL,
  `is_hidden` tinyint(1) DEFAULT NULL,
  `node_group_create_date` datetime DEFAULT NULL,
  `node_group_update_date` datetime DEFAULT NULL,
  `node_group_delete_date` datetime DEFAULT NULL,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE IF NOT EXISTS `resources` (
  `id` int NOT NULL AUTO_INCREMENT,
  `cluster_uuid` varchar(36) DEFAULT NULL,
  `resource_type` varchar(30) DEFAULT NULL,
  `resource_uuid` varchar(36) DEFAULT NULL,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='Stores cluster-related resources for tracking and management';
