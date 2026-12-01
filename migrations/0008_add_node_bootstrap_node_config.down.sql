ALTER TABLE `node_bootstrap_tokens`
  DROP COLUMN `node_taints`,
  DROP COLUMN `node_labels`,
  DROP COLUMN `server_address`,
  DROP COLUMN `kube_version`,
  DROP COLUMN `agent_type`;
