/*!40101 SET @OLD_CHARACTER_SET_CLIENT=@@CHARACTER_SET_CLIENT */;
/*!40101 SET @OLD_CHARACTER_SET_RESULTS=@@CHARACTER_SET_RESULTS */;
/*!40101 SET @OLD_COLLATION_CONNECTION=@@COLLATION_CONNECTION */;
/*!50503 SET NAMES utf8mb4 */;
/*!40103 SET @OLD_TIME_ZONE=@@TIME_ZONE */;
/*!40103 SET TIME_ZONE='+00:00' */;
/*!40014 SET @OLD_UNIQUE_CHECKS=@@UNIQUE_CHECKS, UNIQUE_CHECKS=0 */;
/*!40014 SET @OLD_FOREIGN_KEY_CHECKS=@@FOREIGN_KEY_CHECKS, FOREIGN_KEY_CHECKS=0 */;
/*!40101 SET @OLD_SQL_MODE=@@SQL_MODE, SQL_MODE='NO_AUTO_VALUE_ON_ZERO' */;
/*!40111 SET @OLD_SQL_NOTES=@@SQL_NOTES, SQL_NOTES=0 */;
/*!40101 SET @saved_cs_client     = @@character_set_client */;
/*!50503 SET character_set_client = utf8mb4 */;
CREATE TABLE IF NOT EXISTS `audit_log` (
  `id` int NOT NULL AUTO_INCREMENT,
  `project_uuid` varchar(255) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci DEFAULT NULL,
  `cluster_uuid` varchar(36) DEFAULT NULL,
  `event` text,
  `create_date` datetime DEFAULT NULL,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
/*!40101 SET character_set_client = @saved_cs_client */;
/*!40101 SET @saved_cs_client     = @@character_set_client */;
/*!50503 SET character_set_client = utf8mb4 */;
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
  `application_credential_secret_enc` text,
  `create_request` json DEFAULT NULL,
  `cluster_subdomain_hash` varchar(36) DEFAULT NULL,
  `kubeconfig_public_key` text,
  `create_state` enum('INITIAL','LOADBALANCER','FLOATING_IP','SECURITY_GROUPS','SERVER_GROUPS','PORTS','COMPUTES','DNS','KUBECONFIG','COMPLETED') DEFAULT 'INITIAL',
  PRIMARY KEY (`id`),
  UNIQUE KEY `cluster_uuid` (`cluster_uuid`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
/*!40101 SET character_set_client = @saved_cs_client */;
/*!40101 SET @saved_cs_client     = @@character_set_client */;
/*!50503 SET character_set_client = utf8mb4 */;
CREATE TABLE IF NOT EXISTS `cluster_secrets` (
  `id` bigint NOT NULL AUTO_INCREMENT,
  `cluster_uuid` varchar(36) NOT NULL,
  `purpose` varchar(32) NOT NULL,
  `credential_id` varchar(64) DEFAULT NULL,
  `secret_enc` text NOT NULL,
  `expires_at` datetime NOT NULL,
  `created_at` datetime NOT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `uniq_cluster_secrets_cluster_purpose` (`cluster_uuid`,`purpose`),
  KEY `idx_cluster_secrets_expires_at` (`expires_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='Short-lived sealed credentials for in-flight cluster create/delete jobs';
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
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='Hashes of single-use tokens new nodes trade for their join secrets';
CREATE TABLE IF NOT EXISTS `errors` (
  `id` bigint NOT NULL AUTO_INCREMENT,
  `cluster_uuid` varchar(36) DEFAULT NULL,
  `error_message` text NOT NULL,
  `created_at` datetime NOT NULL,
  PRIMARY KEY (`id`),
  KEY `idx_cluster_uuid` (`cluster_uuid`),
  KEY `idx_created_at` (`created_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='Stores cluster operation errors for monitoring and debugging';
/*!40101 SET character_set_client = @saved_cs_client */;
/*!40101 SET @saved_cs_client     = @@character_set_client */;
/*!50503 SET character_set_client = utf8mb4 */;
CREATE TABLE IF NOT EXISTS `jobs` (
  `id` bigint NOT NULL AUTO_INCREMENT,
  `job_uuid` varchar(36) NOT NULL,
  `job_type` varchar(64) NOT NULL,
  `status` varchar(24) NOT NULL,
  `idempotency_key` varchar(128) NOT NULL,
  `cluster_uuid` varchar(36) DEFAULT NULL,
  `project_uuid` varchar(36) DEFAULT NULL,
  `payload` json DEFAULT NULL,
  `attempts` int NOT NULL DEFAULT '0',
  `max_attempts` int NOT NULL DEFAULT '10',
  `last_error` text,
  `next_run_at` datetime DEFAULT NULL,
  `locked_by` varchar(64) DEFAULT NULL,
  `locked_at` datetime DEFAULT NULL,
  `created_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP,
  `updated_at` datetime NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  PRIMARY KEY (`id`),
  UNIQUE KEY `uq_job_uuid` (`job_uuid`),
  UNIQUE KEY `uq_idempotency_key` (`idempotency_key`),
  KEY `idx_status_next` (`status`,`next_run_at`),
  KEY `idx_cluster_uuid` (`cluster_uuid`),
  KEY `idx_project_uuid` (`project_uuid`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
/*!40101 SET character_set_client = @saved_cs_client */;
/*!40101 SET @saved_cs_client     = @@character_set_client */;
/*!50503 SET character_set_client = utf8mb4 */;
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
/*!40101 SET character_set_client = @saved_cs_client */;
/*!40101 SET @saved_cs_client     = @@character_set_client */;
/*!50503 SET character_set_client = utf8mb4 */;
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
/*!40101 SET character_set_client = @saved_cs_client */;
/*!40101 SET @saved_cs_client     = @@character_set_client */;
/*!50503 SET character_set_client = utf8mb4 */;
CREATE TABLE IF NOT EXISTS `resources` (
  `id` int NOT NULL AUTO_INCREMENT,
  `cluster_uuid` varchar(36) DEFAULT NULL,
  `resource_type` varchar(30) DEFAULT NULL,
  `resource_uuid` varchar(36) DEFAULT NULL,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='Stores cluster-related resources for tracking and management';
/*!40101 SET character_set_client = @saved_cs_client */;
/*!40103 SET TIME_ZONE=@OLD_TIME_ZONE */;

/*!40101 SET SQL_MODE=@OLD_SQL_MODE */;
/*!40014 SET FOREIGN_KEY_CHECKS=@OLD_FOREIGN_KEY_CHECKS */;
/*!40014 SET UNIQUE_CHECKS=@OLD_UNIQUE_CHECKS */;
/*!40101 SET CHARACTER_SET_CLIENT=@OLD_CHARACTER_SET_CLIENT */;
/*!40101 SET CHARACTER_SET_RESULTS=@OLD_CHARACTER_SET_RESULTS */;
/*!40101 SET COLLATION_CONNECTION=@OLD_COLLATION_CONNECTION */;
/*!40111 SET SQL_NOTES=@OLD_SQL_NOTES */;