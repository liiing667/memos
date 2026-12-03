CREATE TABLE IF NOT EXISTS email_outbox (
  id            SERIAL PRIMARY KEY,
  created_ts    BIGINT      NOT NULL DEFAULT EXTRACT(EPOCH FROM NOW()),
  updated_ts    BIGINT      NOT NULL DEFAULT EXTRACT(EPOCH FROM NOW()),
  kind          VARCHAR(32) NOT NULL,
  status        VARCHAR(16) NOT NULL DEFAULT 'PENDING',
  config        TEXT        NOT NULL,
  message       TEXT        NOT NULL,
  attempts      INTEGER     NOT NULL DEFAULT 0,
  max_attempts  INTEGER     NOT NULL DEFAULT 5,
  next_retry_ts BIGINT      NOT NULL DEFAULT 0,
  last_error    TEXT        NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_email_outbox_replay ON email_outbox(status, next_retry_ts);
