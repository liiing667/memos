CREATE TABLE IF NOT EXISTS `email_outbox` (
  `id`            INT          NOT NULL AUTO_INCREMENT PRIMARY KEY,
  `created_ts`    BIGINT       NOT NULL DEFAULT (UNIX_TIMESTAMP()),
  `updated_ts`    BIGINT       NOT NULL DEFAULT (UNIX_TIMESTAMP()),
  `kind`          VARCHAR(32)  NOT NULL,
  `status`        VARCHAR(16)  NOT NULL DEFAULT 'PENDING',
  `config`        TEXT         NOT NULL,
  `message`       TEXT         NOT NULL,
  `attempts`      INT          NOT NULL DEFAULT 0,
  `max_attempts`  INT          NOT NULL DEFAULT 5,
  `next_retry_ts` BIGINT       NOT NULL DEFAULT 0,
  `last_error`    TEXT         NOT NULL
);

CREATE INDEX `idx_email_outbox_replay` ON `email_outbox`(`status`, `next_retry_ts`);
