-- Space admin handover: a tracked, consent-based transfer of Space
-- administration from an outgoing administrator to an active member of the
-- same Space. The generated pending_slot marker is 1 only for PENDING rows
-- and NULL otherwise; MySQL unique indexes allow multiple NULLs, so the
-- composite unique index enforces at most one open handover per Space while
-- retaining every terminal record.
CREATE TABLE IF NOT EXISTS `space_handover` (
  `id` INT NOT NULL AUTO_INCREMENT PRIMARY KEY,
  `uid` VARCHAR(256) NOT NULL UNIQUE,
  `space_id` INT NOT NULL,
  `from_user_id` INT NOT NULL,
  `to_user_id` INT NOT NULL,
  `status` VARCHAR(256) NOT NULL CHECK (`status` IN ('PENDING', 'ACCEPTED', 'REJECTED', 'CANCELLED')),
  `created_ts` BIGINT NOT NULL DEFAULT 0,
  `resolved_ts` BIGINT NOT NULL DEFAULT 0,
  `pending_slot` INT GENERATED ALWAYS AS (CASE WHEN `status` = 'PENDING' THEN 1 ELSE NULL END) STORED,
  UNIQUE KEY `idx_space_handover_pending` (`space_id`, `pending_slot`),
  KEY `idx_space_handover_to_user` (`to_user_id`, `status`),
  KEY `idx_space_handover_space` (`space_id`, `id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
