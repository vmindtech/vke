-- Databases created from a schema file older than 2026-10-21 list the delete_state values in lower case.
-- MySQL returns an enum value the way its definition spells it, and VKE compares it with the upper-case
-- names, so cluster deletion stopped there at "unsupported delete_state". The ALTER converts the stored
-- values too. Where the column already has this definition, it changes nothing.

ALTER TABLE `clusters`
  MODIFY COLUMN `delete_state` enum('INITIAL','LOADBALANCER','DNS','FLOATING_IP','NODES','SECURITY_GROUPS','CREDENTIALS','COMPLETED') DEFAULT NULL;
